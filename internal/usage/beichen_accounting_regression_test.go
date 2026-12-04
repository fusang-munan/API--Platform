package usage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type accountingFixture struct {
	ctx                                context.Context
	db                                 *sql.DB
	store                              *Store
	org, student, mentor, project, key uuid.UUID
	model, provider, credential        uuid.UUID
}

func newAccountingFixture(t *testing.T) *accountingFixture {
	t.Helper()
	ctx, db := newBeichenLedgerTestDB(t)
	exec := func(q string, args ...any) { t.Helper(); ledgerTestExec(t, ctx, db, q, args...) }
	f := &accountingFixture{ctx: ctx, db: db, store: NewStore(db),
		org: uuid.New(), student: uuid.New(), mentor: uuid.New(), project: uuid.New(), key: uuid.New(),
		model: uuid.New(), provider: uuid.New(), credential: uuid.New()}
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Accounting Org',now(),now())`, f.org)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Accounting Student','accounting@example.test','fixture','student',now(),now())`, f.student)
	exec(`INSERT INTO student_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, f.student)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Accounting Mentor','accounting-mentor@example.test','fixture','student',now(),now())`, f.mentor)
	exec(`INSERT INTO mentor_profiles(id,user_id,status,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,'active',now(),now())`, f.mentor)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
		VALUES($1,$2,'Accounting Project',2000000,now(),now())`, f.project, f.org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,2000000,now()),(gen_random_uuid(),$1,$3,0,now())`,
		f.project, f.student, f.mentor)
	exec(`INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now()),(gen_random_uuid(),$1,$3,now())`, f.org, f.student, f.mentor)
	exec(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, f.project, f.mentor)
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'accounting-test','Accounting test','active',1000,now(),now())`, f.model)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES($1,$2,$3,'Accounting Key','active','accounting-test-hash','fixture',now(),now(),now())`,
		f.key, f.project, f.student)
	exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, f.key, f.model)
	exec(`INSERT INTO providers(id,name,base_url,created_at,updated_at)
		VALUES($1,'Accounting Beichen','https://api.beichenapi.com',now(),now())`, f.provider)
	exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
		VALUES($1,$2,'GM1',decode('0a','hex'),now()-interval '2 hours',now()-interval '2 hours')`,
		f.credential, f.provider)
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
		VALUES($1,'GM1',decode(repeat('11',32),'hex'),false)`, f.credential)
	exec(`INSERT INTO beichen_panel_access(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
		SELECT id,1,91,decode('0b','hex'),$2,updated_at FROM provider_credentials WHERE id=$1`,
		f.credential, f.student)
	return f
}

func int64Ptr(v int64) *int64 { return &v }

func (f *accountingFixture) price(t *testing.T, model string, input, output, read, write *int64) {
	t.Helper()
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,
		input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,$2,'upstream','effective','billing',now()-interval '1 hour',$3,$4,$5,$6)`,
		f.credential, model, input, output, read, write)
}

func (f *accountingFixture) dispatch(t *testing.T, model, protocol string) (Reservation, CallRoute) {
	t.Helper()
	route := CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential, UpstreamModelName: model}
	path := "/v1/responses"
	if protocol == "anthropic" {
		path = "/v1/messages"
	}
	if protocol == "google_gemini_v1beta" {
		path = "/v1beta/models/" + model + ":generateContent"
	}
	r, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), protocol, path, "", "", CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.PrepareDispatch(f.ctx, r.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now().UTC()
	return r, route
}

func (f *accountingFixture) finalize(t *testing.T, r Reservation, route CallRoute, metrics CallMetrics) {
	t.Helper()
	if err := f.store.Finalize(f.ctx, r, true, "succeeded", "", "", route, metrics); err != nil {
		t.Fatal(err)
	}
}

func (f *accountingFixture) charge(t *testing.T, id uuid.UUID) (state, exact, base, source string) {
	t.Helper()
	err := f.db.QueryRowContext(f.ctx, `SELECT COALESCE(beichen_state,''),
		COALESCE(trim_scale(beichen_credit_exact)::text,''),COALESCE(trim_scale(beichen_base_credits)::text,''),
		COALESCE(beichen_base_source,'') FROM gateway_calls WHERE id=$1`, id).Scan(&state, &exact, &base, &source)
	if err != nil {
		t.Fatal(err)
	}
	return state, exact, base, source
}

func TestBeichenDispatchKeepsCommittedPricePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	const model = "price-publication"
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions
		(credential_id,model,track,basis,source,actor_id,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,$2,'school','manual','teacher',$3,now()-interval '1 hour',100000000,0,0,0)`,
		f.credential, model, f.student)
	insert, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer insert.Rollback()
	var stagedID int64
	if err := insert.QueryRowContext(f.ctx, `INSERT INTO beichen_price_versions
		(credential_id,model,track,basis,source,actor_id,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,$2,'school','manual','teacher',$3,clock_timestamp()+interval '1 minute',200000000,0,0,0)
		RETURNING id`, f.credential, model, f.student).Scan(&stagedID); err != nil {
		t.Fatal(err)
	}
	beforeInsert, beforeInsertRoute := f.dispatch(t, model, "google_gemini_v1beta")
	if err := insert.Commit(); err != nil {
		t.Fatal(err)
	}
	staged, stagedRoute := f.dispatch(t, model, "google_gemini_v1beta")

	publish, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer publish.Rollback()
	var effective time.Time
	if err := publish.QueryRowContext(f.ctx, `UPDATE beichen_price_versions SET effective_at=clock_timestamp()
		WHERE id=$1 RETURNING effective_at`, stagedID).Scan(&effective); err != nil {
		t.Fatal(err)
	}
	beforePublish, beforePublishRoute := f.dispatch(t, model, "google_gemini_v1beta")
	if beforePublishRoute.SentAt.Before(effective) {
		t.Fatalf("dispatch %s must be after the uncommitted effective_at %s", beforePublishRoute.SentAt, effective)
	}
	if err := publish.Commit(); err != nil {
		t.Fatal(err)
	}
	after, afterRoute := f.dispatch(t, model, "google_gemini_v1beta")

	prompt, zero := int64(1000), int64(0)
	for _, tc := range []struct {
		name, amount, base string
		call               Reservation
		route              CallRoute
	}{
		{"published", "0.22", "0.2", after, afterRoute},
		{"uncommitted publication", "0.11", "0.1", beforePublish, beforePublishRoute},
		{"future effective time", "0.11", "0.1", staged, stagedRoute},
		{"uncommitted insert", "0.11", "0.1", beforeInsert, beforeInsertRoute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.finalize(t, tc.call, tc.route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
				CompletionTokens: &zero, CacheHitTokens: &zero})
			if state, amount, base, source := f.charge(t, tc.call.CallID); state != "charged" ||
				amount != tc.amount || base != tc.base || source != "teacher_manual_price" {
				t.Fatalf("debit=%s/%s state=%s source=%s, want %s/%s", amount, base, state, source, tc.amount, tc.base)
			}
		})
	}
}

// USAGE-01: a 1.10 school receipt supplement must book base*factor and keep the
// receipt row consistent instead of tripping the legacy actual_cost*100 check.
func TestBeichenSchoolReceiptSupplementPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	f.price(t, "gemini-supplement", int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), int64Ptr(2_500_000))
	r, route := f.dispatch(t, "gemini-supplement", "google_gemini_v1beta")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, f.credential, response); err != nil {
		t.Fatal(err)
	}
	prompt, zero := int64(347), int64(0)
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
		CompletionTokens: &zero, CacheHitTokens: &zero})
	_, exact, base, _ := f.charge(t, r.CallID)
	if exact != "0.03817" || base != "0.0347" {
		t.Fatalf("first charge exact=%s base=%s", exact, base)
	}
	receipt := BeichenReceipt{ResponseID: response, RowID: 801, APIKeyID: 91,
		Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.000372",
		InputTokens: 347, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 10}
	for _, want := range []bool{true, false} {
		applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt)
		if err != nil || applied != want {
			t.Fatalf("receipt applied=%t want %t: %v", applied, want, err)
		}
	}
	state, exact, base, source := f.charge(t, r.CallID)
	if state != "charged" || exact != "0.04092" || base != "0.0372" || source != "receipt_usage_price" {
		t.Fatalf("supplement state=%s exact=%s base=%s source=%s", state, exact, base, source)
	}
	var applied, booked, baseBooked, factor, capped string
	err := f.db.QueryRowContext(f.ctx, `SELECT applied::text,trim_scale(credits_booked)::text,
		COALESCE(trim_scale(base_credits)::text,''),COALESCE(trim_scale(school_multiplier)::text,''),
		COALESCE(trim_scale(cap_credits)::text,'') FROM beichen_call_receipts WHERE row_id=801`).
		Scan(&applied, &booked, &baseBooked, &factor, &capped)
	if err != nil || applied != "true" || booked != "0.04092" || baseBooked != "0.0372" || factor != "1.1" || capped != "" {
		t.Fatalf("receipt row applied=%s booked=%s base=%s factor=%s cap=%s: %v", applied, booked, baseBooked, factor, capped, err)
	}
	var bucketDelta string
	if err := f.db.QueryRowContext(f.ctx, `SELECT trim_scale(sum(charged_milli+charged_milli_remainder)*0.001)::text
		FROM api_key_month_credit_buckets WHERE api_key_id=$1`, f.key).Scan(&bucketDelta); err != nil || bucketDelta != "0.04092" {
		t.Fatalf("bucket total=%s: %v", bucketDelta, err)
	}
}

// USAGE-13: a zero-cost first booking completed by a receipt must leave the
// zero-cost report instead of staying counted as a free call.
func TestBeichenZeroChargeReceiptRecountsPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	f.price(t, "gemini-zero", int64Ptr(0), int64Ptr(0), int64Ptr(0), int64Ptr(1_000_000))
	r, route := f.dispatch(t, "gemini-zero", "google_gemini_v1beta")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, f.credential, response); err != nil {
		t.Fatal(err)
	}
	prompt, zero := int64(100), int64(0)
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
		CompletionTokens: &zero, CacheHitTokens: &zero})
	var charged, zeros int
	if err := f.db.QueryRowContext(f.ctx, `SELECT charged_count,zero_cost_count FROM monthly_usage_cube
		WHERE api_key_id=$1`, f.key).Scan(&charged, &zeros); err != nil || charged != 0 || zeros != 1 {
		t.Fatalf("zero booking charged=%d zeros=%d: %v", charged, zeros, err)
	}
	receipt := BeichenReceipt{ResponseID: response, RowID: 802, APIKeyID: 91,
		Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.00001",
		InputTokens: 100, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 10}
	if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || !applied {
		t.Fatalf("zero-cost supplement applied=%t: %v", applied, err)
	}
	_, exact, _, _ := f.charge(t, r.CallID)
	if exact != "0.0011" {
		t.Fatalf("supplement exact=%s", exact)
	}
	if err := f.db.QueryRowContext(f.ctx, `SELECT charged_count,zero_cost_count FROM monthly_usage_cube
		WHERE api_key_id=$1`, f.key).Scan(&charged, &zeros); err != nil || charged != 1 || zeros != 0 {
		t.Fatalf("after supplement charged=%d zeros=%d: %v", charged, zeros, err)
	}
}

// USAGE-02: the dispatch snapshot is the only price evidence a receipt may use.
// A catalog row that disappears after dispatch still supplements the full
// amount; a call dispatched without the rate keeps its partial debit.
func TestBeichenReceiptMissingRateNeverCapsPostgres(t *testing.T) {
	t.Run("catalog rows removed after dispatch", func(t *testing.T) {
		f := newAccountingFixture(t)
		f.price(t, "gemini-catalog-gone", int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), int64Ptr(2_500_000))
		r, route := f.dispatch(t, "gemini-catalog-gone", "google_gemini_v1beta")
		response := uuid.New()
		if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, f.credential, response); err != nil {
			t.Fatal(err)
		}
		ledgerTestExec(t, f.ctx, f.db, `DELETE FROM beichen_price_versions WHERE credential_id=$1 AND model=$2`,
			f.credential, "gemini-catalog-gone")
		ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET student_cap_milli=50000 WHERE id=$1`, r.CallID)
		prompt, zero := int64(100), int64(0)
		f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
			CompletionTokens: &zero, CacheHitTokens: &zero})
		if _, exact, _, _ := f.charge(t, r.CallID); exact != "0.011" {
			t.Fatalf("first charge exact=%s", exact)
		}
		receipt := BeichenReceipt{ResponseID: response, RowID: 806, APIKeyID: 91,
			Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.000125",
			InputTokens: 100, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 10}
		for _, want := range []bool{true, false} {
			if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || applied != want {
				t.Fatalf("receipt applied=%t want %t: %v", applied, want, err)
			}
		}
		if _, exact, base, source := f.charge(t, r.CallID); exact != "0.01375" || base != "0.0125" || source != "receipt_usage_price" {
			t.Fatalf("snapshot supplement exact=%s base=%s source=%s", exact, base, source)
		}
	})

	t.Run("dispatch price lacks the cache-write rate", func(t *testing.T) {
		f := newAccountingFixture(t)
		f.price(t, "gemini-no-write", int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), nil)
		r, route := f.dispatch(t, "gemini-no-write", "google_gemini_v1beta")
		response := uuid.New()
		if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, f.credential, response); err != nil {
			t.Fatal(err)
		}
		ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET student_cap_milli=50000 WHERE id=$1`, r.CallID)
		prompt, zero := int64(100), int64(0)
		f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
			CompletionTokens: &zero, CacheHitTokens: &zero})
		_, exact, _, _ := f.charge(t, r.CallID)
		if exact != "0.011" {
			t.Fatalf("first charge exact=%s", exact)
		}
		receipt := BeichenReceipt{ResponseID: response, RowID: 803, APIKeyID: 91,
			Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.00001",
			InputTokens: 100, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 10}
		if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || applied {
			t.Fatalf("missing rate supplement applied=%t: %v", applied, err)
		}
		_, exact, _, _ = f.charge(t, r.CallID)
		var state string
		var booked string
		if err := f.db.QueryRowContext(f.ctx, `SELECT beichen_state,trim_scale(credits_booked)::text
		FROM beichen_call_receipts JOIN gateway_calls c ON c.id=call_id WHERE row_id=803`).Scan(&state, &booked); err != nil {
			t.Fatal(err)
		}
		if exact != "0.011" || state != "charged" || booked != "0.011" {
			t.Fatalf("call moved to exact=%s state=%s booked=%s", exact, state, booked)
		}
	})
}

// BILL-11: a poisoned recovery row must not stop the rest of the queue.
func TestBeichenRecoverExpiredContinuesPastBadRowPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	first, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.MarkSent(f.ctx, second.CallID); err != nil {
		t.Fatal(err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET lease_expires_at=now()-interval '2 hours' WHERE id IN ($1,$2)`,
		first.CallID, second.CallID)
	// The first row claims a hold larger than any bucket ever received.
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET multiplier_milli=999999999 WHERE id=$1`, first.CallID)
	if err := f.store.RecoverExpired(f.ctx); err == nil {
		t.Fatal("expected the poisoned row to be reported")
	}
	var firstState, secondState string
	if err := f.db.QueryRowContext(f.ctx, `SELECT billing_state FROM gateway_calls WHERE id=$1`, first.CallID).Scan(&firstState); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRowContext(f.ctx, `SELECT billing_state FROM gateway_calls WHERE id=$1`, second.CallID).Scan(&secondState); err != nil {
		t.Fatal(err)
	}
	if firstState != "pending" || secondState != "charged" {
		t.Fatalf("bad row=%s good row=%s", firstState, secondState)
	}
	// BILL-12: the isolated row records why it could not move the bucket so the
	// next automatic pass can retry it without a teacher decision.
	var retryReason string
	if err := f.db.QueryRowContext(f.ctx, `SELECT COALESCE(pricing_detail->>'ledger_retry_reason','')
		FROM gateway_calls WHERE id=$1`, first.CallID).Scan(&retryReason); err != nil || retryReason != "credit_bucket_rebuild_failed" {
		t.Fatalf("ledger retry reason=%q: %v", retryReason, err)
	}
	// BILL-14: recovery restores the turn identity, so the recovered call's
	// turn is finished instead of staying pending forever.
	var turn uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT turn_id FROM gateway_calls WHERE id=$1`, second.CallID).Scan(&turn); err != nil {
		t.Fatal(err)
	}
	var finished bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT finished_at IS NOT NULL FROM gateway_call_turns WHERE id=$1`, turn).Scan(&finished); err != nil || !finished {
		t.Fatalf("recovered turn finished=%t: %v", finished, err)
	}
}

// BILL-12: a missing monthly bucket is rebuilt from the attributable detail
// and the pending holds inside the same transaction, then the call settles.
func TestRecoverExpiredRebuildsMissingBucketPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	other := *f
	other.model = uuid.New()
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO models
		(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'bucket-fraction','Bucket fraction','active',1000,now(),now())`, other.model)
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, f.key, other.model)
	f.price(t, "gemini-bucket-carry", int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), int64Ptr(0))
	for _, fixture := range []*accountingFixture{f, &other} {
		call, route := fixture.dispatch(t, "gemini-bucket-carry", "google_gemini_v1beta")
		prompt, zero := int64(5), int64(0)
		fixture.finalize(t, call, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
			CompletionTokens: &zero, CacheHitTokens: &zero})
		if _, exact, _, _ := fixture.charge(t, call.CallID); exact != "0.00055" {
			t.Fatalf("fractional charge=%s, want 0.00055", exact)
		}
	}
	r, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.MarkSent(f.ctx, r.CallID); err != nil {
		t.Fatal(err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET lease_expires_at=now()-interval '2 hours' WHERE id=$1`, r.CallID)
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM project_month_credit_buckets WHERE project_id=$1 AND month=$2`, f.project, r.Month)
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM project_member_month_credit_buckets WHERE project_id=$1 AND user_id=$2 AND month=$3`, f.project, f.student, r.Month)
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM api_key_month_credit_buckets WHERE api_key_id=$1 AND month=$2`, f.key, r.Month)
	if err := f.store.RecoverExpired(f.ctx); err != nil {
		t.Fatal(err)
	}
	var billing string
	if err := f.db.QueryRowContext(f.ctx, `SELECT billing_state FROM gateway_calls WHERE id=$1`, r.CallID).Scan(&billing); err != nil || billing != "charged" {
		t.Fatalf("rebuilt reservation not charged: %s %v", billing, err)
	}
	var detail string
	if err := f.db.QueryRowContext(f.ctx, `SELECT trim_scale(sum(charged_milli+charged_milli_remainder)*0.001)::text
		FROM monthly_usage_cube WHERE api_key_id=$1 AND month=$2`, f.key, r.Month).Scan(&detail); err != nil || detail != "1.0011" {
		t.Fatalf("monthly detail=%s, want 1.0011: %v", detail, err)
	}
	for _, target := range []struct {
		table, match string
		args         []any
	}{
		{"project_month_credit_buckets", "project_id=$1 AND month=$2", []any{f.project, r.Month}},
		{"project_member_month_credit_buckets", "project_id=$1 AND user_id=$2 AND month=$3", []any{f.project, f.student, r.Month}},
		{"api_key_month_credit_buckets", "api_key_id=$1 AND month=$2", []any{f.key, r.Month}},
	} {
		var charged, pending int64
		var remainder, exact string
		if err := f.db.QueryRowContext(f.ctx, `SELECT charged_milli,trim_scale(charged_milli_remainder)::text,pending_milli,
			trim_scale((charged_milli+charged_milli_remainder)*0.001)::text FROM `+target.table+` WHERE `+target.match,
			target.args...).Scan(&charged, &remainder, &pending, &exact); err != nil ||
			charged != 1001 || remainder != "0.1" || pending != 0 || exact != detail {
			t.Fatalf("%s charged=%d+%s pending=%d amount=%s (detail %s): %v", target.table, charged, remainder, pending, exact, detail, err)
		}
	}
}

func TestRecoverExpiredFinishesUndispatchedTurnPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	r, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET lease_expires_at=now()-interval '2 hours' WHERE id=$1`, r.CallID)
	for i := 0; i < 2; i++ {
		if err := f.store.RecoverExpired(f.ctx); err != nil {
			t.Fatal(err)
		}
		var state, outcome, amount string
		var index, count int
		var finished, finalized sql.NullTime
		err := f.db.QueryRowContext(f.ctx, `SELECT c.billing_state,t.outcome,c.call_index,t.call_count,
			trim_scale((t.credit_milli+t.charged_milli_remainder)*0.001)::text,t.finished_at,c.finalized_at
			FROM gateway_calls c JOIN gateway_call_turns t ON t.id=c.turn_id WHERE c.id=$1 AND t.id=$2`, r.CallID, r.TurnID).
			Scan(&state, &outcome, &index, &count, &amount, &finished, &finalized)
		if err != nil || state != "failed" || outcome != "outcome_unknown" || index != r.CallIndex || count != index ||
			amount != "0" || !finished.Valid || !finalized.Valid || !finished.Time.Equal(finalized.Time) {
			t.Fatalf("released call state=%s turn outcome=%s index/count=%d/%d amount=%s finished/finalized=%v/%v: %v",
				state, outcome, index, count, amount, finished, finalized, err)
		}
	}
}

func TestRecoverExpiredUnsentReservationIsReleasedPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	r, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET lease_expires_at=now()-interval '2 hours' WHERE id=$1`, r.CallID)
	if err := f.store.RecoverExpired(f.ctx); err != nil {
		t.Fatal(err)
	}
	var released bool
	err = f.db.QueryRowContext(f.ctx, `SELECT c.billing_state='failed' AND c.outcome='outcome_unknown' AND c.finalized_at IS NOT NULL
		AND b.pending_milli=0 AND b.charged_milli=0
		AND NOT EXISTS (SELECT 1 FROM monthly_usage_cube m WHERE (m.api_key_id,m.model_id,m.month)=(c.api_key_id,c.model_id,c.month))
		FROM gateway_calls c JOIN api_key_month_credit_buckets b ON (b.api_key_id,b.month)=(c.api_key_id,c.month)
		WHERE c.id=$1`, r.CallID).Scan(&released)
	if err != nil || !released {
		t.Fatalf("unsent reservation did not release its hold: %t %v", released, err)
	}
}

// BILL-10: a mixed-candidate reservation that dispatched through the legacy
// route must release the Beichen hold when that route fails.
func TestBeichenLegacyDispatchReleasesReservePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	legacyProvider, legacyCredential := uuid.New(), uuid.New()
	beichen := CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential, UpstreamModelName: "beichen-model"}
	legacy := CallRoute{ProviderID: legacyProvider, CredentialID: legacyCredential, UpstreamModelName: "legacy-model"}
	r, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{}, legacy, beichen)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.PrepareDispatch(f.ctx, r.CallID, legacy); err != nil {
		t.Fatal(err)
	}
	legacy.SentAt = time.Now().UTC()
	legacy.UpstreamStatus = 500
	if err := f.store.Finalize(f.ctx, r, false, "upstream_failed", "http", "HTTP 500", legacy, CallMetrics{}); err != nil {
		t.Fatal(err)
	}
	state, _, _, _ := f.charge(t, r.CallID)
	var billing, review string
	var pending int64
	if err := f.db.QueryRowContext(f.ctx, `SELECT billing_state,COALESCE(beichen_review_reason,'')
		FROM gateway_calls WHERE id=$1`, r.CallID).Scan(&billing, &review); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRowContext(f.ctx, `SELECT pending_milli FROM api_key_month_credit_buckets
		WHERE api_key_id=$1 AND month=$2`, f.key, r.Month).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if state != "released" || billing != "failed" || review != "" || pending != 0 {
		t.Fatalf("state=%s billing=%s review=%s pending=%d", state, billing, review, pending)
	}
	var cubes int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM monthly_usage_cube WHERE api_key_id=$1`, f.key).Scan(&cubes); err != nil || cubes != 0 {
		t.Fatalf("legacy failed dispatch created %d usage rows: %v", cubes, err)
	}
}

// BILL-03: a pure tiered quote must price the receipt supplement from the same
// intervals as the first charge, never from the flat fallback rows.
func TestBeichenTieredReceiptSupplementPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	const tiers = `{"intervals":[
		{"min_tokens":0,"max_tokens":100,"input_price":0.000001,"output_price":0.000002},
		{"min_tokens":100,"input_price":0.000003,"output_price":0.000004,"cache_write_price":0.00000025}
		]}`
	ledgerTestExec(t, f.ctx, f.db, `WITH first_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '1 hour',0.5) RETURNING id,credential_id,effective_at
	), quote AS (
		INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id, first_rate.effective_at,c.updated_at,1,now()+interval '1 hour',first_rate.id,
		  jsonb_build_object('tier-receipt',$2::jsonb),sha256(c.credential_ciphertext)
		FROM first_rate JOIN provider_credentials c ON c.id=first_rate.credential_id
		RETURNING effective_at,credential_id
	)
	INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
	SELECT credential_id,'tier-receipt','upstream','base','panel',effective_at,9000000,9000000,0,0 FROM quote`, f.credential, tiers)
	r, route := f.dispatch(t, "tier-receipt", "google_gemini_v1beta")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, f.credential, response); err != nil {
		t.Fatal(err)
	}
	prompt, zero := int64(50), int64(0)
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
		CompletionTokens: &zero, CacheHitTokens: &zero})
	_, exact, _, _ := f.charge(t, r.CallID)
	if exact != "0.00275" {
		t.Fatalf("tier first charge exact=%s", exact)
	}
	ledgerTestExec(t, f.ctx, f.db, `WITH next_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,$2,0.9) RETURNING id,effective_at
	)
	INSERT INTO beichen_panel_snapshots (credential_id,effective_at,credential_revision,group_id,
		expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
	SELECT p.credential_id,n.effective_at,p.credential_revision,p.group_id,p.expires_at,n.id,p.model_pricing,p.credential_ciphertext_sha256
	FROM beichen_panel_snapshots p CROSS JOIN next_rate n WHERE p.credential_id=$1`, f.credential, route.SentAt.Add(-time.Minute))
	receipt := BeichenReceipt{ResponseID: response, RowID: 804, APIKeyID: 91,
		Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.00015125",
		InputTokens: 100, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 10}
	if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || !applied {
		t.Fatalf("tier receipt applied=%t: %v", applied, err)
	}
	_, exact, base, _ := f.charge(t, r.CallID)
	if exact != "0.0166375" || base != "0.015125" {
		t.Fatalf("tier supplement exact=%s base=%s", exact, base)
	}
}

func TestBeichenManualGapReceiptUsesDispatchFollowQuotePostgres(t *testing.T) {
	for _, tc := range []struct {
		name, firstAmount, firstSource string
		read                           int64
		manualRead, manualWrite        *int64
	}{
		{"receipt adds unpriced cache writes", "0.0011", "teacher_manual_price", 0, int64Ptr(0), nil},
		{"first debit already used follow quote", "0.0099", "gateway_usage_price", 10, nil, int64Ptr(1_000_000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountingFixture(t)
			const model = "gemini-manual-gap"
			f.price(t, model, int64Ptr(1_000_000), int64Ptr(2_000_000), int64Ptr(0), int64Ptr(2_500_000))
			ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions
				(credential_id,model,track,basis,source,actor_id,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
				VALUES($1,$2,'school','manual','teacher',$3,now()-interval '1 hour',10000000,0,$4,$5)`,
				f.credential, model, f.student, tc.manualRead, tc.manualWrite)
			call, route := f.dispatch(t, model, "google_gemini_v1beta")
			response := uuid.New()
			if err := f.store.RecordBeichenReceiptID(f.ctx, call.CallID, f.credential, response); err != nil {
				t.Fatal(err)
			}
			prompt, zero := int64(100), int64(0)
			f.finalize(t, call, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
				CompletionTokens: &zero, CacheHitTokens: &tc.read})
			if state, exact, _, source := f.charge(t, call.CallID); state != "charged" || exact != tc.firstAmount || source != tc.firstSource {
				t.Fatalf("first debit=%s state=%s source=%s, want %s/%s", exact, state, source, tc.firstAmount, tc.firstSource)
			}
			ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions
				(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
				VALUES($1,$2,'upstream','effective','billing',$3,4000000,2000000,0,9000000)`,
				f.credential, model, route.SentAt.Add(-time.Minute))
			receipt := BeichenReceipt{ResponseID: response, RowID: 805, APIKeyID: 91, Model: model,
				OccurredAt: route.SentAt, ActualCost: "0.000125", InputTokens: 100, CacheWriteTokens: 10}
			for _, want := range []bool{true, false} {
				if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || applied != want {
					t.Fatalf("receipt applied=%t, want %t: %v", applied, want, err)
				}
			}
			if state, exact, base, source := f.charge(t, call.CallID); state != "charged" ||
				exact != "0.01375" || base != "0.0125" || source != "receipt_usage_price" {
				t.Fatalf("supplement debit=%s base=%s state=%s source=%s", exact, base, state, source)
			}
		})
	}
}

// RECON-02: Gemini thoughts and tool input must be read back by the missing
// terminal settlement instead of pricing only the visible candidate tokens.
func TestTerminalPendingGeminiReasoningPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	f.price(t, "gemini-terminal", int64Ptr(1_000_000), int64Ptr(2_000_000), int64Ptr(500_000), int64Ptr(0))
	r, route := f.dispatch(t, "gemini-terminal", "google_gemini_v1beta")
	if err := f.store.Finalize(f.ctx, r, false, "upstream_failed", "stream", "Upstream stream did not complete.",
		route, CallMetrics{State: UsageInterrupted}); err != nil {
		t.Fatal(err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET prompt_tokens=100,completion_tokens=3,cache_hit_tokens=2,
		reasoning_tokens=2,tool_prompt_tokens=1,total_tokens=106,usage_state='partial',
		usage_reason='response_interrupted',finalized_at=now()-interval '1 hour' WHERE id=$1`, r.CallID)
	result, err := ResolveStaleTerminalPending(f.ctx, f.db, 10)
	if err != nil || result.Resolved != 1 {
		t.Fatalf("terminal resolve=%+v: %v", result, err)
	}
	_, exact, base, _ := f.charge(t, r.CallID)
	if exact != "0.0121" || base != "0.011" {
		t.Fatalf("gemini terminal exact=%s base=%s", exact, base)
	}
	var knownInput, knownOutput string
	if err := f.db.QueryRowContext(f.ctx, `SELECT pricing_detail->>'known_input_tokens',
		pricing_detail->>'known_output_tokens' FROM gateway_calls WHERE id=$1`, r.CallID).
		Scan(&knownInput, &knownOutput); err != nil || knownInput != "99" || knownOutput != "5" {
		t.Fatalf("terminal evidence input=%s output=%s: %v", knownInput, knownOutput, err)
	}
}

// BILL-09: a fixed per-call price larger than the remaining balance must be
// rejected; the Beichen admission token still only needs a positive balance.
func TestReserveRejectsFixedPriceOverBalancePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE project_members SET monthly_credit_quota_milli=30
		WHERE project_id=$1 AND user_id=$2`, f.project, f.student)
	legacy := CallRoute{ProviderID: uuid.New(), CredentialID: uuid.New(), UpstreamModelName: "legacy"}
	_, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses",
		"", "", CallCorrelation{}, legacy)
	var quota *QuotaError
	if !errors.As(err, &quota) || quota.Code != "member_quota_exceeded" {
		t.Fatalf("fixed price over balance: %v", err)
	}
	beichen := CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential, UpstreamModelName: "beichen"}
	if _, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses",
		"", "", CallCorrelation{}, beichen); err != nil {
		t.Fatalf("positive balance should admit the Beichen admission token: %v", err)
	}
}

// USAGE-03: deactivating a key releases reservations that never dispatched
// and leaves a dispatched request to its normal finalizer.
func TestDeactivateKeyReleasesUndispatchedReservePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	legacy, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	beichen := CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential, UpstreamModelName: "beichen"}
	reserved, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses",
		"", "", CallCorrelation{}, beichen)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses",
		"", "", CallCorrelation{}, beichen)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.PrepareDispatch(f.ctx, sent.CallID, beichen); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DeactivateKey(f.ctx, f.mentor, f.key, "fixture deactivation"); err != nil {
		t.Fatal(err)
	}
	var legacyBilling, legacyCategory string
	if err := f.db.QueryRowContext(f.ctx, `SELECT billing_state,COALESCE(error_category,'')
		FROM gateway_calls WHERE id=$1`, legacy.CallID).Scan(&legacyBilling, &legacyCategory); err != nil {
		t.Fatal(err)
	}
	var reservedState, sentState, sentBilling string
	if err := f.db.QueryRowContext(f.ctx, `SELECT beichen_state FROM gateway_calls WHERE id=$1`, reserved.CallID).Scan(&reservedState); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRowContext(f.ctx, `SELECT beichen_state,billing_state FROM gateway_calls WHERE id=$1`, sent.CallID).Scan(&sentState, &sentBilling); err != nil {
		t.Fatal(err)
	}
	if legacyBilling != "failed" || legacyCategory != "deactivated_before_dispatch" ||
		reservedState != "released" || sentBilling != "pending" {
		t.Fatalf("legacy=%s/%s reserved=%s dispatched=%s/%s", legacyBilling, legacyCategory, reservedState, sentState, sentBilling)
	}
	var cubes int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM monthly_usage_cube WHERE api_key_id=$1`, f.key).Scan(&cubes); err != nil || cubes != 0 {
		t.Fatalf("deactivation created %d usage rows: %v", cubes, err)
	}
}

// BILL-03: both a recorded base and a recomputed quote must produce the same
// school debit in the comparison trial.
func TestBeichenTrialMatchesDispatchQuotePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	const tiers = `{"intervals":[
		{"min_tokens":0,"max_tokens":100,"input_price":0.000001,"output_price":0.000002},
		{"min_tokens":100,"input_price":0.000001,"output_price":0.000002,
		 "cache_read_price":0.0000005,"cache_write_price":0.00000025}
		]}`
	ledgerTestExec(t, f.ctx, f.db, `WITH first_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '1 hour',1) RETURNING id,credential_id,effective_at
	), quote AS (
		INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id,first_rate.effective_at,c.updated_at,1,now()+interval '1 hour',first_rate.id,
		  jsonb_build_object('tier-trial',$2::jsonb,'manual-trial',$2::jsonb),sha256(c.credential_ciphertext)
		FROM first_rate JOIN provider_credentials c ON c.id=first_rate.credential_id
		RETURNING effective_at,credential_id
	)
	INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
	SELECT credential_id,'tier-trial','upstream','base','panel',effective_at,1000000,2000000,500000,250000 FROM quote`, f.credential, tiers)
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,
		input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,'manual-trial','upstream','effective','billing',now()-interval '1 hour',1000000,2000000,500000,250000)`, f.credential)
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,effective_at,
		input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,'manual-trial','school','manual','teacher',$2,now()-interval '1 hour',200000000,400000000,50000000,NULL)`,
		f.credential, f.student)

	trial := func(model string) string {
		t.Helper()
		tx, err := f.db.BeginTx(f.ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		items, err := BeichenTrialCredits(f.ctx, tx, f.provider, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.Model == model && item.Credits != nil {
				return beichenDecimalString(item.Credits)
			}
		}
		t.Fatalf("trial credits missing for %s: %+v", model, items)
		return ""
	}
	check := func(model string, r Reservation, route CallRoute, metrics CallMetrics) {
		t.Helper()
		f.finalize(t, r, route, metrics)
		_, exact, base, _ := f.charge(t, r.CallID)
		if base == "" {
			t.Fatalf("%s was not priced", model)
		}
		if got := trial(model); got != exact {
			t.Fatalf("%s recorded base=%s school debit=%s trial=%s", model, base, exact, got)
		}
		ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET
			beichen_base_credits=NULL,beichen_base_source=NULL,
			pricing_detail=COALESCE(pricing_detail,'{}'::jsonb)-'base_credits' WHERE id=$1`, r.CallID)
		if got := trial(model); got != exact {
			t.Fatalf("%s recomputed trial=%s want %s", model, got, exact)
		}
	}
	r, route := f.dispatch(t, "tier-trial", "openai_responses")
	prompt, output, read, write := int64(100), int64(3), int64(2), int64(4)
	check("tier-trial", r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
		CompletionTokens: &output, CacheHitTokens: &read, CacheWriteTokens: &write})

	r, route = f.dispatch(t, "manual-trial", "google_gemini_v1beta")
	prompt, output, read = 120000, 10000, 20000
	check("manual-trial", r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
		CompletionTokens: &output, CacheHitTokens: &read})
}

// BILL-13: the member bucket can exceed the attributable detail after the
// historical migration. The gap is reported read-only and never blocks usage.
func TestLegacyAggregateGapReadOnlyPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	f.price(t, "gemini-gap", int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), int64Ptr(0))
	r, route := f.dispatch(t, "gemini-gap", "google_gemini_v1beta")
	prompt, zero := int64(100), int64(0)
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
		CompletionTokens: &zero, CacheHitTokens: &zero})
	ledgerTestExec(t, f.ctx, f.db, `UPDATE project_member_month_credit_buckets
		SET charged_milli=charged_milli+3 WHERE project_id=$1 AND user_id=$2 AND month=$3`,
		f.project, f.student, r.Month)
	view, err := f.store.AggregateStudentUsage(f.ctx, f.student, r.Month)
	if err != nil {
		t.Fatal(err)
	}
	var project *StudentProjectUsage
	for i := range view.Projects {
		if view.Projects[i].ProjectID == f.project.String() {
			project = &view.Projects[i]
		}
	}
	if project == nil || project.LegacyAggregateGap != "0.003" || project.LegacyAggregateGapNote == nil ||
		*project.LegacyAggregateGapNote != "历史汇总缺明细" {
		t.Fatalf("student gap=%+v", project)
	}
	if view.Totals.LegacyAggregateGap != "0.003" {
		t.Fatalf("student total gap=%s", view.Totals.LegacyAggregateGap)
	}
	page, err := f.store.ListTeacherStudentUsage(f.ctx, TeacherStudentUsageQuery{
		TeacherStudentUsageScope: TeacherStudentUsageScope{Month: r.Month},
		Page:                     1, PageSize: 100,
	})
	if err != nil || len(page.Items) != 1 || page.Items[0].LegacyAggregateGap != "0.003" ||
		page.Items[0].LegacyAggregateGapNote == nil || *page.Items[0].LegacyAggregateGapNote != "历史汇总缺明细" {
		t.Fatalf("teacher gap rows=%+v: %v", page.Items, err)
	}
	// The gap is read-only: the attributable cube total did not move.
	var cubeMilli string
	if err := f.db.QueryRowContext(f.ctx, `SELECT trim_scale(sum(charged_milli+charged_milli_remainder))::text
		FROM monthly_usage_cube WHERE user_id=$1 AND month=$2`, f.student, r.Month).Scan(&cubeMilli); err != nil || cubeMilli != "11" {
		t.Fatalf("cube total=%s: %v", cubeMilli, err)
	}
}
