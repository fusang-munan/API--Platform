package db

import (
	"errors"
	"strings"
	"testing"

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
