package beichen

import (
	"context"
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

func probeRouteFixturePostgres(t *testing.T, model string) (context.Context, *sql.DB, *Service, uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{model})
	var key uuid.UUID
	if err := db.QueryRowContext(ctx, `SELECT credential_id FROM provider_model_catalog
WHERE provider_id=$1 AND model_id=$2::citext`, provider, model).Scan(&key); err != nil {
		t.Fatal(err)
	}
	school, binding := uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2::text,$2::text,'active',1000,now(),now())`, school, model)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,'openai_compatible',1,now(),now())`, binding, school, provider, key, model)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate)
SELECT $1,$2,'school','manual','teacher',id,1000000,1000000 FROM users WHERE email='actions@example.test'`, key, model)
	return ctx, db, s, provider, key, school
}

func TestProbeAuthRejectionBlocksGraceUntilPassPostgres(t *testing.T) {
	const model = "fixture-probe-auth"
	ctx, db, s, provider, _, school := probeRouteFixturePostgres(t, model)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	for _, step := range []struct {
		status         int
		addable, grace bool
	}{
		{http.StatusOK, true, false},
		{http.StatusRequestTimeout, true, true},
		{http.StatusUnauthorized, false, false},
		{http.StatusServiceUnavailable, false, false},
		{http.StatusOK, true, false},
		{http.StatusServiceUnavailable, true, true},
		{http.StatusForbidden, false, false},
		{http.StatusOK, true, false},
	} {
		s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
			return scanResponse(step.status, `{"choices":[{}]}`), nil
		})
		s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
		options, err := catalog.LoadPublishedProtocolsWithStudentOffers(ctx, client, []uuid.UUID{school}, s.crypto)
		if err != nil || len(options[school]) != 1 {
			t.Fatalf("HTTP %d: %+v %v", step.status, options, err)
		}
		view := catalog.SummarizeModelAvailability(model, entmodel.StatusActive, options[school])
		if view.AddableForProtocol("openai_compatible") != step.addable || options[school][0].ProbeGrace != step.grace {
			t.Fatalf("HTTP %d: want addable=%t grace=%t, got %+v %+v", step.status, step.addable, step.grace, view, options[school])
		}
	}
}

func TestProbeFirstCheckUsesCurrentEvidencePostgres(t *testing.T) {
	for _, moveGroup := range []bool{false, true} {
		name := "rotate Key"
		if moveGroup {
			name = "move group"
		}
		t.Run(name, func(t *testing.T) {
			ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{"a-current", "z-old"})
			if moveGroup {
				execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
SELECT credential_id,1,14,clock_timestamp() FROM provider_model_catalog WHERE model_id='z-old'`)
			}
			execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
SELECT provider_id,credential_id,model_id::text,'openai_compatible',200,1,clock_timestamp(),clock_timestamp()
FROM provider_model_catalog WHERE model_id='z-old'`)
			if moveGroup {
				execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
SELECT credential_id,1,15,clock_timestamp() FROM provider_model_catalog WHERE model_id='z-old'`)
			} else {
				execCatalogTestSQL(t, ctx, db, `
UPDATE provider_credentials SET updated_at=clock_timestamp()
WHERE id=(SELECT credential_id FROM provider_model_catalog WHERE model_id='z-old')`)
			}
			execCatalogTestSQL(t, ctx, db, `UPDATE provider_model_catalog SET last_seen_at=clock_timestamp()`)
			execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
SELECT provider_id,credential_id,model_id::text,'openai_compatible',200,1,clock_timestamp(),clock_timestamp()
FROM provider_model_catalog WHERE model_id='a-current'`)
			targets, _, err := s.listProbeTargets(ctx, probeJob{provider: provider, startedAt: time.Now().Add(time.Second), force: true})
			if err != nil || len(targets) != 2 || targets[0].model != "z-old" ||
				!targets[0].lastCheck.IsZero() || targets[1].lastCheck.IsZero() {
				t.Fatalf("old evidence must not delay the first current probe: %+v %v", targets, err)
			}
		})
	}
}

func TestProbeClientTimeoutsAreIndependent(t *testing.T) {
	s := New(nil, nil)
	website, probe := s.client.Transport.(*http.Transport), s.probeClient.Transport.(*http.Transport)
	if website == probe || website.ResponseHeaderTimeout != 6*time.Second || website.TLSHandshakeTimeout != 4*time.Second ||
		s.client.Timeout != 8*time.Second || probe.ResponseHeaderTimeout != 25*time.Second ||
		probe.TLSHandshakeTimeout != 10*time.Second || s.probeClient.Timeout != 30*time.Second ||
		probeAttemptTimeout != 30*time.Second {
		t.Fatal("probe and website deadlines must remain independently configured")
	}
}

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
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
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
	returned := make(map[string]bool, len(view.Results))
	for _, result := range view.Results {
		returned[result.Model] = true
		if calls[result.Model] == 0 {
			t.Fatalf("reported model %s was never dispatched: calls=%v", result.Model, calls)
		}
	}
	for _, model := range models {
		if !returned[model] {
			t.Fatalf("completed sweep omitted expected model %s: %+v", model, returned)
		}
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

func TestPersistentGatewayRejectionRetestsEachRouteOncePostgres(t *testing.T) {
	models := make([]string, probeSweepLimit+1)
	for i := range models {
		models[i] = fmt.Sprintf("gateway-fixture-%02d", i+1)
	}
	ctx, db, s, provider := probeRetryWorkerPostgres(t, models)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	var key uuid.UUID
	if err := db.QueryRowContext(ctx, "SELECT credential_id FROM provider_model_catalog WHERE model_id=$1::citext", models[0]).
		Scan(&key); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET updated_at=clock_timestamp()-interval '1 hour' WHERE id=$1", key)
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1", key)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,detail)
SELECT $1,$2,model_id::text,'openai_compatible',401,'http_error',1,clock_timestamp()-interval '1 minute',
  '{"failure_code":"credential_invalid","gateway_rejected":true}'::jsonb
FROM provider_model_catalog WHERE provider_id=$1 AND credential_id=$2`, provider, key)
	calls := make(map[string]int)
	var mu sync.Mutex
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Model string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		mu.Lock()
		calls[payload.Model]++
		mu.Unlock()
		return scanResponse(http.StatusUnauthorized, `{"error":{"type":"fixture"}}`), nil
	})
	first := queueProbeRetryTestJob(t, ctx, s, provider)
	s.runProbeJob(ctx, first)
	run, err := readProbeRun(ctx, db, provider)
	if err != nil || run.State != "queued" || run.ErrorCode == nil || *run.ErrorCode != "sweep_limit_reached" ||
		run.Budget.Used != probeSweepLimit {
		t.Fatalf("first batch did not stop at its dispatch limit: %+v, %v", run, err)
	}
	execCatalogTestSQL(t, ctx, db, "UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp() WHERE provider_id=$1", provider)
	next, err := s.claimProbeJob(ctx, false)
	if err != nil || next.id == first.id || !next.force || !next.startedAt.Equal(first.startedAt) {
		t.Fatalf("continuation should retain the sweep start: %+v, %v", next, err)
	}
	s.runProbeJob(ctx, next)
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != len(models) {
		t.Fatalf("sweep did not complete after one batch per route: %+v, %v, calls=%v", view.Run, err, calls)
	}
	for _, model := range models {
		if calls[model] != 1 {
			t.Fatalf("%s dispatched %d times; persistent rejection must be retested once per route, calls=%v",
				model, calls[model], calls)
		}
	}
}

func TestKeyRotationDoesNotReusePriorKeyAttemptAsRetestedPostgres(t *testing.T) {
	models := make([]string, probeSweepLimit+1)
	for i := range models {
		models[i] = fmt.Sprintf("rotation-fixture-%02d", i+1)
	}
	ctx, db, s, provider := probeRetryWorkerPostgres(t, models)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	var key uuid.UUID
	var oldRevision time.Time
	if err := db.QueryRowContext(ctx, `SELECT id,updated_at FROM provider_credentials
WHERE provider_id=$1 ORDER BY id LIMIT 1`, provider).Scan(&key, &oldRevision); err != nil {
		t.Fatal(err)
	}
	first := queueProbeRetryTestJob(t, ctx, s, provider)
	// A previous-Key request completed after the sweep began. It must not count
	// as a retest for the replacement Key's evidence boundary.
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,dispatched_at,
  status_code,error_code,terminal_result,credential_revision,evidence_since)
VALUES(gen_random_uuid(),$1,$2,$3,'openai_compatible',$4,$5,$5,401,'credential_invalid',
  '{"error_code":"credential_invalid","duration_ms":1}'::jsonb,$6,$6)`,
		provider, key, models[0], first.id, first.startedAt.Add(time.Second), oldRevision)
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET updated_at=clock_timestamp() WHERE id=$1", key)
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1", key)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,detail)
SELECT $1,$2,model_id::text,'openai_compatible',401,'http_error',1,clock_timestamp(),
  '{"failure_code":"credential_invalid","gateway_rejected":true}'::jsonb
FROM provider_model_catalog WHERE provider_id=$1 AND credential_id=$2`, provider, key)
	replacementJob, replacementLease := uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, `
UPDATE beichen_probe_jobs SET job_id=$2,lease_id=$3,lease_until=clock_timestamp()+interval '1 minute',
  finished_at=NULL,next_attempt=NULL,last_error=NULL,started_at=$4
WHERE provider_id=$1`, provider, replacementJob, replacementLease, first.startedAt)
	calls := make(map[string]int)
	var mu sync.Mutex
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Model string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		mu.Lock()
		calls[payload.Model]++
		mu.Unlock()
		return scanResponse(http.StatusOK, `{"choices":[]}`), nil
	})
	s.runProbeJob(ctx, probeJob{provider: provider, lease: replacementLease, id: replacementJob,
		startedAt: first.startedAt, force: true})
	run, err := readProbeRun(ctx, db, provider)
	if err == nil && run.State == "queued" {
		execCatalogTestSQL(t, ctx, db, "UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp() WHERE provider_id=$1", provider)
		next, claimErr := s.claimProbeJob(ctx, false)
		if claimErr != nil || next.id == replacementJob || !next.startedAt.Equal(first.startedAt) {
			t.Fatalf("replacement Key continuation: %+v, %v", next, claimErr)
		}
		s.runProbeJob(ctx, next)
	}
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != len(models)+1 {
		t.Fatalf("replacement Key sweep completed without covering all models: %+v, %v", view.Run, err)
	}
	for _, model := range models {
		if calls[model] != 1 {
			t.Fatalf("replacement Key dispatched %s %d times, want exactly once; calls=%v", model, calls[model], calls)
		}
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
	s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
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
	s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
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

func TestGatewayRejectionSurvivesFailedProbeUntilVerifiedPassPostgres(t *testing.T) {
	const model = "fixture-gateway-rejection"
	ctx, db, s, provider, key, school := probeRouteFixturePostgres(t, model)
	status := http.StatusOK
	s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		if status == http.StatusOK {
			return scanResponse(status, `{"choices":[]}`), nil
		}
		return scanResponse(status, `{"error":{"type":"fixture"}}`), nil
	})
	run := func() {
		t.Helper()
		job := queueProbeRetryTestJob(t, ctx, s, provider)
		s.runProbeJob(ctx, job)
	}
	// The model routes map is keyed by binding ID; search the sole result.
	check := func(want bool) {
		t.Helper()
		client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		routes, err := catalog.LoadModelRoutes(ctx, client, []uuid.UUID{school}, s.crypto)
		if err != nil || len(routes) != 1 {
			t.Fatalf("load route: %+v %v", routes, err)
		}
		for _, route := range routes {
			if (route.DispatchCredential() != "") != want {
				t.Fatalf("dispatch allowed=%t want=%t", route.DispatchCredential() != "", want)
			}
		}
	}
	run()
	check(true)
	execCatalogTestSQL(t, ctx, db, `
UPDATE upstream_probes SET status_code=401,error_code='http_error',duration_ms=1,
  checked_at=clock_timestamp(),detail=jsonb_build_object('failure_code','credential_invalid','gateway_rejected',true)
WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_compatible'`, provider, key, model)
	var priorPass time.Time
	if err := db.QueryRowContext(ctx, `SELECT last_passed_at FROM upstream_probes
WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_compatible'`, provider, key, model).Scan(&priorPass); err != nil || priorPass.IsZero() {
		t.Fatalf("fixture requires a real prior pass: %s %v", priorPass, err)
	}
	check(false)
	status = http.StatusUnauthorized
	run()
	check(false)
	var marker bool
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(detail->'gateway_rejected'='true'::jsonb,false)
FROM upstream_probes WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_compatible'`,
		provider, key, model).Scan(&marker); err != nil || !marker {
		t.Fatalf("failed retest cleared the gateway rejection marker: %t %v", marker, err)
	}
	status = http.StatusOK
	run()
	check(true)
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(detail->'gateway_rejected'='true'::jsonb,false)
FROM upstream_probes WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_compatible'`,
		provider, key, model).Scan(&marker); err != nil || marker {
		t.Fatalf("verified pass must clear the gateway rejection marker: %t %v", marker, err)
	}
}

func TestUpgradeUsesAttemptSuccessAfterSnapshotPassWasClearedPostgres(t *testing.T) {
	const model = "fixture-upgrade-pass"
	ctx, db, s, provider, key, school := probeRouteFixturePostgres(t, model)
	now := time.Now().In(beijing)
	passAt := now.AddDate(0, 0, -12)
	revision := passAt
	failureAt := now.Add(-time.Hour)
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET updated_at=$2 WHERE id=$1", key, revision)
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1", key)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,dispatched_at,
  status_code,error_code,terminal_result,credential_revision,evidence_since)
VALUES(gen_random_uuid(),$1,$2,$3,'openai_compatible',gen_random_uuid(),$4,$4,200,NULL,
  '{"error_code":"","duration_ms":1}'::jsonb,$5,$5)`, provider, key, model, passAt, revision)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,dispatched_at,
  status_code,error_code,terminal_result,credential_revision,evidence_since)
VALUES(gen_random_uuid(),$1,$2,$3,'openai_compatible',gen_random_uuid(),$4,$4,503,'upstream_error',
  '{"error_code":"upstream_error","duration_ms":1}'::jsonb,$5,$5)`, provider, key, model, failureAt, revision)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at)
VALUES($1,$2,$3,'openai_compatible',404,'http_error',1,$4)`, provider, key, model, failureAt)

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	routes, err := catalog.LoadModelRoutes(ctx, client, []uuid.UUID{school}, s.crypto)
	if err != nil || len(routes) != 1 {
		t.Fatalf("load upgrade route: %+v %v", routes, err)
	}
	for _, route := range routes {
		if route.DispatchCredential() == "" {
			t.Fatal("one recent failure must not hide a durable success from the attempt ledger")
		}
	}
	view, err := catalog.ReadBeichenCapabilities(ctx, db, provider, s.crypto)
	if err != nil || len(view.Capabilities) != 1 || len(view.Capabilities[0].Bindings) != 1 {
		t.Fatalf("capabilities: %+v %v", view, err)
	}
	binding := view.Capabilities[0].Bindings[0]
	if binding.ProbeState != "passed" || !binding.ProbeGrace || binding.Probe == nil ||
		binding.Probe.StatusCode != 404 {
		t.Fatalf("upgrade evidence should be available with the latest real failure visible: %+v", binding)
	}
}

func TestProbeFailureDaysUseActualDispatchAcrossMidnightPostgres(t *testing.T) {
	const model = "fixture-midnight-probe"
	ctx, db, _, provider, key, _ := probeRouteFixturePostgres(t, model)
	midnight := time.Date(2026, 11, 1, 0, 0, 0, 0, beijing)
	day := func(offset int, clock string) time.Time {
		t.Helper()
		parsed, err := time.ParseInLocation("15:04:05", clock, beijing)
		if err != nil {
			t.Fatal(err)
		}
		return time.Date(midnight.Year(), midnight.Month(), midnight.Day()+offset,
			parsed.Hour(), parsed.Minute(), parsed.Second(), 0, beijing)
	}
	revision := day(-20, "10:00:00")
	attempt := func(checkedAt time.Time, dispatchedAt any, status int, code string) {
		t.Helper()
		execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,dispatched_at,
  status_code,error_code,terminal_result,credential_revision,evidence_since)
VALUES(gen_random_uuid(),$1,$2,$3,'openai_compatible',gen_random_uuid(),$4,$5,$6,$7,
  jsonb_build_object('error_code',$7::text,'duration_ms',1),$8,$8)`,
			provider, key, model, checkedAt, dispatchedAt, status, code, revision)
	}
	attempt(day(-3, "10:00:00"), day(-3, "10:00:00"), 429, "rate_limited")
	attempt(day(-2, "10:00:00"), day(-2, "10:00:00"), 503, "upstream_error")
	// Reserved before midnight, dispatched after midnight.
	attempt(day(-1, "23:59:50"), day(0, "00:00:02"), 429, "rate_limited")
	failed := func() bool {
		t.Helper()
		var value bool
		if err := db.QueryRowContext(ctx, `SELECT beichen_probe_failed_three_days($1,$2,$3,'openai_compatible',$4,$4,NULL,NULL,$5)`,
			provider, key, model, revision, day(0, "12:00:00")).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if failed() {
		t.Fatal("reservation on two prior dates must not count as three failed dispatch days")
	}
	attempt(day(-1, "12:00:00"), day(-1, "12:00:00"), 429, "rate_limited")
	if !failed() {
		t.Fatal("three actual dispatched failure days should degrade the route")
	}
}

func TestProbeBudgetExcludesLocalFailuresAndManualDiagnosticsPostgres(t *testing.T) {
	const model = "fixture-probe-budget"
	ctx, db, _, provider, key, _ := probeRouteFixturePostgres(t, model)
	day := time.Date(2026, time.December, 6, 12, 0, 0, 0, beijing)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,checked_at,
  manual_diagnostic,dispatched_at,status_code,error_code)
VALUES (gen_random_uuid(),$1,$2,$3,'openai_compatible',$4,false,$4,200,NULL),
       (gen_random_uuid(),$1,$2,$3,'openai_compatible',$4,false,NULL,NULL,'credential_unreadable'),
       (gen_random_uuid(),$1,$2,$3,'openai_compatible',$4,true,NULL,200,NULL)`, provider, key, model, day)
	budget, err := readProbeBudget(ctx, db, day)
	if err != nil || budget.Used != 1 {
		t.Fatalf("only the scheduled upstream dispatch should count against the daily budget: %+v %v", budget, err)
	}
}

func TestLocalUnreadableKeyDoesNotRefreshLastProbePostgres(t *testing.T) {
	const model = "fixture-unreadable-key"
	ctx, db, s, provider, key, _ := probeRouteFixturePostgres(t, model)
	s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return scanResponse(http.StatusOK, `{"choices":[]}`), nil
	})
	s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
	var observedAt time.Time
	if err := db.QueryRowContext(ctx, `SELECT checked_at FROM upstream_probes
WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_compatible'`,
		provider, key, model).Scan(&observedAt); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET credential_ciphertext='broken-ciphertext' WHERE id=$1", key)
	s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || len(view.Results) != 1 || !view.Results[0].CheckedAt.Equal(observedAt) {
		t.Fatalf("local decrypt failure refreshed the upstream observation: %+v %v", view, err)
	}
	if len(view.Run.LocalFailures) != 1 || view.Run.LocalFailures[0].CredentialID != key ||
		view.Run.LocalFailures[0].Model != model || view.Run.LocalFailures[0].ErrorCode != "credential_unreadable" {
		t.Fatalf("local failure was not isolated in diagnostics: %+v", view.Run.LocalFailures)
	}
	var dispatched sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT dispatched_at FROM beichen_probe_usage
WHERE credential_id=$1 AND model=$2 AND error_code='credential_unreadable'
ORDER BY checked_at DESC LIMIT 1`, key, model).Scan(&dispatched); err != nil || dispatched.Valid {
		t.Fatalf("local failure must not be recorded as an upstream dispatch: %+v %v", dispatched, err)
	}
}

func TestLocalUnreadableKeySurvivesContinuationWithoutUpstreamWritePostgres(t *testing.T) {
	const model = "fixture-local-continuation"
	ctx, db, s, provider, key, _ := probeRouteFixturePostgres(t, model)
	s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return scanResponse(http.StatusOK, `{"choices":[]}`), nil
	})
	s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
	var observedAt time.Time
	if err := db.QueryRowContext(ctx, `SELECT checked_at FROM upstream_probes
WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_compatible'`,
		provider, key, model).Scan(&observedAt); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET credential_ciphertext='broken-ciphertext' WHERE id=$1", key)
	localJob := queueProbeRetryTestJob(t, ctx, s, provider)
	s.runProbeJob(ctx, localJob)
	recovered, err := s.terminalProbeResults(ctx, probeJob{provider: provider, startedAt: localJob.startedAt, id: localJob.id})
	if err != nil || len(recovered) != 0 {
		t.Fatalf("continuation must not recover a local failure as an upstream result: %+v, %v", recovered, err)
	}
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || len(view.Results) != 1 || view.Results[0].StatusCode != http.StatusOK ||
		!view.Results[0].CheckedAt.Equal(observedAt) || view.Results[0].ErrorCode != nil {
		t.Fatalf("continuation wrote the local failure as an upstream probe: %+v, %v", view, err)
	}
	if len(view.Run.LocalFailures) != 1 || view.Run.LocalFailures[0].ErrorCode != "credential_unreadable" {
		t.Fatalf("continuation lost the local failure diagnostic: %+v", view.Run.LocalFailures)
	}
	var invalid int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM upstream_probes
WHERE provider_id=$1 AND credential_id=$2 AND model=$3
  AND (status_code=0 OR error_code='credential_unreadable')`, provider, key, model).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("upstream snapshot contains a local failure: count=%d err=%v", invalid, err)
	}
}
