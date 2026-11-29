package usage

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
)

// BILL-03: trial credits must follow the same conditional quote as the first
// charge, including tier selection, cache durations and reasoning effort.
func TestBeichenTrialMatchesConditionalCacheAndEffortPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	// The fixture normally marks the credential as a school channel, which adds
	// the 1.10 student multiplier. Remove it so the base and student debits are
	// directly comparable without hiding a rounding difference.
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM beichen_provision_channels WHERE credential_id=$1`, f.credential)
	const quote = `{"intervals":[
		{"min_tokens":0,"max_tokens":100,"input_price":0.000001,"output_price":0.000002,
		 "cache_read_price":0.0000005,"cache_write_price":0.00000025},
		{"min_tokens":100,"input_price":0.000001,"output_price":0.000002,
		 "cache_read_price":0.0000005,"cache_write_price":0.00000025,"cache_write_1h_price":0.000001}
		],"reasoning_effort_multipliers":{"medium":"1","high":"1.5"}}`
	ledgerTestExec(t, f.ctx, f.db, `WITH first_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '1 hour',1) RETURNING id,credential_id,effective_at
	), quote AS (
		INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id,first_rate.effective_at,c.updated_at,1,now()+interval '1 hour',first_rate.id,
		  jsonb_build_object('tier-5m-anthropic',$2::jsonb,'tier-1h-anthropic',$2::jsonb,'tier-effort-openai',$2::jsonb),
		  sha256(c.credential_ciphertext)
		FROM first_rate JOIN provider_credentials c ON c.id=first_rate.credential_id
		RETURNING effective_at,credential_id
	)
	INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
	SELECT credential_id,model,'upstream','base','panel',effective_at,1000000,2000000,500000,250000
	FROM quote CROSS JOIN (VALUES ('tier-5m-anthropic'),('tier-1h-anthropic'),('tier-effort-openai')) names(model)`, f.credential, quote)

	dispatch := func(model, protocol, ttl, effort string) (Reservation, CallRoute) {
		t.Helper()
		var reasoning *string
		if effort != "" {
			reasoning = &effort
		}
		route := CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential,
			UpstreamModelName: model, CacheTTL: ttl, ReasoningEffort: reasoning}
		path := "/v1/responses"
		if protocol == "anthropic" {
			path = "/v1/messages"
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
	trial := func(model string) BeichenTrialModel {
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
			if item.Model == model {
				return item
			}
		}
		t.Fatalf("trial credits missing for %s: %+v", model, items)
		return BeichenTrialModel{}
	}
	check := func(model, protocol, ttl, effort, want string, metrics CallMetrics) {
		t.Helper()
		r, route := dispatch(model, protocol, ttl, effort)
		f.finalize(t, r, route, metrics)
		state, exact, base, source := f.charge(t, r.CallID)
		if state != "charged" || exact != want || base != want || source != "gateway_usage_price" {
			t.Fatalf("%s first charge state=%s exact=%s base=%s source=%s want %s", model, state, exact, base, source, want)
		}
		ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_base_credits=NULL,beichen_base_source=NULL,
			pricing_detail=COALESCE(pricing_detail,'{}'::jsonb)-'base_credits' WHERE id=$1`, r.CallID)
		item := trial(model)
		if item.Credits == nil || beichenDecimalString(item.Credits) != exact || item.Unpriced != 0 {
			t.Fatalf("%s recomputed trial=%v unpriced=%d want %s", model, item.Credits, item.Unpriced, exact)
		}
	}
	p, out, read, write := int64(94), int64(3), int64(2), int64(4)
	total := p + out + read + write
	anthropic := CallMetrics{State: UsageReported, PromptTokens: &p, CompletionTokens: &out, TotalTokens: &total,
		CacheHitTokens: &read, CacheWriteTokens: &write}
	check("tier-5m-anthropic", "anthropic", "5m", "", "0.0102", anthropic)
	check("tier-1h-anthropic", "anthropic", "1h", "", "0.0105", anthropic)
	p, out, read, write = 100, 3, 2, 4
	check("tier-effort-openai", "openai_responses", "", "high", "0.0153",
		CallMetrics{State: UsageReported, PromptTokens: &p, CompletionTokens: &out,
			CacheHitTokens: &read, CacheWriteTokens: &write})
}

// BILL-03: a missing tier, malformed published quote or missing dispatch
// price must stay unknown; it must never be reported as a zero credit total.
func TestBeichenTrialKeepsUnknownPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM beichen_provision_channels WHERE credential_id=$1`, f.credential)
	const broken = `{"intervals":"bad"}`
	const missingTier = `{"intervals":[{"min_tokens":1000,"input_price":0.000001,"output_price":0.000002}]}`
	ledgerTestExec(t, f.ctx, f.db, `WITH first_rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
		VALUES($1,now()-interval '1 hour',1) RETURNING id,credential_id,effective_at
	), quote AS (
		INSERT INTO beichen_panel_snapshots
		  (credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
		SELECT c.id,first_rate.effective_at,c.updated_at,1,now()+interval '1 hour',first_rate.id,
		  jsonb_build_object('tier-missing',$2::jsonb,'broken-quote',$3::jsonb),sha256(c.credential_ciphertext)
		FROM first_rate JOIN provider_credentials c ON c.id=first_rate.credential_id
		RETURNING effective_at,credential_id
	)
	INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
	SELECT credential_id,model,'upstream','base','panel',effective_at,1000000,2000000,500000,250000
	FROM quote CROSS JOIN (VALUES ('tier-missing'),('broken-quote'),('no-publication')) names(model)`, f.credential, missingTier, broken)

	dispatch := func(model string) (Reservation, CallRoute) {
		t.Helper()
		route := CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential, UpstreamModelName: model}
		r, err := f.store.Reserve(f.ctx, f.key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.PrepareDispatch(f.ctx, r.CallID, route); err != nil {
			t.Fatal(err)
		}
		route.SentAt = time.Now().UTC()
		return r, route
	}
	p, zero := int64(10), int64(0)
	for _, model := range []string{"tier-missing", "broken-quote"} {
		r, route := dispatch(model)
		f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &p, CompletionTokens: &zero,
			CacheHitTokens: &zero, CacheWriteTokens: &zero})
		state, _, base, _ := f.charge(t, r.CallID)
		if state != "pending_review" || base != "" {
			t.Fatalf("%s state=%s base=%q, want pending_review without a guessed amount", model, state, base)
		}
	}
	// A dispatch row whose price publication never produced a usable version is
	// still attributable, but its trial amount stays unknown. Remove the
	// version before dispatch so the saved quote records the missing rates.
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM beichen_price_versions WHERE credential_id=$1 AND model='no-publication'`, f.credential)
	r, route := dispatch("no-publication")
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: &p, CompletionTokens: &zero,
		CacheHitTokens: &zero, CacheWriteTokens: &zero})
	if state, _, base, _ := f.charge(t, r.CallID); state != "pending_review" || base != "" {
		t.Fatalf("no-publication state=%s base=%q, want pending_review without a guessed amount", state, base)
	}

	tx, err := f.db.BeginTx(f.ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	items, err := BeichenTrialCredits(f.ctx, tx, f.provider, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range items {
		switch item.Model {
		case "tier-missing", "broken-quote", "no-publication":
			seen[item.Model] = true
			if item.Credits != nil || item.Calls != 1 || item.Unpriced != 1 {
				t.Fatalf("%s trial=%+v, want one unpriced call and no credits", item.Model, item)
			}
		}
	}
	for _, model := range []string{"tier-missing", "broken-quote", "no-publication"} {
		if !seen[model] {
			t.Fatalf("trial did not report unknown model %s: %+v", model, items)
		}
	}
}
