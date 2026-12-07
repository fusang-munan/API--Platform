package httpapi

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const graceModel = "fixture-refresh-grace"

type refreshGraceFixture struct {
	*usageHTTPFixture
	provider, key, model uuid.UUID
	studentID            uuid.UUID
	revision             time.Time
	teacher, student     string
}

func newRefreshGraceFixture(t *testing.T) refreshGraceFixture {
	t.Helper()
	f := refreshGraceFixture{usageHTTPFixture: newUsageHTTPFixture(t), provider: uuid.New(), key: uuid.New(), model: uuid.New()}
	_, f.teacher = f.account(t, "teacher")
	f.studentID, f.student = f.account(t, "student")
	ciphertext, err := f.manager.EncryptCredential("fixture-refresh-grace-key")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at)
VALUES($1,'Grace fixture','https://api.beichenapi.com',now(),now())`, f.provider)
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'Grace fixture',$3,now()-interval '100 hours',now()-interval '100 hours')`, f.key, f.provider, ciphertext)
	if err := f.db.QueryRowContext(f.ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", f.key).Scan(&f.revision); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,is_common,created_at,updated_at)
VALUES($1,$2::text,$2::text,'active',1000,true,now(),now())`, f.model, graceModel)
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,$4,'openai_responses',now(),now())`, f.model, f.provider, f.key, graceModel)
	f.exec(t, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
VALUES($1,$2,$3,'openai_responses',200,1,now(),now())`, f.provider, f.key, graceModel)
	f.scan(t, graceModel, nil)
	return f
}

func (f refreshGraceFixture) chargeWithGrace(t *testing.T) {
	t.Helper()
	org, project, key := uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Grace fixture',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
VALUES($1,$2,'Grace fixture',1000000,now(),now())`, project, org)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, f.studentID)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
VALUES($1,$2,$3,'Grace fixture','active','fixture-grace-hash','fixture',now(),now(),now())`, key, project, f.studentID)
	f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
VALUES(gen_random_uuid(),$1,$2,$3,now())`, f.studentID, project, f.model)
	store := usage.NewStore(f.db)
	route := usage.CallRoute{ProviderID: f.provider, CredentialID: f.key, UpstreamModelName: graceModel, Beichen: true}
	call, err := store.Reserve(f.ctx, key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", usage.CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareDispatch(f.ctx, call.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now().UTC()
	input, output, zero := int64(10_000), int64(2_500), int64(0)
	metrics := usage.CallMetrics{State: usage.UsageReported, PromptTokens: &input, CompletionTokens: &output,
		CacheHitTokens: &zero, CacheWriteTokens: &zero}
	if err := store.Finalize(f.ctx, call, true, "succeeded", "", "", route, metrics); err != nil {
		t.Fatal(err)
	}
	var billed string
	var recordedSuccess time.Time
	if err := f.db.QueryRowContext(f.ctx, `SELECT trim_scale(student_credits)::text,(pricing_detail->>'price_last_success_at')::timestamptz
FROM gateway_calls WHERE id=$1 AND billing_state='charged' AND pricing_detail->'price_grace'='true'::jsonb`,
		call.CallID).Scan(&billed, &recordedSuccess); err != nil || billed != "1.8" || time.Since(recordedSuccess) < 24*time.Hour {
		t.Fatalf("24-hour snapshot should charge exactly 1.8 credits with its audit time, got %s %v (%v)", billed, recordedSuccess, err)
	}
}

func (f refreshGraceFixture) scan(t *testing.T, model string, failure error) {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	snapshot := catalog.BeichenModelSnapshot{Entries: []catalog.ProviderEntry{{ID: model, SupportedProtocols: []string{"openai_responses"}}}, Complete: true}
	observation, err := catalog.SaveBeichenKeyScan(f.ctx, tx, f.provider, f.key, f.revision, time.Now().UTC(), snapshot, failure)
	if err != nil || !errors.Is(observation, failure) {
		t.Fatalf("scan outcome: %v, write error: %v", observation, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f refreshGraceFixture) price(t *testing.T, age, failure string) {
	t.Helper()
	f.exec(t, `WITH rate AS (
  INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
  VALUES($1,statement_timestamp()-$2::interval,0.6,5,false)
  RETURNING credential_id,id,effective_at
), quote AS (
  INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,credential_ciphertext_sha256)
  SELECT r.credential_id,r.effective_at,c.updated_at,5,r.effective_at+interval '20 minutes',r.id,sha256(c.credential_ciphertext)
  FROM rate r JOIN provider_credentials c ON c.id=r.credential_id
), fixed AS (
  INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,group_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
  SELECT r.credential_id,$3,'upstream','base','panel',r.effective_at,5,2000000,4000000,0,0 FROM rate r
)
INSERT INTO beichen_datasets(credential_id,kind,last_success,last_error)
SELECT credential_id,'billing',effective_at,NULLIF($4,'') FROM rate
ON CONFLICT(credential_id,kind) DO UPDATE SET last_success=excluded.last_success,last_error=excluded.last_error`, f.key, age, graceModel, failure)
}

func (f refreshGraceFixture) check(t *testing.T, available, catalogGrace, priceGrace bool) {
	t.Helper()
	teacher := readUsageHTTPData[[]controlplane.ModelView](t, f.get("/api/v1/teacher/models", f.teacher))
	found := false
	for _, row := range teacher {
		found = found || row.ModelID == graceModel
	}
	student := readUsageHTTPData[controlplane.StudentCatalogPage](t, f.get("/api/v1/student/model-catalog?q="+graceModel, f.student))
	if found != available || (student.Total == 1) != available {
		t.Fatalf("want listed=%t, teacher=%t student count=%d", available, found, student.Total)
	}
	path := "/api/v1/teacher/providers/" + f.provider.String() + "/beichen"
	overview := readUsageHTTPData[beichen.Overview](t, f.get(path, f.teacher))
	caps := readUsageHTTPData[catalog.BeichenCapabilities](t, f.get(path+"/capabilities", f.teacher))
	checkGrace := func(label string, flags catalog.RefreshGrace) {
		t.Helper()
		if flags.CatalogGrace != catalogGrace || (flags.CatalogLastSuccessAt != nil) != catalogGrace ||
			flags.PriceGrace != priceGrace || (flags.PriceLastSuccessAt != nil) != priceGrace {
			t.Fatalf("%s: want catalog grace=%t price grace=%t, got %+v", label, catalogGrace, priceGrace, flags)
		}
	}
	modelFound := false
	for _, row := range caps.Capabilities {
		if row.Model == graceModel {
			checkGrace("model capability", row.RefreshGrace)
			modelFound = true
		}
	}
	if !modelFound {
		t.Fatal("missing capability for the bound model")
	}
	for _, row := range overview.ModelCatalog {
		if row.SchoolModelID == nil || *row.SchoolModelID != f.model {
			continue
		}
		if len(row.BoundRoutes) != 1 || len(row.StudentOfferRoutes) != 1 {
			t.Fatalf("missing teacher route diagnostics: %+v", row)
		}
		checkGrace("teacher bound route", row.BoundRoutes[0].RefreshGrace)
		checkGrace("teacher offer route", row.StudentOfferRoutes[0].RefreshGrace)
		if available {
			o := row.StudentOffers
			if o.Status != "stable" || len(o.Quotes) != 1 || o.Quotes[0].PriceStatus != "quoted" {
				t.Fatalf("expected the ordinary stable quote: %+v", o)
			}
			q := o.Quotes[0]
			if q.PriceGrace != priceGrace || len(q.Bands) != 1 || q.Bands[0].Rates.Input == nil ||
				*q.Bands[0].Rates.Input != "120" || q.ValidUntil == nil || !q.ValidUntil.After(time.Now()) {
				t.Fatalf("incorrect price or validity for the selected snapshot: %+v", q)
			}
		}
		return
	}
	t.Fatal("missing school model in teacher overview")
}

func TestBeichenCatalogRefreshGraceHTTPPostgres(t *testing.T) {
	f := newRefreshGraceFixture(t)
	f.price(t, "1 second", "")
	failure := catalog.BeichenHTTPStatus(http.StatusServiceUnavailable)
	f.scan(t, graceModel, failure)
	for _, age := range []struct {
		hours     int
		available bool
	}{{1, true}, {24, true}, {71, true}, {72, false}} {
		f.exec(t, `UPDATE beichen_datasets SET last_success=now()-make_interval(hours=>$2),
catalog_complete_at=now()-make_interval(hours=>$2) WHERE credential_id=$1 AND kind='catalog'`, f.key, age.hours)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-make_interval(hours=>$2)
WHERE credential_id=$1 AND model_id=$3`, f.key, age.hours, graceModel)
		f.check(t, age.available, age.available, false)
	}
	for _, denial := range []error{catalog.BeichenHTTPStatus(http.StatusUnauthorized),
		catalog.BeichenHTTPStatus(http.StatusForbidden), catalog.ErrBeichenKeyGroupNotAllowed} {
		f.scan(t, graceModel, nil)
		f.scan(t, graceModel, denial)
		f.check(t, false, false, false)
		f.scan(t, graceModel, failure)
		f.check(t, false, false, false)
	}
	f.scan(t, graceModel, nil)
	f.check(t, true, false, false)
	f.scan(t, "other-model", nil)
	f.check(t, false, false, false)
	f.scan(t, graceModel, failure)
	f.check(t, false, false, false)
	var status string
	if err := f.db.QueryRowContext(f.ctx, `SELECT status FROM provider_model_catalog WHERE credential_id=$1 AND model_id=$2`,
		f.key, graceModel).Scan(&status); err != nil || status != "active" {
		t.Fatalf("one complete omission should remove current coverage while keeping the row, status=%s: %v", status, err)
	}
}

func TestBeichenPriceRefreshGraceHTTPPostgres(t *testing.T) {
	t.Run("matching then refreshed", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.check(t, true, false, true)
		f.chargeWithGrace(t)
		f.price(t, "1 second", "")
		f.check(t, true, false, false)
	})
	t.Run("cutoff", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "72 hours", "HTTP 503")
		f.check(t, false, false, false)
	})
	t.Run("limited quote stays out of default lists", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.exec(t, `DELETE FROM beichen_price_versions WHERE credential_id=$1 AND source='panel'`, f.key)
		f.exec(t, `UPDATE beichen_panel_snapshots SET model_pricing=jsonb_build_object($2::text,
 '{"intervals":[{"min_tokens":100000,"input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"cache_write_price":0}]}'::jsonb)
WHERE credential_id=$1`, f.key, graceModel)
		f.check(t, false, false, true)
	})
	t.Run("changed identity and definitive denials", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.check(t, true, false, true)
		f.exec(t, `UPDATE beichen_datasets SET last_error=NULL WHERE credential_id=$1 AND kind='billing'`, f.key)
		f.check(t, false, false, false)
		f.exec(t, `UPDATE beichen_datasets SET last_error='HTTP 403' WHERE credential_id=$1 AND kind='billing'`, f.key)
		f.check(t, false, false, false)
		f.exec(t, `UPDATE beichen_datasets SET last_error='HTTP 503' WHERE credential_id=$1 AND kind='billing'`, f.key)
		f.exec(t, "UPDATE provider_credentials SET status='inactive' WHERE id=$1", f.key)
		f.check(t, false, false, false)
		f.exec(t, "UPDATE provider_credentials SET status='active' WHERE id=$1", f.key)
		for _, denial := range []error{catalog.BeichenHTTPStatus(http.StatusUnauthorized),
			catalog.BeichenHTTPStatus(http.StatusForbidden), catalog.ErrBeichenKeyGroupNotAllowed} {
			f.scan(t, graceModel, denial)
			f.check(t, false, false, false)
			f.scan(t, graceModel, nil)
		}
		f.exec(t, `UPDATE beichen_datasets SET website_group_observation=jsonb_build_object('group_status','assigned',
 'id',6,'credential_revision',$2::timestamptz,'checked_at',clock_timestamp()) WHERE credential_id=$1 AND kind='billing'`, f.key, f.revision)
		f.check(t, false, false, false)
		f.exec(t, `UPDATE beichen_datasets SET website_group_observation=NULL WHERE credential_id=$1 AND kind='billing'`, f.key)
		f.exec(t, `INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
VALUES($1,now()-interval '1 hour',0.7,5,false)`, f.key)
		f.check(t, false, false, false)
		f.exec(t, `DELETE FROM beichen_multiplier_versions WHERE credential_id=$1 AND multiplier=0.7`, f.key)
		f.check(t, true, false, true)
		newCiphertext, err := f.manager.EncryptCredential("fixture-replacement-key")
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE provider_credentials SET credential_ciphertext=$2,updated_at=clock_timestamp() WHERE id=$1`, f.key, newCiphertext)
		f.check(t, false, false, false)
	})
	t.Run("peak boundary", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.exec(t, `UPDATE beichen_multiplier_versions SET peak_enabled=true,timezone='UTC',
 peak_start='23:10',peak_end='23:20',peak_rate=1.2 WHERE credential_id=$1`, f.key)
		f.check(t, false, false, false)
	})
}
