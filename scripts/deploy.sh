#!/usr/bin/env bash
set +x
set -Eeuo pipefail
umask 077

readonly compose_project="nebula-api"
readonly package_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"

export COMPOSE_PARALLEL_LIMIT=1
export DOCKER_BUILDKIT=1

required_secrets=(
  DATABASE_URL
  DATABASE_RUNTIME_URL
  REDIS_URL
  JWT_SIGNING_KEY
  AUTH_STATE_HASH_PEPPER
  API_KEY_HASH_PEPPER
  PROVIDER_CREDENTIAL_ENCRYPTION_KEY
  HTTP_TRUSTED_PROXY_CIDRS
  CONTROL_MAX_REQUEST_BYTES
  CONTROL_REQUEST_BODY_TIMEOUT_SECONDS
  GATEWAY_MAX_REQUEST_BYTES
  GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS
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
  SMTP_FROM
)
for name in "${required_secrets[@]}"; do
  value="${!name:-}"
  if [[ -z "$value" || "$value" == replace_with* ]]; then
    printf 'Production Doppler config has a missing or placeholder value: %s\n' "$name" >&2
    exit 1
  fi
done

if [[ "${APP_ENV:-}" != "production" ]]; then
  printf 'APP_ENV must be production for server deployment\n' >&2
  exit 1
fi
if [[ "${HTTP_ADDRESS:-}" != ":8080" ]]; then
  printf 'HTTP_ADDRESS must be :8080 for the Compose port and health-check contract\n' >&2
  exit 1
fi

mapfile -t connection_values < <(python3 <<'PY'
import base64
import ipaddress
import os
import sys
from urllib.parse import parse_qsl, quote, unquote, urlsplit, urlunsplit


def fail(message: str) -> None:
    print(message, file=sys.stderr)
    raise SystemExit(1)


def clean(value: str, name: str) -> str:
    if any(character in value for character in "\r\n\0"):
        fail(f"{name} contains a control character")
    return value


for name in ("JWT_SIGNING_KEY", "AUTH_STATE_HASH_PEPPER", "API_KEY_HASH_PEPPER"):
    if len(os.environ[name].encode("utf-8")) < 32:
        fail(f"{name} must contain at least 32 UTF-8 bytes")

try:
    provider_key = base64.b64decode(
        os.environ["PROVIDER_CREDENTIAL_ENCRYPTION_KEY"], validate=True
    )
except ValueError:
    fail("PROVIDER_CREDENTIAL_ENCRYPTION_KEY must be valid Base64")
if len(provider_key) != 32:
    fail("PROVIDER_CREDENTIAL_ENCRYPTION_KEY must decode to exactly 32 bytes")

public_url = urlsplit(os.environ.get("PUBLIC_APP_URL", ""))
if not public_url.scheme or not public_url.hostname:
    fail("PUBLIC_APP_URL must be an absolute URL")
if public_url.scheme != "https" and not (
    public_url.scheme == "http" and public_url.hostname in {"localhost", "127.0.0.1", "::1"}
):
    fail("PUBLIC_APP_URL must use HTTPS unless it targets a loopback SSH tunnel")

api_url = urlsplit(os.environ.get("NEBULA_PUBLIC_API_URL") or "https://api.lyn91r.cn")
if (api_url.scheme != "https" or not api_url.hostname or "." not in api_url.hostname
        or not api_url.hostname.isascii()
        or api_url.username is not None or api_url.password is not None
        or api_url.path not in ("", "/") or api_url.query or api_url.fragment
        or api_url.port not in (None, 443)):
    fail("NEBULA_PUBLIC_API_URL must be a bare HTTPS origin with a DNS hostname")
try:
    ipaddress.ip_address(api_url.hostname)
except ValueError:
    pass
else:
    fail("NEBULA_PUBLIC_API_URL must use a DNS hostname")

database = urlsplit(os.environ["DATABASE_URL"])
if database.scheme not in {"postgres", "postgresql"}:
    fail("DATABASE_URL must use the postgres or postgresql scheme")
if database.hostname not in {"localhost", "127.0.0.1", "::1", "postgres"}:
    fail("DATABASE_URL must target loopback or the postgres Compose service")
if database.username is None or database.password is None:
    fail("DATABASE_URL must contain a username and password")
target_options = {"host", "hostaddr", "port", "user", "password", "dbname",
                  "database", "service", "servicefile", "options", "search_path"}
if any(key.lower() in target_options for key, _ in parse_qsl(database.query, keep_blank_values=True)):
    fail("DATABASE_URL query options must preserve the Compose backup and migration target")
database_name = clean(unquote(database.path.lstrip("/")), "DATABASE_URL database name")
if not database_name or "/" in database_name:
    fail("DATABASE_URL must contain one database name")
database_user = clean(unquote(database.username), "DATABASE_URL username")
database_password = clean(unquote(database.password), "DATABASE_URL password")
database_netloc = (
    f"{quote(database_user, safe='')}:{quote(database_password, safe='')}@postgres:5432"
)
container_database_url = urlunsplit(
    (database.scheme, database_netloc, f"/{quote(database_name, safe='')}", database.query, "")
)

runtime = urlsplit(os.environ["DATABASE_RUNTIME_URL"])
if runtime.scheme not in {"postgres", "postgresql"}:
    fail("DATABASE_RUNTIME_URL must use the postgres or postgresql scheme")
if runtime.hostname not in {"localhost", "127.0.0.1", "::1", "postgres"}:
    fail("DATABASE_RUNTIME_URL must target loopback or the postgres Compose service")
if runtime.username is None or runtime.password is None:
    fail("DATABASE_RUNTIME_URL must contain a username and password")
if any(key.lower() in target_options for key, _ in parse_qsl(runtime.query, keep_blank_values=True)):
    fail("DATABASE_RUNTIME_URL query options must preserve the Compose migration target")
runtime_name = clean(unquote(runtime.path.lstrip("/")), "DATABASE_RUNTIME_URL database name")
runtime_user = clean(unquote(runtime.username), "DATABASE_RUNTIME_URL username")
runtime_password = clean(unquote(runtime.password), "DATABASE_RUNTIME_URL password")
if runtime_name != database_name:
    fail("DATABASE_RUNTIME_URL must use the same database as DATABASE_URL")
if runtime_user == database_user:
    fail("DATABASE_RUNTIME_URL must use a dedicated role, not the migration role")
runtime_netloc = (
    f"{quote(runtime_user, safe='')}:{quote(runtime_password, safe='')}@postgres:5432"
)
container_runtime_url = urlunsplit(
    (runtime.scheme, runtime_netloc, f"/{quote(runtime_name, safe='')}", runtime.query, "")
)

try:
    trusted_proxies = {
        ipaddress.ip_network(item.strip(), strict=True)
        for item in os.environ["HTTP_TRUSTED_PROXY_CIDRS"].split(",")
        if item.strip()
    }
except ValueError:
    fail("HTTP_TRUSTED_PROXY_CIDRS must contain valid CIDRs")
if trusted_proxies != {ipaddress.ip_network("172.31.10.2/32")}:
    fail("HTTP_TRUSTED_PROXY_CIDRS must be the fixed production Tunnel address 172.31.10.2/32")

for name, minimum in (("CONTROL_MAX_REQUEST_BYTES", 1048576),
                      ("GATEWAY_MAX_REQUEST_BYTES", 104857600),
                      ("CONTROL_REQUEST_BODY_TIMEOUT_SECONDS", 1),
                      ("GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS", 1)):
    try:
        value = int(os.environ[name])
    except ValueError:
        fail(f"{name} must be a positive integer")
    if value < minimum:
        fail(f"{name} must be at least {minimum}")

redis = urlsplit(os.environ["REDIS_URL"])
if redis.scheme not in {"redis", "rediss"}:
    fail("REDIS_URL must use the redis or rediss scheme")
if redis.hostname not in {"localhost", "127.0.0.1", "::1", "redis"}:
    fail("REDIS_URL must target loopback or the redis Compose service")
if redis.username is not None or redis.password is not None:
    fail("REDIS_URL credentials are unsupported by the current Compose Redis service")
container_redis_url = urlunsplit((redis.scheme, "redis:6379", redis.path, redis.query, ""))

for value in (
    container_database_url,
    database_user,
    database_password,
    database_name,
    container_redis_url,
    container_runtime_url,
    f"https://{api_url.netloc}",
):
    print(value, flush=True)
PY
)

if ((${#connection_values[@]} != 7)); then
  printf 'Failed to derive container connection settings\n' >&2
  exit 1
fi

export DATABASE_URL="${connection_values[0]}"
export POSTGRES_USER="${connection_values[1]}"
export POSTGRES_PASSWORD="${connection_values[2]}"
export POSTGRES_DB="${connection_values[3]}"
export REDIS_URL="${connection_values[4]}"
export DATABASE_RUNTIME_URL="${connection_values[5]}"
readonly public_api_origin="${connection_values[6]}"

if [[ -z "${CF_TUNNEL_TOKEN:-}" || "$CF_TUNNEL_TOKEN" == replace_with* ]]; then
  printf 'CF_TUNNEL_TOKEN is required for production deployment\n' >&2
  exit 1
fi
export TUNNEL_TOKEN="$CF_TUNNEL_TOKEN"

source "$package_root/scripts/backup-release.sh"
source "$package_root/scripts/provision-database-role.sh"
source "$package_root/scripts/production-release.sh"
release_main "$@"
