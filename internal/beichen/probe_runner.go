package beichen

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

const (
	probePollInterval      = 5 * time.Second
	probeParallelism       = 4
	probeDBTimeout         = 15 * time.Second
	probeAttemptTimeout    = 30 * time.Second
	defaultProbeDailyLimit = 500
	// Includes first attempts and retries, for both manual and automatic sweeps.
	probeSweepLimit     = 32
	probeFailureRetries = 2
	probeRetryDelay     = 2 * time.Second
)

// probeDailyLimit reads the cap on each call so a changed environment is
// picked up without rebuilding the service. Invalid values fall back to the
// default; config.Load still rejects them at server startup.
func probeDailyLimit() int {
	raw := strings.TrimSpace(os.Getenv("BEICHEN_PROBE_DAILY_LIMIT"))
	if raw == "" {
		return defaultProbeDailyLimit
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return defaultProbeDailyLimit
	}
	return n
}

func probeBudget(used, limit int, now time.Time) ProbeBudget {
	if limit < 1 {
		limit = defaultProbeDailyLimit
	}
	if used < 0 {
		used = 0
	}
	remaining := limit - used
	if remaining < 0 {
		remaining = 0
	}
	return ProbeBudget{
		Date: now.In(beijing).Format(dayLayout), Used: used, Limit: limit,
		Remaining: remaining, Exhausted: remaining == 0,
	}
}

type probeJob struct {
	provider, lease, id uuid.UUID
	startedAt           time.Time
	force               bool
	resumed             bool
}

type probeTarget struct {
	credential uuid.UUID
	revision   time.Time
	evidenceAt time.Time
	groupID    sql.NullInt64
	lastCheck  time.Time
	retryAt    time.Time
	model      string
	protocol   string
	registered string
	client     *catalog.RouteProbe
}

type probeObservation struct {
	usage             catalog.ProbeUsage
	target            probeTarget
	responseID        uuid.UUID
	statusCode        int
	errorCode         string
	durationMS        int64
	checkedAt         time.Time
	retryAt           time.Time
	dispatchedAt      time.Time
	upstreamRequestID string
	observed          bool
	recovered         bool
}

func (o probeObservation) passed() bool {
	return o.errorCode == "" && o.statusCode >= 200 && o.statusCode < 300
}

func (s *Service) RunProbes(ctx context.Context, automatic bool) {
	if s.db == nil || s.crypto == nil {
		return
	}
	ticker := time.NewTicker(probePollInterval)
	defer ticker.Stop()
	draining := lifecycle.Draining(ctx)
	for ctx.Err() == nil && draining.Err() == nil {
		claimCtx, cancel := context.WithTimeout(ctx, probeDBTimeout)
		job, err := s.claimProbeJob(claimCtx, automatic)
		cancel()
		switch {
		case err == nil:
			s.runProbeJob(ctx, job)
		case !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil:
			slog.Warn("北辰探活无法领取任务")
		}
		select {
		case <-ctx.Done():
			return
		case <-draining.Done():
			return
		case <-ticker.C:
		}
	}
}

// A waiting manual sweep retains its original request for resumption. Only
// a request newer than the start can override the job-level wait on claim.
const freshProbeRequestSQL = `(q.requested_at IS NOT NULL AND (q.started_at IS NULL OR q.requested_at>q.started_at))`

func (s *Service) claimProbeJob(ctx context.Context, automatic bool) (probeJob, error) {
	job := probeJob{lease: uuid.New()}
	// A due retry gets new reservation slots when the previous job ID used all
	// of its slots. The original start still identifies completed observations.
	err := s.db.QueryRowContext(ctx, `
WITH candidate AS (
  SELECT p.id FROM providers p LEFT JOIN beichen_probe_jobs q ON q.provider_id = p.id
  WHERE `+beichenProvider+` AND (q.lease_until IS NULL OR q.lease_until <= statement_timestamp())
    AND (`+freshProbeRequestSQL+` OR q.next_attempt IS NULL OR q.next_attempt<=statement_timestamp())
    AND (q.requested_at IS NOT NULL OR ($1 AND p.status = 'active' AND `+activeProbeCatalog+`
      AND (q.finished_at IS NULL OR q.next_attempt IS NOT NULL OR q.finished_at <= statement_timestamp() - interval '1 hour')))
  ORDER BY q.requested_at NULLS LAST, q.started_at NULLS FIRST, p.id
  LIMIT 1
)
INSERT INTO beichen_probe_jobs AS q(provider_id, started_at, lease_id, lease_until)
SELECT id, statement_timestamp(), $2, clock_timestamp() + interval '60 seconds' FROM candidate
ON CONFLICT (provider_id) DO UPDATE
SET started_at = CASE WHEN q.finished_at IS NULL AND q.started_at IS NOT NULL AND NOT `+freshProbeRequestSQL+`
                      THEN q.started_at ELSE GREATEST(EXCLUDED.started_at,q.requested_at) END,
    job_id = CASE WHEN q.finished_at IS NULL AND q.started_at IS NOT NULL AND NOT `+freshProbeRequestSQL+`
                    AND (SELECT count(*) FROM beichen_probe_usage a WHERE a.job_id=q.job_id) < $3
                  THEN q.job_id ELSE EXCLUDED.job_id END,
    finished_at = NULL, last_error = NULL, next_attempt = NULL, lease_id = EXCLUDED.lease_id, lease_until = EXCLUDED.lease_until
WHERE (q.lease_until IS NULL OR q.lease_until <= clock_timestamp())
  AND (`+freshProbeRequestSQL+` OR q.next_attempt IS NULL OR q.next_attempt<=clock_timestamp())
  AND (q.requested_at IS NOT NULL OR ($1 AND
    (q.finished_at IS NULL OR q.next_attempt IS NOT NULL OR q.finished_at <= clock_timestamp() - interval '1 hour')))
RETURNING provider_id, started_at, job_id, COALESCE(requested_at <= started_at, false),
          started_at < statement_timestamp()`, automatic, job.lease, probeSweepLimit).
		Scan(&job.provider, &job.startedAt, &job.id, &job.force, &job.resumed)
	return job, err
}

func (s *Service) runProbeJob(ctx context.Context, job probeJob) {
	code, err := s.executeProbeJob(ctx, job)
	if err != nil && code == "" {
		code = "incomplete"
	}
	var retryAt *time.Time
	if err != nil {
		at := catalog.BeichenRetryAt(err)
		if at.IsZero() {
			at = time.Now().Add(probePollInterval)
		}
		retryAt = &at
	}
	resume := ctx.Err() != nil || retryAt != nil
	// An interrupted sweep keeps its starting time and manual request so a
	// replacement worker can resume and skip the results already saved.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeDBTimeout)
	defer cancel()
	_, finishErr := s.db.ExecContext(finishCtx, `
UPDATE beichen_probe_jobs
SET requested_at = CASE WHEN $4 OR NOT $5 THEN requested_at END,
    finished_at = CASE WHEN NOT $4 THEN clock_timestamp() END,
    last_error = CASE WHEN $6::timestamptz IS NOT NULL OR NOT $4 THEN NULLIF($3, '') END,
    next_attempt=$6, lease_id = NULL, lease_until = NULL
WHERE provider_id = $1 AND lease_id = $2`, job.provider, job.lease, code, resume, job.force, retryAt)
	if finishErr != nil || (code == "incomplete" && ctx.Err() == nil) {
		slog.Warn("北辰探活任务未完成")
	}
}

func (s *Service) executeProbeJob(ctx context.Context, job probeJob) (string, error) {
	var terminalResults []probeObservation
	var recoveryErr error
	if job.resumed {
		recoveryCtx, cancel := context.WithTimeout(ctx, probeDBTimeout)
		results, err := s.terminalProbeResults(recoveryCtx, job)
		cancel()
		if err != nil {
			return "", err
		}
		terminalResults = results
		recoveryErr = s.saveProbeBatch(ctx, job, terminalResults)
	}
	listCtx, cancel := context.WithTimeout(ctx, probeDBTimeout)
	targets, hasTargets, err := s.listProbeTargets(listCtx, job)
	cancel()
	if err != nil {
		return "", err
	}
	if !hasTargets {
		return "no_token_protocols", nil
	}
	if recoveryErr != nil {
		// A route whose terminal result still cannot be written only needs
		// another database write. Other pending routes can still be dispatched.
		type routeKey struct {
			credential      uuid.UUID
			model, protocol string
		}
		terminalRoutes := make(map[routeKey]probeTarget, len(terminalResults))
		for _, result := range terminalResults {
			target := result.target
			terminalRoutes[routeKey{target.credential, target.model, target.protocol}] = target
		}
		targets = slices.DeleteFunc(targets, func(target probeTarget) bool {
			terminal, ok := terminalRoutes[routeKey{target.credential, target.model, target.protocol}]
			return ok && terminal.revision.Equal(target.revision) && terminal.evidenceAt.Equal(target.evidenceAt) &&
				terminal.groupID == target.groupID
		})
	}
	var deferred time.Time
	rememberDelay := func(at time.Time) {
		if !at.IsZero() && (deferred.IsZero() || at.Before(deferred)) {
			deferred = at
		}
	}
	var localResults []probeObservation
	now := time.Now()
	targets = slices.DeleteFunc(targets, func(target probeTarget) bool {
		switch {
		case target.retryAt.After(now):
			rememberDelay(target.retryAt)
			return true
		case target.client == nil:
			localResults = append(localResults, probeObservation{target: target, errorCode: "credential_unreadable", checkedAt: now})
			return true
		default:
			return false
		}
	})
	saveErr := errors.Join(recoveryErr, s.saveProbeBatch(ctx, job, localResults))
	runRound := func(ctx context.Context, batch []probeTarget) ([]probeObservation, error) {
		results, err := s.runProbeRound(ctx, job, batch)
		for _, result := range results {
			rememberDelay(result.retryAt)
		}
		return results, err
	}
	var retryable []probeObservation
	for len(targets) > 0 {
		n := min(len(targets), probeParallelism)
		observations, err := runRound(ctx, targets[:n])
		saveErr = errors.Join(saveErr, err)
		for _, result := range observations {
			if result.observed && result.retryAt.IsZero() && probeFailureRetryable(result) {
				retryable = append(retryable, result)
			}
		}
		targets = targets[len(observations):]
		if len(observations) < n || ctx.Err() != nil {
			break
		}
	}
	if saveErr != nil {
		return "", saveErr
	}
	// First observations get the available slots before optional transient retries.
	if len(targets) == 0 {
		retrySlotsExhausted := false
		for len(retryable) > 0 && !retrySlotsExhausted {
			n := min(len(retryable), probeParallelism)
			err := retryFailedProbes(ctx, retryable[:n], probeRetryDelay, func(ctx context.Context, batch []probeTarget) ([]probeObservation, error) {
				results, err := runRound(ctx, batch)
				retrySlotsExhausted = len(results) < len(batch)
				return results, err
			})
			if err != nil {
				return "", err
			}
			retryable = retryable[n:]
		}
	}
	if len(targets) > 0 || !deferred.IsZero() {
		now := time.Now().In(beijing)
		budget, err := readProbeBudget(ctx, s.db, now)
		if err != nil {
			return "", err
		}
		if budget.Exhausted {
			tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, beijing)
			return "budget_exhausted", catalog.WithRetryDeadline(errors.New("当日探活额度已用完"), tomorrow)
		}
		if len(targets) > 0 {
			rememberDelay(now.Add(probePollInterval))
			return "sweep_limit_reached", catalog.WithRetryDeadline(errors.New("本轮探活次数已达上限"), deferred)
		}
		return "retry_after", catalog.WithRetryDeadline(errors.New("北辰已要求稍后探活"), deferred)
	}
	return "", nil
}

// retryFailedProbes gives transient failures another chance once the sweep
// has visited its other eligible routes.
func retryFailedProbes(ctx context.Context, observations []probeObservation, delay time.Duration,
	runRound func(context.Context, []probeTarget) ([]probeObservation, error)) error {
	for attempt := 0; attempt < probeFailureRetries; attempt++ {
		pending := make([]int, 0, len(observations))
		for i := range observations {
			observation := observations[i]
			if observation.retryAt.IsZero() && probeFailureRetryable(observation) {
				pending = append(pending, i)
			}
		}
		if len(pending) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay * time.Duration(attempt+1)):
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		targets := make([]probeTarget, len(pending))
		for i, index := range pending {
			targets[i] = observations[index].target
		}
		retried, err := runRound(ctx, targets)
		if err != nil {
			return err
		}
		for i, result := range retried {
			observations[pending[i]] = result
		}
		if len(retried) < len(targets) {
			break
		}
	}
	return nil
}

// probeFailureRetryable reports failures that can heal on their own.
func probeFailureRetryable(observation probeObservation) bool {
	switch classifiedProbeFailure(observation.statusCode, observation.errorCode) {
	case "network_error", "timeout", "rate_limited", "upstream_error":
		return true
	}
	return false
}

func classifiedProbeFailure(status int, code string) string {
	if code == "GROUP_NOT_ALLOWED" || code == "credential_unreadable" {
		return code
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "credential_invalid"
	case status == http.StatusNotFound:
		return "endpoint_unsupported"
	case status == http.StatusRequestTimeout:
		return "timeout"
	case status == http.StatusTooManyRequests:
		return "rate_limited"
	case status == http.StatusPaymentRequired:
		return "payment_required"
	case status >= 500 && status <= 599:
		return "upstream_error"
	case status >= 300:
		return "http_" + strconv.Itoa(status)
	default:
		return code
	}
}

func (s *Service) listProbeTargets(ctx context.Context, job probeJob) ([]probeTarget, bool, error) {
	// A resumed request skips terminal observations since its original start,
	// even if a new job ID is needed for reservations. Automatic sweeps also
	// skip recent results. A teacher can recheck prior payment/auth failures
	// after a top-up. Catalog authorization still requires a positive scan.
	rows, err := s.db.QueryContext(ctx, `
SELECT c.id, c.updated_at, e.evidence_since, e.group_id, c.credential_ciphertext, m.model_id::text, m.raw_entry, to_json(m.supported_protocols),
       prior.done, prior.checks, retry.delays
FROM providers p JOIN provider_credentials c ON c.provider_id = p.id
JOIN provider_model_catalog m ON m.provider_id = p.id AND m.credential_id = c.id
JOIN LATERAL (`+catalog.BeichenKeyEvidenceSQL+` WHERE c.id=m.credential_id) e ON true
CROSS JOIN LATERAL (
  SELECT COALESCE(json_agg(r.protocol) FILTER (WHERE `+catalog.BeichenCurrentProbeSQL+`
    AND r.detail->>'retry_at' IS NULL
    AND (r.detail->'gateway_rejected' IS DISTINCT FROM 'true'::jsonb OR EXISTS (
      SELECT 1 FROM beichen_probe_usage a
      WHERE a.provider_id=r.provider_id AND a.credential_id=r.credential_id
        AND a.model=r.model AND a.protocol=r.protocol AND a.job_id IS NOT NULL
        AND COALESCE(a.dispatched_at,a.checked_at)>=$2::timestamptz
        AND a.credential_revision=e.revision AND a.evidence_since=e.evidence_since
        AND a.group_id IS NOT DISTINCT FROM e.group_id
        AND COALESCE(a.dispatched_at,a.checked_at)>=e.evidence_since
        AND a.status_code IS NOT NULL AND a.terminal_result IS NOT NULL
    ))
    AND (r.checked_at >= $2::timestamptz OR (NOT $3::boolean AND r.checked_at > statement_timestamp() -
      CASE WHEN r.status_code BETWEEN 200 AND 299 AND r.error_code IS NULL THEN interval '6 hours' ELSE interval '1 hour' END))), '[]') AS done,
    COALESCE(json_object_agg(r.protocol, r.checked_at) FILTER (WHERE `+catalog.BeichenCurrentProbeSQL+`), '{}') AS checks
  FROM upstream_probes r
  WHERE r.provider_id = p.id AND r.credential_id = c.id AND r.model = m.model_id::text
) prior
CROSS JOIN LATERAL (
  SELECT COALESCE(json_object_agg(wait.protocol,wait.retry_at), '{}') AS delays
  FROM (
    SELECT DISTINCT ON (a.protocol) a.protocol,a.retry_at
    FROM beichen_probe_usage a
    WHERE a.provider_id=p.id AND a.credential_id=c.id AND a.credential_revision=c.updated_at
      AND a.model=m.model_id::text AND a.checked_at>=e.evidence_since
      AND (a.evidence_since IS NULL OR (a.evidence_since=e.evidence_since AND a.group_id IS NOT DISTINCT FROM e.group_id))
      AND a.retry_at>statement_timestamp() AND a.status_code IS NOT NULL
      AND NOT ($3::boolean AND a.status_code IN (401,402,403) AND a.checked_at<$2::timestamptz)
    ORDER BY a.protocol, a.retry_at DESC, a.checked_at DESC
  ) wait
) retry
WHERE p.id = $1 AND `+beichenProvider+` AND p.status = 'active' AND c.status = 'active' AND m.status = 'active'
  AND m.catalog_source IN `+catalog.BeichenKeyCatalogSourcesSQL+`
  AND m.last_seen_at >= e.evidence_since AND COALESCE(e.website_key_enabled,true)
  AND NOT COALESCE(jsonb_exists(e.catalog_missing,lower(btrim(m.model_id::text))),false)
  AND `+catalog.BeichenCatalogAuthReadySQL+`
ORDER BY c.id, m.model_id`, job.provider, job.startedAt, job.force)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var targets []probeTarget
	var currentKey uuid.UUID
	var client *catalog.RouteProbe
	hasTargets := false
	for rows.Next() {
		var target probeTarget
		var ciphertext, raw, protocols, done, priorChecks, retryDelays []byte
		if err := rows.Scan(&target.credential, &target.revision, &target.evidenceAt, &target.groupID,
			&ciphertext, &target.model, &raw, &protocols, &done, &priorChecks, &retryDelays); err != nil {
			return nil, false, err
		}
		entry, err := probeCatalogEntry(target.model, raw, protocols)
		if err != nil || !validModel(target.model) {
			continue
		}
		if currentKey != target.credential {
			currentKey = target.credential
			client = nil
			key, err := s.crypto.DecryptCredential(ciphertext)
			key = strings.TrimSpace(key)
			if err == nil && key != "" && len(key) <= 4096 && !strings.ContainsAny(key, "\r\n") {
				client = &catalog.RouteProbe{BaseURL: origin, Credential: key, Client: s.probeClient}
			}
		}
		var checked []string
		if err := json.Unmarshal(done, &checked); err != nil {
			return nil, false, err
		}
		var lastChecks map[string]time.Time
		if err := json.Unmarshal(priorChecks, &lastChecks); err != nil {
			return nil, false, err
		}
		var delays map[string]time.Time
		if err := json.Unmarshal(retryDelays, &delays); err != nil {
			return nil, false, err
		}
		target.client = client
		registered := catalog.RegisteredProtocols(entry)
		if len(entry.SupportedProtocols) == 0 {
			encoded, err := json.Marshal(registered)
			if err != nil {
				return nil, false, err
			}
			target.registered = string(encoded)
		}
		for _, protocol := range registered {
			if _, ok := catalog.TokenProbeEndpoint(protocol); !ok {
				continue
			}
			hasTargets = true
			if !slices.Contains(checked, protocol) {
				target.protocol = protocol
				target.lastCheck = lastChecks[protocol]
				target.retryAt = delays[protocol]
				targets = append(targets, target)
			}
		}
	}
	// New and oldest observations get first access to a limited sweep.
	slices.SortStableFunc(targets, func(a, b probeTarget) int { return a.lastCheck.Compare(b.lastCheck) })
	return targets, hasTargets, rows.Err()
}

// A Key may return an empty optional array. Try model defaults only for
// probing. Publication and billing still require a real protocol observation.
func probeCatalogEntry(model string, raw, protocols []byte) (catalog.ProviderEntry, error) {
	entry, err := storedCatalogEntry(model, raw, protocols)
	if err == nil && len(entry.SupportedProtocols) == 0 {
		if values, ok := entry.Raw["supported_protocols"].([]any); ok && len(values) == 0 {
			delete(entry.Raw, "supported_protocols")
			entry.SupportedProtocols = catalog.RegisteredProtocols(entry)
		}
	}
	return entry, err
}

func storedCatalogEntry(model string, raw, protocols []byte) (catalog.ProviderEntry, error) {
	entry := catalog.ProviderEntry{ID: model}
	if len(protocols) == 0 {
		protocols = []byte("null")
	}
	err := json.Unmarshal(protocols, &entry.SupportedProtocols)
	if err == nil && len(entry.SupportedProtocols) == 0 {
		// Some historical entries have no usable metadata. RegisteredProtocols
		// can still infer a protocol from the model ID.
		if json.Unmarshal(raw, &entry.Raw) != nil {
			entry.Raw = nil
		}
	}
	return entry, err
}

func observeTarget(ctx context.Context, target probeTarget) probeObservation {
	result := probeObservation{target: target}
	if target.client == nil {
		result.errorCode = "credential_unreadable"
		return result
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, probeAttemptTimeout)
	defer cancel()
	probe := *target.client
	client := probe.Client
	if client == nil {
		client = catalog.NewRouteProbe(probe.BaseURL, probe.Credential).Client
	}
	singleRequest := *client
	transport := singleRequest.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	capture := &probeResponseCapture{transport: transport}
	singleRequest.Transport = capture
	probe.Client = &singleRequest
	step, err := probe.ProbeTokenStep(ctx, target.model, target.protocol)
	if err != nil {
		result.errorCode = "outcome_unknown"
		return result
	}
	result.usage = step.Usage
	result.responseID = step.ResponseID
	result.retryAt = capture.retryAt
	result.dispatchedAt = capture.dispatchedAt
	result.upstreamRequestID = capture.upstreamRequestID
	result.statusCode, result.durationMS = step.HTTPStatus, step.DurationMS
	result.errorCode = classifiedProbeFailure(step.HTTPStatus, step.FailureCode)
	if capture.groupDenied && step.HTTPStatus == http.StatusForbidden {
		result.errorCode = "GROUP_NOT_ALLOWED"
	}
	result.observed = capture.dispatched && (parent.Err() == nil || result.passed() || step.HTTPStatus >= 300)
	if !result.observed {
		result.errorCode = "outcome_unknown"
	}
	return result
}

type probeResponseCapture struct {
	transport         http.RoundTripper
	groupDenied       bool
	dispatched        bool
	dispatchedAt      time.Time
	retryAt           time.Time
	upstreamRequestID string
}

func (c *probeResponseCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	c.dispatched = req.Context().Err() == nil
	if c.dispatched {
		c.dispatchedAt = time.Now()
	}
	resp, err := c.transport.RoundTrip(req)
	if err != nil || resp == nil || req.URL.Scheme != "https" || req.URL.Host != "api.beichenapi.com" {
		return resp, err
	}
	c.upstreamRequestID = probeUpstreamRequestID(resp.Header)
	switch classifiedProbeFailure(resp.StatusCode, "") {
	case "payment_required", "timeout", "rate_limited", "upstream_error":
		now := time.Now()
		if at := catalog.RetryAfter(resp.Header.Get("Retry-After"), now); at.After(now) {
			c.retryAt = at
		}
	}
	if resp.StatusCode != http.StatusForbidden || resp.Body == nil {
		return resp, err
	}
	body := resp.Body
	var prefix bytes.Buffer
	c.groupDenied = catalog.BeichenGroupDenied(io.TeeReader(body, &prefix))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&prefix, body), body}
	return resp, nil
}

// The archive identifies this Beichen response as client:<canonical UUID>.
// Duplicate header values or other identifiers leave the association unknown.
func probeUpstreamRequestID(header http.Header) string {
	var values []string
	for key, found := range header {
		if strings.EqualFold(key, "X-Client-Request-ID") {
			values = append(values, found...)
		}
	}
	if len(values) != 1 || len(values[0]) != 36 {
		return ""
	}
	id, err := uuid.Parse(values[0])
	if err != nil || id == uuid.Nil || id.String() != values[0] {
		return ""
	}
	return "client:" + id.String()
}

func renewProbeLease(ctx context.Context, db rowQueryer, job probeJob) error {
	var owner uuid.UUID
	return db.QueryRowContext(ctx, `
UPDATE beichen_probe_jobs SET lease_until = clock_timestamp() + interval '60 seconds'
WHERE provider_id = $1 AND lease_id = $2 AND lease_until > clock_timestamp()
RETURNING provider_id`, job.provider, job.lease).Scan(&owner)
}

// Commit each route independently, since a resumed job uses those commits to
// skip completed observations. Continue saving the other routes after a failure.
func (s *Service) saveProbeBatch(ctx context.Context, job probeJob, observations []probeObservation) error {
	var failures []error
	for _, result := range observations {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		var err error
		if !result.observed && result.errorCode == "credential_unreadable" {
			err = s.saveProbeLocalFailure(ctx, job, result)
		} else {
			err = s.saveProbeResult(ctx, job, result)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// A local Key read failure is a durable diagnostic, not an upstream
// observation. It does not consume the shared dispatch budget or move the
// last real probe timestamp.
func (s *Service) saveProbeLocalFailure(ctx context.Context, job probeJob, result probeObservation) error {
	ctx, cancel := context.WithTimeout(ctx, probeDBTimeout)
	defer cancel()
	checkedAt := result.checkedAt
	if checkedAt.IsZero() {
		checkedAt = time.Now()
	}
	var evidence any
	if !result.target.evidenceAt.IsZero() {
		evidence = result.target.evidenceAt
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,
  status_code,error_code,terminal_result,credential_revision,evidence_since,group_id)
VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,NULL,'credential_unreadable',
  jsonb_build_object('error_code','credential_unreadable','duration_ms',0),$7,$8,$9)`,
		job.provider, result.target.credential, result.target.model, result.target.protocol, job.id,
		checkedAt, result.target.revision, evidence, result.target.groupID)
	return err
}

func (s *Service) saveProbeResult(ctx context.Context, job probeJob, result probeObservation) error {
	if !result.observed {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeDBTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := catalog.LockBeichenRouteEvidence(ctx, tx, job.provider); err != nil {
		return err
	}
	if err := renewProbeLease(ctx, tx, job); err != nil {
		return err
	}
	target := result.target
	var key uuid.UUID
	// Check the current evidence boundary after locking the Key row. A Key
	// update and a website group change both serialize on this row.
	err = tx.QueryRowContext(ctx, `
SELECT c.id FROM provider_credentials c JOIN providers p ON p.id = c.provider_id
WHERE p.id = $1 AND `+beichenProvider+` AND p.status = 'active' AND c.id = $2 AND c.status = 'active' AND c.updated_at = $3
  AND EXISTS (SELECT 1 FROM provider_model_catalog m
    WHERE m.provider_id=p.id AND m.credential_id=c.id AND m.model_id::text=$4
      AND m.status='active' AND m.catalog_source IN `+catalog.BeichenKeyCatalogSourcesSQL+` AND m.last_seen_at>=c.updated_at)
FOR SHARE OF p FOR NO KEY UPDATE OF c`, job.provider, target.credential, target.revision, target.model).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	var evidenceAt time.Time
	var groupID sql.NullInt64
	var enabled bool
	if err := tx.QueryRowContext(ctx, `
SELECT e.evidence_since,e.group_id,COALESCE(e.website_key_enabled,true) FROM (`+catalog.BeichenKeyEvidenceSQL+` WHERE c.id=$1) e`,
		key).Scan(&evidenceAt, &groupID, &enabled); err != nil {
		return err
	}
	expected := target.evidenceAt
	if expected.IsZero() {
		expected = target.revision
	}
	if !enabled || !evidenceAt.Equal(expected) || groupID != target.groupID ||
		!result.checkedAt.IsZero() && result.checkedAt.Before(evidenceAt) {
		return tx.Commit()
	}
	var checkedAt, retryAt *time.Time
	if !result.checkedAt.IsZero() {
		checkedAt = &result.checkedAt
	}
	if !result.retryAt.IsZero() {
		retryAt = &result.retryAt
	}
	storedCode := result.errorCode
	if result.statusCode >= 300 {
		// The legacy column has a closed set of codes. Keep the specific
		// attribution in the probe detail without a schema change.
		storedCode = "http_error"
	}
	var saved bool
	if err := tx.QueryRowContext(ctx, `
WITH saved AS (
  INSERT INTO upstream_probes(provider_id, credential_id, model, protocol, status_code, error_code, duration_ms, checked_at, detail, last_passed_at)
  SELECT $1, $2, m.model_id::text, $4, $5, NULLIF($6, ''), $7, COALESCE($11::timestamptz,statement_timestamp()),
    jsonb_strip_nulls(jsonb_build_object('max_output_tokens',1,'failure_code',NULLIF($10::text,$6::text),
      'retry_at',$12::timestamptz,'local',CASE WHEN $11::timestamptz IS NULL THEN true END,
      'probe_auth_rejected',CASE WHEN $5 IN (401,403) THEN true END)),
    CASE WHEN NULLIF($6, '') IS NULL AND $5 BETWEEN 200 AND 299 THEN COALESCE($11::timestamptz,statement_timestamp())
      ELSE (
        SELECT a.checked_at FROM beichen_probe_usage a
        WHERE a.provider_id=$1 AND a.credential_id=$2 AND a.model=m.model_id::text AND a.protocol=$4
          AND a.credential_revision=$14 AND a.evidence_since=$9 AND a.group_id IS NOT DISTINCT FROM $15::bigint
          AND a.checked_at >= $9 AND a.checked_at < COALESCE($11::timestamptz,statement_timestamp())
          AND a.status_code BETWEEN 200 AND 299 AND a.terminal_result->>'error_code'=''
          AND a.job_id IS NOT NULL AND a.error_code IS DISTINCT FROM 'outcome_unknown'
        ORDER BY a.checked_at DESC LIMIT 1
      ) END
  FROM provider_model_catalog m
  WHERE m.provider_id = $1 AND m.credential_id = $2 AND m.model_id = $3::citext
    AND m.model_id::text = $3::text AND m.status = 'active' AND m.catalog_source IN `+catalog.BeichenKeyCatalogSourcesSQL+`
  ON CONFLICT (provider_id, credential_id, model, protocol) DO UPDATE SET status_code = EXCLUDED.status_code,
    error_code = EXCLUDED.error_code, duration_ms = EXCLUDED.duration_ms, checked_at = EXCLUDED.checked_at,
    detail = CASE WHEN NULLIF($6,'') IS NULL AND $5 BETWEEN 200 AND 299 THEN EXCLUDED.detail
      ELSE EXCLUDED.detail || jsonb_strip_nulls(jsonb_build_object('gateway_rejected',
        CASE WHEN upstream_probes.checked_at>=$9::timestamptz
          AND upstream_probes.detail->'gateway_rejected'='true'::jsonb THEN true END,
        'probe_auth_rejected',CASE WHEN $5 IN (401,403) OR (
          upstream_probes.checked_at>=$9::timestamptz AND (upstream_probes.status_code IN (401,403)
            OR upstream_probes.detail->'probe_auth_rejected'='true'::jsonb)) THEN true END)) END,
    last_passed_at = GREATEST(EXCLUDED.last_passed_at,
      CASE WHEN upstream_probes.last_passed_at BETWEEN $9::timestamptz AND EXCLUDED.checked_at THEN upstream_probes.last_passed_at
           WHEN upstream_probes.checked_at >= $9::timestamptz AND upstream_probes.error_code IS NULL
             AND upstream_probes.status_code BETWEEN 200 AND 299 THEN upstream_probes.checked_at END)
  WHERE upstream_probes.checked_at < EXCLUDED.checked_at
  RETURNING error_code
), protocols AS (
UPDATE provider_model_catalog m SET supported_protocols = CASE
  WHEN COALESCE(cardinality(m.supported_protocols),0) = 0 AND $8::text <> ''
    THEN ARRAY(SELECT jsonb_array_elements_text(NULLIF($8::text, '')::jsonb))
  ELSE array_append(m.supported_protocols, $4) END
WHERE m.provider_id = $1 AND m.credential_id = $2 AND m.model_id = $3::citext
  AND NOT $13::boolean AND NOT COALESCE($4 = ANY(m.supported_protocols),false)
  AND EXISTS (SELECT 1 FROM saved WHERE error_code IS NULL)
)
SELECT EXISTS (SELECT 1 FROM saved)`,
		job.provider, key, target.model, target.protocol, result.statusCode, storedCode, result.durationMS,
		target.registered, evidenceAt, result.errorCode, checkedAt, retryAt, result.recovered,
		target.revision, target.groupID).Scan(&saved); err != nil {
		return err
	}
	denied := result.errorCode == "GROUP_NOT_ALLOWED"
	if saved && (denied || result.passed()) {
		if err := catalog.SaveBeichenProbeGroupDenial(ctx, tx, key, target.revision, target.model, target.protocol, denied); err != nil {
			return err
		}
	}
	return tx.Commit()
}
