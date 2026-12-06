package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestProbeUsageMigration0066Postgres(t *testing.T) {
	ctx, conn := openMigrationTestDB(t)
	applyMigrationTestBaseline(t, ctx, conn, "0066")
	if _, err := conn.ExecContext(ctx, `INSERT INTO beichen_probe_jobs(provider_id) SELECT id FROM providers WHERE base_url='https://api.beichenapi.com'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Migrate(ctx, conn); err != nil {
			t.Fatal(err)
		}
	}
	var jobs, rows, versions int
	var providerIndex, credentialIndex string
	err := conn.QueryRowContext(ctx, `SELECT (SELECT count(job_id) FROM beichen_probe_jobs),
		(SELECT count(*) FROM beichen_probe_usage),
		(SELECT count(*) FROM schema_migrations WHERE version='0066_beichen_probe_usage.sql'),
		pg_get_indexdef('beichen_probe_usage_provider_time'::regclass),
		pg_get_indexdef('beichen_probe_usage_credential_time'::regclass)`).Scan(
		&jobs, &rows, &versions, &providerIndex, &credentialIndex)
	if err != nil || jobs != 1 || rows != 0 || versions != 1 ||
		!strings.Contains(providerIndex, "(provider_id, checked_at)") ||
		!strings.Contains(credentialIndex, "(credential_id, checked_at)") {
		t.Fatalf("jobs=%d rows=%d versions=%d providerIndex=%q credentialIndex=%q err=%v",
			jobs, rows, versions, providerIndex, credentialIndex, err)
	}
}

func TestProbeTerminalResultsMigration0095Postgres(t *testing.T) {
	ctx, conn := openIsolatedMigrationSchema(t)
	if _, err := conn.ExecContext(ctx, `
CREATE TABLE beichen_probe_usage (id integer PRIMARY KEY);
INSERT INTO beichen_probe_usage VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	migration, err := migrationFiles.ReadFile("migrations/0095_beichen_probe_terminal_results.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	var validated, originalEmpty bool
	if err := conn.QueryRowContext(ctx, `
SELECT convalidated,(SELECT terminal_result IS NULL AND evidence_since IS NULL AND group_id IS NULL
  FROM beichen_probe_usage WHERE id=1)
FROM pg_constraint WHERE conrelid='beichen_probe_usage'::regclass AND conname='beichen_probe_usage_terminal_result_object'`).
		Scan(&validated, &originalEmpty); err != nil || validated || !originalEmpty {
		t.Fatalf("expected an unvalidated constraint and unchanged historical row: validated=%t empty=%t err=%v",
			validated, originalEmpty, err)
	}
	if _, err := conn.ExecContext(ctx, `
INSERT INTO beichen_probe_usage (id,terminal_result,evidence_since,group_id)
VALUES (2,'{"error_code":"endpoint_unsupported","duration_ms":1}',now(),11), (3,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(ctx, "INSERT INTO beichen_probe_usage (id,terminal_result) VALUES (4,'[]')")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "beichen_probe_usage_terminal_result_object" {
		t.Fatalf("the unvalidated constraint must still check new rows: %v", err)
	}
}

func TestProbeRouteHealthMigration0096MetadataOnlyPostgres(t *testing.T) {
	migration, err := migrationFiles.ReadFile("migrations/0096_beichen_probe_route_health.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(migration), "\n") {
		statement := strings.TrimSpace(line)
		if strings.HasPrefix(statement, "--") {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(statement), "CREATE INDEX") {
			t.Fatal("0096 must not build indexes while holding the migration transaction")
		}
	}
	ctx, conn := openIsolatedMigrationSchema(t)
	if _, err := conn.ExecContext(ctx, `
CREATE TABLE beichen_probe_usage (
  id bigint PRIMARY KEY,
  provider_id uuid NOT NULL,
  credential_id uuid NOT NULL,
  model text NOT NULL,
  protocol text NOT NULL,
  job_id uuid,
  checked_at timestamptz NOT NULL,
  status_code integer,
  error_code text,
  retry_at timestamptz,
  terminal_result jsonb,
  credential_revision timestamptz,
  evidence_since timestamptz,
  group_id bigint
);
INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,checked_at)
SELECT value,gen_random_uuid(),gen_random_uuid(),'fixture','openai_compatible',
  now()-value*interval '1 second'
FROM generate_series(1,20000) value`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := conn.ExecContext(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("metadata-only migration took %s on 20,000 rows", elapsed)
	}
	var rows int
	var columns, function bool
	if err := conn.QueryRowContext(ctx, `
SELECT (SELECT count(*) FROM beichen_probe_usage),
  (SELECT count(*)=4 FROM information_schema.columns
    WHERE table_schema=current_schema() AND table_name='beichen_probe_usage'
      AND column_name IN ('upstream_request_id','upstream_key_id','upstream_user_id','dispatched_at')),
  to_regprocedure('beichen_probe_failed_three_days(uuid,uuid,text,text,timestamptz,timestamptz,bigint,timestamptz,timestamptz)') IS NOT NULL`).
		Scan(&rows, &columns, &function); err != nil || rows != 20000 || !columns || !function {
		t.Fatalf("rows=%d columns=%t function=%t err=%v", rows, columns, function, err)
	}
	var indexCount int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pg_indexes
WHERE schemaname=current_schema() AND tablename='beichen_probe_usage'
  AND indexname IN ('beichen_probe_usage_route_observations','beichen_probe_usage_upstream_request')`).
		Scan(&indexCount); err != nil || indexCount != 0 {
		t.Fatalf("0096 created a blocking query index: count=%d err=%v", indexCount, err)
	}
}
