#!/usr/bin/env bash
set +x
set -Eeuo pipefail
umask 077

readonly api_url="https://api.doppler.com/v3/configs/config/secrets"
readonly project="nebula-api"
readonly config="prd"
readonly -a requested_secrets=(
  APP_ENV
  HTTP_ADDRESS
  PUBLIC_APP_URL
  DATABASE_URL
  DATABASE_RUNTIME_URL
  REDIS_URL
  JWT_SIGNING_KEY
  ACCESS_TOKEN_TTL_MINUTES
  REFRESH_TOKEN_TTL_HOURS
  AUTH_STATE_HASH_PEPPER
  API_KEY_HASH_PEPPER
  API_KEY_HASH_PEPPER_NEXT
  API_KEY_HASH_PEPPER_WRITE_NEXT
  PROVIDER_CREDENTIAL_ENCRYPTION_KEY
  PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT
  PROVIDER_CREDENTIAL_ENCRYPTION_KEY_WRITE_NEXT
  HTTP_TRUSTED_PROXY_CIDRS
  CONTROL_MAX_REQUEST_BYTES
  CONTROL_REQUEST_BODY_TIMEOUT_SECONDS
  BOOTSTRAP_TEACHER_NAME
  BOOTSTRAP_TEACHER_EMAIL
  BOOTSTRAP_TEACHER_PASSWORD
  TEST_STUDENT_1_NAME
  TEST_STUDENT_1_EMAIL
  TEST_STUDENT_1_PASSWORD
  TEST_STUDENT_2_NAME
  TEST_STUDENT_2_EMAIL
  TEST_STUDENT_2_PASSWORD
  TEST_STUDENT_3_NAME
  TEST_STUDENT_3_EMAIL
  TEST_STUDENT_3_PASSWORD
  TEST_MENTOR_1_NAME
  TEST_MENTOR_1_EMAIL
  TEST_MENTOR_1_PASSWORD
  TEST_MENTOR_2_NAME
  TEST_MENTOR_2_EMAIL
  TEST_MENTOR_2_PASSWORD
  TEST_MENTOR_3_NAME
  TEST_MENTOR_3_EMAIL
  TEST_MENTOR_3_PASSWORD
  SMTP_HOST
  SMTP_MODE
  EXPOSE_VERIFICATION_CODE_IN_RESPONSE
  SMTP_PORT
  SMTP_USER
  SMTP_PASS
  SMTP_FROM
  SMTP_FROM_NAME
  SMTP_TLS_MODE
  SMTP_TIMEOUT_SECONDS
  EMAIL_VERIFICATION_CODE_TTL_MINUTES
  EMAIL_VERIFICATION_SEND_COOLDOWN_SECONDS
  EMAIL_VERIFICATION_MAX_ATTEMPTS
  EMAIL_VERIFICATION_LOCKOUT_MINUTES
  TEACHER_INVITATION_TTL_HOURS
  SSE_STREAM_MAX_LENGTH
  SSE_HEARTBEAT_SECONDS
  UPSTREAM_CONNECT_TIMEOUT_SECONDS
  UPSTREAM_RESPONSE_HEADER_TIMEOUT_SECONDS
  GATEWAY_MAX_REQUEST_BYTES
  GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS
  LOG_AUTH_MAIL_SECRETS
  GATEWAY_RESOURCE_ROUTE_TTL_HOURS
  NEBULA_STUDENT_CONCURRENCY_LIMIT
  NEBULA_STUDENT_UNRESOLVED_CREDIT_LIMIT
  NEBULA_UNRESOLVED_EXPOSURE
  NEBULA_STUDENT_PENDING_REVIEW_LIMIT
  NEBULA_STUDENT_PENDING_RESERVE_CREDITS
  NEBULA_PENDING_AUTO_SETTLE
  NEBULA_PENDING_AUTO_SETTLE_YUAN
  NEBULA_PENDING_AUTO_SETTLE_RELATIVE
  NEBULA_TERMINAL_PENDING_POLICY
  NEBULA_TERMINAL_PENDING_GRACE_SECONDS
  NEBULA_TERMINAL_PENDING_BATCH
  NEBULA_BEICHEN_PENDING_CLOSE_AFTER
  BEICHEN_PROBES_ENABLED
  BEICHEN_PROBE_DAILY_LIMIT
  NEBULA_PUBLIC_API_URL
  NEBULA_ROLLBACK_COMPATIBLE_COMMIT
  CF_TUNNEL_TOKEN
)

if [[ -z "${DOPPLER_TOKEN:-}" ]]; then
  printf 'DOPPLER_TOKEN is required to retrieve production configuration\n' >&2
  exit 1
fi
if (($# == 0)); then
  printf 'A deployment command is required\n' >&2
  exit 1
fi

secret_names="$(IFS=,; printf '%s' "${requested_secrets[*]}")"
python_program="$(cat <<'PY'
import json
import os
import subprocess
import sys

try:
    payload = json.load(sys.stdin)
except ValueError:
    raise SystemExit("Doppler returned invalid JSON")

secrets = payload.get("secrets") if isinstance(payload, dict) else None
if not isinstance(secrets, dict):
    raise SystemExit("Doppler response does not contain a secrets object")

count = int(sys.argv[1])
env = os.environ.copy()
env.pop("DOPPLER_TOKEN", None)
for name in sys.argv[2:2 + count]:
    item = secrets.get(name)
    value = item.get("raw") if isinstance(item, dict) else None
    if value is None:
        continue
    if not isinstance(value, str) or "\x00" in value:
        raise SystemExit(f"Doppler response has an invalid production configuration value: {name}")
    env[name] = value
command = sys.argv[2 + count:]
if os.name == "nt":
    try:
        raise SystemExit(subprocess.run(command, env=env).returncode)
    except OSError:
        raise SystemExit("Unable to start the deployment command")
os.execvpe(command[0], command, env)
PY
)"

# Capture curl's status before the decoded configuration can run a command.
# Keep its response in memory and the token out of curl's argument list.
if [[ "$DOPPLER_TOKEN" == *[$'\r\n']* ]]; then
  printf 'DOPPLER_TOKEN contains an unexpected newline\n' >&2
  exit 1
fi
response="$(printf 'Authorization: Bearer %s\n' "$DOPPLER_TOKEN" |
  /usr/bin/env -u DOPPLER_TOKEN curl --disable --fail --silent --show-error --retry 5 --retry-delay 5 \
    --connect-timeout 15 --max-time 90 --get "$api_url" --header @- \
    --data-urlencode "project=$project" --data-urlencode "config=$config" \
    --data-urlencode "secrets=$secret_names")"
printf '%s' "$response" | /usr/bin/env -u DOPPLER_TOKEN python3 -c "$python_program" "${#requested_secrets[@]}" "${requested_secrets[@]}" "$@"
