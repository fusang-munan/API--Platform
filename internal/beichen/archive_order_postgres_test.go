package beichen

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/starprince1234/Nebula-api/internal/testutil"
)

func newArchiveTestDB(t *testing.T) (context.Context, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("NEBULA_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires a disposable local nebula_test database")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Host != "127.0.0.1" || !testutil.IsIsolatedPostgresDatabase(config.Database) ||
		(config.User != "nebula_qa" && config.User != "nebula_test") || config.TLSConfig != nil || len(config.Fallbacks) != 0 {
		t.Fatal("requires the loopback nebula_test database with a test role and sslmode=disable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = admin.Close() })
	schema := pgx.Identifier{"beichen_archive_order_" + uuid.NewString()}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE")
	})
	config.RuntimeParams["search_path"] = schema + ",public"
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = db.Close() })
	paths, err := testutil.LegacySchemaMigrationPaths("../infrastructure/db/migrations/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("locate migrations: %v", err)
	}
	for _, path := range paths {
		migration, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, db
}

// JOB-06: a channel that just failed must wait behind healthy channels, while
// a never-scanned channel still starts first.
func TestArchiveUsageOrdersHealthyChannelsFirstPostgres(t *testing.T) {
	ctx, db := newArchiveTestDB(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	provider := uuid.New()
	teacher := uuid.New()
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Archive Teacher','archive@example.test','fixture','teacher',now(),now())`, teacher)
	exec(`INSERT INTO providers(id,name,base_url,created_at,updated_at)
		VALUES($1,'Archive Beichen',$2,now(),now())`, provider, origin)
	failed, healthy, fresh := uuid.New(), uuid.New(), uuid.New()
	for i, credential := range []uuid.UUID{failed, healthy, fresh} {
		key := int64(11 + i)
		label := string(rune('A' + i))
		exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,status,created_at,updated_at)
			VALUES($1,$2,$3,decode('0a','hex'),'active',now()-interval '1 hour',now()-interval '1 hour')`,
			credential, provider, label)
		exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
			VALUES($1,'GM1',decode(repeat('22',32),'hex'),false)`, credential)
		exec(`INSERT INTO beichen_panel_access(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
			SELECT id,1,$2,decode('0b','hex'),$3,updated_at FROM provider_credentials WHERE id=$1`, credential, key, teacher)
	}
	exec(`INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,caught_up,last_success,failed_at)
		SELECT $1,updated_at,11,true,now()-interval '1 hour',now() FROM provider_credentials WHERE id=$1`, failed)
	exec(`INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,caught_up,last_success,failed_at)
		SELECT $1,updated_at,12,true,now()-interval '2 hours',NULL FROM provider_credentials WHERE id=$1`, healthy)

	rows, err := db.QueryContext(ctx, archiveJobsSQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var order []uuid.UUID
	for rows.Next() {
		var credential uuid.UUID
		var channel string
		var key, owner, previous, generation int64
		var revision time.Time
		var page int
		var restart bool
		if err := rows.Scan(&credential, &channel, &key, &owner, &revision, &page, &previous, &generation, &restart); err != nil {
			t.Fatal(err)
		}
		order = append(order, credential)
	}
	if len(order) != 3 || order[0] != fresh || order[1] != healthy || order[2] != failed {
		t.Fatalf("archive order = %v, want fresh/healthy/failed", order)
	}
}
