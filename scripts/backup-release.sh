#!/usr/bin/env bash

schema_versions_sql() {
  cat <<'SQL'
BEGIN;
SELECT pg_advisory_xact_lock_shared(7823409117) AS migration_lock \gset
SELECT to_regclass('public.schema_migrations') IS NOT NULL AS has_migrations \gset
\if :has_migrations
SELECT 'schema_migrations present';
SELECT version FROM public.schema_migrations ORDER BY version COLLATE "C";
\endif
COMMIT;
SQL
}

read_schema_versions() {
  schema_versions_sql | timeout 30s "$@" exec -T postgres sh -ec '
    export PGPASSWORD="${POSTGRES_PASSWORD:?}"
    exec psql -XqAtw -v ON_ERROR_STOP=1 --host=127.0.0.1 --username="$POSTGRES_USER" --dbname="$POSTGRES_DB"
  '
}

restore_point_checksums() (
  cd -- "$1" || exit
  local kind
  kind="$(sed -n '1p' environment.txt)" || exit
  local files=(environment.txt schema-versions.txt postgres.dump redis.rdb)
  case "$kind" in
    production) ;;
    school) files+=(maintenance-tls.tar) ;;
    *) return 1 ;;
  esac
  sha256sum -- "${files[@]}"
)

verify_restore_point() {
  local actual expected
  actual="$(restore_point_checksums "$1")" || return
  expected="$(cat -- "$1/SHA256SUMS")" || return
  [[ "$actual" == "$expected" ]]
}

create_restore_point() (
  set -Eeuo pipefail
  umask 077
  local destination="$1" kind="$2"
  shift 2
  [[ "$kind" == "production" || "$kind" == "school" ]]
  [[ "$destination" == /* && "$destination" != */ && ! -e "$destination" && ! -L "$destination" ]]
  mkdir -p -- "${destination%/*}"
  local staging
  staging="$(mktemp -d "$destination.partial.XXXXXXXX")"
  trap 'printf "Restore point is incomplete. Inspect restricted staging directory %s\n" "$staging" >&2' ERR

  printf '%s\n%s\n' "$kind" "$(date -u +%FT%TZ)" >"$staging/environment.txt"
  # The caller supplies its Compose command, including the active project and files.
  read_schema_versions "$@" >"$staging/schema-versions.txt"
  printf 'Taking and verifying PostgreSQL backup\n'
  timeout 600s "$@" exec -T postgres sh -ec '
    export PGPASSWORD="${POSTGRES_PASSWORD:?}"
    exec pg_dump --no-password --format=custom --host=127.0.0.1 --username="$POSTGRES_USER" --dbname="$POSTGRES_DB"
  ' >"$staging/postgres.dump"
  test -s "$staging/postgres.dump"
  timeout 600s "$@" exec -T postgres pg_restore --exit-on-error --file=/dev/null <"$staging/postgres.dump"
  read_schema_versions "$@" >"$staging/schema-versions-after.txt"
  cmp -- "$staging/schema-versions.txt" "$staging/schema-versions-after.txt"
  rm -f -- "$staging/schema-versions-after.txt"

  printf 'Taking and verifying Redis RDB backup\n'
  timeout 180s "$@" exec -T redis sh -ec '
    snapshot=$(mktemp)
    trap "rm -f -- \"\$snapshot\"" EXIT
    redis-cli --rdb "$snapshot" >&2
    redis-check-rdb "$snapshot" >/dev/null
    cat -- "$snapshot"
  ' >"$staging/redis.rdb"
  test -s "$staging/redis.rdb"

  if [[ "$kind" == "school" ]]; then
    local backend image volume
    backend="$("$@" ps -a -q backend)"
    [[ -n "$backend" ]]
    image="$(docker inspect --format '{{.Image}}' "$backend")"
    volume="$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/app/maintenance-tls"}}{{.Name}}{{end}}{{end}}' "$backend")"
    [[ "$volume" == "nebula-api_maintenance-tls" ]]
    docker volume inspect "$volume" >/dev/null
    timeout 120s docker run --rm --pull never --network none --user 0:0 --entrypoint tar \
      --mount "type=volume,src=$volume,dst=/identity,readonly" "$image" \
      -C /identity -cpf - . >"$staging/maintenance-tls.tar"
    tar -tf "$staging/maintenance-tls.tar" | grep -Fx './identity.pem' >/dev/null
  fi

  restore_point_checksums "$staging" >"$staging/SHA256SUMS"
  verify_restore_point "$staging"
  mv -T -- "$staging" "$destination"
  sync -f "$destination"
  printf 'Verified restore point retained at %s\n' "$destination"
)

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  set -Eeuo pipefail
  case "${1:-}" in
    create)
      if (($# < 5)) || [[ "$4" != "--" ]]; then
        printf 'Usage: %s create PATH {production|school} -- COMPOSE_COMMAND...\n' "$0" >&2
        exit 2
      fi
      point="$2"
      environment="$3"
      shift 4
      create_restore_point "$point" "$environment" "$@"
      ;;
    verify)
      if [[ $# -ne 2 ]] || ! verify_restore_point "$2"; then
        printf 'Restore point is missing or failed checksum validation\n' >&2
        exit 1
      fi
      printf 'Restore point checksums verified\n'
      ;;
    *)
      printf 'Usage: %s {create PATH KIND -- COMPOSE_COMMAND...|verify PATH}\n' "$0" >&2
      exit 2
      ;;
  esac
fi
