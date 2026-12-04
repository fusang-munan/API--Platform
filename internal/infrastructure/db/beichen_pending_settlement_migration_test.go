package db

import (
	"testing"

	"github.com/google/uuid"
)

func TestBeichenPendingSettlementMigrationPostgres(t *testing.T) {
	ctx, db := openMigrationTestDB(t)
	files, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := prepareMigrationHistory(ctx, session, files); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.name >= "0092" {
			break
		}
		if err := applyMigration(ctx, session, file); err != nil {
			t.Fatalf("baseline %s: %v", file.name, err)
		}
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	oldCall, newCall := uuid.New(), uuid.New()
	const pendingCall = `INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
		billing_state,beichen_state,beichen_review_reason,unresolved_credit_milli,created_at)
		VALUES($1,$1::uuid::text,date_trunc('month',now()),$1,$1,$1,$1,$1,'org','project','user','key','model','openai_responses',
		'/v1/responses',1000,0,'failed','pending_review','missing_dispatch_price',10,now()-interval '7 days')`
	if _, err := db.ExecContext(ctx, pendingCall, oldCall); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := db.QueryRowContext(ctx, `SELECT to_jsonb(c)::text FROM gateway_calls c WHERE id=$1`, oldCall).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := VerifyMigrations(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, pendingCall, newCall); err != nil {
		t.Fatal(err)
	}
	var retained bool
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT (to_jsonb(c)-'beichen_pending_since')::text FROM gateway_calls c WHERE id=$1),
		(SELECT beichen_pending_since IS NULL FROM gateway_calls WHERE id=$1)
		AND (SELECT beichen_pending_since>created_at FROM gateway_calls WHERE id=$2)
		AND NOT EXISTS (SELECT 1 FROM beichen_pending_settlements)
		AND (SELECT count(*)=1 AND bool_and(length(checksum_sha256)=64) FROM schema_migrations
			WHERE version='0092_beichen_pending_settlements.sql')`, oldCall, newCall).Scan(&after, &retained)
	if err != nil || before != after || !retained {
		t.Fatalf("migration changed historical data or enrolled a call: unchanged=%t, schema=%t, %v", before == after, retained, err)
	}
}
