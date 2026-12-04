#!/usr/bin/env bash
set -Eeuo pipefail

repo="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
temp="$(mktemp -d -t nebula-release-test.XXXXXXXX)"
case "$temp" in */nebula-release-test.*) ;; *) exit 2 ;; esac
trap 'rm -rf -- "$temp"' EXIT
trap 'printf "Release test failed on line %s\n" "$LINENO" >&2; tail -25 "${MOCK_STATE:-/nonexistent}/result" >&2 || true' ERR
export MOCK_COMMIT="0123456789012345678901234567890123456789"
export MOCK_REPO="$repo"
release_id="$MOCK_COMMIT-test0001"
mkdir "$temp/bin"
export PATH="$temp/bin:$PATH"

cat >"$temp/bin/docker" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
state="$MOCK_STATE"
printf 'docker %s\n' "$*" >>"$state/commands"
case "$1" in
  image)
    if [[ "$2" == inspect ]]; then printf 'sha256:%064d\n' 1; fi
    exit 0
    ;;
  volume|container) [[ "$2" != inspect ]]; exit ;;
  run) cat >/dev/null; exit ;;
  exec)
    shift
    if [[ "$1" == -i ]]; then shift; fi
    shift
    case "$1" in
      pg_isready|test) ;;
      pg_restore) cat >/dev/null ;;
      psql) cat >/dev/null; cat "$state/schema" ;;
      redis-cli)
        case "$2" in
          PING) printf 'PONG\n' ;;
          CONFIG) printf 'OK\n' ;;
          INFO) printf 'aof_enabled:1\naof_rewrite_in_progress:0\naof_last_bgrewrite_status:ok\n' ;;
          DBSIZE) printf '1\n' ;;
        esac
        ;;
      *) exit 2 ;;
    esac
    exit 0
    ;;
  wait)
    if [[ "$MOCK_MODE" == *drift* ]]; then printf '0078_fixture.sql\n' >>"$state/schema"; fi
    if [[ "$MOCK_MODE" == migrate-error* ]]; then printf '1\n'; else printf '0\n'; fi
    exit 0
    ;;
  inspect)
    service="${@: -1}"
    if [[ "$*" == *'.State.Running}} {{.Image'* ]]; then
      printf 'true sha256:%064d\n' 1
    elif [[ "$2" == --format && "$3" == '{{.State.Running}}' ]]; then
      printf 'true\n'
    elif [[ "$service" == migrate ]]; then
      if [[ "$MOCK_MODE" == migrate-error* ]]; then printf 'exited 1\n'; else printf 'exited 0\n'; fi
    elif [[ "$service" == provider-catalog || ("$service" == maintenance && "$MOCK_MODE" == maintenance-running) ]]; then
      printf 'running\n'
    else
      printf 'healthy\n'
    fi
    exit 0
    ;;
esac
[[ "$1" == compose ]]
shift
rollback=no
while [[ "$1" == --* ]]; do
  [[ "$2" == *rollback-compose.yaml ]] && rollback=yes
  shift 2
done
case "$1" in
  config|pull|build) exit 0 ;;
  stop) printf 'stopped\n' >"$state/runtime" ;;
  ps) if [[ "$*" == *'-q '* ]]; then printf '%s\n' "${@: -1}"; fi ;;
  up)
    case " $* " in
      *" --no-recreate postgres redis "*)
        if [[ "$MOCK_MODE" == interrupted ]]; then kill -KILL "$PPID"; fi
        ;;
      *" backend "*)
        if [[ "$rollback" == yes ]]; then
          printf 'previous\n' >"$state/runtime"
          touch "$state/rollback"
        else
          [[ " $* " != *" --no-deps "* && -f "$state/migration-started" ]]
          printf '%s\n' "$NEBULA_RELEASE_ID" >"$state/runtime"
          touch "$state/candidate-started"
        fi
        ;;
      *" migrate "*) touch "$state/migration-started" ;;
    esac
    ;;
  exec)
    if [[ "$*" == *expected_database* ]]; then
      cat >/dev/null
      [[ "$MOCK_MODE" != database-target ]]
    elif [[ "$*" == *psql* ]]; then
      cat >/dev/null
      cat "$state/schema"
    elif [[ "$*" == *pg_dump* ]]; then
      [[ "$MOCK_MODE" != backup-error ]]
      printf 'mock PostgreSQL archive\n'
    elif [[ "$*" == *pg_restore* ]]; then
      grep -q 'mock PostgreSQL archive'
    elif [[ "$*" == *redis-cli* ]]; then
      printf 'mock Redis archive\n'
    else
      exit 2
    fi
    ;;
  *) exit 2 ;;
esac
MOCK

cat >"$temp/bin/curl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$*" == *api.doppler.com* ]]; then
  IFS= read -r line
  [[ "$line" == 'Authorization: Bearer fixture-doppler' && "$*" != *fixture-doppler* ]]
  for arg; do
    if [[ "$arg" == secrets=* ]]; then printf '%s\n' "${arg#secrets=}" >"$MOCK_STATE/doppler"; fi
  done
  printf '%s' '{"secrets":{"DATABASE_RUNTIME_URL":{"raw":"postgres://fixture_runtime:fixture@127.0.0.1:5432/fixture?sslmode=disable"},"HTTP_TRUSTED_PROXY_CIDRS":{"raw":"172.31.10.2/32"},"CONTROL_MAX_REQUEST_BYTES":{"raw":"1048576"},"CONTROL_REQUEST_BODY_TIMEOUT_SECONDS":{"raw":"15"},"GATEWAY_MAX_REQUEST_BYTES":{"raw":"104857600"},"GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS":{"raw":"120"},"NEBULA_TERMINAL_PENDING_POLICY":{"raw":"off"},"NEBULA_BEICHEN_PENDING_CLOSE_AFTER":{"raw":"24h"},"NEBULA_PENDING_AUTO_SETTLE":{"raw":"0"},"BEICHEN_PROBES_ENABLED":{"raw":"false"},"BEICHEN_PROBE_DAILY_LIMIT":{"raw":"50"},"NEBULA_STUDENT_CONCURRENCY_LIMIT":{"raw":"3"}}}'
  exit 0
fi
target="${@: -1}"
printf '%s\n' "$target" >>"$MOCK_STATE/curl-targets"
[[ "$*" != *--insecure* && "$*" != *' -k '* ]]
runtime="$(cat "$MOCK_STATE/runtime")"
was_previous=false
if [[ "$target" == https://* && "$runtime" != previous ]]; then
  [[ "$*" == *'--proto =https'* && "$target" == https://api.fixture.test/* ]]
  case "$MOCK_MODE" in
    public-*wrong*) runtime=wrong-origin ;;
    public-certificate) exit 60 ;;
  esac
fi
if [[ "$runtime" == previous ]]; then
  was_previous=true
  runtime=""
fi
if [[ "$target" == */health/ready\?* ]]; then
  code=200
  [[ "$MOCK_MODE" == public-redirect && "$was_previous" == false ]] && code=302
  printf '{"status":"ok","checks":{"postgres":"ok","redis":"ok","schema":"ok"},"release":"%s"}\n%s' "$runtime" "$code"
  exit 0
fi
if [[ "$target" == */v1/models ]]; then
  if [[ "$target" == https://* && "$MOCK_MODE" == public-business-5xx && "$was_previous" == false ]]; then
    printf '{"error":{"message":"fixture gateway unavailable","type":"server_error","param":null,"code":"dependency_unavailable"}}\n503'
  elif [[ "$target" == https://* && "$MOCK_MODE" == public-business-malformed && "$was_previous" == false ]]; then
    printf '{"error":{"message":"proxy rejected request"}}\n401'
  else
    printf '{"error":{"message":"API Key 无效或已停用。请打开 Nebula 控制台「申请密钥」页确认 Key 状态，重新领取或重新生成 Key 后，再更新客户端配置。","type":"authentication_error","param":null,"code":"invalid_api_key"}}\n401'
  fi
  exit 0
fi
printf 'Unexpected curl target %s\n' "$target" >&2
exit 41
MOCK

cat >"$temp/bin/git" <<'MOCK'
#!/usr/bin/env bash
set -eu
case "$3" in
  rev-parse) printf '%s\n' "$MOCK_COMMIT" ;;
  archive) tar -cf - -C "$MOCK_REPO" VERSION ;;
  *) exit 2 ;;
esac
MOCK

cat >"$temp/bin/sshpass" <<'MOCK'
#!/usr/bin/env bash
set -eu
command="${@: -1}"
command="${command//\/opt\/nebula-api-releases/$MOCK_STATE/nebula-api-releases}"
if [[ "$command" == *'cat >'* ]]; then
  if [[ "$MOCK_MODE" == short-upload ]]; then
    command="${command/cat >/head -c 12 >}"
    bash -c "$command"
    exit 4
  fi
  bash -c "${command/cat >/head -c 12 >}"
  exit 0
fi
exec bash -c "$command"
MOCK

printf '#!/usr/bin/env bash\nexit 0\n' >"$temp/bin/sleep"
chmod +x "$temp/bin/"*

export APP_ENV=production HTTP_ADDRESS=:8080 PUBLIC_APP_URL=https://console.fixture.test
export DATABASE_URL=postgres://fixture:fixture@127.0.0.1:5432/fixture REDIS_URL=redis://127.0.0.1:6379/0
export DATABASE_RUNTIME_URL=postgres://fixture_runtime:fixture@127.0.0.1:5432/fixture
export HTTP_TRUSTED_PROXY_CIDRS=172.31.10.2/32
export CONTROL_MAX_REQUEST_BYTES=1048576 CONTROL_REQUEST_BODY_TIMEOUT_SECONDS=15
export GATEWAY_MAX_REQUEST_BYTES=104857600 GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS=120
export JWT_SIGNING_KEY=fixture-token-with-32-bytes-123456
export AUTH_STATE_HASH_PEPPER="$JWT_SIGNING_KEY" API_KEY_HASH_PEPPER="$JWT_SIGNING_KEY"
export PROVIDER_CREDENTIAL_ENCRYPTION_KEY=MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=
export BOOTSTRAP_TEACHER_NAME=fixture BOOTSTRAP_TEACHER_EMAIL=fixture@example.test BOOTSTRAP_TEACHER_PASSWORD=fixture
for role in STUDENT MENTOR; do
  for number in 1 2 3; do
    for field in NAME EMAIL PASSWORD; do export "TEST_${role}_${number}_${field}=fixture"; done
  done
done
export SMTP_HOST=fixture SMTP_FROM=fixture@example.test CF_TUNNEL_TOKEN=fixture NEBULA_PUBLIC_API_URL=https://api.fixture.test
export DOPPLER_TOKEN=fixture-doppler DEPLOY_SSH_HOST=fixture.test DEPLOY_SSH_PORT=22
export DEPLOY_SSH_USER=fixture DEPLOY_SSH_PASSWORD=fixture DEPLOY_SSH_KNOWN_HOSTS=fixture

fixture() {
  export MOCK_MODE="$1" MOCK_STATE="$temp/$1"
  unset NEBULA_ROLLBACK_COMPATIBLE_COMMIT
  store="$MOCK_STATE/nebula-api-releases"
  live="$MOCK_STATE/nebula-api"
  candidate="$store/releases/$release_id"
  legacy="$store/releases/legacy-$release_id"
  point="$store/restore-points/$release_id"
  mkdir -p "$candidate/scripts" "$candidate/deploy" "$live/deploy"
  cp "$repo/scripts/"{deploy,production-release,backup-release,provision-database-role}.sh "$candidate/scripts/"
  cp "$repo/compose.production.yaml" "$candidate/compose.production.yaml"
  cp "$repo/deploy/docker-default-seccomp-v26.1.4-enosys.json" "$candidate/deploy/"
  printf '1.2.3\n' >"$candidate/VERSION"
  printf '1.2.3\n' >"$live/VERSION"
  cp "$repo/compose.production.yaml" "$live/compose.production.yaml"
  printf 'legacy seccomp artifact\n' >"$live/deploy/docker-default-seccomp-v26.1.4-enosys.json"
  printf 'previous\n' >"$MOCK_STATE/runtime"
  printf 'schema_migrations present\n0077_fixture.sql\n' >"$MOCK_STATE/schema"
}

deploy() { bash "$candidate/scripts/deploy.sh" deploy "$MOCK_COMMIT" >"$MOCK_STATE/result" 2>&1; }
recover() { bash "$candidate/scripts/deploy.sh" recover >>"$MOCK_STATE/result" 2>&1; }
expect_failure() { if "$@"; then printf 'Unexpected success in %s\n' "$MOCK_MODE" >&2; return 1; fi; }

fixture success
deploy
[[ "$(readlink "$live")" == "$candidate" && -s "$legacy/compose.production.yaml" && ! -e "$store/pending" ]]
grep -q '/v1/models$' "$MOCK_STATE/curl-targets"
grep -Fx 'legacy seccomp artifact' "$legacy/deploy/docker-default-seccomp-v26.1.4-enosys.json" >/dev/null
bash "$repo/scripts/backup-release.sh" verify "$point"
bash "$repo/scripts/restore-release.sh" "$point" postgres-fixture redis-fixture
printf 'corruption\n' >>"$point/redis.rdb"
expect_failure bash "$repo/scripts/backup-release.sh" verify "$point"

for scenario in short-upload corrupt-upload; do
  fixture "$scenario"
  expect_failure bash "$repo/scripts/ci-deploy.sh" >"$MOCK_STATE/result" 2>&1
  [[ -d "$live" && ! -L "$live" && ! -e "$store/pending" && ! -e "$MOCK_STATE/commands" ]]
done

fixture database-target
expect_failure deploy
[[ "$(cat "$MOCK_STATE/runtime")" == previous && ! -e "$store/pending" && ! -e "$MOCK_STATE/migration-started" ]]
grep -q 'disagree on the backup and migration target' "$MOCK_STATE/result"

for scenario in backup-error migrate-error public-wrong public-certificate public-redirect \
  public-business-5xx public-business-malformed maintenance-running; do
  fixture "$scenario"
  expect_failure deploy
  [[ "$(readlink "$live")" == "$legacy" && -f "$MOCK_STATE/rollback" && ! -e "$store/pending" ]]
  if [[ "$scenario" == backup-error || "$scenario" == migrate-error ]]; then
    [[ ! -e "$MOCK_STATE/candidate-started" ]]
  fi
  if [[ "$scenario" == backup-error ]]; then
    [[ ! -e "$point" && ! -e "$MOCK_STATE/migration-started" ]]
  fi
done

for scenario in migrate-error-drift public-wrong-drift; do
  fixture "$scenario"
  if [[ "$scenario" == migrate-error-drift ]]; then export NEBULA_ROLLBACK_COMPATIBLE_COMMIT="$MOCK_COMMIT"; fi
  expect_failure deploy
  [[ "$(readlink "$live")" == "$legacy" && -f "$store/pending" && ! -e "$MOCK_STATE/rollback" ]]
  grep -q 'Database recovery required' "$MOCK_STATE/result"
  expect_failure recover
  cp "$point/schema-versions.txt" "$MOCK_STATE/schema"
  recover
  [[ -f "$MOCK_STATE/rollback" && ! -e "$store/pending" ]]
done

fixture public-wrong-drift-compatible
export NEBULA_ROLLBACK_COMPATIBLE_COMMIT="$MOCK_COMMIT"
expect_failure deploy
[[ -f "$MOCK_STATE/rollback" && ! -e "$store/pending" ]]
grep -q 'Restoring only the application' "$MOCK_STATE/result"
grep -q 0078_fixture.sql "$MOCK_STATE/schema"

fixture interrupted
expect_failure deploy
[[ "$(readlink "$live")" == "$candidate" && -f "$store/pending" && ! -e "$MOCK_STATE/rollback" ]]
export MOCK_MODE=recover
recover
[[ "$(readlink "$live")" == "$legacy" && -f "$MOCK_STATE/rollback" && ! -e "$store/pending" ]]

bash "$repo/scripts/fetch-production-configuration.sh" bash -ec '
  [[ -z "${DOPPLER_TOKEN+x}" && "$NEBULA_TERMINAL_PENDING_POLICY" == off &&
     "$NEBULA_BEICHEN_PENDING_CLOSE_AFTER" == 24h &&
     "$NEBULA_PENDING_AUTO_SETTLE" == 0 && "$BEICHEN_PROBES_ENABLED" == false &&
     "$BEICHEN_PROBE_DAILY_LIMIT" == 50 && "$NEBULA_STUDENT_CONCURRENCY_LIMIT" == 3 ]]
'
for flag in \
    NEBULA_STUDENT_CONCURRENCY_LIMIT NEBULA_STUDENT_UNRESOLVED_CREDIT_LIMIT NEBULA_UNRESOLVED_EXPOSURE \
    NEBULA_STUDENT_PENDING_REVIEW_LIMIT NEBULA_STUDENT_PENDING_RESERVE_CREDITS \
    NEBULA_PENDING_AUTO_SETTLE NEBULA_PENDING_AUTO_SETTLE_YUAN NEBULA_PENDING_AUTO_SETTLE_RELATIVE \
    NEBULA_TERMINAL_PENDING_POLICY NEBULA_TERMINAL_PENDING_GRACE_SECONDS NEBULA_TERMINAL_PENDING_BATCH \
    NEBULA_BEICHEN_PENDING_CLOSE_AFTER \
    BEICHEN_PROBES_ENABLED BEICHEN_PROBE_DAILY_LIMIT; do
  grep -qw "$flag" "$MOCK_STATE/doppler"
  grep -q "^  $flag:" "$repo/compose.production.yaml"
done
printf 'Production release, recovery and configuration mocks passed\n'
