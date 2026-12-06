package db

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestStudentProjectModelAccessMigrationPostgres(t *testing.T) {
	ctx, db := openMigrationTestDB(t)
	applyChecksummedMigrationTestBaseline(t, ctx, db, "0093_")
	student, unverified, org, primary, ambiguous, other := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	activeModel, anotherModel, retiredModel := uuid.New(), uuid.New(), uuid.New()
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Student','student-migration@example.test','fixture','student',now(),now()),
		($2,'Unverified','unverified-migration@example.test','fixture','student',now(),now())`, student, unverified)
	seed(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) SELECT gen_random_uuid(),id,now(),now() FROM users WHERE id IN ($1,$2)`, student, unverified)
	seed(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture',now(),now())`, org)
	seed(`INSERT INTO projects(id,organization_id,name,created_at,updated_at) VALUES
		($1,$4,'Primary',now(),now()),($2,$4,'Ambiguous',now(),now()),($3,$4,'Other',now(),now())`, primary, ambiguous, other, org)
	seed(`INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, student)
	seed(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,teacher_quota_assigned,created_at) VALUES
		(gen_random_uuid(),$1,$4,0,true,now()),(gen_random_uuid(),$2,$4,0,false,now()),
		(gen_random_uuid(),$3,$5,0,false,now())`, primary, ambiguous, other, student, unverified)
	seed(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at) VALUES
		($1,'migration-active','Active','active',1000,now(),now()),($2,'migration-other','Other','active',1000,now(),now()),
		($3,'migration-retired','Retired','inactive',1000,now(),now())`, activeModel, anotherModel, retiredModel)
	// The old live-slot index normally prevents the ambiguity. Simulate an
	// imported duplicate in the disposable schema only.
	seed(`DROP INDEX api_keys_owner_project_live, api_key_owner_user_id_project_id`)
	addKey := func(project, owner uuid.UUID, name, status string) uuid.UUID {
		t.Helper()
		key := uuid.New()
		seed(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,revoked_at,key_version,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5::varchar,CASE WHEN $5::varchar<>'rejected' THEN $6::bytea END,
			CASE WHEN $5::varchar<>'rejected' THEN 'fixture' END, CASE WHEN $5::varchar<>'rejected' THEN now() END,
			CASE WHEN $5::varchar='inactive' THEN now() END,3,now(),now())`, key, project, owner, name, status, []byte(name))
		return key
	}
	validKey := addKey(primary, student, "eligible", "active")
	historicalKey := addKey(primary, student, "history", "rejected")
	firstKey := addKey(ambiguous, student, "first", "active")
	secondKey := addKey(ambiguous, student, "second", "inactive")
	unverifiedKey := addKey(other, unverified, "unverified", "active")
	want := map[uuid.UUID]string{}
	link := func(key, model uuid.UUID, disposition string) {
		t.Helper()
		id := uuid.New()
		seed(`INSERT INTO api_key_models(id,api_key_id,model_id,created_at) VALUES($1,$2,$3,now())`, id, key, model)
		want[id] = disposition
	}
	link(validKey, activeModel, "backfilled")
	link(validKey, retiredModel, "inactive_model")
	link(historicalKey, anotherModel, "inactive_key")
	link(firstKey, activeModel, "multiple_live_keys")
	link(secondKey, anotherModel, "multiple_live_keys")
	link(unverifiedKey, activeModel, "ineligible_project_student")

	seed(`CREATE VIEW active_student_project_model_grants AS SELECT 1`)
	if err := Migrate(ctx, db); err == nil {
		t.Fatal("migration succeeded despite a conflicting view")
	}
	var partial bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('student_project_model_grants') IS NOT NULL`).Scan(&partial); err != nil || partial {
		t.Fatalf("failed migration left partial authorization schema: %t (%v)", partial, err)
	}
	seed(`DROP VIEW active_student_project_model_grants`)
	for range 2 {
		if err := Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	for id, expected := range want {
		var disposition string
		var granted bool
		err := db.QueryRowContext(ctx, `SELECT lm.disposition,EXISTS(
			SELECT 1 FROM active_student_project_model_grants g WHERE g.id=lm.legacy_link_id)
			FROM legacy_key_model_migration lm WHERE lm.legacy_link_id=$1`, id).Scan(&disposition, &granted)
		if err != nil || disposition != expected || granted != (expected == "backfilled") {
			t.Fatalf("migration disposition %s: %s, active=%t, err=%v", expected, disposition, granted, err)
		}
	}
	var legacyCount, newCount, auditCount, keyVersion, zeroCeiling int
	err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM api_key_models),
		(SELECT count(*) FROM student_project_model_grants),
		(SELECT count(*) FROM project_access_audits WHERE action='legacy_backfilled'),
		(SELECT key_version FROM api_keys WHERE id=$1),
		(SELECT teacher_quota_ceiling_milli FROM project_members WHERE project_id=$2 AND user_id=$3)`,
		validKey, primary, student).Scan(&legacyCount, &newCount, &auditCount, &keyVersion, &zeroCeiling)
	if err != nil || legacyCount != len(want) || newCount != 1 || auditCount != 1 || keyVersion != 3 || zeroCeiling != 0 {
		t.Fatalf("preservation check: legacy=%d grants=%d audits=%d version=%d ceiling=%d err=%v",
			legacyCount, newCount, auditCount, keyVersion, zeroCeiling, err)
	}
	_, err = db.ExecContext(ctx, `DELETE FROM api_key_models WHERE api_key_id=$1`, validKey)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		t.Fatalf("legacy storage was writable: %v", err)
	}
}

func TestModelApplicationDualIdentityMigrationPostgres(t *testing.T) {
	ctx, db := openMigrationTestDB(t)
	applyChecksummedMigrationTestBaseline(t, ctx, db, "0100_")
	student, mentor, org, project, model, stepModel, past := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Student','dual-student@example.test','fixture','student',now(),now()),
		($2,'Mentor','dual-mentor@example.test','fixture','student',now(),now())`, student, mentor)
	seed(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Dual identity',now(),now())`, org)
	seed(`INSERT INTO projects(id,organization_id,name,created_at,updated_at) VALUES($1,$2,'Review history',now(),now())`, project, org)
	seed(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'dual-model','Dual model','active',1000,now(),now()),
		($2,'dual-step-model','Dual step model','active',1000,now(),now())`, model, stepModel)
	seed(`INSERT INTO student_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, student)
	seed(`INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, student)
	seed(`INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now())`, org, student)
	seed(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,0,now())`, project, student)
	seed(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, project, student)
	seed(`INSERT INTO student_model_applications(id,student_id,project_id,model_id,mentor_id,status,reviewed_by,reviewed_at,created_at,updated_at)
		VALUES($1,$2,$3,$4,$5,'approved',$5,now(),now(),now())`, past, student, project, model, mentor)
	seed(`INSERT INTO project_access_audits(project_id,student_id,subject_type,subject_id,action,actor_user_id)
		VALUES($1,$2,'model_application',$3,'approved',$4)`, project, student, past, mentor)

	for range 2 {
		if err := Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	var preserved bool
	err := db.QueryRowContext(ctx, `SELECT app.reviewed_by=$2 AND app.status='approved' AND app.reviewed_role IS NULL AND audit.actor_role IS NULL
		FROM student_model_applications app JOIN project_access_audits audit ON audit.subject_id=app.id
		WHERE app.id=$1`, past, mentor).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("history lost original reviewer or gained an inferred role: %v (%v)", preserved, err)
	}

	pending := uuid.New()
	seed(`INSERT INTO student_model_applications(id,student_id,project_id,model_id,mentor_id,status,created_at,updated_at)
		VALUES($1,$2,$3,$4,$2,'pending_mentor',now(),now())`, pending, student, project, model)
	const decide = `UPDATE student_model_applications SET status='approved',mentor_id=$2,reviewed_by=student_id,
		reviewed_at=now(),reviewed_role=$3 WHERE id=$1`
	for _, invalid := range []struct {
		assignee uuid.UUID
		role     any
	}{{student, nil}, {student, "teacher"}, {mentor, "mentor"}} {
		_, err := db.ExecContext(ctx, decide, pending, invalid.assignee, invalid.role)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "student_model_same_account_review" {
			t.Fatalf("self review without the assigned mentor role must fail: %v", err)
		}
	}
	expectScopeFailure := func(label string) {
		t.Helper()
		_, err := db.ExecContext(ctx, decide, pending, student, "mentor")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "student_model_dual_identity_scope" {
			t.Fatalf("%s must fail the dual-identity project scope: %v", label, err)
		}
		var status string
		if err := db.QueryRowContext(ctx, `SELECT status FROM student_model_applications WHERE id=$1`, pending).Scan(&status); err != nil || status != "pending_mentor" {
			t.Fatalf("%s changed the pending application: status=%q err=%v", label, status, err)
		}
	}
	seed(`DELETE FROM project_members WHERE project_id=$1 AND user_id=$2`, project, student)
	expectScopeFailure("missing student project membership")
	seed(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,0,now())`, project, student)
	seed(`DELETE FROM project_mentor_assignments WHERE project_id=$1 AND user_id=$2`, project, student)
	expectScopeFailure("missing project mentor assignment")
	seed(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, project, student)
	seed(decide, pending, student, "mentor")

	stepped := uuid.New()
	seed(`INSERT INTO student_model_applications(id,student_id,project_id,model_id,mentor_id,status,created_at,updated_at)
		VALUES($1,$2,$3,$4,$2,'pending_mentor',now(),now())`, stepped, student, project, stepModel)
	// Persist the reviewer identity first, then remove each qualification and
	// attempt the terminal transition separately.
	seed(`UPDATE student_model_applications
		SET reviewed_by=student_id,reviewed_role='mentor' WHERE id=$1`, stepped)
	const approveStep = `UPDATE student_model_applications
		SET status='approved',reviewed_at=now() WHERE id=$1`
	expectStepFailure := func(label string) {
		t.Helper()
		_, err := db.ExecContext(ctx, approveStep, stepped)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "student_model_dual_identity_scope" {
			t.Fatalf("%s must fail the dual-identity terminal check: %v", label, err)
		}
		var status string
		if err := db.QueryRowContext(ctx, `SELECT status FROM student_model_applications WHERE id=$1`, stepped).Scan(&status); err != nil || status != "pending_mentor" {
			t.Fatalf("%s changed the pending application: status=%q err=%v", label, status, err)
		}
	}
	seed(`DELETE FROM project_members WHERE project_id=$1 AND user_id=$2`, project, student)
	expectStepFailure("stepwise update without student project membership")
	seed(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,0,now())`, project, student)
	seed(`DELETE FROM project_mentor_assignments WHERE project_id=$1 AND user_id=$2`, project, student)
	expectStepFailure("stepwise update without project mentor assignment")
	seed(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, project, student)
	seed(approveStep, stepped)
	var steppedStatus string
	if err := db.QueryRowContext(ctx, `SELECT status FROM student_model_applications WHERE id=$1`, stepped).Scan(&steppedStatus); err != nil || steppedStatus != "approved" {
		t.Fatalf("restored qualifications did not allow the terminal approval: status=%q err=%v", steppedStatus, err)
	}
}
