#!/usr/bin/env bash
# Preview or remove closed, nonbillable gateway history.
set -Eeuo pipefail

apply=false
local_postgres=false
for arg in "$@"; do
  case "$arg" in
    --yes) apply=true ;;
    --local-postgres) local_postgres=true ;;
    *)
      printf 'Usage: %s [--yes] [--local-postgres]\n' "${0##*/}" >&2
      exit 2
      ;;
  esac
done

if $local_postgres; then
  case "${PGHOST:-}" in
    127.0.0.1|::1) ;;
    *) printf 'Local preview or cleanup requires PGHOST=127.0.0.1 or ::1\n' >&2; exit 2 ;;
  esac
  : "${PGPORT:?PGPORT is required}" "${PGDATABASE:?PGDATABASE is required}" "${PGUSER:?PGUSER is required}"
  if [[ ! "$PGDATABASE" =~ ^[A-Za-z0-9_]+$ || ! "$PGPORT" =~ ^[0-9]{1,5}$ ]]; then
    printf 'PGDATABASE must be a database name and PGPORT must be a port number\n' >&2
    exit 2
  fi
  unset PGHOSTADDR
  psql_command=(psql -h "$PGHOST" -p "$PGPORT" -d "$PGDATABASE" -U "$PGUSER")
else
  psql_command=(docker exec -i "${PG_CONTAINER:-nebula-api-postgres-1}" psql -U "${PG_USER:-nebula}" -d "${PG_DB:-nebula}")
fi

selection="$(cat <<'SQL'
WITH disposable AS (
  SELECT c.id, c.turn_id FROM gateway_calls c
  WHERE c.billing_state = 'failed'
    AND c.beichen_state IS NULL
    AND c.finalized_at IS NOT NULL
    AND c.outcome IN ('upstream_failed', 'quota_rejected')
    AND c.credit_milli = 0 AND COALESCE(c.beichen_credit_exact, 0) = 0
    AND c.upstream_response_id IS NULL
    AND c.prompt_tokens IS NULL AND c.completion_tokens IS NULL AND c.total_tokens IS NULL
    AND c.cache_hit_tokens IS NULL AND c.cache_miss_tokens IS NULL AND c.cache_write_tokens IS NULL
    AND c.reasoning_tokens IS NULL AND c.tool_prompt_tokens IS NULL AND c.upstream_credit_micros IS NULL
    AND COALESCE(c.usage_state, 'missing') = 'missing'
), whole_turns AS (
  SELECT t.id FROM gateway_call_turns t
  JOIN gateway_calls c ON c.turn_id = t.id
  LEFT JOIN disposable d ON d.id = c.id
  WHERE t.outcome <> 'pending' AND t.credit_milli = 0
  GROUP BY t.id HAVING count(*) = count(d.id)
)
SELECT d.id, d.turn_id FROM disposable d
WHERE d.turn_id IS NULL OR d.turn_id IN (SELECT id FROM whole_turns)
SQL
)"

{
  cat <<'SQL'
\if :apply
  BEGIN;
  SET LOCAL lock_timeout = '5s';
  LOCK TABLE project_month_credit_buckets, project_member_month_credit_buckets,
    api_key_month_credit_buckets, monthly_usage_cube, gateway_call_turns, gateway_calls,
    gateway_call_attempts, gateway_call_finalizations, monitored_inputs IN SHARE ROW EXCLUSIVE MODE;
\else
  BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
  SET LOCAL lock_timeout = '5s';
\endif
SET LOCAL statement_timeout = '2min';

SELECT current_database() AS database;
WITH credit_delta AS (
  SELECT month, project_id, user_id, api_key_id, sum(charged_milli + charged_milli_remainder) AS delta
  FROM monthly_usage_cube
  GROUP BY GROUPING SETS ((month, project_id), (month, project_id, user_id), (month, project_id, api_key_id))
  UNION ALL
  SELECT month, project_id, NULL, NULL, -(charged_milli + charged_milli_remainder)
  FROM project_month_credit_buckets
  UNION ALL
  SELECT month, project_id, user_id, NULL, -(charged_milli + charged_milli_remainder)
  FROM project_member_month_credit_buckets
  UNION ALL
  SELECT month, project_id, NULL, api_key_id, -(charged_milli + charged_milli_remainder)
  FROM api_key_month_credit_buckets
), checks AS (
  SELECT
    (SELECT count(*) FROM gateway_calls WHERE billing_state = 'pending' OR outcome = 'pending'
      OR lease_expires_at IS NOT NULL OR beichen_state = 'reserved') AS in_flight,
    (SELECT count(*) FROM gateway_call_attempts WHERE status = 'connecting') AS connecting,
    (SELECT count(*) FROM gateway_call_finalizations) AS finalizations,
    (SELECT count(*) FROM gateway_call_turns WHERE outcome = 'pending') AS pending_turns,
    (SELECT count(*) FROM gateway_calls WHERE beichen_state = 'pending_review' OR unresolved_credit_milli <> 0) AS pending_review,
    (SELECT count(*) FROM project_month_credit_buckets WHERE pending_milli <> 0) +
    (SELECT count(*) FROM project_member_month_credit_buckets WHERE pending_milli <> 0) +
    (SELECT count(*) FROM api_key_month_credit_buckets WHERE pending_milli <> 0) AS quota_holds,
    (SELECT count(*) FROM (
      SELECT month, project_id, user_id, api_key_id FROM credit_delta
      GROUP BY month, project_id, user_id, api_key_id HAVING sum(delta) <> 0
    ) AS unbalanced) AS unbalanced_scopes
)
SELECT *, (in_flight + connecting + finalizations + pending_turns + pending_review + quota_holds + unbalanced_scopes > 0) AS blocked
FROM checks
\gset
\echo in_flight=:in_flight connecting=:connecting finalizations=:finalizations pending_turns=:pending_turns pending_review=:pending_review quota_holds=:quota_holds unbalanced_scopes=:unbalanced_scopes blocked=:blocked
\if :apply
  \if :blocked
    DO $$BEGIN RAISE EXCEPTION 'Cleanup blocked by in-flight calls, pending review, or unreconciled credits'; END$$;
  \endif
\endif
SQL
  if $apply; then
    printf 'CREATE TEMP TABLE wipe_candidates ON COMMIT DROP AS\n%s;\n' "$selection"
    cat <<'SQL'
SELECT count(*) AS candidate_calls FROM wipe_candidates;
DELETE FROM monitored_inputs i USING wipe_candidates c WHERE i.call_id = c.id;
DELETE FROM gateway_call_attempts a USING wipe_candidates c WHERE a.call_id = c.id;
DELETE FROM gateway_calls c USING wipe_candidates selected WHERE c.id = selected.id;
DELETE FROM gateway_call_turns t
WHERE EXISTS (SELECT 1 FROM wipe_candidates c WHERE c.turn_id = t.id)
  AND NOT EXISTS (SELECT 1 FROM gateway_calls c WHERE c.turn_id = t.id);
SQL
  else
    printf 'WITH candidates AS (\n%s\n)\n' "$selection"
    cat <<'SQL'
SELECT
  (SELECT count(*) FROM candidates) AS candidate_calls,
  (SELECT count(DISTINCT turn_id) FROM candidates) AS candidate_turns,
  (SELECT count(*) FROM gateway_call_attempts a JOIN candidates c ON c.id = a.call_id) AS candidate_attempts,
  (SELECT count(*) FROM monitored_inputs i JOIN candidates c ON c.id = i.call_id) AS candidate_inputs;
SQL
    printf '\\echo Read-only preview. Pass --yes to apply after checking these counts.\n'
  fi
  printf 'COMMIT;\n'
} | "${psql_command[@]}" -X -w -v ON_ERROR_STOP=1 -v "apply=$apply"
