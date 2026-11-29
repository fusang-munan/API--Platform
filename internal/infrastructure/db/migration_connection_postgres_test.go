package db

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type migrationTrace struct {
	mu      sync.Mutex
	queries map[uint32][]string
}

func (m *migrationTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	pid := conn.PgConn().PID()
	m.queries[pid] = append(m.queries[pid], data.SQL)
	return ctx
}

func (*migrationTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestConcurrentMigrationsHoldOneSessionPostgres(t *testing.T) {
	ctx, fixture := openIsolatedMigrationSchema(t)
	var schema string
	if err := fixture.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(os.Getenv("NEBULA_TEST_POSTGRES"))
	if err != nil {
		t.Fatal("invalid test PostgreSQL URL")
	}
	cfg.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize() + ",public"
	trace := &migrationTrace{queries: make(map[uint32][]string)}
	cfg.Tracer = trace
	database := stdlib.OpenDB(*cfg)
	defer database.Close()
	database.SetMaxOpenConns(4)

	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-start; results <- Migrate(ctx, database) }()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}

	migrationRuns, writeSessions := 0, 0
	for _, statements := range trace.queries {
		log := strings.Join(statements, "\n")
		if !strings.Contains(log, "SELECT pg_advisory_lock($1)") {
			t.Fatal("a PostgreSQL session executed queries outside the migration lock")
		}
		migrationRuns++
		lock := strings.Index(log, "SELECT pg_advisory_lock($1)")
		history := strings.Index(log, "SELECT version,checksum_sha256 FROM schema_migrations")
		unlock := strings.LastIndex(log, "SELECT pg_advisory_unlock($1)")
		if lock < 0 || history < lock || unlock < history {
			t.Fatal("migration history and unlock did not use the locked session")
		}
		if write := strings.Index(log, "INSERT INTO schema_migrations(version,checksum_sha256)"); write >= 0 {
			writeSessions++
			if write < history || write > unlock {
				t.Fatal("migration writes occurred outside the locked session")
			}
		}
	}
	if migrationRuns != 2 || writeSessions != 1 {
		t.Fatalf("lock sessions=%d, write sessions=%d", migrationRuns, writeSessions)
	}
	if err := VerifyMigrations(ctx, database); err != nil {
		t.Fatal(err)
	}
}
