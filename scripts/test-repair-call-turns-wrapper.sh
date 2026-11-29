#!/usr/bin/env bash
set -Eeuo pipefail

source_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
fixture="$(mktemp -d -t nebula-repair-wrapper.XXXXXXXX)"
case "$fixture" in */nebula-repair-wrapper.*) ;; *) exit 2 ;; esac
trap 'rm -rf -- "$fixture"' EXIT

mkdir -p "$fixture/bin" "$fixture/repo/scripts"
cp -- "$source_root/scripts/repair-call-turns.sh" "$fixture/repo/scripts/"
printf '1.2.3\n' >"$fixture/repo/VERSION"
printf 'DATABASE_URL=postgres://fixture:fixture@127.0.0.1:5432/fixture\n' >"$fixture/repo/.env.local"
cat >"$fixture/bin/docker" <<'MOCK'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$REPAIR_DOCKER_LOG"
MOCK
chmod +x "$fixture/bin/docker"
export PATH="$fixture/bin:$PATH"
export REPAIR_DOCKER_LOG="$fixture/docker.log"
wrapper="$fixture/repo/scripts/repair-call-turns.sh"

run_case() {
  local expected="$1"
  shift
  local output code=0
  : >"$REPAIR_DOCKER_LOG"
  output="$(bash "$wrapper" "$@" 2>&1)" || code=$?
  if [[ "$code" != "$expected" ]]; then
    printf 'Arguments [%s] exited %s, expected %s\n%s\n' "$*" "$code" "$expected" "$output" >&2
    return 1
  fi
  CASE_OUTPUT="$output"
}

assert_no_docker() {
  if [[ -s "$REPAIR_DOCKER_LOG" ]]; then
    printf 'Invalid arguments reached Docker: %s\n' "$(cat "$REPAIR_DOCKER_LOG")" >&2
    return 1
  fi
}

for bad in --dryrun --dry-run=true --apply --unknown; do
  run_case 2 "$bad"
  assert_no_docker
done
for args in \
    '--dry-run extra' 'extra' '--dry-run --dry-run' '--help extra' \
    '--dry-run -h' '--dry-run --help' '-h --dry-run' '--help --dry-run'; do
  read -r -a values <<<"$args"
  run_case 2 "${values[@]}"
  assert_no_docker
done

for help in -h --help; do
  run_case 0 "$help"
  assert_no_docker
  [[ "$CASE_OUTPUT" == Usage:* ]]
done

run_case 0 --dry-run
[[ "$(cat "$REPAIR_DOCKER_LOG")" == *'migrate --dry-run' ]]

run_case 0
[[ "$(cat "$REPAIR_DOCKER_LOG")" != *'--dry-run' ]]

printf 'Repair wrapper argument regression passed\n'
