#!/usr/bin/env bash
set +x
set -Eeuo pipefail

if (($# == 0)); then
  printf 'A deployment command is required\n' >&2
  exit 1
fi

# No credential file or encoded copy exists when exec replaces the wrapper.
python_program="$(cat <<'PY'
import json
import os
import subprocess
import sys

required_secrets = (
    "DEPLOY_SSH_HOST",
    "DEPLOY_SSH_PORT",
    "DEPLOY_SSH_USER",
    "DEPLOY_SSH_PASSWORD",
    "DEPLOY_SSH_KNOWN_HOSTS",
)

try:
    payload = json.load(sys.stdin)
except ValueError:
    raise SystemExit("Doppler returned invalid JSON")
secrets = payload.get("secrets") if isinstance(payload, dict) else None
if not isinstance(secrets, dict):
    raise SystemExit("Doppler response does not contain a secrets object")

env = os.environ.copy()
for name in required_secrets:
    item = secrets.get(name)
    value = item.get("raw") if isinstance(item, dict) else None
    if not isinstance(value, str) or not value:
        raise SystemExit(f"Doppler response is missing deployment credential: {name}")
    if "\x00" in value:
        raise SystemExit(f"Doppler deployment credential contains a NUL byte: {name}")
    env[name] = value

command = sys.argv[1:]
if os.name == "nt":
    try:
        raise SystemExit(subprocess.run(command, env=env).returncode)
    except OSError:
        raise SystemExit("Unable to start the deployment command")
try:
    os.execvpe(command[0], command, env)
except OSError:
    raise SystemExit("Unable to start the deployment command")
PY
)"

if [[ -z "${DOPPLER_TOKEN:-}" || "$DOPPLER_TOKEN" == *[$'\r\n']* ]]; then
  printf 'A valid DOPPLER_TOKEN is required to retrieve deployment credentials\n' >&2
  exit 1
fi
readonly secret_names="DEPLOY_SSH_HOST,DEPLOY_SSH_PORT,DEPLOY_SSH_USER,DEPLOY_SSH_PASSWORD,DEPLOY_SSH_KNOWN_HOSTS"
response="$(printf 'Authorization: Bearer %s\n' "$DOPPLER_TOKEN" |
  /usr/bin/env -u DOPPLER_TOKEN curl --disable --fail --silent --show-error --retry 5 --retry-delay 5 \
    --connect-timeout 15 --max-time 90 --get \
    https://api.doppler.com/v3/configs/config/secrets --header @- \
    --data-urlencode project=nebula-api --data-urlencode config=prd \
    --data-urlencode "secrets=$secret_names")" ||
  { printf 'Doppler deployment credential request failed\n' >&2; exit 1; }
printf '%s' "$response" | /usr/bin/env -u DOPPLER_TOKEN python3 -c "$python_program" "$@"
