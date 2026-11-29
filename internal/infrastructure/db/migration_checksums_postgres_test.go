package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestMigrationChecksumsPostgres(t *testing.T) {
	ctx, database := openIsolatedMigrationSchema(t)
	applyMigrationTestBaseline(t, ctx, database, "0078_")

	for range 2 {
		if err := Migrate(ctx, database); err != nil {
			t.Fatalf("upgrade and rerun migration runner: %v", err)
		}
	}
	if err := VerifyMigrations(ctx, database); err != nil {
		t.Fatal(err)
	}
	files, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	history, err := readMigrationHistory(ctx, database)
	if err != nil || len(history) != len(files) || !history["0078_migration_checksums.sql"].Valid {
		t.Fatalf("incomplete checksum history: %v", err)
	}
	for _, f := range files {
		if history[f.name].String != f.checksum {
			t.Fatalf("missing or incorrect checksum for %s", f.name)
		}
	}

	for _, tc := range []struct {
		name       string
		checksum   any
		code       string
		constraint string
	}{
		{"missing checksum", nil, "23502", ""},
		{"short checksum", "abcd", "23514", "schema_migrations_sha256_check"},
		{"uppercase checksum", strings.Repeat("A", 64), "23514", "schema_migrations_sha256_check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := database.ExecContext(ctx, `INSERT INTO schema_migrations(version,checksum_sha256) VALUES('fixture.sql',$1)`, tc.checksum)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code ||
				(tc.constraint != "" && pgErr.ConstraintName != tc.constraint) {
				t.Fatalf("unexpected checksum constraint result: %v", err)
			}
		})
	}

	_, err = database.ExecContext(ctx, `
		UPDATE schema_migrations SET checksum_sha256=$1 WHERE version='0078_migration_checksums.sql'
	`, strings.Repeat("0", 64))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyMigrations(ctx, database); err == nil || !strings.Contains(err.Error(), "0078_migration_checksums.sql checksum") {
		t.Fatalf("read-only verification accepted a modified digest: %v", err)
	}
	if err := Migrate(ctx, database); err == nil || !strings.Contains(err.Error(), "0078_migration_checksums.sql checksum mismatch") {
		t.Fatalf("migration runner accepted a modified digest: %v", err)
	}
}
