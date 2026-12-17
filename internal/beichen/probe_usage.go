package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
)

// reserveProbeAttempts persists a slot before dispatch. A worker that dies between
// reservation and recording the response leaves an identifiable unknown outcome.
// The transaction lock covers all providers; it is released before network I/O.
func (s *Service) reserveProbeAttempts(ctx context.Context, job probeJob, targets []probeTarget) ([]uuid.UUID, error) {
	ctx, cancel := context.WithTimeout(ctx, probeDBTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(660066, 1)"); err != nil {
		return nil, err
	}
	if err := renewProbeLease(ctx, tx, job); err != nil {
		return nil, err
	}
	var now time.Time
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp(), count(*) FROM beichen_probe_usage
WHERE job_id = $1 AND NOT (dispatched_at IS NULL AND status_code IS NULL AND error_code='credential_unreadable')`,
		job.id).Scan(&now, &used); err != nil {
		return nil, err
	}
	budget, err := readProbeBudget(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	count := min(len(targets), budget.Remaining, max(0, probeSweepLimit-used))
	ids := make([]uuid.UUID, count)
	for i, target := range targets[:count] {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		ids[i] = id
		var evidenceSince *time.Time
		if !target.evidenceAt.IsZero() {
			evidenceSince = &target.evidenceAt
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO beichen_probe_usage(id, provider_id, credential_id, model, protocol, job_id, checked_at, error_code,
  credential_revision, evidence_since, group_id, upstream_key_id, upstream_user_id)
SELECT $1,$2,$3,$4,$5,$6,$7,'outcome_unknown',$8,$9,$10,a.upstream_key_id,NULLIF(cp.upstream_user_id,0)
FROM (VALUES ($3::uuid)) k(id)
LEFT JOIN beichen_receipt_active_bindings a ON a.credential_id=k.id AND a.updated_at=$8
LEFT JOIN beichen_usage_checkpoints cp ON cp.credential_id=a.credential_id
  AND cp.upstream_key_id=a.upstream_key_id AND cp.revision=a.updated_at`, id, job.provider, target.credential, target.model,
			target.protocol, job.id, now, target.revision, evidenceSince, target.groupID); err != nil {
			return nil, err
		}
	}
	return ids, tx.Commit()
}

// Each retry enters here as a new attempt. Finishing a row is independent of the
// sweep lease, key revision and parent cancellation: those only govern availability.
func (s *Service) runProbeRound(ctx context.Context, job probeJob, targets []probeTarget) ([]probeObservation, error) {
	ids, err := s.reserveProbeAttempts(ctx, job, targets)
	if err != nil {
		return nil, err
	}
	results := make([]probeObservation, len(ids))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.beginProbeReceipt(ctx, id)
			result := observeTarget(ctx, targets[i])
			s.FinishProbeReceipt(ctx, id, result.responseID, 0, "")
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeDBTimeout)
			defer cancel()
			errs[i] = s.saveProbeAttempt(saveCtx, id, &result)
			if errs[i] == nil {
				results[i] = result
				if !result.observed {
					errs[i] = errors.New("探活尝试结果待确认")
				}
			}
		}()
	}
	wg.Wait()
	// The attempt ledger, including any Retry-After deadline, is committed
	// before taking the locks for updating the latest route observations.
	var observations []probeObservation
	for _, result := range results {
		if result.observed {
			observations = append(observations, result)
		}
	}
	usageErr := errors.Join(errs...)
	observationErr := s.saveProbeBatch(context.WithoutCancel(ctx), job, observations)
	return results, errors.Join(usageErr, observationErr)
}

func (s *Service) saveProbeAttempt(ctx context.Context, id uuid.UUID, result *probeObservation) error {
	usageError := result.errorCode
	input, output := result.usage.InputTokens, result.usage.OutputTokens
	cacheRead, cacheWrite := result.usage.CacheReadTokens, result.usage.CacheWriteTokens
	if result.usage.Reason != "" {
		usageError = result.usage.AccountingErrorCode()
		input, output, cacheRead, cacheWrite = nil, nil, nil, nil
	}
	var evidence any
	if len(result.usage.Evidence) != 0 {
		evidence = string(result.usage.Evidence)
	}
	var retryAt *time.Time
	if !result.retryAt.IsZero() {
		retryAt = &result.retryAt
	}
	var dispatchedAt *time.Time
	if !result.dispatchedAt.IsZero() {
		dispatchedAt = &result.dispatchedAt
	}
	terminal := result.observed || result.errorCode == "credential_unreadable"
	return s.db.QueryRowContext(ctx, `
UPDATE beichen_probe_usage SET status_code=NULLIF($2::integer,0), error_code=NULLIF($3,''),
  input_tokens=$4, output_tokens=$5, cache_read_tokens=$6, cache_write_tokens=$7,
  raw_usage=$8::jsonb,retry_at=$9,upstream_request_id=NULLIF($13,''),dispatched_at=$14,
  terminal_result=CASE WHEN $10::boolean THEN jsonb_build_object('error_code',$11::text,'duration_ms',$12::bigint) END
WHERE id=$1 RETURNING COALESCE(dispatched_at,checked_at)`, id, result.statusCode, usageError, input, output, cacheRead, cacheWrite, evidence, retryAt,
		terminal, result.errorCode, result.durationMS, result.upstreamRequestID, dispatchedAt).Scan(&result.checkedAt)
}

func (s *Service) terminalProbeResults(ctx context.Context, job probeJob) ([]probeObservation, error) {
	// Use the original start because a resumed sweep can have a fresh budget ID.
	// Only recover a terminal result when it is the route's newest attempt.
	// A newer unknown attempt leaves the route pending for the resumed sweep.
	rows, err := s.db.QueryContext(ctx, `
WITH attempts AS (
  SELECT DISTINCT ON (a.credential_id,a.model,a.protocol) a.*
  FROM beichen_probe_usage a
  JOIN provider_credentials c ON c.id=a.credential_id AND c.provider_id=a.provider_id
    AND c.updated_at=a.credential_revision AND c.status='active'
  JOIN providers p ON p.id=a.provider_id AND p.status='active' AND `+beichenProvider+`
  WHERE a.provider_id=$1 AND COALESCE(a.dispatched_at,a.checked_at)>=$2 AND a.job_id IS NOT NULL
  ORDER BY a.credential_id,a.model,a.protocol,COALESCE(a.dispatched_at,a.checked_at) DESC,a.id DESC
)
SELECT a.credential_id,a.credential_revision,a.evidence_since,a.group_id,a.model,a.protocol,
       COALESCE(a.status_code,0),COALESCE(a.dispatched_at,a.checked_at),a.retry_at,a.terminal_result
FROM attempts a
JOIN provider_model_catalog m ON m.provider_id=a.provider_id AND m.credential_id=a.credential_id
  AND m.model_id=a.model::citext AND m.model_id::text=a.model AND m.status='active'
JOIN LATERAL (`+catalog.BeichenKeyEvidenceSQL+` WHERE c.id=a.credential_id) e ON true
LEFT JOIN upstream_probes r ON r.provider_id=a.provider_id AND r.credential_id=a.credential_id
  AND r.model=a.model AND r.protocol=a.protocol
WHERE m.catalog_source IN `+catalog.BeichenKeyCatalogSourcesSQL+`
  AND m.last_seen_at>=e.evidence_since AND COALESCE(e.website_key_enabled,true) AND `+catalog.BeichenCatalogAuthReadySQL+`
  AND NOT COALESCE(jsonb_exists(e.catalog_missing,lower(btrim(m.model_id::text))),false)
  AND (COALESCE(cardinality(m.supported_protocols),0)=0 OR a.protocol=ANY(m.supported_protocols))
  AND a.evidence_since=e.evidence_since AND a.group_id IS NOT DISTINCT FROM e.group_id
  AND COALESCE(a.dispatched_at,a.checked_at)>=a.evidence_since
  AND (r.checked_at IS NULL OR r.checked_at<COALESCE(a.dispatched_at,a.checked_at))
  AND jsonb_typeof(a.terminal_result->'error_code')='string'
  AND NOT (a.dispatched_at IS NULL AND a.status_code IS NULL AND a.error_code='credential_unreadable')
ORDER BY a.credential_id,a.model,a.protocol`, job.provider, job.startedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []probeObservation
	for rows.Next() {
		var result probeObservation
		var retryAt sql.NullTime
		var terminal []byte
		target := &result.target
		if err := rows.Scan(&target.credential, &target.revision, &target.evidenceAt, &target.groupID,
			&target.model, &target.protocol, &result.statusCode, &result.checkedAt, &retryAt, &terminal); err != nil {
			return nil, err
		}
		if _, ok := catalog.TokenProbeEndpoint(target.protocol); !ok || !validModel(target.model) {
			continue
		}
		var verdict struct {
			ErrorCode  string `json:"error_code"`
			DurationMS int64  `json:"duration_ms"`
		}
		if err := json.Unmarshal(terminal, &verdict); err != nil || verdict.DurationMS < 0 {
			continue
		}
		result.errorCode, result.durationMS = verdict.ErrorCode, verdict.DurationMS
		result.retryAt = retryAt.Time
		result.observed = result.errorCode != "credential_unreadable"
		result.recovered = true
		results = append(results, result)
	}
	return results, rows.Err()
}

// ProbeTokenTotal sums reported counts only. Reported counts rows with an explicit
// counter (including zero); Tokens is nil when none were reported.
type ProbeTokenTotal struct {
	Tokens   *int64
	Reported int64
}

type ProbeUsageDay struct {
	Attempts                             int64
	Input, Output, CacheRead, CacheWrite ProbeTokenTotal
}

// ProbeUsageForDay reads the provider's independent bucket for a Shanghai calendar day.
// Input is the protocol-native input count and may already include cache hits.
func (s *Service) ProbeUsageForDay(ctx context.Context, providerID uuid.UUID, day string) (ProbeUsageDay, error) {
	start, err := dayStart(day)
	if err != nil {
		return ProbeUsageDay{}, err
	}
	if s.db == nil {
		return ProbeUsageDay{}, unavailable("北辰探活未配置", nil)
	}
	var result ProbeUsageDay
	err = s.db.QueryRowContext(ctx, `
SELECT count(*), sum(input_tokens), count(input_tokens), sum(output_tokens), count(output_tokens),
       sum(cache_read_tokens), count(cache_read_tokens), sum(cache_write_tokens), count(cache_write_tokens)
FROM beichen_probe_usage WHERE provider_id=$1 AND checked_at >= $2 AND checked_at < $3`,
		providerID, start, start.AddDate(0, 0, 1)).Scan(&result.Attempts, &result.Input.Tokens, &result.Input.Reported,
		&result.Output.Tokens, &result.Output.Reported, &result.CacheRead.Tokens, &result.CacheRead.Reported,
		&result.CacheWrite.Tokens, &result.CacheWrite.Reported)
	return result, err
}
