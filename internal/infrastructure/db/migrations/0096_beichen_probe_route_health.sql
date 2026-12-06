ALTER TABLE beichen_probe_usage
  ADD COLUMN upstream_request_id text,
  ADD COLUMN upstream_key_id bigint,
  ADD COLUMN upstream_user_id bigint,
  ADD COLUMN dispatched_at timestamptz;

-- The query indexes are maintained outside this migration transaction. On a
-- populated database, run these statements separately so writes are not
-- blocked while each index finishes:
--
-- CREATE INDEX CONCURRENTLY IF NOT EXISTS beichen_probe_usage_route_observations
--   ON beichen_probe_usage (provider_id, credential_id, model, protocol,
--     credential_revision, evidence_since, dispatched_at)
--   WHERE terminal_result IS NOT NULL OR (retry_at IS NOT NULL AND status_code >= 300);
--
-- CREATE INDEX CONCURRENTLY IF NOT EXISTS beichen_probe_usage_upstream_request
--   ON beichen_probe_usage (provider_id, upstream_key_id, upstream_request_id)
--   WHERE upstream_key_id IS NOT NULL AND upstream_request_id IS NOT NULL;
--
-- A failed concurrent build leaves an invalid index. Check pg_index.indisvalid,
-- DROP INDEX CONCURRENTLY the invalid index, then rerun the statement and
-- confirm indisvalid=true.

-- An eligible run of three dates stays in effect until a verified pass.
-- Assign days by dispatch time and use only finished Shanghai dates.
CREATE FUNCTION beichen_probe_failed_three_days(
  route_provider uuid, route_credential uuid, route_model text, route_protocol text,
  revision timestamptz, boundary timestamptz, route_group bigint,
  last_pass timestamptz, read_at timestamptz
) RETURNS boolean LANGUAGE sql STABLE AS $$
  WITH observations AS (
    SELECT (COALESCE(a.dispatched_at,a.checked_at) AT TIME ZONE 'Asia/Shanghai')::date AS day,
      CASE
        WHEN a.status_code BETWEEN 200 AND 299 AND
          ((a.terminal_result IS NOT NULL AND COALESCE(a.terminal_result->>'error_code','') = '')
           OR (a.terminal_result IS NULL AND a.error_code IS NULL)) THEN true
        WHEN a.terminal_result->>'error_code' IN ('network_error','timeout') THEN false
        WHEN a.status_code IS NOT NULL AND jsonb_typeof(a.terminal_result->'error_code') = 'string'
          AND a.terminal_result->>'error_code' NOT IN ('','credential_unreadable','outcome_unknown') THEN false
        -- 0095 workers kept a Retry-After response without a terminal verdict.
        WHEN a.terminal_result IS NULL AND a.retry_at IS NOT NULL AND a.status_code >= 300 THEN false
      END AS passed
    FROM beichen_probe_usage a
    WHERE a.provider_id=route_provider AND a.credential_id=route_credential
      AND a.model=route_model AND a.protocol=route_protocol AND a.credential_revision=revision
      AND a.evidence_since=boundary AND a.group_id IS NOT DISTINCT FROM route_group
      AND COALESCE(a.dispatched_at,a.checked_at) >= GREATEST(boundary,last_pass)
      AND COALESCE(a.dispatched_at,a.checked_at) <= read_at
      AND a.job_id IS NOT NULL AND a.error_code IS DISTINCT FROM 'outcome_unknown'
      AND (a.terminal_result IS NOT NULL OR (a.retry_at IS NOT NULL AND a.status_code >= 300))
  ), failure_days AS (
    SELECT DISTINCT day FROM observations
    WHERE passed IS FALSE AND day < (read_at AT TIME ZONE 'Asia/Shanghai')::date
      AND day > COALESCE(
        GREATEST((last_pass AT TIME ZONE 'Asia/Shanghai')::date,
          (SELECT max(day) FROM observations WHERE passed)),
        '-infinity'::date)
  ), consecutive AS (
    SELECT day, lag(day,2) OVER (ORDER BY day) AS first_day FROM failure_days
  )
  SELECT EXISTS (SELECT FROM consecutive WHERE day-first_day=2)
$$;
