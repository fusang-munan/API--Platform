package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const migrationLockID int64 = 7_823_409_117
const checksummedMigrationsStart = "0078_"

type migrationFile struct {
	name, checksum, script string
}

var embeddedMigrations = sync.OnceValues(func() ([]migrationFile, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	files := make([]migrationFile, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		// Worktrees on Windows can use CRLF for the same tracked SQL.
		script := strings.ReplaceAll(string(data), "\r\n", "\n")
		files = append(files, migrationFile{name, fmt.Sprintf("%x", sha256.Sum256([]byte(script))), script})
	}
	return files, nil // embed.FS.ReadDir returns entries in filename order.
})

func Migrate(ctx context.Context, database *sql.DB) (migrationErr error) {
	files, err := embeddedMigrations()
	if err != nil {
		return err
	}
	connection, err := database.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open migration connection: %w", err)
	}
	defer connection.Close()
	if _, err := connection.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		// On an interrupted response we cannot know if the session got the lock.
		_ = connection.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("lock migrations: %w", err)
	}
	defer func() {
		unlockContext, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var unlocked bool
		if err := connection.QueryRowContext(unlockContext, "SELECT pg_advisory_unlock($1)", migrationLockID).Scan(&unlocked); err != nil || !unlocked {
			_ = connection.Raw(func(any) error { return driver.ErrBadConn })
			migrationErr = errors.Join(migrationErr, fmt.Errorf("could not confirm migration lock release"), err)
		}
	}()

	history, err := prepareMigrationHistory(ctx, connection, files)
	if err != nil {
		return fmt.Errorf("prepare migration history: %w", err)
	}
	for _, file := range files {
		if _, applied := history[file.name]; applied {
			continue
		}
		if err := applyMigration(ctx, connection, file); err != nil {
			return fmt.Errorf("apply migration %s: %w", file.name, err)
		}
	}
	return nil
}

// VerifyMigrations checks the schema required by this binary without changing it.
// A newer schema can only be used by an older release after an operator reviews compatibility.
func VerifyMigrations(ctx context.Context, database *sql.DB) error {
	files, err := embeddedMigrations()
	if err != nil {
		return err
	}
	history, err := readMigrationHistory(ctx, database)
	if err != nil {
		return fmt.Errorf("read migration history: %w", err)
	}
	for _, file := range files {
		saved, exists := history[file.name]
		if !exists {
			return fmt.Errorf("migration %s is missing; run nebula-migrate", file.name)
		}
		if !saved.Valid || saved.String != file.checksum {
			return fmt.Errorf("migration %s checksum is missing or differs", file.name)
		}
	}
	return nil
}

func prepareMigrationHistory(ctx context.Context, connection *sql.Conn, files []migrationFile) (map[string]sql.NullString, error) {
	tx, err := connection.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations(version varchar(128) PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now(), checksum_sha256 text);
ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum_sha256 text`); err != nil {
		return nil, err
	}
	history, err := readMigrationHistory(ctx, tx)
	if err != nil {
		return nil, err
	}
	known := make(map[string]migrationFile, len(files))
	for _, file := range files {
		known[file.name] = file
	}
	baselined := 0
	for name, saved := range history {
		file, exists := known[name]
		if !exists {
			return nil, fmt.Errorf("database contains migration %s which is absent from this release", name)
		}
		if saved.Valid {
			if saved.String != file.checksum {
				return nil, fmt.Errorf("migration %s checksum mismatch; use a forward migration", name)
			}
			continue
		}
		if name >= checksummedMigrationsStart {
			return nil, fmt.Errorf("migration %s is missing its required checksum", name)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schema_migrations SET checksum_sha256=$2 WHERE version=$1`, name, file.checksum); err != nil {
			return nil, err
		}
		baselined++
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if baselined > 0 {
		slog.Warn("recorded release checksums for legacy migration history without replay", "versions", baselined)
	}
	return history, nil
}

func applyMigration(ctx context.Context, connection *sql.Conn, file migrationFile) error {
	tx, err := connection.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	runScript := true
	if file.name == "0001_v06_baseline.sql" {
		runScript, err = databaseIsEmpty(ctx, tx)
		if err != nil {
			return err
		}
		if !runScript {
			if err := validateV06Fingerprint(ctx, tx); err != nil {
				return err
			}
		}
	}
	if runScript {
		if _, err := tx.ExecContext(ctx, file.script); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version,checksum_sha256) VALUES($1,$2)", file.name, file.checksum); err != nil {
		return fmt.Errorf("record migration: %w", err)
	}
	return tx.Commit()
}

type queryRows interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readMigrationHistory(ctx context.Context, database queryRows) (map[string]sql.NullString, error) {
	rows, err := database.QueryContext(ctx, `SELECT version,checksum_sha256 FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := make(map[string]sql.NullString)
	for rows.Next() {
		var version string
		var checksum sql.NullString
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, err
		}
		history[version] = checksum
	}
	return history, rows.Err()
}

type migrationQueryer interface {
	queryRows
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func databaseIsEmpty(ctx context.Context, database migrationQueryer) (bool, error) {
	var count int
	err := database.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_type='BASE TABLE' AND table_name<>'schema_migrations'`).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("inspect database: %w", err)
	}
	return count == 0, nil
}

func validateV06Fingerprint(ctx context.Context, database migrationQueryer) error {
	required := []string{"api_key_audits", "api_key_models", "api_keys", "mentor_project_applications", "model_bindings", "models", "organization_members", "organizations", "project_members", "projects", "providers", "users"}
	rows, err := database.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema=current_schema() AND table_type='BASE TABLE' AND table_name<>'schema_migrations' ORDER BY table_name`)
	if err != nil {
		return fmt.Errorf("inspect existing schema: %w", err)
	}
	defer rows.Close()
	actual := make([]string, 0, len(required))
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return fmt.Errorf("scan existing schema: %w", err)
		}
		actual = append(actual, table)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read existing schema: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close existing schema query: %w", err)
	}
	if strings.Join(actual, ",") != strings.Join(required, ",") {
		return fmt.Errorf("database schema is not the exact v0.6 baseline: found [%s]", strings.Join(actual, ", "))
	}
	var newColumns int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND ((table_name='projects' AND column_name='monthly_credit_quota_milli') OR (table_name='models' AND column_name='credit_multiplier_milli') OR (table_name='api_keys' AND column_name='requested_monthly_credit_quota_milli'))`).Scan(&newColumns); err != nil {
		return fmt.Errorf("inspect v0.7 columns: %w", err)
	}
	if newColumns != 0 {
		return fmt.Errorf("database contains a partial v0.7 schema")
	}
	return nil
}
