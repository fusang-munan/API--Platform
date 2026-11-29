#!/usr/bin/env bash

release_id_pattern='^([a-f0-9]{40}|[a-f0-9]{64})-[A-Za-z0-9]{8}$'
app_services=(backend maintenance provider-catalog cloudflared)

fail_release() {
  printf '%s\n' "$*" >&2
  return 1
}

select_release() {
  local directory="$1" folder="${1##*/}"
  local version
  version="$(tr -d '\r\n' <"$directory/VERSION")" || return
  if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    fail_release "Invalid VERSION in $directory"
    return 1
  fi
  export NEBULA_VERSION="$version"
  export NEBULA_IMAGE_TAG="$version"
  export NEBULA_RELEASE_ID=""
  if [[ "$folder" =~ $release_id_pattern ]]; then
    export NEBULA_IMAGE_TAG="$version-$folder"
    export NEBULA_RELEASE_ID="$folder"
  fi
  compose=(docker compose --project-name "$compose_project" --project-directory "$directory" --file "$directory/compose.production.yaml")
}

wait_for_service() {
  local service="$1" expected="$2" container status
  for _ in {1..60}; do
    container="$("${compose[@]}" ps -a -q "$service")" || return
    if [[ -n "$container" ]]; then
      status="$(docker inspect --format '{{if not .State.Running}}{{.State.Status}}{{else if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$container")" || return
      if [[ "$status" == "$expected" ]]; then
        return 0
      fi
      case "$status" in
        running|unhealthy|exited|dead)
          fail_release "Service $service is $status; expected $expected"
          return 1
          ;;
      esac
    fi
    sleep 2
  done
  fail_release "Service $service did not reach $expected"
}

confirm_database_target() {
  if ! printf '%s\n' "$POSTGRES_USER" "$POSTGRES_DB" "$POSTGRES_PASSWORD" |
    timeout 15s "${compose[@]}" exec -T postgres sh -ec '
      IFS= read -r expected_user
      IFS= read -r expected_database
      IFS= read -r expected_password
      test "$POSTGRES_USER" = "$expected_user"
      test "$POSTGRES_DB" = "$expected_database"
      test "$POSTGRES_PASSWORD" = "$expected_password"
    '; then
    fail_release "The running PostgreSQL container and deployment configuration disagree on the backup and migration target"
    return 1
  fi
}

probe_ready() {
  local origin="$1" scheme="$2" release="$3"
  curl --disable --fail --silent --noproxy '*' --proto "=$scheme" --connect-timeout 2 --max-time 5 --max-redirs 0 \
    --header 'Cache-Control: no-cache' --write-out '\n%{http_code}' \
    "$origin/health/ready?release_probe=${release:-previous}" |
    python3 -c '
import json
import sys

body, _, code = sys.stdin.read().rpartition("\n")
try:
    data = json.loads(body)
    checks = data["checks"]
    release = sys.argv[1]
    healthy = (code == "200" and data["status"] == "ok"
               and checks["postgres"] == "ok" and checks["redis"] == "ok"
               and (not release or (data.get("release") == release and checks["schema"] == "ok")))
except (KeyError, TypeError, ValueError):
    healthy = False
raise SystemExit(0 if healthy else 1)
' "$release"
}

probe_business() {
  local origin="$1" scheme="$2"
  curl --disable --silent --show-error --noproxy '*' --proto "=$scheme" \
    --connect-timeout 2 --max-time 5 --max-redirs 0 \
    --header 'Accept: application/json' --header 'Cache-Control: no-cache' \
    --write-out '\n%{http_code}' "$origin/v1/models" |
    python3 -c '
import json
import sys

body, separator, code = sys.stdin.read().rpartition("\n")
if not separator or code.strip() != "401":
    raise SystemExit(1)
try:
    error = json.loads(body)["error"]
    valid = (error["type"] == "authentication_error"
             and error["code"] == "invalid_api_key"
             and error["param"] is None
             and isinstance(error["message"], str)
             and bool(error["message"].strip()))
except (KeyError, TypeError, ValueError):
    valid = False
raise SystemExit(0 if valid else 1)
'
}

wait_for_release() {
  local origin="$1" scheme="$2" release="$3"
  for _ in {1..36}; do
    if probe_ready "$origin" "$scheme" "$release" &&
      probe_business "$origin" "$scheme"; then
      return 0
    fi
    sleep 3
  done
  fail_release "Readiness, release identity or gateway authentication route failed for $origin (TLS verification is required for HTTPS; /v1/models must return its standard unauthenticated 401)"
}

replace_release_link() {
  local target="$1" link="$2" staging
  staging="$(mktemp -d "${link%/*}/.nebula-release-link.XXXXXXXX")" || return
  ln -sT -- "$target" "$staging/link" || return
  mv -Tf -- "$staging/link" "$link" || return
  rmdir -- "$staging"
}

adopt_legacy_directory() {
  local legacy="$release_store/releases/legacy-$1"
  if [[ ! -s "$live_root/VERSION" || ! -s "$live_root/compose.production.yaml" ]]; then
    fail_release "Legacy $live_root is incomplete"
    return 1
  fi
  # Atomically exchange the real directory with a link to its new location.
  # Both the old pathname and the seccomp file stay usable through the switch.
  ln -sT -- "$legacy" "$legacy" || return
  python3 - "$live_root" "$legacy" <<'PY'
import ctypes
import os
import sys

try:
    exchange = ctypes.CDLL(None, use_errno=True).renameat2
except AttributeError:
    raise SystemExit("Atomic exchange is unavailable; the existing release was left in place")
exchange.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
if exchange(-100, os.fsencode(sys.argv[1]), -100, os.fsencode(sys.argv[2]), 2) != 0:
    raise SystemExit("Could not atomically adopt the legacy release: " + os.strerror(ctypes.get_errno()))
PY
}

mark_phase() {
  printf '%s\n' "$2" >"$1/.phase" && mv -Tf -- "$1/.phase" "$1/phase" && sync -f "$1"
}

pin_previous_images() {
  local journal="$1" id="$2" service container details running image alias
  : >"$journal/services"
  printf 'services:\n' >"$journal/rollback-compose.yaml"
  for service in "${app_services[@]}"; do
    container="$("${compose[@]}" ps -a -q "$service")" || return
    [[ -n "$container" ]] || continue
    details="$(docker inspect --format '{{.State.Running}} {{.Image}}' "$container")" || return
    read -r running image <<<"$details"
    [[ "$running" == "true" || "$running" == "false" ]] || fail_release "Cannot determine state for $service" || return
    [[ "$running" == "true" ]] || continue
    [[ -n "$(cat "$journal/previous")" ]] || fail_release "Running $service has no prior release source" || return
    [[ "$image" =~ ^sha256:[a-f0-9]{64}$ ]] || fail_release "Cannot identify rollback image for $service" || return
    alias="nebula-api-rollback:$id-$service"
    docker image tag "$image" "$alias" || return
    printf '%s\n' "$service" >>"$journal/services" || return
    printf '  %s:\n    image: %s\n' "$service" "$alias" >>"$journal/rollback-compose.yaml" || return
  done
}

rollback_release() {
  local id journal phase previous point active diff_status=0 service
  id="$(cat "$pending")" || return
  [[ "$id" =~ $release_id_pattern ]] || fail_release "Invalid pending release journal" || return
  journal="$release_store/transactions/$id"
  point="$release_store/restore-points/$id"
  phase="$(cat "$journal/phase")" || return
  case "$phase" in
    complete|rolled-back) rm -f -- "$pending"; return ;;
    prepared|migrating|migrated) ;;
    *) fail_release "Unknown release journal phase: $phase"; return 1 ;;
  esac
  previous="$(cat "$journal/previous")" || return
  if [[ -n "$previous" && ( "$previous" != "$release_store/releases/"* || ! -s "$previous/compose.production.yaml" ) ]]; then
    fail_release "Prior release source is unavailable: $previous"
    return 1
  fi
  if [[ -e "$live_root" || -L "$live_root" ]]; then
    active="$(realpath -e -- "$live_root")" || return
    if [[ ! -L "$live_root" || ( "$active" != "$previous" && "$active" != "$release_store/releases/$id" ) ]]; then
      fail_release "Active source changed outside the pending release; inspect $pending"
      return 1
    fi
  fi

  select_release "$release_store/releases/$id" || return
  printf 'Recovering release %s at phase %s\n' "$id" "$phase" >&2
  "${compose[@]}" stop -t 40 "${app_services[@]}" || return
  if [[ -n "$previous" ]]; then
    replace_release_link "$previous" "$live_root" || return
  fi
  if [[ "$phase" != "prepared" ]]; then
    "${compose[@]}" stop -t 5 migrate || return
    if confirm_database_target && verify_restore_point "$point" &&
        read_schema_versions "${compose[@]}" >"$journal/schema-versions-observed.txt"; then
      cmp -s -- "$point/schema-versions.txt" "$journal/schema-versions-observed.txt" || diff_status=$?
    else
      diff_status=2
    fi
  fi
  if ((diff_status)); then
    # Opt in only for the exact reviewed commit after a confirmed, complete migration.
    if [[ "$diff_status" != 1 || "$phase" != "migrated" || "$(cat "$journal/compatible")" != "yes" ]]; then
      printf 'Database recovery required. Application remains stopped. Verify the database and retained restore point %s before recovery.\n' "$point" >&2
      return 1
    fi
    printf 'The database schema advanced. Compatibility was reviewed for this commit. Restoring only the application.\n' >&2
  fi

  local services=()
  mapfile -t services <"$journal/services" || return
  if ((${#services[@]} > 0)); then
    select_release "$previous" || return
    # Do not run an older migrate image. The database was checked above
    # before starting these already-deployed, pinned application images.
    "${compose[@]}" --file "$journal/rollback-compose.yaml" up -d --no-build --pull never --no-deps --force-recreate "${services[@]}" || return
    for service in "${services[@]}"; do
      case "$service" in
        backend)
          wait_for_release http://127.0.0.1:8080 http "$NEBULA_RELEASE_ID" || return
          ;;
        maintenance)
          if [[ -n "$NEBULA_RELEASE_ID" ]]; then
            wait_for_service maintenance healthy || return
          fi
          ;;
        cloudflared)
          wait_for_release "$public_api_origin" https "$NEBULA_RELEASE_ID" || return
          ;;
      esac
    done
    printf 'Prior application release restored: %s\n' "$previous" >&2
  else
    printf 'There were no running application containers to restore.\n' >&2
  fi
  mark_phase "$journal" rolled-back && rm -f -- "$pending"
}

release_exit() {
  local code=$?
  trap - EXIT
  if ((code != 0 && release_in_progress)); then
    if ! rollback_release; then
      printf 'Release recovery is pending. Journal retained at %s\n' "$pending" >&2
    fi
  fi
  exit "$code"
}

release_main() {
  local action="${1:-}" commit="${2:-}" id="${package_root##*/}"
  local journal previous postgres_container postgres_running migrate_container migrate_code compatible pending_file
  release_store="$(dirname -- "$(dirname -- "$package_root")")"
  live_root="${release_store%/nebula-api-releases}/nebula-api"
  pending="$release_store/pending"
  release_in_progress=0
  [[ "${release_store##*/}" == "nebula-api-releases" && "$package_root" == "$release_store/releases/"* ]] ||
    fail_release "Use a verified source directory under /opt/nebula-api-releases/releases"

  case "$action" in
    deploy)
      [[ $# -eq 2 && "$id" =~ $release_id_pattern && "${id%-*}" == "$commit" ]] ||
        fail_release "A verified release id and Git commit are required"
      ;;
    recover)
      [[ $# -eq 1 ]] || fail_release "Usage: deploy.sh recover"
      ;;
    *) fail_release "Usage: deploy.sh {deploy COMMIT|recover}" ;;
  esac
  mkdir -p -- "$release_store/transactions" "$release_store/restore-points"
  exec 9>"$release_store/lock"
  flock -n 9 || fail_release "A release or recovery is already in progress"
  if [[ -e "$pending" ]]; then
    rollback_release || fail_release "Unresolved release recovery must be completed first"
  fi
  if [[ "$action" == "recover" ]]; then
    return 0
  fi

  select_release "$package_root"
  test -s "$package_root/deploy/docker-default-seccomp-v26.1.4-enosys.json"
  "${compose[@]}" config --quiet
  "${compose[@]}" pull --quiet postgres redis cloudflared
  printf 'Building the staged backend image %s\n' "$NEBULA_IMAGE_TAG"
  "${compose[@]}" build backend

  if [[ ! -L "$live_root" && -d "$live_root" ]]; then
    adopt_legacy_directory "$id"
  fi
  previous=""
  if [[ -e "$live_root" || -L "$live_root" ]]; then
    previous="$(realpath -e -- "$live_root")"
    [[ -L "$live_root" && "$previous" == "$release_store/releases/"* && -s "$previous/compose.production.yaml" ]] ||
      fail_release "Existing release path is not a managed, complete release"
    [[ "$previous" != "$package_root" ]] || fail_release "This release is already selected; upload a new staged release"
  fi
  postgres_container="$("${compose[@]}" ps -a -q postgres)"
  if [[ -n "$postgres_container" ]]; then
    postgres_running="$(docker inspect --format '{{.State.Running}}' "$postgres_container")"
    if [[ "$postgres_running" == "true" ]]; then
      confirm_database_target
    fi
  fi

  journal="$release_store/transactions/$id"
  mkdir -- "$journal"
  printf '%s\n' "$previous" >"$journal/previous"
  compatible=no
  if [[ "${NEBULA_ROLLBACK_COMPATIBLE_COMMIT:-}" == "$commit" ]]; then
    compatible=yes
  fi
  printf '%s\n' "$compatible" >"$journal/compatible"
  pin_previous_images "$journal" "$id"
  mark_phase "$journal" prepared
  trap release_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  trap 'exit 129' HUP

  pending_file="$(mktemp "$release_store/.pending.XXXXXXXX")"
  printf '%s\n' "$id" >"$pending_file"
  mv -Tf -- "$pending_file" "$pending"
  release_in_progress=1
  sync -f "$release_store"
  "${compose[@]}" stop -t 40 "${app_services[@]}"
  replace_release_link "$package_root" "$live_root"
  "${compose[@]}" up -d --no-recreate postgres redis
  wait_for_service postgres healthy
  wait_for_service redis healthy
  confirm_database_target
  create_restore_point "$release_store/restore-points/$id" production "${compose[@]}"
  provision_database_runtime_role

  printf 'Running database migration\n'
  mark_phase "$journal" migrating
  "${compose[@]}" up -d --no-build --no-deps --force-recreate migrate
  migrate_container="$("${compose[@]}" ps -a -q migrate)"
  [[ -n "$migrate_container" ]] || fail_release "Migration container was not created"
  migrate_code="$(timeout 150s docker wait "$migrate_container")"
  if [[ "$migrate_code" != "0" || "$(docker inspect --format '{{.State.Status}} {{.State.ExitCode}}' "$migrate_container")" != "exited 0" ]]; then
    fail_release "Migration container did not exit successfully (exit code $migrate_code)"
  fi
  mark_phase "$journal" migrated
  provision_database_runtime_role

  printf 'Starting backend, maintenance worker and provider catalog worker\n'
  "${compose[@]}" up -d --no-build backend maintenance provider-catalog
  wait_for_service backend healthy
  wait_for_release http://127.0.0.1:8080 http "$NEBULA_RELEASE_ID"
  wait_for_service maintenance healthy
  wait_for_service provider-catalog running
  "${compose[@]}" up -d --no-build cloudflared
  wait_for_release "$public_api_origin" https "$NEBULA_RELEASE_ID"
  "${compose[@]}" ps
  mark_phase "$journal" complete
  release_in_progress=0
  rm -f -- "$pending"
  printf 'Nebula %s is ready at %s (release %s)\n' "$NEBULA_VERSION" "$public_api_origin" "$NEBULA_RELEASE_ID"
}
