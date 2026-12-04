package usage

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBeichenConditionalLedgerPostgres(t *testing.T) {
	ctx, db := newBeichenLedgerTestDB(t)
	exec := func(q string, args ...any) { t.Helper(); ledgerTestExec(t, ctx, db, q, args...) }
	org, student, model, provider := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO organizations(id,name,created_at,updated_at)
		VALUES($1,'Conditional Org',now(),now())`, org)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Student','conditional@example.test','fixture','student',now(),now())`, student)
	exec(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, student)
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'conditional-test','Conditional test','active',1250,now(),now())`, model)
	exec(`INSERT INTO providers(id,name,base_url,created_at,updated_at)
		VALUES($1,'Conditional Beichen','https://api.beichenapi.com',now(),now())`, provider)
	credential, project, key := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
		VALUES($1,$2,'Conditional test',decode('08','hex'),now()-interval '2 hours',now()-interval '2 hours')`, credential, provider)
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
		VALUES($1,'G3',decode(repeat('ab',32),'hex'),false)`, credential)
	exec(`INSERT INTO beichen_panel_access(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
		SELECT id,1,93,decode('09','hex'),$2,updated_at FROM provider_credentials WHERE id=$1`, credential, student)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
		VALUES($1,$2,'Conditional test',1000000,now(),now())`, project, org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, student)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES($1,$2,$3,'Conditional Key','active','conditional-test-hash','fixture',now(),now(),now())`, key, project, student)
	exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, key, model)

	const conditional = `{"intervals":[
		{"min_tokens":0,"max_tokens":100,"input_price":0.01,"output_price":0.01},
		{"min_tokens":100,"max_tokens":null,"input_price":0.000001000000000000000001,"output_price":0.000002,
		"cache_read_price":0.0000005,"cache_write_price":0.00000025,"cache_write_1h_price":0.00000075}
		],"reasoning_effort_multipliers":{"high":1.25,"medium":2}}`
	const flat = `{"billing_mode":"token","input_price":0.000001,"output_price":0.000002,
		"cache_read_price":0.0000005,"cache_write_price":0.00000025}`
	exec(`WITH first_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '1 hour',2.5) RETURNING id,credential_id,effective_at
	), quote AS (
		INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id, first_rate.effective_at,c.updated_at,1,now()+interval '1 hour',first_rate.id,
		  jsonb_build_object('conditional-model',$2::jsonb,'conditional-with-flat',$2::jsonb,'fixed-model',$3::jsonb),
		  sha256(c.credential_ciphertext)
		FROM first_rate JOIN provider_credentials c ON c.id=first_rate.credential_id
		RETURNING effective_at,credential_id
	)
	INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
	SELECT credential_id,names.model,'upstream','base','panel',effective_at,1000000,2000000,500000,250000
	FROM quote CROSS JOIN (VALUES ('fixed-model'),('conditional-with-flat')) names(model)`, credential, conditional, flat)
	exec(`INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '30 min',9)`, credential)
	exec(`INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id,now()+interval '30 min',c.updated_at,1,now()+interval '2 hours',m.id,
		  '{"conditional-model":{"billing_mode":"per_request","per_request_price":9}}',sha256(c.credential_ciphertext)
		FROM provider_credentials c JOIN beichen_multiplier_versions m ON m.credential_id=c.id
		WHERE c.id=$1 ORDER BY m.effective_at DESC LIMIT 1`, credential)

	store := NewStore(db)
	dispatch := func(name, protocol string, effort *string, ttl string, cap any) (Reservation, CallRoute) {
		t.Helper()
		route := CallRoute{Beichen: true, ProviderID: provider, CredentialID: credential, UpstreamModelName: name,
			ReasoningEffort: effort, CacheTTL: ttl}
		path := "/v1/responses"
		if protocol == "anthropic" {
			path = "/v1/messages"
		}
		if protocol == "google_gemini_v1beta" {
			path = "/v1beta/models/" + name + ":generateContent"
		}
		r, err := store.Reserve(ctx, key, model, uuid.NewString(), protocol, path, "", "", CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(ctx, r.CallID, route); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE gateway_calls SET student_cap_milli=$2 WHERE id=$1`, r.CallID, cap)
		route.SentAt = time.Now()
		return r, route
	}
	finalize := func(r Reservation, route CallRoute, metrics CallMetrics) {
		t.Helper()
		if err := store.Finalize(ctx, r, true, "succeeded", "", "", route, metrics); err != nil {
			t.Fatal(err)
		}
	}
	input, output, read, write := int64(100), int64(3), int64(2), int64(4)
	report := CallMetrics{State: UsageReported, PromptTokens: &input, CompletionTokens: &output, CacheHitTokens: &read, CacheWriteTokens: &write}
	anthropicReport := report
	uncached := input - read - write
	anthropicReport.PromptTokens = &uncached
	checkCharge := func(r Reservation, actual, debit, school, base, source string) {
		t.Helper()
		var ok bool
		err := db.QueryRowContext(ctx, `SELECT beichen_state='charged' AND billing_state='charged'
			AND beichen_review_reason IS NULL AND actual_credits=$2::numeric AND student_credits=$3::numeric
			AND beichen_credit_exact=student_credits AND credit_milli=trunc(student_credits*1000)::bigint
			AND school_absorbed_credits=$4::numeric
			FROM gateway_calls WHERE id=$1`, r.CallID, actual, debit, school).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("want actual=%s debit=%s school=%s: %v", actual, debit, school, err)
		}
		got, err := store.StudentCallReceipt(ctx, student, r.RequestID)
		if err != nil || got.ChargedCredits == nil || *got.ChargedCredits != debit ||
			got.BaseCredits == nil || *got.BaseCredits != base || got.BaseSource == nil || *got.BaseSource != source {
			show := func(v *string) string {
				if v == nil {
					return "<nil>"
				}
				return *v
			}
			t.Fatalf("student receipt debit=%s base=%s source=%s want %s/%s/%s: %v",
				show(got.ChargedCredits), show(got.BaseCredits), show(got.BaseSource), debit, base, source, err)
		}
	}

	const actual, base = "0.0357500000000000000323125", "0.032500000000000000029375"
	high := "high"
	for _, tc := range []struct {
		name   string
		cap    any
		debit  string
		school string
	}{
		{"uncapped", nil, actual, "0"},
		{"over cap", int64(29), "0.029", "0.0067500000000000000323125"},
		{"below cap", int64(36), actual, "0"},
		{"zero cap", int64(0), "0", actual},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, route := dispatch("conditional-model", "anthropic", &high, "1h", tc.cap)
			var response uuid.UUID
			if tc.name == "over cap" {
				response = uuid.New()
				if err := store.RecordBeichenReceiptID(ctx, r.CallID, credential, response); err != nil {
					t.Fatal(err)
				}
				finalize(r, route, CallMetrics{})
				replays := make(chan error, 4)
				for range cap(replays) {
					go func() { replays <- store.CompleteCallMetrics(ctx, r.CallID, anthropicReport) }()
				}
				for range cap(replays) {
					if err := <-replays; err != nil {
						t.Fatal(err)
					}
				}
			}
			finalize(r, route, anthropicReport)
			finalize(r, route, anthropicReport)
			checkCharge(r, actual, tc.debit, tc.school, base, "gateway_usage_price")
			var ok bool
			err := db.QueryRowContext(ctx, `SELECT price_tier='[100,)' AND price_snapshot=$2::jsonb
				AND pricing_detail @> '{"input_tokens":94,"total_input_tokens":100,"reasoning_effort":"high",
				  "reasoning_multiplier":"1.25","cache_ttl":"1h","upstream_multiplier":"2.5","school_multiplier":"1.1"}'
				FROM gateway_calls WHERE id=$1`, r.CallID, conditional).Scan(&ok)
			if err != nil || !ok {
				t.Fatalf("tier, dispatch quote or price evidence missing: %v", err)
			}
			if response != uuid.Nil {
				receipt := BeichenReceipt{ResponseID: response, RowID: 941, APIKeyID: 93,
					Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.002",
					InputTokens: 94, OutputTokens: 3, CacheReadTokens: 2, CacheWriteTokens: 4}
				applied, err := store.ApplyBeichenReceipt(ctx, credential, receipt)
				if err != nil || applied {
					t.Fatalf("late receipt applied=%t: %v", applied, err)
				}
				err = db.QueryRowContext(ctx, `SELECT NOT applied AND credits_booked=$2::numeric
					FROM beichen_call_receipts WHERE call_id=$1`, r.CallID, actual).Scan(&ok)
				if err != nil || !ok {
					t.Fatalf("late receipt did not retain the full priced charge for audit: %v", err)
				}
			}
		})
	}
	t.Run("fixed price uses the same cap", func(t *testing.T) {
		r, route := dispatch("fixed-model", "openai_responses", nil, "", int64(20))
		finalize(r, route, report)
		checkCharge(r, "0.02805", "0.02", "0.00805", "0.0255", "gateway_usage_price")
	})
	t.Run("missing condition never falls back to flat, receipt uses the same cap", func(t *testing.T) {
		r, route := dispatch("conditional-with-flat", "anthropic", &high, "", int64(29))
		response := uuid.New()
		if err := store.RecordBeichenReceiptID(ctx, r.CallID, credential, response); err != nil {
			t.Fatal(err)
		}
		finalize(r, route, anthropicReport)
		var pending bool
		err := db.QueryRowContext(ctx, `SELECT beichen_state='pending_review' AND beichen_review_reason='unknown_cache_ttl'
			AND actual_credits IS NULL AND student_credits IS NULL AND school_absorbed_credits=0
			FROM gateway_calls WHERE id=$1`, r.CallID).Scan(&pending)
		if err != nil || !pending {
			t.Fatalf("expected explicit review with no charge: %v", err)
		}
		receipt := BeichenReceipt{ResponseID: response, RowID: 940, APIKeyID: 93,
			Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.002",
			InputTokens: 94, OutputTokens: 3, CacheReadTokens: 2, CacheWriteTokens: 4}
		for _, expected := range []bool{true, false} {
			applied, err := store.ApplyBeichenReceipt(ctx, credential, receipt)
			if err != nil || applied != expected {
				t.Fatalf("receipt applied=%t, want %t: %v", applied, expected, err)
			}
		}
		finalize(r, route, anthropicReport)
		checkCharge(r, "0.22", "0.029", "0.191", "0.2", "receipt_actual_cost")
	})

	for _, table := range []struct{ name, match, released string }{
		{"project_month_credit_buckets", "project_id", "pending_milli=0"},
		{"project_member_month_credit_buckets", "project_id", "pending_milli=0"},
		{"api_key_month_credit_buckets", "api_key_id", "pending_milli=0"},
		{"monthly_usage_cube", "project_id", "charged_count=5 AND zero_cost_count=1"},
	} {
		id := project
		if table.match == "api_key_id" {
			id = key
		}
		var total string
		var ok bool
		err := db.QueryRowContext(ctx, `SELECT trim_scale((charged_milli+charged_milli_remainder)*0.001)::text,
			`+table.released+` FROM `+table.name+` WHERE `+table.match+`=$1`, id).Scan(&total, &ok)
		if err != nil || !ok || total != "0.149500000000000000064625" {
			t.Errorf("%s charge=%s state ok=%t: %v", table.name, total, ok, err)
		}
	}

	t.Run("default medium effort and input ledger share one preview basis", func(t *testing.T) {
		input, zero := int64(1_000_000), int64(0)
		metrics := CallMetrics{State: UsageReported, PromptTokens: &input, CompletionTokens: &zero,
			CacheHitTokens: &zero, CacheWriteTokens: &zero}
		r, route := dispatch("conditional-model", "openai_compatible", nil, "", nil)
		finalize(r, route, metrics)
		checkCharge(r, "550.00000000000000055", "550.00000000000000055", "0",
			"500.0000000000000005", "gateway_usage_price")
		var ok bool
		err := db.QueryRowContext(ctx, `SELECT pricing_detail @> '{"reasoning_effort":"medium",
			"reasoning_multiplier":"2"}' FROM gateway_calls WHERE id=$1`, r.CallID).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("default medium effort evidence missing: %v", err)
		}
	})

	t.Run("fixed quotes retain partial usage and book the unique amount once", func(t *testing.T) {
		t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "0") // Exercise the exact-only fallback.
		m := report
		m.CacheWriteTokens = nil
		r, route := dispatch("fixed-model", "openai_responses", nil, "", nil)
		finalize(r, route, m)
		var state string
		if err := db.QueryRowContext(ctx, "SELECT beichen_state FROM gateway_calls WHERE id=$1", r.CallID).Scan(&state); err != nil || state != "pending_review" {
			t.Fatalf("different fixed rates: %s %v", state, err)
		}
		// Use a published panel version at the exact snapshot time.
		exec(`UPDATE beichen_panel_snapshots SET model_pricing=model_pricing || jsonb_build_object('fixed-unique',
			'{"input_price":0.000001,"cache_write_price":0.000001,"output_price":0.000002,"cache_read_price":0.0000005}'::jsonb)
			WHERE credential_id=$1 AND effective_at<now()`, credential)
		exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
			SELECT credential_id,'fixed-unique','upstream','base','panel',effective_at,1000000,2000000,500000,1000000
			FROM beichen_panel_snapshots WHERE credential_id=$1 AND effective_at<now()`, credential)
		for _, tc := range []struct{ source, base, actual string }{
			{"gateway_usage_price", "0.02625", "0.028875"},
			{"teacher_manual_price", "0.000105", "0.0001155"},
		} {
			if tc.source == "teacher_manual_price" {
				exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,input_rate,output_rate,cache_read_rate,cache_write_rate,actor_id)
					VALUES($1,'fixed-unique','school','manual','teacher',1000000,2000000,500000,1000000,$2)`, credential, student)
			}
			r, route := dispatch("fixed-unique", "openai_responses", nil, "", nil)
			finalize(r, route, m)
			finalize(r, route, m)
			checkCharge(r, tc.actual, tc.actual, "0", tc.base, tc.source)
			receipt, err := store.StudentCallReceipt(ctx, student, r.RequestID)
			if err != nil || receipt.AmountSource == nil || *receipt.AmountSource != "estimated_unique_amount" || receipt.UsageState == nil || *receipt.UsageState != "partial" {
				t.Fatalf("receipt missing amount provenance: %+v %v", receipt, err)
			}
		}
	})
	t.Run("Gemini fixed and manual quotes book confirmed usage once", func(t *testing.T) {
		t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "0")
		prompt, candidate, read, thought, tool, total := int64(100), int64(3), int64(2), int64(2), int64(1), int64(106)
		m := CallMetrics{State: UsageReported, PromptTokens: &prompt, CompletionTokens: &candidate,
			CacheHitTokens: &read, ReasoningTokens: &thought, ToolPromptTokens: &tool, TotalTokens: &total}
		for _, tc := range []struct{ source, base, actual string }{
			{"gateway_usage_price", "0.0275", "0.03025"},
			{"teacher_manual_price", "0.00011", "0.000121"},
		} {
			if tc.source == "teacher_manual_price" {
				exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,input_rate,output_rate,cache_read_rate,actor_id)
					VALUES($1,'fixed-model','school','manual','teacher',1000000,2000000,500000,$2)`, credential, student)
			}
			var before int
			if err := db.QueryRowContext(ctx, `SELECT charged_count FROM monthly_usage_cube WHERE api_key_id=$1`, key).Scan(&before); err != nil {
				t.Fatal(err)
			}
			r, route := dispatch("fixed-model", "google_gemini_v1beta", nil, "", nil)
			finalize(r, route, m)
			finalize(r, route, m)
			checkCharge(r, tc.actual, tc.actual, "0", tc.base, tc.source)
			var after int
			if err := db.QueryRowContext(ctx, `SELECT charged_count FROM monthly_usage_cube WHERE api_key_id=$1`, key).Scan(&after); err != nil || after != before+1 {
				t.Fatalf("Gemini charge count was %d before and %d after: %v", before, after, err)
			}
			receipt, err := store.StudentCallReceipt(ctx, student, r.RequestID)
			if err != nil || receipt.AmountSource == nil || *receipt.AmountSource != "confirmed_tokens_only" ||
				receipt.UsageState == nil || *receipt.UsageState != "partial" {
				t.Fatalf("Gemini charge lost its partial usage provenance: %+v %v", receipt, err)
			}
		}
	})
	t.Run("Gemini receipt supplements unknown cache write once", func(t *testing.T) {
		supplementCredential := uuid.New()
		exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,status,created_at,updated_at)
			VALUES($1,$2,'Gemini supplement',decode('0a','hex'),'active',now()-interval '2 hours',now()-interval '2 hours')`,
			supplementCredential, provider)
		exec(`INSERT INTO beichen_panel_access(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
			SELECT id,1,94,decode('0b','hex'),$2,updated_at FROM provider_credentials WHERE id=$1`,
			supplementCredential, student)
		exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,
			input_rate,output_rate,cache_read_rate,cache_write_rate)
			VALUES($1,'supplement-model','upstream','effective','billing',now()-interval '1 hour',
			1000000,0,0,2500000)`, supplementCredential)
		route := CallRoute{Beichen: true, ProviderID: provider, CredentialID: supplementCredential,
			UpstreamModelName: "supplement-model"}
		r, err := store.Reserve(ctx, key, model, uuid.NewString(), "google_gemini_v1beta",
			"/v1beta/models/supplement-model:generateContent", "", "", CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(ctx, r.CallID, route); err != nil {
			t.Fatal(err)
		}
		route.SentAt = time.Now()
		response := uuid.New()
		if err := store.RecordBeichenReceiptID(ctx, r.CallID, supplementCredential, response); err != nil {
			t.Fatal(err)
		}
		prompt, zero := int64(347), int64(0)
		finalize(r, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
			CompletionTokens: &zero, CacheHitTokens: &zero})
		var before bool
		var countBefore int
		var local, bucketBefore string
		if err := db.QueryRowContext(ctx, `SELECT beichen_state='charged',trim_scale(student_credits)::text,
			(SELECT charged_count FROM monthly_usage_cube WHERE api_key_id=$2),
			(SELECT trim_scale((charged_milli+charged_milli_remainder)*0.001)::text
			 FROM api_key_month_credit_buckets WHERE api_key_id=$2)
			FROM gateway_calls WHERE id=$1`, r.CallID, key).Scan(&before, &local, &countBefore, &bucketBefore); err != nil {
			t.Fatal(err)
		}
		if !before || local != "0.0347" {
			t.Fatalf("local confirmed charge=%s, want 0.0347", local)
		}
		receipt := BeichenReceipt{ResponseID: response, RowID: 942, APIKeyID: 94,
			Model: route.UpstreamModelName, OccurredAt: route.SentAt, ActualCost: "0.000372",
			InputTokens: 347, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 10}
		for _, expected := range []bool{true, false} {
			applied, err := store.ApplyBeichenReceipt(ctx, supplementCredential, receipt)
			if err != nil || applied != expected {
				t.Fatalf("receipt applied=%t, want %t: %v", applied, expected, err)
			}
		}
		var total, actual, receiptApplied string
		var countAfter int
		var receiptCredits string
		if err := db.QueryRowContext(ctx, `SELECT trim_scale(student_credits)::text,
			trim_scale(actual_credits)::text,(SELECT charged_count FROM monthly_usage_cube WHERE api_key_id=$2),
			pricing_detail->>'receipt_supplement_credits'
			FROM gateway_calls WHERE id=$1`, r.CallID, key).Scan(&total, &actual, &countAfter, &receiptApplied); err != nil {
			t.Fatal(err)
		}
		if total != "0.0372" || actual != "0.0372" || receiptApplied != "0.0025" || countAfter != countBefore {
			t.Fatalf("supplement total=%s actual=%s delta=%s count=%d/%d",
				total, actual, receiptApplied, countBefore, countAfter)
		}
		if err := db.QueryRowContext(ctx, `SELECT applied::text,trim_scale(credits_booked)::text
			FROM beichen_call_receipts WHERE call_id=$1`, r.CallID).Scan(&receiptApplied, &receiptCredits); err != nil {
			t.Fatal(err)
		}
		if receiptApplied != "true" || receiptCredits != "0.0372" {
			t.Fatalf("receipt not marked as applied: applied=%s credits=%s", receiptApplied, receiptCredits)
		}
		var bucketDelta string
		if err := db.QueryRowContext(ctx, `SELECT trim_scale((charged_milli+charged_milli_remainder)*0.001-$2::numeric)::text
			FROM api_key_month_credit_buckets WHERE api_key_id=$1`, key, bucketBefore).Scan(&bucketDelta); err != nil {
			t.Fatal(err)
		}
		if bucketDelta != "0.0025" {
			t.Fatalf("receipt supplement changed the key bucket by %s, want 0.0025", bucketDelta)
		}

		capped, err := store.Reserve(ctx, key, model, uuid.NewString(), "google_gemini_v1beta",
			"/v1beta/models/supplement-model:generateContent", "", "", CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(ctx, capped.CallID, route); err != nil {
			t.Fatal(err)
		}
		route.SentAt = time.Now()
		cappedResponse := uuid.New()
		if err := store.RecordBeichenReceiptID(ctx, capped.CallID, supplementCredential, cappedResponse); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE gateway_calls SET student_cap_milli=35 WHERE id=$1`, capped.CallID)
		finalize(capped, route, CallMetrics{State: UsageReported, PromptTokens: &prompt,
			CompletionTokens: &zero, CacheHitTokens: &zero})
		receipt.ResponseID, receipt.RowID, receipt.OccurredAt = cappedResponse, 943, route.SentAt
		if applied, err := store.ApplyBeichenReceipt(ctx, supplementCredential, receipt); err != nil || !applied {
			t.Fatalf("capped receipt supplement applied=%t: %v", applied, err)
		}
		var cappedTotal string
		if err := db.QueryRowContext(ctx, `SELECT trim_scale(student_credits)::text
			FROM gateway_calls WHERE id=$1`, capped.CallID).Scan(&cappedTotal); err != nil {
			t.Fatal(err)
		}
		if cappedTotal != "0.035" {
			t.Fatalf("receipt supplement exceeded the dispatch cap: %s", cappedTotal)
		}
		if applied, err := store.ApplyBeichenReceipt(ctx, supplementCredential, receipt); err != nil || applied {
			t.Fatalf("capped receipt replay applied=%t, err=%v; want quiet false,nil", applied, err)
		}
		var cappedTotalAfter string
		if err := db.QueryRowContext(ctx, `SELECT trim_scale(student_credits)::text
			FROM gateway_calls WHERE id=$1`, capped.CallID).Scan(&cappedTotalAfter); err != nil {
			t.Fatal(err)
		}
		if cappedTotalAfter != "0.035" {
			t.Fatalf("capped receipt replay changed the total to %s", cappedTotalAfter)
		}
	})
}

func TestBeichenConditionalSnapshotAndSchoolPriceMatchModelCasePostgres(t *testing.T) {
	ctx, db := newBeichenLedgerTestDB(t)
	exec := func(q string, args ...any) { t.Helper(); ledgerTestExec(t, ctx, db, q, args...) }
	migration, err := os.ReadFile("../infrastructure/db/migrations/0080_beichen_price_model_case.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(migration))
	org, student, model, provider, credential := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	project, key, teacher := uuid.New(), uuid.New(), uuid.New()
	const catalogModel = "Review-Case-Exact"
	const dispatchedModel = "REVIEW-CASE-EXACT"
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Case Org',now(),now())`, org)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
($1,'Student','case-student@example.test','fixture','student',now(),now()),
($2,'Teacher','case-teacher@example.test','fixture','teacher',now(),now())`, student, teacher)
	exec(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, student)
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,'case-model','Case model','active',1000,now(),now())`, model)
	exec(`INSERT INTO providers(id,name,base_url,created_at,updated_at)
VALUES($1,'Case Beichen','https://api.beichenapi.com',now(),now())`, provider)
	exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'Case key',decode('18','hex'),now()-interval '2 hours',now()-interval '2 hours')`, credential, provider)
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
VALUES($1,'G3',sha256('case-price-key'::bytea),false)`, credential)
	exec(`INSERT INTO beichen_panel_access(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
SELECT id,1,91,decode('0b','hex'),$2,updated_at FROM provider_credentials WHERE id=$1`, credential, teacher)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
VALUES($1,$2,'Case project',1000000,now(),now())`, project, org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, student)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
VALUES($1,$2,$3,'Case Key','active','case-price-hash','fixture',now(),now(),now())`, key, project, student)
	exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
		VALUES(gen_random_uuid(),$1,$2,$3,now())`, student, project, model)

	terms := `{"billing_mode":"token","intervals":[{"min_tokens":0,"max_tokens":100,"input_price":0.01,"output_price":0.01},` +
		`{"min_tokens":100,"max_tokens":null,"input_price":0.000001,"output_price":0.000002,"cache_read_price":0.0000005,"cache_write_price":0.00000025}],` +
		`"reasoning_effort_multipliers":{"medium":1}}`
	exec(`WITH multiplier AS (
  INSERT INTO beichen_multiplier_versions(credential_id,effective_at,group_id,multiplier)
  VALUES($1,now()-interval '1 hour',1,1) RETURNING id,effective_at
), quote AS (
  INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,
    multiplier_version,model_pricing,credential_ciphertext_sha256)
  SELECT c.id,m.effective_at,c.updated_at,1,now()+interval '1 hour',m.id,
    jsonb_build_object($2::text,$3::jsonb),sha256(c.credential_ciphertext)
  FROM multiplier m JOIN provider_credentials c ON c.id=$1
  RETURNING effective_at
)
INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
SELECT $1,$2,'upstream','base','panel',effective_at,1000000,2000000,500000,250000
FROM quote`, credential, catalogModel, terms)

	store := NewStore(db)
	route := CallRoute{Beichen: true, ProviderID: provider, CredentialID: credential, UpstreamModelName: dispatchedModel, PriceModel: catalogModel}
	var sameUpstreamVersion bool
	if err := db.QueryRowContext(ctx, `SELECT a.upstream_version IS NOT NULL AND a.upstream_version=b.upstream_version
FROM beichen_price_at($1,$2,statement_timestamp()) a
CROSS JOIN beichen_price_at($1,$3,statement_timestamp()) b`, credential, catalogModel, dispatchedModel).
		Scan(&sameUpstreamVersion); err != nil || !sameUpstreamVersion {
		t.Fatalf("catalog and dispatch spelling picked different upstream versions: %t (%v)", sameUpstreamVersion, err)
	}
	reservation, err := store.Reserve(ctx, key, model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareDispatch(ctx, reservation.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now().UTC()
	input, output, zero := int64(50), int64(1), int64(0)
	metrics := CallMetrics{State: UsageReported, PromptTokens: &input, CompletionTokens: &output,
		CacheHitTokens: &zero, CacheWriteTokens: &zero}
	if err := store.Finalize(ctx, reservation, true, "succeeded", "", "", route, metrics); err != nil {
		t.Fatal(err)
	}
	var state, tier, source, priceModel string
	var snapshotMatches bool
	if err := db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(price_tier,''),COALESCE(beichen_base_source,''),
beichen_dispatch_model,price_snapshot=$2::jsonb FROM gateway_calls WHERE id=$1`,
		reservation.CallID, terms).Scan(&state, &tier, &source, &priceModel, &snapshotMatches); err != nil {
		t.Fatal(err)
	}
	if state != "charged" || tier != "[0,100)" || source != "gateway_usage_price" ||
		priceModel != catalogModel || !snapshotMatches {
		t.Fatalf("case variant lost the dispatch quote: state=%s tier=%s source=%s model=%s snapshot=%t",
			state, tier, source, priceModel, snapshotMatches)
	}
	exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
VALUES($1,$2,'school','manual','teacher',$3,1000000,2000000,500000,250000)`, credential, strings.ToLower(catalogModel), teacher)
	manual, err := store.Reserve(ctx, key, model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareDispatch(ctx, manual.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now().UTC()
	if err := store.Finalize(ctx, manual, true, "succeeded", "", "", route, metrics); err != nil {
		t.Fatal(err)
	}
	var firstDebit string
	if err := db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(beichen_base_source,''),trim_scale(student_credits)::text
FROM gateway_calls WHERE id=$1`, manual.CallID).Scan(&state, &source, &firstDebit); err != nil {
		t.Fatal(err)
	}
	if state != "charged" || source != "teacher_manual_price" {
		t.Fatalf("case variant school price was not used: state=%s source=%s", state, source)
	}
	pending, err := store.Reserve(ctx, key, model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareDispatch(ctx, pending.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now().UTC()
	response := uuid.New()
	if err := store.RecordBeichenReceiptID(ctx, pending.CallID, credential, response); err != nil {
		t.Fatal(err)
	}
	if err := store.Finalize(ctx, pending, true, "succeeded", "", "", route, CallMetrics{State: UsageInterrupted}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
VALUES($1,$2,'school','manual','teacher',$3,2000000,4000000,1000000,500000)`, credential, dispatchedModel, teacher)
	var sameCurrentSchoolVersion bool
	if err := db.QueryRowContext(ctx, `SELECT a.school_version IS NOT NULL AND a.school_version=b.school_version
AND a.school_input=2000000 AND b.school_input=2000000
FROM beichen_price_at($1,$2,statement_timestamp()) a
CROSS JOIN beichen_price_at($1,$3,statement_timestamp()) b`, credential, catalogModel, dispatchedModel).
		Scan(&sameCurrentSchoolVersion); err != nil || !sameCurrentSchoolVersion {
		t.Fatalf("case variants did not pick the same current school version: %t (%v)", sameCurrentSchoolVersion, err)
	}
	receipt := BeichenReceipt{ResponseID: response, RowID: 805, APIKeyID: 91, Model: dispatchedModel,
		OccurredAt: route.SentAt, ActualCost: "0.1", InputTokens: input, OutputTokens: output}
	if applied, err := store.ApplyBeichenReceipt(ctx, credential, receipt); err != nil || !applied {
		t.Fatalf("receipt with the actual dispatch spelling applied=%t: %v", applied, err)
	}
	var receiptDebit string
	if err := db.QueryRowContext(ctx, `SELECT trim_scale(student_credits)::text FROM gateway_calls WHERE id=$1`,
		pending.CallID).Scan(&receiptDebit); err != nil || firstDebit != receiptDebit {
		t.Fatalf("receipt used a different price from the dispatch-time debit: first=%q receipt=%q (%v)", firstDebit, receiptDebit, err)
	}
}
