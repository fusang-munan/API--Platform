#!/usr/bin/env bash
set +x

# Idempotently create or refresh the runtime login without touching existing data.
provision_database_runtime_role() {
  python3 - "${POSTGRES_USER:-}" "${POSTGRES_DB:-}" <<'PY' |
import os
import re
import sys
from urllib.parse import parse_qsl, unquote, urlsplit

admin_user, database_name = sys.argv[1:3]
runtime = urlsplit(os.environ["DATABASE_RUNTIME_URL"])
runtime_user = unquote(runtime.username or "")
runtime_password = unquote(runtime.password or "")
runtime_name = unquote(runtime.path.lstrip("/"))

if not re.fullmatch(r"[a-z_][a-z0-9_]{0,62}", runtime_user):
    raise SystemExit("DATABASE_RUNTIME_URL must use a lowercase PostgreSQL role name")
if not runtime_password or any(ch in runtime_password for ch in "\r\n\0"):
    raise SystemExit("DATABASE_RUNTIME_URL must contain a safe password")
if runtime_name != database_name or runtime_user == admin_user:
    raise SystemExit("DATABASE_RUNTIME_URL must name the same database and a distinct role")
if any(key.lower() in {"host", "hostaddr", "port", "user", "password", "dbname",
                       "database", "service", "servicefile", "options", "search_path"}
       for key, _ in parse_qsl(runtime.query, keep_blank_values=True)):
    raise SystemExit("DATABASE_RUNTIME_URL must not override the Compose target")

def ident(value):
    return '"' + value.replace('"', '""') + '"'

def literal(value):
    return "'" + value.replace("'", "''") + "'"

admin = ident(admin_user)
role = ident(runtime_user)
password = literal(runtime_password)
database = ident(database_name)

print("BEGIN;")
print("DO $provision$ BEGIN")
print("IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = " + literal(runtime_user) + ") THEN")
print("EXECUTE format('CREATE ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS', "
      + literal(runtime_user) + ", " + password + ");")
print("ELSE")
print("EXECUTE format('ALTER ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS', "
      + literal(runtime_user) + ", " + password + ");")
print("END IF; END $provision$;")
print(f"REVOKE ALL PRIVILEGES ON DATABASE {database} FROM {role};")
print(f"GRANT CONNECT ON DATABASE {database} TO {role};")
print(f"REVOKE CREATE ON SCHEMA public FROM {role};")
print(f"GRANT USAGE ON SCHEMA public TO {role};")
print(f"GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA public TO {role};")
print("DO $migration_acl$ BEGIN IF to_regclass('public.schema_migrations') IS NOT NULL THEN")
print(f"EXECUTE format('REVOKE INSERT,UPDATE,DELETE ON TABLE public.schema_migrations FROM %I', {literal(runtime_user)});")
print(f"EXECUTE format('GRANT SELECT ON TABLE public.schema_migrations TO %I', {literal(runtime_user)});")
print("END IF; END $migration_acl$;")
print(f"GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA public TO {role};")
print(f"GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA public TO {role};")
print(f"ALTER DEFAULT PRIVILEGES FOR ROLE {admin} IN SCHEMA public "
      f"GRANT SELECT,INSERT,UPDATE,DELETE ON TABLES TO {role};")
print(f"ALTER DEFAULT PRIVILEGES FOR ROLE {admin} IN SCHEMA public "
      f"GRANT USAGE,SELECT ON SEQUENCES TO {role};")
print(f"ALTER DEFAULT PRIVILEGES FOR ROLE {admin} IN SCHEMA public "
      f"GRANT EXECUTE ON FUNCTIONS TO {role};")
print("COMMIT;")
PY
    "${compose[@]}" exec -T postgres psql -X -q -v ON_ERROR_STOP=1 \
      --username "$POSTGRES_USER" --dbname "$POSTGRES_DB"
}
