package beichen

import (
	"database/sql"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestRatMilliKeepsExactInteger(t *testing.T) {
	// The old float64 path cannot represent this integer exactly and returned
	// 9007199254740992, drifting one milli-credit from trial_credits.
	value := new(big.Rat).SetFrac64(9007199254740993, 1000)
	if got := ratMilli(value); got != 9007199254740993 {
		t.Fatalf("ratMilli=%d, want exact 9007199254740993", got)
	}
	if got := ratMilli(big.NewRat(1, 2000)); got != 1 {
		t.Fatalf("half-credit rounding=%d, want 1", got)
	}
}

// BILL-03: the teacher comparison row must reuse the dispatch quote. A pure
// tiered quote, a missing tier and a vanished publication are all covered.
func TestComparisonTrialMatchesConditionalChargePostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	credential := keys[0]
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	org, project, student, studentKey, model := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Trial Org',now(),now())`, org)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Trial Student','trial@example.test','fixture','student',now(),now())`, student)
	exec(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, student)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
		VALUES($1,$2,'Trial Project',1000000,now(),now())`, project, org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, student)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES($1,$2,$3,'Trial Key','active','trial-hash','trial',now(),now(),now())`, studentKey, project, student)
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'trial-school','Trial school','active',1000,now(),now())`, model)
	exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, studentKey, model)
	exec(`INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,status,priority,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,$3,'overview-ok','openai_responses','active',10,now(),now())`,
		model, provider, credential)

	const quote = `{"intervals":[
		{"min_tokens":0,"max_tokens":100,"input_price":0.000001,"output_price":0.000002,
		 "cache_read_price":0.0000005,"cache_write_price":0.00000025},
		{"min_tokens":100,"input_price":0.000001,"output_price":0.000002,
		 "cache_read_price":0.0000005,"cache_write_price":0.00000025}
		]}`
	const missingTier = `{"intervals":[{"min_tokens":1000,"input_price":0.000001,"output_price":0.000002}]}`
	exec(`WITH first_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '1 hour',1) RETURNING id,credential_id,effective_at
	), quote AS (
		INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id,first_rate.effective_at,c.updated_at,1,now()+interval '1 hour',first_rate.id,
		  jsonb_build_object('overview-ok',$2::jsonb,'overview-missing',$3::jsonb),sha256(c.credential_ciphertext)
		FROM first_rate JOIN provider_credentials c ON c.id=first_rate.credential_id
		RETURNING effective_at,credential_id
	)
	INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
	SELECT credential_id,model,'upstream','base','panel',effective_at,1000000,2000000,500000,250000
	FROM quote CROSS JOIN (VALUES ('overview-ok'),('overview-missing')) names(model)`, credential, quote, missingTier)

	store := usage.NewStore(db)
	dispatch := func(name string) (usage.Reservation, usage.CallRoute) {
		t.Helper()
		route := usage.CallRoute{Beichen: true, ProviderID: provider, CredentialID: credential, UpstreamModelName: name}
		r, err := store.Reserve(ctx, studentKey, model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", usage.CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(ctx, r.CallID, route); err != nil {
			t.Fatal(err)
		}
		route.SentAt = time.Now().UTC()
		return r, route
	}
	p, out, read, write := int64(100), int64(3), int64(2), int64(4)
	metrics := usage.CallMetrics{State: usage.UsageReported, PromptTokens: &p, CompletionTokens: &out,
		CacheHitTokens: &read, CacheWriteTokens: &write}
	r, route := dispatch("overview-ok")
	if err := store.Finalize(ctx, r, true, "succeeded", "", "", route, metrics); err != nil {
		t.Fatal(err)
	}
	var state, exact string
	if err := db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(trim_scale(beichen_credit_exact)::text,'')
		FROM gateway_calls WHERE id=$1`, r.CallID).Scan(&state, &exact); err != nil || state != "charged" || exact != "0.0102" {
		t.Fatalf("first charge state=%s exact=%s err=%v", state, exact, err)
	}
	exec(`UPDATE gateway_calls SET beichen_base_credits=NULL,beichen_base_source=NULL,
		pricing_detail=COALESCE(pricing_detail,'{}'::jsonb)-'base_credits' WHERE id=$1`, r.CallID)

	r, route = dispatch("overview-missing")
	q, zero := int64(10), int64(0)
	if err := store.Finalize(ctx, r, true, "succeeded", "", "", route,
		usage.CallMetrics{State: usage.UsageReported, PromptTokens: &q, CompletionTokens: &zero,
			CacheHitTokens: &zero, CacheWriteTokens: &zero}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT beichen_state FROM gateway_calls WHERE id=$1`, r.CallID).Scan(&state); err != nil || state != "pending_review" {
		t.Fatalf("missing tier state=%s err=%v, want pending_review", state, err)
	}

	start, err := dayStart(time.Now().In(beijing).Format(dayLayout))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var view Overview
	if err := readComparison(ctx, tx, provider, start, time.Now(), &view); err != nil {
		t.Fatal(err)
	}
	rows := map[string]Comparison{}
	for _, row := range view.Comparison {
		rows[row.Model] = row
	}
	ok, exists := rows["overview-ok"]
	if !exists || ok.TrialCredits == nil || *ok.TrialCredits != "0.0102" || ok.TrialCreditMilli == nil ||
		*ok.TrialCreditMilli != 10 || ok.TrialUnpricedCalls == nil || *ok.TrialUnpricedCalls != 0 ||
		ok.ChargedCredits == nil || *ok.ChargedCredits != "0.0102" {
		t.Fatalf("priced comparison=%+v", ok)
	}
	missing, exists := rows["overview-missing"]
	if !exists || missing.TrialCredits != nil || missing.TrialCreditMilli != nil ||
		missing.TrialUnpricedCalls == nil || *missing.TrialUnpricedCalls != 1 ||
		missing.ChargedCredits != nil || missing.PendingReviewCalls == nil || *missing.PendingReviewCalls != 1 {
		t.Fatalf("missing tier comparison=%+v", missing)
	}
}
