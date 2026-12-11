package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func TestProbeFrequencyWindowsPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	key := keys[0]
	_, err := db.ExecContext(ctx, "UPDATE provider_credentials SET updated_at=now()-interval '1 day' WHERE id=$1", key)
	if err != nil {
		t.Fatal(err)
	}
	store := catalog.ProviderCatalogSyncer{DB: db}
	entries := []catalog.ProviderEntry{
		{ID: "healthy", SupportedProtocols: []string{"openai_compatible"}},
		{ID: "failure", SupportedProtocols: []string{"openai_compatible"}},
	}
	if _, err := store.UpsertCredentialEntries(ctx, provider, key, entries, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at)
	VALUES ($1,$2,'healthy','openai_compatible',200,NULL,1,now()-interval '2 hours'),
	($1,$2,'failure','openai_compatible',200,'invalid_response',1,now()-interval '65 minutes')`, provider, key)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat("x", 32))
	manager, err := security.NewManager(secret, secret, secret, secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, manager)
	check := func(force bool, want int, first string) {
		t.Helper()
		targets, _, err := s.listProbeTargets(ctx, probeJob{provider: provider, startedAt: time.Now(), force: force})
		if err != nil || len(targets) != want || want > 0 && targets[0].model != first {
			t.Fatalf("force=%t, targets=%v, err=%v", force, targets, err)
		}
	}
	check(false, 1, "failure")
	check(true, 2, "healthy")
	_, err = db.ExecContext(ctx, `UPDATE upstream_probes SET checked_at=CASE WHEN model='healthy' THEN now()-interval '361 minutes' ELSE now()-interval '59 minutes' END WHERE provider_id=$1`, provider)
	if err != nil {
		t.Fatal(err)
	}
	check(false, 1, "healthy")
}

func TestProbeUsageDayBoundsPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	_, err := db.ExecContext(ctx, `INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,checked_at,input_tokens)
	SELECT gen_random_uuid(),$1,$2,'day','anthropic',stamp,tokens FROM (VALUES
	  ('2026-11-22 15:59:59+00'::timestamptz,50), ('2026-11-22 16:00:00+00',0),
	  ('2026-11-23 15:59:59+00',NULL), ('2026-11-23 16:00:00+00',30)) v(stamp,tokens)`, provider, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, nil)
	day, err := s.ProbeUsageForDay(ctx, provider, "2026-11-23")
	if err != nil || day.Attempts != 2 || day.Input.Reported != 1 || day.Input.Tokens == nil || *day.Input.Tokens != 0 {
		t.Fatalf("Shanghai day with unknown and zero: %+v %v", day, err)
	}
	empty, err := s.ProbeUsageForDay(ctx, keys[1], "2026-11-23")
	if err != nil || empty.Attempts != 0 || empty.Input.Tokens != nil {
		t.Fatalf("provider filter: %+v %v", empty, err)
	}
}

func TestProbeUsageConflictRemainsReachableButUnknownPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "500")
	key := keys[0]
	store := catalog.ProviderCatalogSyncer{DB: db}
	if _, err := store.UpsertCredentialEntries(ctx, provider, key, []catalog.ProviderEntry{
		{ID: "conflict", SupportedProtocols: []string{"openai_compatible"}},
		{ID: "agreeing", SupportedProtocols: []string{"openai_compatible"}},
	}, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var revision time.Time
	if err := db.QueryRowContext(ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	s := New(db, nil)
	job := probeJob{provider: provider, lease: keys[1], id: keys[2]}
	if _, err := db.ExecContext(ctx, "INSERT INTO beichen_probe_jobs(provider_id,lease_id,lease_until,job_id) VALUES ($1,$2,now()+interval '1 minute',$3)", provider, job.lease, job.id); err != nil {
		t.Fatal(err)
	}
	client := &catalog.RouteProbe{BaseURL: origin, Credential: "fixture", Client: &http.Client{Transport: panelTransport(func(req *http.Request) (*http.Response, error) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		var model string
		if err := json.Unmarshal(body["model"], &model); err != nil {
			return nil, err
		}
		response := `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":2},"prompt_cache_hit_tokens":2}}`
		if model == "conflict" {
			response = `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":2},"prompt_cache_hit_tokens":8}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(response))}, nil
	})}}
	targets := []probeTarget{
		{credential: key, revision: revision, model: "conflict", protocol: "openai_compatible", client: client},
		{credential: key, revision: revision, model: "agreeing", protocol: "openai_compatible", client: client},
	}
	observations, err := s.runProbeRound(ctx, job, targets)
	if err != nil {
		t.Fatal(err)
	}
	for _, observation := range observations {
		if observation.statusCode != http.StatusOK || observation.errorCode != "" {
			t.Fatalf("usage conflict changed route availability: %+v", observation)
		}
	}
	if err := s.saveProbeBatch(ctx, job, observations); err != nil {
		t.Fatal(err)
	}
	var conflictStatus int
	var conflictCode sql.NullString
	var conflictUnknown bool
	var conflictEvidence bool
	var conflictVerdict string
	if err := db.QueryRowContext(ctx, `SELECT status_code,error_code,
		input_tokens IS NULL AND output_tokens IS NULL AND cache_read_tokens IS NULL AND cache_write_tokens IS NULL,
		raw_usage @> '{"prompt_tokens_details":{"cached_tokens":2},"prompt_cache_hit_tokens":8}'::jsonb, terminal_result->>'error_code'
		FROM beichen_probe_usage WHERE job_id=$1 AND model='conflict'`, job.id).Scan(
		&conflictStatus, &conflictCode, &conflictUnknown, &conflictEvidence, &conflictVerdict); err != nil {
		t.Fatal(err)
	}
	if conflictStatus != http.StatusOK || !conflictCode.Valid || conflictCode.String != "probe_usage_conflict" ||
		!conflictUnknown || !conflictEvidence || conflictVerdict != "" {
		t.Fatalf("conflicting usage was recorded as reported: status=%d code=%v unknown=%t evidence=%t", conflictStatus, conflictCode, conflictUnknown, conflictEvidence)
	}
	var agreeingStatus int
	var agreeingCode sql.NullString
	var input, output, cacheRead int64
	var cacheWriteUnknown bool
	if err := db.QueryRowContext(ctx, `SELECT status_code,error_code,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens IS NULL
		FROM beichen_probe_usage WHERE job_id=$1 AND model='agreeing'`, job.id).Scan(
		&agreeingStatus, &agreeingCode, &input, &output, &cacheRead, &cacheWriteUnknown); err != nil {
		t.Fatal(err)
	}
	if agreeingStatus != http.StatusOK || agreeingCode.Valid || input != 10 || output != 1 || cacheRead != 2 || !cacheWriteUnknown {
		t.Fatalf("agreeing usage not recorded: status=%d code=%v tokens=%d/%d/%d writeUnknown=%t",
			agreeingStatus, agreeingCode, input, output, cacheRead, cacheWriteUnknown)
	}
	var reachable int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM upstream_probes
		WHERE provider_id=$1 AND credential_id=$2 AND status_code=200 AND error_code IS NULL`,
		provider, key).Scan(&reachable); err != nil || reachable != 2 {
		t.Fatalf("route probes reachable=%d err=%v", reachable, err)
	}
	day, err := s.ProbeUsageForDay(ctx, provider, time.Now().In(beijing).Format(dayLayout))
	if err != nil || day.Attempts != 2 || day.Input.Reported != 1 || day.Input.Tokens == nil || *day.Input.Tokens != 10 ||
		day.Output.Reported != 1 || day.CacheRead.Reported != 1 || day.CacheRead.Tokens == nil || *day.CacheRead.Tokens != 2 ||
		day.CacheWrite.Reported != 0 || day.CacheWrite.Tokens != nil {
		t.Fatalf("conflicting usage leaked into daily total: %+v err=%v", day, err)
	}
}

func TestProbeRetryAndSweepReservationPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "500")
	s := New(db, nil)
	job := probeJob{provider: provider, lease: keys[1], id: keys[2]}
	if _, err := db.ExecContext(ctx, `INSERT INTO beichen_probe_jobs(provider_id,lease_id,lease_until,job_id) VALUES ($1,$2,now()+interval '1 minute',$3)`, provider, job.lease, job.id); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	target := probeTarget{credential: keys[0], model: "retry", protocol: "openai_compatible", client: &catalog.RouteProbe{BaseURL: origin, Credential: "fixture", Client: &http.Client{Transport: panelTransport(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("fixture transport error")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":0}}`))}, nil
	})}}}
	run := func(ctx context.Context, batch []probeTarget) ([]probeObservation, error) {
		return s.runProbeRound(ctx, job, batch)
	}
	results, err := run(ctx, []probeTarget{target})
	if err != nil {
		t.Fatal(err)
	}
	if err := retryFailedProbes(ctx, results, 0, run); err != nil || results[0].statusCode != 200 {
		t.Fatalf("retried: %v %v", results, err)
	}
	var failed, passed int
	err = db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE status_code IS NULL AND error_code='network_error' AND input_tokens IS NULL),
	count(*) FILTER(WHERE status_code=200 AND error_code IS NULL AND input_tokens=7 AND output_tokens=0)
	FROM beichen_probe_usage WHERE job_id=$1`, job.id).Scan(&failed, &passed)
	if err != nil || failed != 1 || passed != 1 {
		t.Fatalf("failures=%d successes=%d err=%v", failed, passed, err)
	}
	// Overlapping reservations compete for the last slots of this same sweep.
	batch := make([]probeTarget, probeSweepLimit)
	for i := range batch {
		batch[i] = target
	}
	type reserved struct {
		n   int
		err error
	}
	done := make(chan reserved, 2)
	for range 2 {
		go func() {
			ids, err := s.reserveProbeAttempts(ctx, job, batch)
			done <- reserved{len(ids), err}
		}()
	}
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || a.n+b.n != probeSweepLimit-2 {
		t.Fatalf("reservations: %+v %+v", a, b)
	}
}

func probeRetryWorkerPostgres(t *testing.T, models []string) (context.Context, *sql.DB, *Service, uuid.UUID) {
	t.Helper()
	ctx, db, provider, _, keys := newActionsPostgres(t)
	manager, err := security.NewManager([]byte(strings.Repeat("j", 32)), []byte(strings.Repeat("a", 32)),
		[]byte(strings.Repeat("k", 32)), []byte(strings.Repeat("e", 32)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	key := keys[0]
	cipher, err := manager.EncryptCredential("fixture-probe-key")
	if err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, "UPDATE provider_credentials SET credential_ciphertext=$1 WHERE id=$2", cipher, key)
	entries := make([]catalog.ProviderEntry, 0, len(models))
	for _, model := range models {
		entries = append(entries, catalog.ProviderEntry{ID: model, SupportedProtocols: []string{"openai_compatible"}})
	}
	store := catalog.ProviderCatalogSyncer{DB: db}
	if _, err := store.UpsertCredentialEntries(ctx, provider, key, entries, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	return ctx, db, New(db, manager), provider
}

func queueProbeRetryTestJob(t *testing.T, ctx context.Context, s *Service, provider uuid.UUID) probeJob {
	t.Helper()
	if run, err := s.RequestProbes(ctx, provider); err != nil || run.State != "queued" {
		t.Fatalf("manual request = %+v, %v", run, err)
	}
	job, err := s.claimProbeJob(ctx, false)
	if err != nil || !job.force {
		t.Fatalf("manual job = %+v, %v", job, err)
	}
	return job
}

func TestProbeRetryDeadlineSurvivesObservationWriteFailurePostgres(t *testing.T) {
	ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{"fixture-delayed"})
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes ADD CONSTRAINT fixture_failed_write CHECK (status_code<>502)`)
	var calls atomic.Int32
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		header := http.Header{"Retry-After": []string{"900"}}
		return &http.Response{StatusCode: http.StatusBadGateway, Header: header, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	started := time.Now()
	job := queueProbeRetryTestJob(t, ctx, s, provider)
	s.runProbeJob(ctx, job)
	var status int
	var code string
	var retryAt, checkedAt time.Time
	if err := db.QueryRowContext(ctx, `SELECT status_code,error_code,retry_at,COALESCE(dispatched_at,checked_at) FROM beichen_probe_usage WHERE job_id=$1`, job.id).
		Scan(&status, &code, &retryAt, &checkedAt); err != nil || status != http.StatusBadGateway || code != "upstream_error" ||
		retryAt.Before(started.Add(14*time.Minute+59*time.Second)) || retryAt.After(time.Now().Add(15*time.Minute)) {
		t.Fatalf("attempt or retry deadline was lost after failing to write the observation: %d %q %s %v", status, code, retryAt, err)
	}
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || len(view.Results) != 0 || view.Run.State != "failed" ||
		view.Run.NextAttempt == nil || !view.Run.NextAttempt.Before(retryAt) || calls.Load() != 1 {
		t.Fatalf("the failed observation should leave a scheduled retry: %+v, %v, calls=%d", view, err, calls.Load())
	}
	execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes DROP CONSTRAINT fixture_failed_write`)
	s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
	view, err = s.LatestProbes(ctx, provider)
	if err != nil || calls.Load() != 1 || len(view.Results) != 1 || view.Results[0].StatusCode != status ||
		view.Run.NextAttempt == nil || !view.Run.NextAttempt.Equal(retryAt) || view.Run.Budget.Used != 1 {
		t.Fatalf("manual refresh must recover the real observation without another dispatch: %+v, %v, calls=%d", view, err, calls.Load())
	}
	if !view.Results[0].CheckedAt.Equal(checkedAt) {
		t.Fatalf("recovery should keep the original dispatch time: %+v", view.Results[0])
	}
	var detail struct {
		Deferred bool `json:"deferred"`
	}
	if err := json.Unmarshal(view.Results[0].Detail, &detail); err != nil || detail.Deferred {
		t.Fatalf("a dispatched recovery must not be marked as a local deferred check: %s, %v", view.Results[0].Detail, err)
	}
}

func TestProbeMixedBatchPreservesSuccessfulObservationPostgres(t *testing.T) {
	const passed, delayed = "a-passed", "b-delayed"
	ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{passed, delayed})
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes ADD CONSTRAINT fixture_failed_write CHECK (status_code<>502)`)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	var mu sync.Mutex
	calls := make(map[string]int)
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Model string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		mu.Lock()
		calls[payload.Model]++
		count := calls[payload.Model]
		mu.Unlock()
		if payload.Model == delayed && count == 1 {
			header := http.Header{"Retry-After": []string{deadline.Format(http.TimeFormat)}}
			return &http.Response{StatusCode: http.StatusBadGateway, Header: header, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"choices":[]}`))}, nil
	})
	job := queueProbeRetryTestJob(t, ctx, s, provider)
	s.runProbeJob(ctx, job)
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "failed" || view.Run.NextAttempt == nil || !view.Run.NextAttempt.Before(deadline) ||
		view.Run.Budget.Used != 2 || len(view.Results) != 1 || view.Results[0].Model != passed ||
		view.Results[0].StatusCode != http.StatusOK {
		t.Fatalf("the successful route should be committed while the failed observation waits: %+v, %v", view, err)
	}
	passedAt := view.Results[0].CheckedAt
	if _, err := s.claimProbeJob(ctx, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("worker resumed before the scheduled recovery: %v", err)
	}
	execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes DROP CONSTRAINT fixture_failed_write`)
	execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_usage SET retry_at=clock_timestamp()-interval '1 second'
WHERE job_id=$1 AND retry_at IS NOT NULL`, job.id)
	execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp()-interval '1 second'
WHERE provider_id=$1`, provider)
	resumed, err := s.claimProbeJob(ctx, false)
	if err != nil || resumed.id != job.id || !resumed.force || !resumed.startedAt.Equal(job.startedAt) {
		t.Fatalf("expected the original manual job to resume: %+v, %v", resumed, err)
	}
	s.runProbeJob(ctx, resumed)
	view, err = s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != 3 ||
		calls[passed] != 1 || calls[delayed] != 2 || len(view.Results) != 2 ||
		view.Results[0].Model != delayed || view.Results[0].StatusCode != http.StatusOK ||
		view.Results[1].Model != passed || !view.Results[1].CheckedAt.Equal(passedAt) {
		t.Fatalf("only the delayed route should dispatch again: %+v, %v, calls=%v", view, err, calls)
	}
}

func TestProbeObservationWriteFailureWithoutCooldownResumesPostgres(t *testing.T) {
	const failed, other, pending = "a-failed", "b-not-found", "e-pending"
	models := []string{failed, other, "c-passed", "d-passed", pending}
	ctx, db, s, provider := probeRetryWorkerPostgres(t, models)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes ADD CONSTRAINT fixture_failed_write CHECK (model<>'a-failed')`)
	var mu sync.Mutex
	calls := make(map[string]int)
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Model string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		mu.Lock()
		calls[payload.Model]++
		mu.Unlock()
		if payload.Model == failed || payload.Model == other {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"choices":[]}`))}, nil
	})
	job := queueProbeRetryTestJob(t, ctx, s, provider)
	beforeRun := time.Now()
	s.runProbeJob(ctx, job)
	afterRun := time.Now()
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "failed" || view.Run.ErrorCode == nil || *view.Run.ErrorCode != "incomplete" ||
		view.Run.NextAttempt == nil || view.Run.NextAttempt.Before(beforeRun.Add(probePollInterval-time.Millisecond)) ||
		view.Run.NextAttempt.After(afterRun.Add(probePollInterval+time.Millisecond)) ||
		view.Run.Budget.Used != len(models) || len(view.Results) != len(models)-1 || calls[pending] != 1 {
		t.Fatalf("a failed write without Retry-After should schedule a short retry and keep the other results: %+v, %v, calls=%v",
			view, err, calls)
	}
	var attemptedAt time.Time
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(dispatched_at,checked_at) FROM beichen_probe_usage WHERE job_id=$1 AND model=$2`,
		job.id, failed).Scan(&attemptedAt); err != nil {
		t.Fatal(err)
	}
	resume := func() {
		t.Helper()
		execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp()-interval '1 second'
WHERE provider_id=$1`, provider)
		resumed, err := s.claimProbeJob(ctx, false)
		if err != nil || resumed.id != job.id || !resumed.force || !resumed.startedAt.Equal(job.startedAt) {
			t.Fatalf("the remaining manual work should be claimable without another click: %+v, %v", resumed, err)
		}
		s.runProbeJob(ctx, resumed)
	}
	resume()
	view, err = s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "failed" || view.Run.NextAttempt == nil || view.Run.Budget.Used != len(models) ||
		calls[failed] != 1 || calls[pending] != 1 || len(view.Results) != len(models)-1 {
		t.Fatalf("a persistent write error must not repeat the 404 or stop unvisited routes: %+v, %v, calls=%v", view, err, calls)
	}
	execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes DROP CONSTRAINT fixture_failed_write`)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
SELECT provider_id,credential_id,model,protocol,200,0,checked_at-interval '1 microsecond',checked_at-interval '1 microsecond'
FROM beichen_probe_usage WHERE job_id=$1 AND model=$2`, job.id, failed)
	resume()
	view, err = s.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != len(models) ||
		calls[failed] != 1 || calls[other] != 1 || calls[pending] != 1 || len(view.Results) != len(models) {
		t.Fatalf("the terminal result should be restored without another dispatch: %+v, %v, calls=%v", view, err, calls)
	}
	for _, result := range view.Results {
		if result.Model == failed && (result.StatusCode != http.StatusNotFound || !result.CheckedAt.Equal(attemptedAt)) {
			t.Fatalf("recovery should update the stale observation with the original attempt: %+v", result)
		}
	}
}

func TestProbeRecoveryPreservesNewerObservationPostgres(t *testing.T) {
	const model = "fixture-terminal"
	ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{model})
	job := queueProbeRetryTestJob(t, ctx, s, provider)
	targets, _, err := s.listProbeTargets(ctx, job)
	if err != nil || len(targets) != 1 {
		t.Fatalf("expected one probe target: %v %v", targets, err)
	}
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,credential_revision,
  status_code,error_code,terminal_result)
VALUES (gen_random_uuid(),$1,$2,$3,'openai_compatible',$4,clock_timestamp(),$5,404,'endpoint_unsupported',
  '{"error_code":"endpoint_unsupported","duration_ms":7}')`, provider, targets[0].credential, model, job.id, targets[0].revision)
	if results, err := s.terminalProbeResults(ctx, job); err != nil || len(results) != 0 {
		t.Fatalf("an attempt without its original group context must not be restored: %+v, %v", results, err)
	}
	execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_usage SET evidence_since=$2,group_id=$3 WHERE job_id=$1`,
		job.id, targets[0].evidenceAt, targets[0].groupID)
	results, err := s.terminalProbeResults(ctx, job)
	if err != nil || len(results) != 1 || results[0].statusCode != http.StatusNotFound {
		t.Fatalf("terminal attempt with matching evidence was not recoverable: %+v, %v", results, err)
	}
	newerAt := results[0].checkedAt.Add(time.Microsecond)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
VALUES ($1,$2,$3,'openai_compatible',200,8,$4,$4)`, provider, results[0].target.credential, model, newerAt)
	for range 2 {
		if err := s.saveProbeBatch(ctx, job, results); err != nil {
			t.Fatal(err)
		}
	}
	view, err := s.LatestProbes(ctx, provider)
	if err != nil || view.Run.Budget.Used != 1 || len(view.Results) != 1 ||
		view.Results[0].StatusCode != http.StatusOK || view.Results[0].DurationMS != 8 ||
		!view.Results[0].CheckedAt.Equal(newerAt) {
		t.Fatalf("a repeated recovery must not overwrite newer evidence or consume budget: %+v, %v", view, err)
	}
}

func TestProbeRecoverySkipsChangedGroupEvidencePostgres(t *testing.T) {
	for _, tc := range []struct {
		name         string
		initialGroup int64
		groups       []int64
	}{
		{"group_changed", 11, []int64{12}},
		{"group_returned_to_same_id", 11, []int64{12, 11}},
		{"group_became_known", 0, []int64{12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const model = "fixture-group-route"
			ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{model})
			t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
			var key uuid.UUID
			if err := db.QueryRowContext(ctx, `SELECT credential_id FROM provider_model_catalog WHERE provider_id=$1`,
				provider).Scan(&key); err != nil {
				t.Fatal(err)
			}
			if tc.initialGroup != 0 {
				execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
VALUES($1,1,$2,clock_timestamp()-interval '1 hour')`, key, tc.initialGroup)
			}
			job := queueProbeRetryTestJob(t, ctx, s, provider)
			targets, _, err := s.listProbeTargets(ctx, job)
			if err != nil || len(targets) != 1 {
				t.Fatalf("expected one original probe target: %v %v", targets, err)
			}
			original := targets[0]
			for _, group := range tc.groups {
				execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
VALUES($1,1,$2,clock_timestamp())`, key, group)
			}
			execCatalogTestSQL(t, ctx, db, "UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1", key)
			var revision, currentEvidence time.Time
			var currentGroup int64
			if err := db.QueryRowContext(ctx, `SELECT e.revision,e.evidence_since,e.group_id
FROM (`+catalog.BeichenKeyEvidenceSQL+` WHERE c.id=$1) e`, key).Scan(&revision, &currentEvidence, &currentGroup); err != nil ||
				!revision.Equal(original.revision) || currentGroup != tc.groups[len(tc.groups)-1] ||
				currentEvidence.Equal(original.evidenceAt) != (tc.initialGroup == 0) {
				t.Fatalf("fixture did not change only the expected group evidence: group=%d evidence=%v revision=%v, %v",
					currentGroup, currentEvidence, revision, err)
			}

			// The group changed after selection but before the attempt was
			// reserved. A recent dispatch timestamp alone cannot identify it.
			s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
				return scanResponse(http.StatusForbidden, `{"error":{"reason":"GROUP_NOT_ALLOWED"}}`), nil
			})
			observations, err := s.runProbeRound(ctx, job, targets)
			if err != nil || len(observations) != 1 || observations[0].errorCode != "GROUP_NOT_ALLOWED" ||
				observations[0].checkedAt.Before(currentEvidence) {
				t.Fatalf("expected a terminal attempt selected under old group evidence: %+v, %v", observations, err)
			}
			var storedEvidence time.Time
			var storedGroup sql.NullInt64
			if err := db.QueryRowContext(ctx, "SELECT evidence_since,group_id FROM beichen_probe_usage WHERE job_id=$1",
				job.id).Scan(&storedEvidence, &storedGroup); err != nil ||
				!storedEvidence.Equal(original.evidenceAt) || storedGroup != original.groupID {
				t.Fatalf("attempt did not preserve the original scope: %s %v %v", storedEvidence, storedGroup, err)
			}
			if results, err := s.terminalProbeResults(ctx, job); err != nil || len(results) != 0 {
				t.Fatalf("old terminal result should not be recovered: %+v, %v", results, err)
			}
			execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_jobs SET lease_until=clock_timestamp()-interval '1 second'
WHERE provider_id=$1`, provider)
			resumed, err := s.claimProbeJob(ctx, false)
			if err != nil || resumed.id != job.id || !resumed.resumed {
				t.Fatalf("expected to resume the original job: %+v, %v", resumed, err)
			}
			s.probeClient.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
				return scanResponse(http.StatusOK, `{"choices":[]}`), nil
			})
			s.runProbeJob(ctx, resumed)
			view, err := s.LatestProbes(ctx, provider)
			if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != 2 ||
				len(view.Results) != 1 || view.Results[0].StatusCode != http.StatusOK {
				t.Fatalf("the updated group should get a fresh probe: %+v, %v", view, err)
			}
		})
	}
}

func TestProbeRecoveryAppliesGroupDenialPostgres(t *testing.T) {
	const denied, peer, group = "a-group-denied", "b-same-key", 11
	ctx, db, s, provider := probeRetryWorkerPostgres(t, []string{denied, peer})
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	var key uuid.UUID
	if err := db.QueryRowContext(ctx, `SELECT credential_id FROM provider_model_catalog
WHERE provider_id=$1 AND model_id=$2::citext`, provider, denied).Scan(&key); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
VALUES($1,1,$2,clock_timestamp()-interval '1 hour')`, key, group)
	isDenied := true
	s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Model string }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		if isDenied && payload.Model == denied {
			return scanResponse(http.StatusForbidden, `{"error":{"reason":"GROUP_NOT_ALLOWED"}}`), nil
		}
		return scanResponse(http.StatusOK, `{"choices":[]}`), nil
	})
	readAllowed := func() bool {
		t.Helper()
		var allowed bool
		if err := db.QueryRowContext(ctx, "SELECT "+catalog.BeichenGroupAllowsRouteSQL+
			" FROM ("+catalog.BeichenKeyEvidenceSQL+" WHERE c.id=$1) e", key).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		return allowed
	}
	verifyRecovery := func(wantUsed int) {
		t.Helper()
		execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes ADD CONSTRAINT fixture_failed_write CHECK (model<>'a-group-denied') NOT VALID`)
		job := queueProbeRetryTestJob(t, ctx, s, provider)
		s.runProbeJob(ctx, job)
		view, err := s.LatestProbes(ctx, provider)
		if err != nil || view.Run.State != "failed" || view.Run.Budget.Used != wantUsed || !readAllowed() {
			t.Fatalf("the failed write should defer the group verdict: %+v, %v", view, err)
		}
		execCatalogTestSQL(t, ctx, db, `ALTER TABLE upstream_probes DROP CONSTRAINT fixture_failed_write`)
		execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp()-interval '1 second'
WHERE provider_id=$1`, provider)
		resumed, err := s.claimProbeJob(ctx, false)
		if err != nil || resumed.id != job.id || !resumed.resumed {
			t.Fatalf("expected to resume the failed write: %+v, %v", resumed, err)
		}
		s.runProbeJob(ctx, resumed)
		view, err = s.LatestProbes(ctx, provider)
		if err != nil || view.Run.State != "completed" || view.Run.Budget.Used != wantUsed ||
			len(view.Results) != 2 || !readAllowed() {
			t.Fatalf("a restored route denial must leave its Key group ready: %+v, %v", view, err)
		}
	}
	verifyRecovery(2)
	var marked bool
	if err := db.QueryRowContext(ctx, `
SELECT (last_error::jsonb->>'group_id')::bigint=$2 AND last_error::jsonb->'probe_routes' ? $3
FROM maintenance_state WHERE name=$1`, "beichen_group_denial/"+key.String(), group, "openai_compatible/"+denied).
		Scan(&marked); err != nil || !marked {
		t.Fatalf("group denial should include the original group and route: %t, %v", marked, err)
	}
	isDenied = false
	verifyRecovery(4)
}

func TestProbeResumesWithNewSlotsAfterCooldownPostgres(t *testing.T) {
	for _, tc := range []struct {
		name       string
		extra      int
		dailyLimit string
		waitCode   string
	}{
		{"exact_limit_with_daily_pause", 0, "32", "budget_exhausted"},
		{"additional_targets_after_limit", 1, "50", "sweep_limit_reached"},
		{"rollover_needs_another_batch", probeSweepLimit, "100", "sweep_limit_reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models := make([]string, probeSweepLimit+tc.extra)
			for i := range models {
				models[i] = fmt.Sprintf("fixture-%02d", i+1)
			}
			ctx, db, s, provider := probeRetryWorkerPostgres(t, models)
			t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", tc.dailyLimit)
			delayed := models[probeSweepLimit-1]
			deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
			var mu sync.Mutex
			calls := make(map[string]int)
			s.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
				var payload struct{ Model string }
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				mu.Lock()
				calls[payload.Model]++
				count := calls[payload.Model]
				mu.Unlock()
				header := make(http.Header)
				status, body := http.StatusOK, `{"choices":[]}`
				if payload.Model == delayed && count == 1 {
					status, body = http.StatusServiceUnavailable, `{}`
					header.Set("Retry-After", deadline.Format(http.TimeFormat))
				}
				return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			readRun := func() ProbeRun {
				t.Helper()
				run, err := readProbeRun(ctx, db, provider)
				if err != nil {
					t.Fatal(err)
				}
				return run
			}
			job := queueProbeRetryTestJob(t, ctx, s, provider)
			s.runProbeJob(ctx, job)
			run := readRun()
			wantState := "queued"
			if tc.waitCode == "budget_exhausted" {
				wantState = "failed"
			}
			if run.State != wantState || run.ErrorCode == nil || *run.ErrorCode != tc.waitCode ||
				run.NextAttempt == nil || (wantState == "queued" && !run.NextAttempt.Before(deadline)) || run.Budget.Used != probeSweepLimit ||
				len(calls) != probeSweepLimit || calls[delayed] != 1 {
				t.Fatalf("the 32nd dispatch should queue unvisited routes or wait for the daily budget: %+v, calls=%v", run, calls)
			}
			if _, err := s.claimProbeJob(ctx, false); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("worker resumed before the deadline: %v", err)
			}
			execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_usage SET retry_at=clock_timestamp()-interval '1 second'
WHERE job_id=$1 AND retry_at IS NOT NULL`, job.id)
			expireJobWait := func() {
				t.Helper()
				execCatalogTestSQL(t, ctx, db, `UPDATE beichen_probe_jobs SET next_attempt=clock_timestamp()-interval '1 second'
WHERE provider_id=$1`, provider)
			}
			expireJobWait()
			resumed, err := s.claimProbeJob(ctx, false)
			if err != nil || resumed.id == job.id || !resumed.force || !resumed.startedAt.Equal(job.startedAt) {
				t.Fatalf("resumption should have new slots and retain progress: old=%+v new=%+v err=%v", job, resumed, err)
			}
			s.runProbeJob(ctx, resumed)
			switch tc.extra {
			case 0:
				run = readRun()
				if run.State != "failed" || run.ErrorCode == nil || *run.ErrorCode != "budget_exhausted" ||
					run.NextAttempt == nil || !run.Budget.Exhausted || calls[delayed] != 1 {
					t.Fatalf("new slots must still respect the daily budget: %+v, calls=%v", run, calls)
				}
				t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
				expireJobWait()
				resumed, err = s.claimProbeJob(ctx, false)
				if err != nil || !resumed.startedAt.Equal(job.startedAt) {
					t.Fatalf("daily pause lost pending work: %+v, %v", resumed, err)
				}
				s.runProbeJob(ctx, resumed)
			case probeSweepLimit:
				run = readRun()
				if run.State != "queued" || run.ErrorCode == nil || *run.ErrorCode != "sweep_limit_reached" ||
					run.NextAttempt == nil || run.Budget.Used != 2*probeSweepLimit {
					t.Fatalf("a continuation reaching its own limit should keep the remaining target queued: %+v", run)
				}
				expireJobWait()
				next, err := s.claimProbeJob(ctx, false)
				if err != nil || next.id == resumed.id || !next.startedAt.Equal(job.startedAt) {
					t.Fatalf("another continuation lost work: %+v, %v", next, err)
				}
				s.runProbeJob(ctx, next)
			}
			run = readRun()
			if run.State != "completed" || run.Budget.Used != len(models)+1 || calls[delayed] != 2 ||
				(tc.extra > 0 && calls[models[len(models)-1]] != 1) {
				t.Fatalf("only the deferred and unvisited models should resume: %+v, calls=%v", run, calls)
			}
		})
	}
}
