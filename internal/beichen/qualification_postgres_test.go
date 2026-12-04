package beichen

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestBeichenBatchQualificationContinuesPastTwoUnpricedModelsPostgres(t *testing.T) {
	f := newFirstConnectFixture(t)
	ready := f.pendingSchool(t, firstConnectUpstream, nil)
	const otherUpstream = "gemini-fixture-alternate-alias"
	otherKey := f.keys[1]
	saveCatalogFixture(t, f.ctx, f.db, f.provider, otherKey, []catalog.ProviderEntry{
		{ID: otherUpstream, SupportedProtocols: firstConnectAdapters},
	}, nil)
	primarySource := firstConnectUpstream
	if err := f.service.PutModelAlias(f.ctx, f.provider, f.actor, &otherKey, otherUpstream, &primarySource); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, f.ctx, f.db, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate)
VALUES($1,$2,'school','manual','teacher',$3,1000000,1000000)`, otherKey, otherUpstream, f.actor)
	ambiguous, err := f.service.EnableModelsBatch(f.ctx, f.provider, f.actor, []string{ready.String()})
	if err != nil || len(ambiguous.Skipped) != 1 || ambiguous.Skipped[0].Code != "multi_candidate" {
		t.Fatalf("fixture should reproduce UUID-only ambiguity: %+v (%v)", ambiguous, err)
	}
	unpriced := []string{"gemini-fixture-no-quote-a", "gemini-fixture-no-quote-b"}
	for _, name := range unpriced {
		f.pendingSchool(t, name, nil)
		execCatalogTestSQL(t, f.ctx, f.db, `
INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,supported_protocols,last_seen_at,synced_at,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,ARRAY['google_gemini_v1beta'],now(),now(),now(),now())`, f.provider, f.keys[0], name)
		execCatalogTestSQL(t, f.ctx, f.db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at)
VALUES($1,$2,$3,'google_gemini_v1beta',200,1,now())`, f.provider, f.keys[0], name)
	}
	result, err := f.service.EnableModelsBatch(f.ctx, f.provider, f.actor, []string{unpriced[0], ready.String(), unpriced[1]},
		map[string]string{ready.String(): firstConnectUpstream})
	if err != nil || len(result.Enabled) != 1 || result.Enabled[0].ModelID != ready || len(result.Skipped) != 2 {
		t.Fatalf("expected the priced model to publish independently: %+v (%v)", result, err)
	}
	for i, item := range result.Skipped {
		if item.Model != unpriced[i] || item.Reason != "no_price" || item.Code != "price_missing" {
			t.Fatalf("wrong reason for Key-listed model without a quote: %+v", item)
		}
	}
	f.assertPublished(t, ready, f.keys[0], firstConnectAdapters)
	execCatalogTestSQL(t, f.ctx, f.db, "UPDATE beichen_panel_snapshots SET expires_at=effective_at+interval '1 microsecond' WHERE credential_id=$1", f.keys[0])
	if _, err := f.service.EnableModel(f.ctx, f.provider, f.actor, firstConnectUpstream, firstConnectUpstream); domain.ErrorCode(err) != domain.CodeValidation ||
		!strings.Contains(err.Error(), "报价") {
		t.Fatalf("published model with expired pricing should fail the same price gate: %v", err)
	}
	result, err = f.service.EnableModelsBatch(f.ctx, f.provider, f.actor, []string{ready.String()})
	if err != nil || len(result.Skipped) != 1 || result.Skipped[0].Reason != "no_price" {
		t.Fatalf("expired price was presented as already enabled: %+v (%v)", result, err)
	}
}

func TestConfirmedPriceScopeKeepsUnconfirmedKeyAndAutomaticallyPricesFutureKeyPostgres(t *testing.T) {
	ctx, db, provider, actor, keys := newActionsPostgres(t)
	const model = "Fixture-Cased-Model"
	for _, key := range keys[:2] {
		saveCatalogFixture(t, ctx, db, provider, key, []catalog.ProviderEntry{{ID: model}}, nil)
	}
	service := New(db, nil)
	rate := int64(21_000_000)
	applied, failures, inheritance, err := service.SetConfirmedModelPrice(ctx, provider, actor, strings.ToLower(model), PriceInput{
		Mode: "manual", Rates: &Rates{Input: &rate, Output: &rate},
	}, ModelPriceScope{Scope: "all", ConfirmedCredentialIDs: []uuid.UUID{keys[2], keys[0]}})
	if err != nil || inheritance != "" || len(applied) != 1 || applied[0].CredentialID != keys[0] ||
		len(failures) != 1 || failures[0].CredentialID != keys[2] {
		t.Fatalf("price scope did not isolate an unavailable Key: %+v %+v %q %v", applied, failures, inheritance, err)
	}
	future := uuid.New()
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'Future Key','fixture',clock_timestamp(),clock_timestamp())`, future, provider)
	saveCatalogFixture(t, ctx, db, provider, future, []catalog.ProviderEntry{{ID: model}}, nil)
	for _, tc := range []struct {
		key  uuid.UUID
		mode string
	}{
		{keys[0], "manual"}, {keys[1], "follow"}, {future, "manual"},
	} {
		var mode string
		var input sql.NullInt64
		err := db.QueryRowContext(ctx, "SELECT mode,school_input::bigint FROM beichen_price_at($1,$2,clock_timestamp())",
			tc.key, strings.ToLower(model)).Scan(&mode, &input)
		if err != nil || mode != tc.mode || input.Valid != (tc.mode == "manual") || input.Valid && input.Int64 != rate {
			t.Fatalf("Key %s mode/rate=%s/%+v want %s (%v)", tc.key, mode, input, tc.mode, err)
		}
	}
}

func TestTeacherPricePublishFailureKeepsDispatchTimePricePostgres(t *testing.T) {
	ctx, db, provider, actor, keys := newActionsPostgres(t)
	const model = "fixture-price-publish"
	key := keys[0]
	saveCatalogFixture(t, ctx, db, provider, key, []catalog.ProviderEntry{{ID: model}}, nil)
	execCatalogTestSQL(t, ctx, db, `
CREATE TABLE fixture_price_dispatch (sent_at timestamptz NOT NULL);
CREATE FUNCTION fixture_price_dispatch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP='UPDATE' THEN
    RAISE EXCEPTION 'fixture: publication failed after commit';
  END IF;
  INSERT INTO fixture_price_dispatch VALUES(clock_timestamp());
  RETURN NEW;
END
$$;
CREATE TRIGGER fixture_price_dispatch AFTER INSERT OR UPDATE OF effective_at ON beichen_price_versions
  FOR EACH ROW EXECUTE FUNCTION fixture_price_dispatch();`)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate,effective_at)
VALUES($1,$2,'school','manual','teacher',$3,1000000,1000000,clock_timestamp()-interval '1 minute')`, key, model, actor)
	execCatalogTestSQL(t, ctx, db, "TRUNCATE fixture_price_dispatch")

	org, project, student, studentKey, schoolModel := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		execCatalogTestSQL(t, ctx, db, query, args...)
	}
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
VALUES($1,'Gemini',sha256('price-publish-fixture'::bytea),false)`, key)
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture',now(),now())`, org)
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
VALUES($1,'Fixture','price-publish@example.test','fixture','student',now(),now())`, student)
	exec(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, student)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
VALUES($1,$2,'Fixture',1000000,now(),now())`, project, org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, student)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
VALUES($1,$2,$3,'Fixture','active','price-publish-fixture','fixture',now(),now(),now())`, studentKey, project, student)
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2,'Fixture','active',1000,now(),now())`, schoolModel, model)
	exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, studentKey, schoolModel)
	store := usage.NewStore(db)
	route := usage.CallRoute{Beichen: true, ProviderID: provider, CredentialID: key, UpstreamModelName: model}
	reserve := func() usage.Reservation {
		t.Helper()
		const protocol = "openai_responses"
		call, err := store.Reserve(ctx, studentKey, schoolModel, uuid.NewString(), protocol, "/v1/responses", "", "", usage.CallCorrelation{}, route)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(ctx, call.CallID, route); err != nil {
			t.Fatal(err)
		}
		return call
	}
	oldCall := reserve()

	service := New(db, nil)
	rate := int64(2_000_000)
	if err := service.SetPrice(ctx, provider, key, actor, model, PriceInput{Mode: "manual", Rates: &Rates{Input: &rate, Output: &rate}}); err != nil {
		t.Fatalf("price version should stay saved after the publication attempt fails: %v", err)
	}
	var dispatched, effective time.Time
	err := db.QueryRowContext(ctx, `
SELECT (SELECT sent_at FROM fixture_price_dispatch),effective_at FROM beichen_price_versions
WHERE credential_id=$1 AND model=$2 AND input_rate=$3`, key, model, rate).Scan(&dispatched, &effective)
	if err != nil || effective.Sub(dispatched) < 30*time.Second {
		t.Fatalf("saved price lost the safety window: sent=%s effective=%s (%v)", dispatched, effective, err)
	}
	assertRate := func(at time.Time, want int64) {
		t.Helper()
		var actual int64
		err := db.QueryRowContext(ctx, "SELECT school_input::bigint FROM beichen_price_at($1,$2,$3)", key, model, at).Scan(&actual)
		if err != nil || actual != want {
			t.Fatalf("dispatch at %s chose %d, want %d (%v)", at, actual, want, err)
		}
	}
	assertRate(dispatched, 1_000_000)
	assertRate(effective.Add(time.Microsecond), rate)
	stagedCall := reserve()
	stagedAt := time.Now().UTC()

	// Move the staged version into effect in this isolated database after
	// checking the safety window. A future SentAt on an earlier reservation
	// cannot simulate a new dispatch because it already has a price snapshot.
	exec("DROP TRIGGER fixture_price_dispatch ON beichen_price_versions")
	exec(`UPDATE beichen_price_versions SET effective_at=clock_timestamp()
		WHERE credential_id=$1 AND model=$2 AND input_rate=$3`, key, model, rate)
	newCall := reserve()
	newAt := time.Now().UTC()
	for _, tc := range []struct {
		call    usage.Reservation
		at      time.Time
		credits string
	}{{oldCall, dispatched, "0.0011"}, {stagedCall, stagedAt, "0.0011"}, {newCall, newAt, "0.0022"}} {
		if err := store.MarkSent(ctx, tc.call.CallID); err != nil {
			t.Fatal(err)
		}
		sentRoute := route
		sentRoute.SentAt = tc.at
		input, zero := int64(1000), int64(0)
		metrics := usage.CallMetrics{State: usage.UsageReported, PromptTokens: &input, CompletionTokens: &zero,
			CacheHitTokens: &zero, CacheWriteTokens: &zero}
		if err := store.Finalize(ctx, tc.call, true, "succeeded", "", "", sentRoute, metrics); err != nil {
			t.Fatal(err)
		}
		var state, booked string
		err := db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(trim_scale(beichen_credit_exact)::text,'')
FROM gateway_calls WHERE id=$1`, tc.call.CallID).Scan(&state, &booked)
		if err != nil || state != "charged" || booked != tc.credits {
			t.Fatalf("dispatch at %s settled as %s/%s, want charged/%s (%v)", tc.at, state, booked, tc.credits, err)
		}
	}
}
