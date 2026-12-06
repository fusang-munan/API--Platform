package beichen

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

func TestManualProbeContinuesWithoutCooldownPostgres(t *testing.T) {
	models := make([]string, probeSweepLimit+1)
	for i := range models {
		models[i] = fmt.Sprintf("fixture-%02d", i+1)
	}
	ctx, db, s, provider := probeRetryWorkerPostgres(t, models)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_panel_access(credential_id, group_id, upstream_key_id, token_ciphertext, updated_by, updated_at)
SELECT c.id,11,41,'fixture',(SELECT id FROM users WHERE email='actions@example.test'),c.updated_at
FROM provider_credentials c JOIN provider_model_catalog m ON m.credential_id=c.id
WHERE m.provider_id=$1 AND m.model_id=$2::citext`, provider, models[0])
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_usage_checkpoints(credential_id, revision, upstream_key_id, upstream_user_id)
SELECT credential_id, updated_at, upstream_key_id, 17 FROM beichen_receipt_active_bindings`)

	receipt := uuid.NewString()
	var mu sync.Mutex
	calls := map[string]int{}
	s.client.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Model string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		mu.Lock()
		calls[payload.Model]++
		mu.Unlock()
		switch payload.Model {
		case models[0]:
			resp := scanResponse(http.StatusTooManyRequests, `{}`)
			resp.Header = http.Header{"X-Client-Request-Id": {receipt}}
			return resp, nil
		case models[1]:
			resp := scanResponse(http.StatusOK, `{"choices":[]}`)
			resp.Header = http.Header{"X-Client-Request-Id": {receipt, uuid.NewString()}}
			return resp, nil
		default:
			return scanResponse(http.StatusOK, `{"choices":[]}`), nil
		}
	})
	first := queueProbeRetryTestJob(t, ctx, s, provider)
	s.runProbeJob(ctx, first)
	run, err := readProbeRun(ctx, db, provider)
	if err != nil || run.State != "queued" || run.ErrorCode == nil || *run.ErrorCode != "sweep_limit_reached" ||
		run.NextAttempt == nil || run.FinishedAt != nil || run.Budget.Used != probeSweepLimit ||
		len(calls) != probeSweepLimit || calls[models[0]] != 1 {
		t.Fatalf("remaining routes must wait for a new batch without retrying ahead of first visits: %+v, %v, calls=%v", run, err, calls)
	}
	execCatalogTestSQL(t, ctx, db, "UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp() WHERE provider_id=$1", provider)
	next, err := s.claimProbeJob(ctx, false)
	if err != nil || !next.force || next.id == first.id || !next.startedAt.Equal(first.startedAt) {
		t.Fatalf("expected a continuation with fresh slots and the original progress: first=%+v next=%+v err=%v", first, next, err)
	}
	s.runProbeJob(ctx, next)
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != len(models) ||
		len(view.Results) != len(models) || calls[models[len(models)-1]] != 1 {
		t.Fatalf("unvisited route did not dispatch and save its result: %+v, %v, calls=%v", view.Run, err, calls)
	}
	var requestID, ambiguous sql.NullString
	var keyID, userID int64
	err = db.QueryRowContext(ctx, `
SELECT a.upstream_request_id,a.upstream_key_id,a.upstream_user_id,b.upstream_request_id
FROM beichen_probe_usage a JOIN beichen_probe_usage b ON b.job_id=a.job_id AND b.model=$3
WHERE a.job_id=$1 AND a.model=$2`, first.id, models[0], models[1]).Scan(&requestID, &keyID, &userID, &ambiguous)
	if err != nil || requestID.String != "client:"+receipt || keyID != 41 || userID != 17 || ambiguous.Valid {
		t.Fatalf("upstream identity must be pinned and only a single canonical response ID may be stored: %v", err)
	}
}

func TestProbeRouteAvailabilityThreeShanghaiDaysPostgres(t *testing.T) {
	const model, protocol = "fixture-three-day-route", "openai_compatible"
	ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{model})
	var key uuid.UUID
	if err := db.QueryRowContext(ctx, "SELECT credential_id FROM provider_model_catalog WHERE model_id=$1::citext", model).
		Scan(&key); err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(beijing)
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
	day := func(offset int) time.Time { return midnight.AddDate(0, 0, offset).Add(10 * time.Hour) }
	revision, lastPass, latestFailure := day(-13), day(-12), day(-1)
	school, bindingID := uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET updated_at=$2 WHERE id=$1", key, revision)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2::text,$2::text,'active',1000,now(),now())`, school, model)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6,1,now(),now())`, bindingID, school, provider, key, model, protocol)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate)
SELECT $1,$2,'school','manual','teacher',id,1000000,1000000 FROM users WHERE email='actions@example.test'`, key, model)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,last_passed_at)
VALUES($1,$2,$3,$4,429,'http_error',1,$5,$6)`, provider, key, model, protocol, latestFailure, lastPass)

	attempt := func(at time.Time, status any, usageError string, terminal any, group any) {
		t.Helper()
		execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,
  credential_revision,evidence_since,group_id,status_code,error_code,terminal_result)
VALUES(gen_random_uuid(),$1,$2,$3,$4,gen_random_uuid(),$5,$6,$6,$7,$8,$9,$10::jsonb)`,
			provider, key, model, protocol, at, revision, group, status, usageError, terminal)
	}
	const failure = `{"error_code":"rate_limited","duration_ms":1}`
	attempt(day(-3), 429, "rate_limited", failure, nil)
	attempt(day(-3).Add(time.Hour), 429, "rate_limited", failure, nil)
	attempt(day(-2), nil, "outcome_unknown", nil, nil)
	attempt(day(-2), 429, "rate_limited", failure, int64(11))
	attempt(latestFailure, 429, "rate_limited", failure, nil)

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	binding := &ent.ModelBinding{ID: bindingID, ModelID: school, ProviderID: provider, CredentialID: &key,
		UpstreamModelName: model, Adapter: modelbinding.AdapterOpenaiCompatible, Status: modelbinding.StatusActive}
	check := func(wantAvailable bool) {
		t.Helper()
		routes, err := catalog.LoadModelRoutes(ctx, client, []uuid.UUID{school}, s.crypto)
		if err != nil || (routes[bindingID].DispatchCredential() != "") != wantAvailable {
			t.Fatalf("gateway dispatch availability want=%t: %v", wantAvailable, err)
		}
		ready, err := catalog.BindingRouteReady(ctx, client, binding)
		if err != nil || ready != wantAvailable {
			t.Fatalf("binding readiness=%t want=%t: %v", ready, wantAvailable, err)
		}
		view, err := catalog.ReadBeichenCapabilities(ctx, db, provider, s.crypto)
		if err != nil || len(view.Capabilities) != 1 || len(view.Capabilities[0].Bindings) != 1 ||
			(view.Capabilities[0].Availability == catalog.AvailabilityAvailable) != wantAvailable ||
			view.Capabilities[0].Bindings[0].DispatchReady != wantAvailable {
			t.Fatalf("teacher availability want=%t: %+v %v", wantAvailable, view.Capabilities, err)
		}
		options, err := catalog.LoadPublishedProtocols(ctx, client, []uuid.UUID{school}, s.crypto)
		if err != nil || (catalog.SummarizeModelAvailability(model, entmodel.StatusActive, options[school]).Availability ==
			catalog.AvailabilityAvailable) != wantAvailable {
			t.Fatalf("published availability want=%t: %+v %v", wantAvailable, options, err)
		}
	}
	check(true)

	// Exhausting the budget leaves a job and a reserved attempt with unknown outcome.
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "1")
	attempt(now, nil, "outcome_unknown", nil, nil)
	s.client.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		t.Error("an exhausted budget must not dispatch")
		return scanResponse(http.StatusTooManyRequests, `{}`), nil
	})
	job := queueProbeRetryTestJob(t, ctx, s, provider)
	s.runProbeJob(ctx, job)
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.ErrorCode == nil || *view.Run.ErrorCode != "budget_exhausted" || len(view.Results) != 1 ||
		!view.Results[0].CheckedAt.Equal(latestFailure) {
		t.Fatalf("budget pause should leave the observed timestamp unchanged: %+v, %v", view, err)
	}
	check(true)

	attempt(day(-2).Add(time.Hour), 429, "rate_limited", failure, nil)
	failedAt := func(at time.Time) bool {
		t.Helper()
		var failed bool
		err := db.QueryRowContext(ctx, `SELECT beichen_probe_failed_three_days($1,$2,$3,$4,$5,$5,NULL,$6,$7)`,
			provider, key, model, protocol, revision, lastPass, at).Scan(&failed)
		if err != nil {
			t.Fatal(err)
		}
		return failed
	}
	if failedAt(midnight.Add(-time.Second)) || !failedAt(midnight) || !failedAt(midnight.AddDate(0, 0, 4)) {
		t.Fatal("the third day must finish at Shanghai midnight and later missing days must not heal the route")
	}
	check(false)
	attempt(day(-1).Add(-time.Hour), 200, "usage_conflict", `{"error_code":"","duration_ms":1}`, nil)
	if failedAt(midnight) {
		t.Fatal("a protocol pass wins its date even if accounting evidence is conflicting")
	}
	check(true)

	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	s.client.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return scanResponse(http.StatusOK, `{"choices":[]}`), nil
	})
	s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
	view, err = s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "completed" || len(view.Results) != 1 ||
		view.Results[0].StatusCode != http.StatusOK || !view.Results[0].CheckedAt.After(latestFailure) {
		t.Fatalf("manual pass should refresh the observed timestamp and restore normal operation: %+v, %v", view, err)
	}
	check(true)
}
