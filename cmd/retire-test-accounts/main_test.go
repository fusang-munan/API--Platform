package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
	"github.com/starprince1234/Nebula-api/internal/testutil"
)

func TestRetirementCommandRequiresOneExactTarget(t *testing.T) {
	for _, args := range [][]string{
		nil, {"Test Student"}, {"--email", "Test Student"}, {"--user-id", "1"},
		{"--user-id", uuid.Nil.String()}, {"--email", "fixture@example.test", "--user-id", uuid.NewString()},
		{"--email", "fixture@example.test", "--apply", "--dry-run"},
		{"--email", "fixture@example.test", "--force"},
	} {
		if _, err := parseOptions(args, io.Discard); err == nil {
			t.Fatalf("invalid options accepted: %v", args)
		}
	}
}

func TestRetirementCommandPostgres(t *testing.T) {
	ctx, database := retirementTestDB(t)
	target, peer, teacher := uuid.New(), uuid.New(), uuid.New()
	org, project, secondProject, key, peerKey, model := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := database.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Test Mentor','local-retirement@example.test','fixture','student',now(),now()),
		($2,'Peer','peer-retirement@example.test','fixture','student',now(),now()),
		($3,'Teacher','teacher-retirement@example.test','fixture','teacher',now(),now())`, target, peer, teacher)
	seed(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, target)
	seed(`INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, target)
	seed(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Org',now(),now())`, org)
	seed(`INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES($1,$3,'Project',now(),now()),($2,$3,'Project Two',now(),now())`, project, secondProject, org)
	seed(`INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, target)
	seed(`INSERT INTO project_members(id,project_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, project, target)
	seed(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, project, target)
	seed(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, secondProject, target)
	seed(`INSERT INTO mentor_project_applications(id,project_id,mentor_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, project, target)
	seed(`INSERT INTO api_keys(id,project_id,owner_user_id,review_mentor_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at) VALUES
		($1,$3,$4,NULL,'Old fixture','active',decode('07','hex'),'fixture',now(),now(),now()),
		($2,$3,$5,$4,'Peer fixture','pending_mentor',NULL,NULL,NULL,now(),now())`,
		key, peerKey, project, target, peer)
	seed(`INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,created_at) VALUES
		(gen_random_uuid(),$1,$2,'mentor_approved',now()),(gen_random_uuid(),$1,$3,'teacher_approved',now())`, key, target, teacher)
	seed(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'retirement-fixture','Model','active',1000,now(),now())`, model)
	seed(`INSERT INTO student_model_applications(id,student_id,project_id,model_id,mentor_id,status,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,$3,$4,'pending_mentor',now(),now())`, peer, project, model, target)
	seed(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
		VALUES(gen_random_uuid(),$1,$2,$3,now())`, target, project, model)
	seed(`INSERT INTO project_access_audits(project_id,student_id,actor_user_id,mentor_id,subject_type,action)
		VALUES($1,$2,$3,$3,'model_application','reassigned')`, project, peer, target)
	seed(`INSERT INTO project_member_month_credit_buckets(id,project_id,user_id,month,quota_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,date_trunc('month',now()),10000,now(),now())`, project, target)
	seed(`INSERT INTO api_key_month_credit_buckets(id,api_key_id,project_id,month,quota_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,date_trunc('month',now()),0,now(),now())`, key, project)
	seed(`INSERT INTO quota_adjustment_audits(id,owner_type,owner_id,actor_user_id,old_quota_milli,new_quota_milli,reason,created_at)
		VALUES(gen_random_uuid(),'api_key',$1,$2,0,1000,'Key quota history',now())`, key, teacher)
	seed(`INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,created_at)
		VALUES(gen_random_uuid(),'retirement-fixture',date_trunc('month',now()),$1,$2,$3,$4,$5,
		  'Org','Project','Test Mentor','Old fixture','Model','openai_compatible','/v1/chat/completions',1000,0,now())`,
		org, project, target, key, model)
	seed(`INSERT INTO monthly_usage_cube(id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,created_at,updated_at)
		VALUES(gen_random_uuid(),date_trunc('month',now()),$1,$2,$3,$4,$5,'Org','Project','Test Mentor',
		  'Old fixture','Model',now(),now())`, org, project, target, key, model)
	seed(`INSERT INTO auth_audits(id,event,outcome,user_id) VALUES(gen_random_uuid(),'login','succeeded',$1)`, target)

	runReport := func(args ...string) report {
		t.Helper()
		var output bytes.Buffer
		if err := run(ctx, args, &output, io.Discard); err != nil {
			t.Fatal(err)
		}
		var result report
		if err := json.Unmarshal(output.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if err := run(ctx, []string{"--user-id", teacher.String(), "--apply"}, io.Discard, io.Discard); err == nil {
		t.Fatal("teacher account must be rejected")
	}
	if err := run(ctx, []string{"--email", "retirement@example.test"}, io.Discard, io.Discard); err == nil {
		t.Fatal("partial email matched a user")
	}
	preview := runReport("--email", " LOCAL-RETIREMENT@EXAMPLE.TEST ")
	if preview.Mode != "dry-run" || preview.Before.ID != target || preview.Changed || preview.AuditAuthVersion != nil ||
		preview.Before.Status != "active" || preview.After.Status != "active" || preview.Before.AuthVersion != 0 ||
		preview.References["test_account_retirement_audits"] != 0 || preview.References["quota_adjustment_audits"] != 1 ||
		preview.QuotaAdjustments.AsActor != 0 || preview.QuotaAdjustments.AsMember != 0 || preview.QuotaAdjustments.OnOwnedKeys != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	wantReferences := map[string]int64{
		"organization_members": 1, "project_members": 1, "project_mentor_assignments": 2, "mentor_project_applications": 1,
		"api_keys": 2, "api_key_audits": 2, "student_model_applications": 1, "student_project_model_grants": 1,
		"project_access_audits": 1, "api_key_month_credit_buckets": 1, "project_member_month_credit_buckets": 1,
		"gateway_calls": 1, "monthly_usage_cube": 1, "auth_audits": 1, "quota_adjustment_audits": 1,
	}
	for name, want := range wantReferences {
		if count, exists := preview.References[name]; !exists || count != want {
			t.Errorf("%s references = %d (present=%t), want %d", name, count, exists, want)
		}
	}
	if len(preview.ProjectHandoff) != 2 || preview.ProjectHandoff[0] != (projectHandoff{
		ID: project, Name: "Project", Active: true, Assigned: true, PendingKeyReviews: 1, PendingModelReviews: 1,
	}) || preview.OpenRecords.OwnedKeysActive != 1 || preview.OpenRecords.UnrevokedModelGrants != 1 {
		t.Fatalf("missing project or access evidence: %+v", preview)
	}
	if len(preview.ProjectsWithoutMentor) != 2 || preview.ProjectsWithoutMentor[0].ID != project ||
		preview.ProjectsWithoutMentor[1].ID != secondProject {
		t.Fatalf("missing last-mentor warning: %+v", preview.ProjectsWithoutMentor)
	}
	if err := run(ctx, []string{"--user-id", target.String(), "--apply"}, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "use --force") {
		t.Fatalf("retiring a sole mentor should require replacement or --force, got %v", err)
	}

	forced := runReport("--user-id", target.String(), "--apply", "--force")
	if !forced.Changed || !forced.Forced || forced.AuditAuthVersion == nil || *forced.AuditAuthVersion != 1 ||
		forced.After.Status != "disabled" || len(forced.ProjectsWithoutMentor) != 2 {
		t.Fatalf("unexpected forced apply: %+v", forced)
	}
	var forcedAudited, orphanAudited bool
	err := database.QueryRowContext(ctx, `SELECT forced, $2=ANY(forced_orphan_projects) AND $3=ANY(forced_orphan_projects)
		FROM test_account_retirement_audits WHERE user_id=$1 AND auth_version_after=1`,
		target, project, secondProject).Scan(&forcedAudited, &orphanAudited)
	if err != nil || !forcedAudited || !orphanAudited {
		t.Fatalf("forced orphan project was not audited: forced=%t orphan=%t err=%v", forcedAudited, orphanAudited, err)
	}
	restore := func(version int64, want bool) {
		t.Helper()
		var restored bool
		if err := database.QueryRowContext(ctx, "SELECT restore_test_account_retirement($1,$2)", target, version).Scan(&restored); err != nil || restored != want {
			t.Fatalf("restore=%t, want %t: %v", restored, want, err)
		}
	}
	restore(*forced.AuditAuthVersion, true)
	restore(*forced.AuditAuthVersion, false)

	seed("UPDATE mentor_profiles SET status='disabled',updated_at=now() WHERE user_id=$1", target)
	inactiveProfile := runReport("--user-id", target.String(), "--apply")
	if inactiveProfile.Changed || inactiveProfile.After.Status != "active" {
		t.Fatalf("non-effective mentor profile should be idempotent, got %+v", inactiveProfile)
	}
	seed("UPDATE mentor_profiles SET status='active',updated_at=now() WHERE user_id=$1", target)
	seed("INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())", peer)
	seed("INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())", org, peer)
	seed("INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)", project, peer)
	seed("INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)", secondProject, peer)
	applied := runReport("--user-id", target.String(), "--apply")
	if !applied.Changed || applied.Forced || applied.AuditAuthVersion == nil || *applied.AuditAuthVersion != 3 ||
		applied.Before.Status != "active" || applied.After.Status != "disabled" || applied.After.AuthVersion != 3 ||
		applied.After.StudentProfileStatus == nil || *applied.After.StudentProfileStatus != "disabled" ||
		applied.After.MentorProfileStatus == nil || *applied.After.MentorProfileStatus != "disabled" ||
		len(applied.ProjectsWithoutMentor) != 0 {
		t.Fatalf("unexpected apply after assigning a replacement: %+v", applied)
	}
	replayed := runReport("--email", "local-retirement@example.test", "--apply")
	if replayed.Changed || replayed.AuditAuthVersion != nil || replayed.After.AuthVersion != 3 ||
		replayed.References["test_account_retirement_audits"] != 2 {
		t.Fatalf("unexpected replay: %+v", replayed)
	}
	for name, want := range wantReferences {
		if count := replayed.References[name]; count != want {
			t.Errorf("retirement changed %s references to %d, want %d", name, count, want)
		}
	}
	var owner uuid.UUID
	var keyStatus string
	if err := database.QueryRowContext(ctx, "SELECT owner_user_id,status FROM api_keys WHERE id=$1", key).
		Scan(&owner, &keyStatus); err != nil || owner != target || keyStatus != "active" {
		t.Fatalf("Key ownership or lifecycle history changed: %v", err)
	}
	restore(*applied.AuditAuthVersion, true)
	restore(*applied.AuditAuthVersion, false)
	restored := runReport("--user-id", target.String(), "--dry-run")
	if restored.After.Status != "active" || restored.After.AuthVersion != 4 ||
		*restored.After.StudentProfileStatus != "active" || *restored.After.MentorProfileStatus != "active" {
		t.Fatalf("unexpected restore state: %+v", restored.After)
	}
	next := runReport("--user-id", target.String(), "--apply")
	seed("UPDATE users SET auth_version=auth_version+1 WHERE id=$1", target)
	if _, err := database.ExecContext(ctx, "SELECT restore_test_account_retirement($1,$2)", target, next.AuditAuthVersion); err == nil {
		t.Fatal("restore overwrote a later account change")
	}
}

func TestConcurrentMentorRetirementReportsFunctionLockedProjectsPostgres(t *testing.T) {
	ctx, database := retirementTestDB(t)
	first, second, org, project := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := database.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'First Mentor','first-concurrent@example.test','fixture','student',now(),now()),
		($2,'Second Mentor','second-concurrent@example.test','fixture','student',now(),now())`, first, second)
	seed(`INSERT INTO student_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now()),(gen_random_uuid(),$2,now(),now())`, first, second)
	seed(`INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now()),(gen_random_uuid(),$2,now(),now())`, first, second)
	seed(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Concurrent Org',now(),now())`, org)
	seed(`INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now()),(gen_random_uuid(),$1,$3,now())`, org, first, second)
	seed(`INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES($1,$2,'Concurrent Project',now(),now())`, project, org)
	seed(`INSERT INTO project_mentor_assignments(project_id,user_id)
		VALUES($1,$2),($1,$3)`, project, first, second)

	type retryResult struct {
		id       uuid.UUID
		version  sql.NullInt64
		affected []uuid.UUID
		err      error
	}
	start := make(chan struct{})
	results := make(chan retryResult, 2)
	for _, id := range []uuid.UUID{first, second} {
		go func(target uuid.UUID) {
			<-start
			var result retryResult
			result.id = target
			var affectedText sql.NullString
			err := database.QueryRowContext(ctx,
				"SELECT changed_auth_version,affected_projects::text FROM retire_test_account($1,'explicit',true)", target).
				Scan(&result.version, &affectedText)
			if err == nil {
				result.affected, err = parseUUIDArray(affectedText.String)
			}
			result.err = err
			results <- result
		}(id)
	}
	close(start)
	projectReports := 0
	for range 2 {
		result := <-results
		if result.err != nil || !result.version.Valid {
			t.Fatalf("concurrent retirement for %s: version=%v err=%v", result.id, result.version, result.err)
		}
		for _, id := range result.affected {
			if id == project {
				projectReports++
			}
		}
	}
	if projectReports != 1 {
		t.Fatalf("locked function reported the last-mentor project %d times, want once", projectReports)
	}
	var audits, auditedProjects int
	err := database.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE $2=ANY(forced_orphan_projects))
		FROM test_account_retirement_audits WHERE user_id IN ($1,$3)`, first, project, second).
		Scan(&audits, &auditedProjects)
	if err != nil || audits != 2 || auditedProjects != 1 {
		t.Fatalf("concurrent audit rows=%d with project=%d, err=%v", audits, auditedProjects, err)
	}
}

func retirementTestDB(t *testing.T) (context.Context, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("NEBULA_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires an isolated local PostgreSQL")
	}
	cfg, err := pgx.ParseConfig(dsn)
	parsed, urlErr := url.Parse(dsn)
	if err != nil || urlErr != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") ||
		cfg.Host != "127.0.0.1" || !testutil.IsIsolatedPostgresDatabase(cfg.Database) || cfg.TLSConfig != nil || len(cfg.Fallbacks) != 0 {
		t.Fatal("requires a loopback-only nebula_test PostgreSQL URL with sslmode=disable")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	schema := "retire_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop disposable schema: %v", err)
		}
	})
	query := parsed.Query()
	query.Set("search_path", schema+",public")
	parsed.RawQuery = query.Encode()
	t.Setenv("DATABASE_URL", parsed.String())
	client, database, err := db.Open(ctx, parsed.String())
	if err != nil {
		t.Fatal("open disposable database")
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	return ctx, database
}
