package beichen

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestBeichenGM1SharedBasePriceSettlementPostgres(t *testing.T) {
	ctx, db, provider, teacher, keys := newActionsPostgres(t)
	const secret, bearer = "sk-fixture-gm1", "fixture-web-session"
	const flash, pro = "deepseek-v4.1-flash", "deepseek-v4-pro"
	const protocol = "openai_compatible"
	credential := keys[1]
	manager := switchTestManager(t)
	sealed, err := manager.EncryptCredential(secret)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) { t.Helper(); execCatalogTestSQL(t, ctx, db, query, args...) }
	exec("UPDATE provider_credentials SET credential_ciphertext=$2 WHERE id=$1", credential, sealed)
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
VALUES($1,'GM1',sha256('shared-price-fixture'::bytea),false)`, credential)
	service := New(db, manager)
	service.ConfigurePanelFallback(bearer)
	gm1 := sharedPriceGroup(6, "openai", "active", "0.10",
		`{"name":"deepseek-v4.1-flash","pricing":null},{"name":"deepseek-v4-pro","pricing":null}`)
	gm3 := sharedPriceGroup(34, "openai", "active", "0.40",
		`{"name":"deepseek-v4.1-flash","pricing":{"input_price":0.000002,"output_price":0.000006,"cache_read_price":0,"cache_write_price":0}},
		  {"name":"deepseek-v4-pro","pricing":{"input_price":0.000009,"output_price":0.000027,"cache_read_price":3e-7,"cache_write_price":0}}`)
	channel := sharedPriceChannel(1, "GM1-DS/Minimax", "openai", "active", gm1, gm3)
	gm2Models := `{"name":"deepseek-v4.1-flash","pricing":null}`
	service.client.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			return nil, errors.New("expected metadata GET")
		}
		auth := req.Header.Get("Authorization")
		var body string
		switch {
		case req.URL.Host == publicKeyHost && req.URL.Path == "/api/v1/keys" && auth == "Bearer "+bearer:
			body = websiteKeyListFixture(secret, "GM1", 41, 6)
		case req.URL.String() == panelURL && auth == "Bearer "+bearer:
			gm2 := sharedPriceGroup(14, "openai", "active", "0.30", gm2Models)
			body = `{"code":0,"data":[` + channel + "," + sharedPriceChannel(2, "GM2-Kimi/GLM", "openai", "active", gm2) + `]}`
		case req.URL.Host == publicKeyHost && req.URL.Path == "/api/v1/groups/rates" && auth == "Bearer "+bearer:
			body = `{"code":0,"data":{"6":0.08,"14":0.30,"34":0.35}}`
		case req.URL.Path == modelsPath && auth == "Bearer "+secret:
			body = `{"data":[{"id":"deepseek-v4.1-flash","supported_protocols":["openai_compatible"]},
				{"id":"deepseek-v4-pro","supported_protocols":["openai_compatible"]}],"has_more":false}`
		default:
			return nil, errors.New("unexpected fixture metadata endpoint or credential")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	refresh := func() {
		t.Helper()
		if _, err := service.runJob(ctx, syncJob{provider: provider, credential: credential, kind: "billing"}, true); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	view, err := service.Overview(ctx, provider, "")
	if err != nil {
		t.Fatal(err)
	}
	group := datasetForCredential(t, view, credential, "billing")
	if group.GroupID == nil || *group.GroupID != 6 || group.EffectiveMultiplier == nil ||
		*group.EffectiveMultiplier != "0.08" || group.GroupRate == nil || *group.GroupRate != "0.10" {
		t.Fatalf("expected verified GM1 multiplier: %+v", group)
	}
	for _, model := range []string{flash, pro} {
		exec(`INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at)
VALUES($1,$2,$3,$4,200,1,now())`, provider, credential, model, protocol)
	}

	org, student, project, key := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec("INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture',now(),now())", org)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
VALUES($1,'Fixture','shared-base-price@example.test','fixture','student',now(),now())`, student)
	exec("INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())", student)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
VALUES($1,$2,'Fixture',1000000,now(),now())`, project, org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, student)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
VALUES($1,$2,$3,'Fixture','active','shared-base-price-fixture','fixture',now(),now(),now())`, key, project, student)

	store := usage.NewStore(db)
	for _, test := range []struct{ model, base, debit string }{
		{flash, "0.0208", "0.02288"},
		{pro, "0.0936", "0.10296"},
	} {
		modelID, err := service.EnableModel(ctx, provider, teacher, test.model, "")
		if err != nil {
			t.Fatalf("shared quote must be usable for %s: %v", test.model, err)
		}
		exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
VALUES(gen_random_uuid(),$1,$2,$3,now())`, student, project, modelID)
		route := usage.CallRoute{Beichen: true, ProviderID: provider, CredentialID: credential, UpstreamModelName: test.model}
		call, err := store.Reserve(ctx, key, modelID, uuid.NewString(), protocol, "/v1/chat/completions", "", "", usage.CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(ctx, call.CallID, route); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkSent(ctx, call.CallID); err != nil {
			t.Fatal(err)
		}
		route.SentAt = time.Now().UTC()
		input, output, zero := int64(1000), int64(100), int64(0)
		metrics := usage.CallMetrics{State: usage.UsageReported, PromptTokens: &input, CompletionTokens: &output,
			CacheHitTokens: &zero, CacheWriteTokens: &zero}
		if err := store.Finalize(ctx, call, true, "succeeded", "", "", route, metrics); err != nil {
			t.Fatal(err)
		}
		var base, debit, review string
		err = db.QueryRowContext(ctx, `SELECT COALESCE(trim_scale(beichen_base_credits)::text,''),
  COALESCE(trim_scale(student_credits)::text,''), COALESCE(beichen_review_reason,'')
FROM gateway_calls WHERE id=$1`, call.CallID).Scan(&base, &debit, &review)
		if err != nil || base != test.base || debit != test.debit || review != "" {
			t.Fatalf("%s: base %q, debit %q, review %q, error %v", test.model, base, debit, review, err)
		}
	}

	// A conflicting refresh must remove the previously usable Flash quote
	// while leaving Pro available on the same Key and multiplier.
	gm2Models = `{"name":"deepseek-v4.1-flash","pricing":{"input_price":0.000012,"output_price":0.000006,"cache_read_price":0,"cache_write_price":0}}`
	refresh()
	var flashUnpriced, proPriced bool
	var diagnostic string
	err = db.QueryRowContext(ctx, `
SELECT s.model_pricing->$2='null'::jsonb, jsonb_typeof(s.model_pricing->$3)='object', d.last_error
FROM beichen_panel_snapshots s JOIN beichen_datasets d ON d.credential_id=s.credential_id AND d.kind='prices'
WHERE s.credential_id=$1 ORDER BY s.effective_at DESC LIMIT 1`, credential, flash, pro).Scan(&flashUnpriced, &proPriced, &diagnostic)
	if err != nil || !flashUnpriced || !proPriced || !strings.Contains(diagnostic, "北辰同轮官网基础价冲突："+flash) {
		t.Fatalf("conflict refresh: unpriced=%t priced=%t diagnostic=%q error=%v", flashUnpriced, proPriced, diagnostic, err)
	}
}
