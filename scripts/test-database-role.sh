#!/usr/bin/env bash
set +x
set -Eeuo pipefail

case "${PGHOST:-}" in
  127.0.0.1|::1) ;;
  *) printf 'A dedicated loopback PostgreSQL fixture is required\n' >&2; exit 2 ;;
esac
[[ "${PGDATABASE:-}" =~ ^nebula_test_[a-zA-Z0-9_]+$ ]]
: "${PGPORT:?}" "${PGUSER:?}"
unset PGHOSTADDR
python_path="$(command -v python || command -v python3)"
python_bin="$(mktemp -d)"
printf '#!/bin/sh\nexec "%s" "$@"\n' "$python_path" >"$python_bin/python3"
chmod 700 "$python_bin/python3"
PATH="$python_bin:$PATH"

psql_admin=(psql -XqwAt -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" -d "$PGDATABASE" -v ON_ERROR_STOP=1)
role="nebula_runtime_${BASHPID:-$$}"
password="fixture-runtime-password-${BASHPID:-$$}"
table="role_probe_${BASHPID:-$$}"

cleanup() {
  "${psql_admin[@]}" -c "DROP TABLE IF EXISTS public.\"$table\"; DROP ROLE IF EXISTS \"$role\";" >/dev/null 2>&1 || true
  rm -rf -- "$python_bin"
}
trap cleanup EXIT

"${psql_admin[@]}" -c "CREATE TABLE public.\"$table\"(id int PRIMARY KEY, note text); INSERT INTO public.\"$table\" VALUES (1,'preserved');"
before="$("${psql_admin[@]}" -c 'SELECT count(*) FROM users')"

compose=(psql_wrapper)
psql_wrapper() {
  [[ "$1" == exec && "$2" == -T && "$3" == postgres && "$4" == psql ]]
  shift 4
  psql -X -q -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" -d "$PGDATABASE" "$@"
}
source "$(dirname -- "${BASH_SOURCE[0]}")/provision-database-role.sh"
export POSTGRES_USER="$PGUSER" POSTGRES_DB="$PGDATABASE"
export DATABASE_RUNTIME_URL="postgres://$role:$password@postgres:5432/$PGDATABASE?sslmode=disable"
provision_database_runtime_role
provision_database_runtime_role

after="$("${psql_admin[@]}" -c 'SELECT count(*) FROM users')"
[[ "$before" == "$after" ]]
flags="$("${psql_admin[@]}" -c "SELECT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls FROM pg_roles WHERE rolname='$role'")"
[[ "$flags" == t ]]

runtime=(psql -XqwAt -h "$PGHOST" -p "$PGPORT" -U "$role" -d "$PGDATABASE" -v ON_ERROR_STOP=1)
export PGPASSWORD="$password"
[[ "$("${runtime[@]}" -c "SELECT note FROM public.\"$table\" WHERE id=1")" == preserved ]]
if "${runtime[@]}" -c "CREATE TABLE public.\"${table}_denied\"(id int)" >/dev/null 2>&1; then
  printf 'Runtime role unexpectedly created a table\n' >&2
  exit 1
fi
if "${runtime[@]}" -c 'DELETE FROM schema_migrations' >/dev/null 2>&1; then
  printf 'Runtime role unexpectedly modified migration history\n' >&2
  exit 1
fi
[[ "$("${runtime[@]}" -c 'SELECT count(*) FROM users')" == "$after" ]]
unset PGPASSWORD
printf 'Database runtime role is isolated; existing data preserved\n'
