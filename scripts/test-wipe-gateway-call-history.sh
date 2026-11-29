#!/usr/bin/env bash
set -Eeuo pipefail

case "${PGHOST:-}" in
  127.0.0.1|::1) ;;
  *) printf 'A dedicated loopback PostgreSQL fixture is required\n' >&2; exit 2 ;;
esac
[[ "${PGDATABASE:-}" =~ ^nebula_test_[a-zA-Z0-9_]+$ ]]
: "${PGPORT:?}" "${PGUSER:?}"
unset PGHOSTADDR
schema="wipe_security_${BASHPID}"
export PGOPTIONS="-c search_path=$schema"
psql_test=(psql -XqwAt -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" -d "$PGDATABASE" -v ON_ERROR_STOP=1)
script="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/wipe-gateway-call-history.sh"

"${psql_test[@]}" -c "CREATE SCHEMA $schema"
trap '"${psql_test[@]}" -c "DROP SCHEMA $schema CASCADE" >/dev/null 2>&1' EXIT
"${psql_test[@]}" <<'SQL'
CREATE TABLE gateway_call_turns(id int PRIMARY KEY, outcome text, credit_milli bigint);
CREATE TABLE gateway_calls(
  id int PRIMARY KEY, turn_id int REFERENCES gateway_call_turns(id), billing_state text, outcome text,
  beichen_state text, finalized_at timestamptz, lease_expires_at timestamptz, unresolved_credit_milli bigint DEFAULT 0,
  credit_milli bigint, beichen_credit_exact numeric, upstream_response_id text, prompt_tokens int,
  completion_tokens int, total_tokens int, cache_hit_tokens bigint, cache_miss_tokens bigint,
  cache_write_tokens bigint, reasoning_tokens bigint, tool_prompt_tokens bigint,
  upstream_credit_micros bigint, usage_state text
);
CREATE TABLE monitored_inputs(call_id int REFERENCES gateway_calls(id) ON DELETE RESTRICT);
CREATE TABLE gateway_call_attempts(call_id int REFERENCES gateway_calls(id) ON DELETE RESTRICT, status text);
CREATE TABLE gateway_call_finalizations(call_id int REFERENCES gateway_calls(id) ON DELETE CASCADE);
CREATE TABLE monthly_usage_cube(month date, project_id uuid, user_id uuid, api_key_id uuid, charged_milli bigint, charged_milli_remainder numeric);
CREATE TABLE project_month_credit_buckets(month date, project_id uuid, pending_milli bigint, charged_milli bigint, charged_milli_remainder numeric);
CREATE TABLE project_member_month_credit_buckets(LIKE project_month_credit_buckets);
ALTER TABLE project_member_month_credit_buckets ADD COLUMN user_id uuid;
CREATE TABLE api_key_month_credit_buckets(LIKE project_month_credit_buckets);
ALTER TABLE api_key_month_credit_buckets ADD COLUMN api_key_id uuid;
INSERT INTO monthly_usage_cube VALUES ('2026-01-01',gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),10,0.125);
INSERT INTO project_month_credit_buckets SELECT month,project_id,0,charged_milli,charged_milli_remainder FROM monthly_usage_cube;
INSERT INTO project_member_month_credit_buckets SELECT month,project_id,0,charged_milli,charged_milli_remainder,user_id FROM monthly_usage_cube;
INSERT INTO api_key_month_credit_buckets SELECT month,project_id,0,charged_milli,charged_milli_remainder,api_key_id FROM monthly_usage_cube;
INSERT INTO gateway_call_turns VALUES (1,'succeeded',10),(2,'upstream_failed',0);
INSERT INTO gateway_calls(id,turn_id,billing_state,outcome,finalized_at,credit_milli) VALUES
  (1,1,'charged','succeeded',now(),10),
  (2,2,'failed','upstream_failed',now(),0),
  (3,1,'failed','upstream_failed',now(),0);
INSERT INTO gateway_call_attempts VALUES (1,'succeeded'),(2,'failed'),(3,'failed');
INSERT INTO monitored_inputs VALUES (1),(2),(3);
SQL

unchanged() {
  [[ "$("${psql_test[@]}" -c 'SELECT count(*) FROM gateway_calls')" == 3 ]]
}

expect_block() {
  local output
  if output="$(bash "$script" --local-postgres --yes 2>&1)"; then
    printf 'Cleanup unexpectedly accepted %s\n' "$1" >&2
    exit 1
  fi
  [[ "$output" == *"$1"* && "$output" == *'blocked=t'* ]]
  unchanged
}

preview="$(WIPE_CONFIRM=yes bash "$script" --local-postgres)"
[[ "$preview" == *'Read-only preview'* && "$preview" == *'blocked=f'* ]]
unchanged

"${psql_test[@]}" -c "UPDATE gateway_calls SET billing_state='pending',lease_expires_at=now() WHERE id=2"
expect_block 'in_flight=1'
"${psql_test[@]}" -c "UPDATE gateway_calls SET billing_state='failed',lease_expires_at=NULL,beichen_state='pending_review' WHERE id=2"
expect_block 'pending_review=1'
"${psql_test[@]}" -c 'UPDATE gateway_calls SET beichen_state=NULL WHERE id=2; INSERT INTO gateway_call_finalizations VALUES (2)'
expect_block 'finalizations=1'
"${psql_test[@]}" -c 'DELETE FROM gateway_call_finalizations WHERE call_id=2; UPDATE api_key_month_credit_buckets SET pending_milli=1'
expect_block 'quota_holds=1'
"${psql_test[@]}" -c 'UPDATE api_key_month_credit_buckets SET pending_milli=0,charged_milli_remainder=0.126'
expect_block 'unbalanced_scopes=1'
"${psql_test[@]}" -c 'UPDATE api_key_month_credit_buckets SET charged_milli_remainder=0.125'

bash "$script" --local-postgres --yes
[[ "$("${psql_test[@]}" -c 'SELECT string_agg(id::text,chr(44) ORDER BY id) FROM gateway_calls')" == '1,3' ]]
[[ "$("${psql_test[@]}" -c 'SELECT count(*) FROM monitored_inputs')" == 2 ]]
[[ "$("${psql_test[@]}" -c 'SELECT count(*) FROM gateway_call_attempts')" == 2 ]]
[[ "$("${psql_test[@]}" -c 'SELECT id FROM gateway_call_turns')" == 1 ]]
[[ "$("${psql_test[@]}" -c 'SELECT charged_milli + charged_milli_remainder FROM monthly_usage_cube')" == '10.125' ]]
printf 'Gateway history cleanup guards passed\n'
