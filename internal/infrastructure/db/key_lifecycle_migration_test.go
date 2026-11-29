package db

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestKeyLifecycleMigrationPostgres(t *testing.T) {
	ctx, conn := openMigrationTestDB(t)
	applyMigrationTestBaseline(t, ctx, conn, "0073")
	student, org, project, other, third := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	oldKey, reusedKey, withdrawnKey, model := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Student','s-key-migration@example.test','fixture','student',now(),now())`, student)
	seed(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture',now(),now())`, org)
	seed(`INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES($1,$4,'Old course',now(),now()),($2,$4,'Second course',now(),now()),($3,$4,'Third course',now(),now())`,
		project, other, third, org)
	seed(`INSERT INTO api_keys(id,owner_user_id,project_id,name,status,key_hash,key_prefix,claimed_at,revoked_at,created_at,updated_at)
		VALUES($1,$4,$5,'Used Name','inactive','old-fixture-hash','old',now(),now(),now()-interval '1 day',now()),
		($2,$4,$6,'used name','active','other-fixture-hash','other',now(),NULL,now(),now()),
		($3,$4,$7,'Old withdrawal','rejected',NULL,NULL,NULL,NULL,now(),now())`, oldKey, reusedKey, withdrawnKey, student, project, other, third)
	seed(`INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,created_at)
		VALUES(gen_random_uuid(),$1,$2,'student_withdrawn',now())`, withdrawnKey, student)
	seed(`INSERT INTO models(id,model_id,display_name,status,created_at,updated_at)
		VALUES($1,'legacy-key-model','Legacy model','inactive',now(),now())`, model)
	seed(`INSERT INTO api_key_models(id,api_key_id,model_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now())`, oldKey, model)
	seed(`INSERT INTO api_key_month_credit_buckets(id,api_key_id,project_id,month,quota_milli,
		allocation_active,charged_milli,pending_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,'2026-11-01',3000,false,555,0,now(),now())`, oldKey, project)
	for range 2 {
		if err := Migrate(ctx, conn); err != nil {
			t.Fatal(err)
		}
	}
	seed(`UPDATE api_keys SET status='active',revoked_at=NULL WHERE id=$1`, oldKey)
	var preserved bool
	err := conn.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM api_keys WHERE status='active' AND name='USED NAME' AND key_version=0)=2
		AND EXISTS(SELECT 1 FROM api_keys WHERE id=$1 AND legacy_name_duplicate AND key_hash='old-fixture-hash')
		AND EXISTS(SELECT 1 FROM api_key_models WHERE api_key_id=$1 AND model_id=$2)
		AND EXISTS(SELECT 1 FROM api_key_month_credit_buckets WHERE api_key_id=$1 AND charged_milli=555)
		AND EXISTS(SELECT 1 FROM api_key_audits WHERE api_key_id=$3 AND action='student_withdrawn' AND comment IS NULL)`,
		oldKey, model, withdrawnKey).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("migration lost old Key material, history, or same-name recovery: %t (%v)", preserved, err)
	}
	var pgErr *pgconn.PgError
	_, err = conn.ExecContext(ctx, `INSERT INTO api_keys(id,owner_user_id,project_id,name,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,'USED NAME',now(),now())`, student, third)
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "api_keys_owner_name_live" {
		t.Fatalf("new applicant bypassed the case-insensitive occupied name: %v", err)
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,comment,created_at)
		VALUES(gen_random_uuid(),$1,$2,'student_withdrawn',' ',now())`, withdrawnKey, student)
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "api_key_audit_withdraw_reason_required" {
		t.Fatalf("new audit accepted a blank reason: %v", err)
	}
}
