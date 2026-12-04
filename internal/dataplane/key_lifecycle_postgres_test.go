package dataplane_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	httpapi "github.com/starprince1234/Nebula-api/internal/api/http"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const lifecycleLegacyKey = "fixture-lifecycle-legacy"

type lifecycleFixture struct {
	ctx                           context.Context
	db                            *sql.DB
	manager                       *security.Manager
	service                       *controlplane.Service
	gateway                       *dataplane.Gateway
	student, mentor, org, project uuid.UUID
}

func newLifecycleFixture(t *testing.T) lifecycleFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	manager, err := security.NewManager([]byte("fixture-signing-key"), nil, []byte("fixture-api-pepper"), make([]byte, 32), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	db, client, gateway := dataplane.NewBeichenActivationFixture(t, ctx, manager, http.DefaultTransport.RoundTrip)
	db.SetMaxOpenConns(8)
	f := lifecycleFixture{ctx: ctx, db: db, manager: manager, student: uuid.New(), mentor: uuid.New(), org: uuid.New(),
		service: controlplane.NewService(client, db, nil, manager, nil, controlplane.Config{}),
		gateway: gateway,
	}
	f.exec(t, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Student','lifecycle-student@example.test','fixture','student',now(),now()),
		($2,'Mentor','lifecycle-mentor@example.test','fixture','student',now(),now())`, f.student, f.mentor)
	f.exec(t, `INSERT INTO student_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, f.student)
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, f.mentor)
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Key lifecycle',now(),now())`, f.org)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now())`, f.org, f.mentor)
	f.project = f.addProject(t, "Course", f.student)
	return f
}

func (f lifecycleFixture) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := f.db.ExecContext(f.ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
}

func (f lifecycleFixture) addProject(t *testing.T, name string, student uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
		VALUES($1,$2,$3,200000,now(),now())`, id, f.org, name)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,10000,now()),(gen_random_uuid(),$1,$3,0,now())`, id, student, f.mentor)
	f.exec(t, `INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, id, f.mentor)
	return id
}

func (f lifecycleFixture) addKey(t *testing.T, project, owner uuid.UUID, name, status, secret string) uuid.UUID {
	t.Helper()
	var hash []byte
	if secret != "" {
		hash = f.manager.HashAPIKey(secret)
	}
	id := uuid.New()
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,revoked_at,created_at,updated_at)
		VALUES($1,$2,$3,$4,$5::varchar,$6,CASE WHEN $6::bytea IS NOT NULL THEN 'fixture' END,
		CASE WHEN $6::bytea IS NOT NULL THEN now() END,CASE WHEN $5::varchar='inactive' THEN now() END,now(),now())`,
		id, project, owner, name, status, hash)
	return id
}

func (f lifecycleFixture) rejectAudit(t *testing.T, action string) {
	t.Helper()
	f.exec(t, `CREATE OR REPLACE FUNCTION fail_fixture_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.action=TG_ARGV[0] THEN RAISE EXCEPTION 'fixture audit write failure'; END IF;
			RETURN NEW;
		END $$`)
	switch action {
	case "student_claimed":
		f.exec(t, `CREATE TRIGGER fail_fixture_audit BEFORE INSERT ON api_key_audits
			FOR EACH ROW EXECUTE FUNCTION fail_fixture_audit('student_claimed')`)
	case "student_regenerated":
		f.exec(t, `CREATE TRIGGER fail_fixture_audit BEFORE INSERT ON api_key_audits
			FOR EACH ROW EXECUTE FUNCTION fail_fixture_audit('student_regenerated')`)
	}
}

func TestKeyLifecyclePostgres(t *testing.T) {
	t.Run("claim rolls back on the second write and can be retried", func(t *testing.T) {
		f := newLifecycleFixture(t)
		key := f.addKey(t, f.project, f.student, "Pending", domain.KeyPendingMentor, "")
		if err := f.service.ReviewKeyAsMentor(f.ctx, f.mentor, key, true, "", 10000); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE projects SET status='inactive' WHERE id=$1`, f.project)
		if _, err := f.service.ClaimAPIKey(f.ctx, f.student, key); domain.ErrorCode(err) != domain.CodeInvalidTransition {
			t.Fatalf("claim on inactive project: %v", err)
		}
		f.exec(t, `UPDATE projects SET status='active' WHERE id=$1`, f.project)
		f.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND user_id=$2`, f.project, f.student)
		if _, err := f.service.ClaimAPIKey(f.ctx, f.student, key); domain.ErrorCode(err) != domain.CodeInvalidTransition {
			t.Fatalf("claim without membership: %v", err)
		}
		f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
			VALUES(gen_random_uuid(),$1,$2,10000,now())`, f.project, f.student)
		f.exec(t, `ALTER TABLE api_keys ADD CONSTRAINT fixture_no_ciphertext CHECK (key_ciphertext IS NULL)`)
		if _, err := f.service.ClaimAPIKey(f.ctx, f.student, key); domain.ErrorCode(err) != domain.CodeDependencyUnavailable {
			t.Fatalf("fixture did not fail the combined credential write: %v", err)
		}
		f.assertBool(t, `SELECT status='approved' AND key_version=0 AND key_hash IS NULL AND key_ciphertext IS NULL
			FROM api_keys WHERE id=$1`, key)
		f.exec(t, `ALTER TABLE api_keys DROP CONSTRAINT fixture_no_ciphertext`)
		f.rejectAudit(t, "student_claimed")
		if _, err := f.service.ClaimAPIKey(f.ctx, f.student, key); domain.ErrorCode(err) != domain.CodeDependencyUnavailable {
			t.Fatalf("fault injection did not fail claim: %v", err)
		}
		f.assertBool(t, `SELECT status='approved' AND key_hash IS NULL AND key_ciphertext IS NULL AND
			key_prefix IS NULL AND claimed_at IS NULL AND key_version=0 AND NOT EXISTS(
			SELECT 1 FROM api_key_audits a WHERE a.api_key_id=k.id AND a.action='student_claimed')
			FROM api_keys k WHERE id=$1`, key)
		f.exec(t, `DROP TRIGGER fail_fixture_audit ON api_key_audits`)

		token, _, err := f.manager.IssueAccessToken(f.student, "student")
		if err != nil {
			t.Fatal(err)
		}
		server := httpapi.NewServer(f.service, f.manager, nil, f.gateway, httpapi.HealthDependencies{}, httpapi.Config{}).Handler()
		path := "/api/v1/student/api-keys/" + key.String()
		claim := serveLifecycleRequest(f.ctx, server, http.MethodPost, path+"/claim", token, "")
		var issued struct{ Data controlplane.ClaimView }
		if claim.Code != 200 || !strings.Contains(claim.Header().Get("Cache-Control"), "no-store") ||
			json.Unmarshal(claim.Body.Bytes(), &issued) != nil || issued.Data.APIKey == "" {
			t.Fatalf("claim did not return a private credential: status=%d headers=%v", claim.Code, claim.Header())
		}
		detail := serveLifecycleRequest(f.ctx, server, http.MethodGet, path, token, "")
		var view struct{ Data controlplane.APIKeyView }
		if detail.Code != 200 || !strings.Contains(detail.Header().Get("Cache-Control"), "no-store") ||
			json.Unmarshal(detail.Body.Bytes(), &view) != nil || view.Data.APIKey == nil || *view.Data.APIKey != issued.Data.APIKey {
			t.Fatalf("detail did not return the same private credential: status=%d", detail.Code)
		}
		if len(view.Data.Audits) != 2 || view.Data.Audits[0].ActorRole != "mentor" ||
			view.Data.Audits[1].Action != "student_claimed" || view.Data.Audits[1].ActorRole != "student" {
			t.Fatalf("incorrect audit actors/actions: %+v", view.Data.Audits)
		}
		if view.Data.MemberMonthlyCredits == nil || *view.Data.MemberMonthlyCredits != "10.000" ||
			view.Data.MemberUsedCredits == nil || *view.Data.MemberUsedCredits != "0.000" {
			t.Fatal("student detail lacks the current member quota and zero usage")
		}
		if _, err := f.service.ClaimAPIKey(f.ctx, f.student, key); domain.ErrorCode(err) != domain.CodeKeyAlreadyClaimed {
			t.Fatalf("second claim: %v", err)
		}
	})

	t.Run("rotation is atomic and only one writer of a version succeeds", func(t *testing.T) {
		f := newLifecycleFixture(t)
		key := f.addKey(t, f.project, f.student, "Legacy", domain.KeyActive, lifecycleLegacyKey)
		if result := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, "/v1/models", lifecycleLegacyKey, ""); result.Code != 200 {
			t.Fatalf("old key with no ciphertext stopped working: %d", result.Code)
		}
		view, err := f.service.StudentAPIKey(f.ctx, f.student, key)
		if err != nil || view.APIKey != nil {
			t.Fatal("legacy detail returned a secret it cannot verify")
		}
		staleCiphertext, err := f.manager.EncryptAPIKey("fixture-previously-mismatched-ciphertext")
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE api_keys SET key_ciphertext=$2 WHERE id=$1`, key, staleCiphertext)
		view, err = f.service.StudentAPIKey(f.ctx, f.student, key)
		if err != nil || view.APIKey != nil {
			t.Fatal("stale legacy ciphertext was shown as the working key")
		}
		f.rejectAudit(t, "student_regenerated")
		if _, err := f.service.RegenerateAPIKey(f.ctx, f.student, key); domain.ErrorCode(err) != domain.CodeDependencyUnavailable {
			t.Fatalf("fault injection did not fail rotation: %v", err)
		}
		f.assertBool(t, `SELECT key_version=0 AND key_hash=$2 AND key_ciphertext=$3
			FROM api_keys WHERE id=$1`, key, f.manager.HashAPIKey(lifecycleLegacyKey), staleCiphertext)
		f.exec(t, `DROP TRIGGER fail_fixture_audit ON api_key_audits`)
		blocker := f.lockKey(t, key)
		type result struct {
			claim controlplane.ClaimView
			err   error
		}
		done := make(chan result, 2)
		for range cap(done) {
			go func() {
				claim, err := f.service.RegenerateAPIKey(f.ctx, f.student, key)
				done <- result{claim, err}
			}()
		}
		f.waitForKeyWriters(t, 2, `%UPDATE api_keys SET status=$5,key_hash=%`)
		if err := blocker.Commit(); err != nil {
			t.Fatal(err)
		}
		var winner controlplane.ClaimView
		conflicts := 0
		for range cap(done) {
			got := <-done
			if got.err == nil {
				winner = got.claim
			} else if domain.ErrorCode(got.err) == domain.CodeInvalidTransition {
				conflicts++
			} else {
				t.Fatalf("unexpected concurrent rotation error: %v", got.err)
			}
		}
		if conflicts != 1 || winner.APIKey == "" {
			t.Fatalf("expected exactly one version conflict, got %d", conflicts)
		}
		view, err = f.service.StudentAPIKey(f.ctx, f.student, key)
		if err != nil || view.APIKey == nil || *view.APIKey != winner.APIKey ||
			view.ClaimedAt == nil || !view.ClaimedAt.Equal(winner.ClaimedAt) {
			t.Fatal("committed ciphertext and rotation response disagree")
		}
		f.assertBool(t, `SELECT key_version=1 AND key_hash=$2 AND (SELECT count(*) FROM api_key_audits a
			WHERE a.api_key_id=k.id AND a.action='student_regenerated')=1 FROM api_keys k WHERE id=$1`,
			key, f.manager.HashAPIKey(winner.APIKey))
		for secret, want := range map[string]int{winner.APIKey: 200, lifecycleLegacyKey: 401} {
			if result := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, "/v1/models", secret, ""); result.Code != want {
				t.Fatalf("rotated credential test: got %d want %d", result.Code, want)
			}
		}
	})

	t.Run("inactive and grandfathered names remain occupied", func(t *testing.T) {
		f := newLifecycleFixture(t)
		const name = "Occupied name"
		key := f.addKey(t, f.project, f.student, name, domain.KeyInactive, lifecycleLegacyKey)
		other := f.addProject(t, "New application", f.student)
		input := controlplane.SubmitAPIKeyInput{Name: name, OrganizationID: f.org, ProjectID: other}
		for _, flagged := range []bool{false, true} {
			f.exec(t, `UPDATE api_keys SET legacy_name_duplicate=$2 WHERE id=$1`, key, flagged)
			if _, err := f.service.SubmitAPIKey(f.ctx, f.student, input); domain.ErrorCode(err) != domain.CodeNameConflict {
				t.Fatalf("inactive Key allowed a new same-name application, legacy duplicate=%t: %v", flagged, err)
			}
		}
	})

	t.Run("withdrawal and approval serialize while history stays", func(t *testing.T) {
		f := newLifecycleFixture(t)
		key := f.addKey(t, f.project, f.student, "Application", domain.KeyPendingMentor, "")
		model := uuid.New()
		f.exec(t, `INSERT INTO models(id,model_id,display_name,status,created_at,updated_at)
			VALUES($1,'historical-model','Historical model','inactive',now(),now())`, model)
		f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, key, model)
		f.exec(t, `INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,comment,created_at)
			VALUES(gen_random_uuid(),$1,$2,'student_model_added','historical-model',now())`, key, f.student)
		f.exec(t, `INSERT INTO api_key_month_credit_buckets(id,api_key_id,project_id,month,quota_milli,
			allocation_active,charged_milli,pending_milli,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,2000,false,125,0,now(),now())`, key, f.project, usage.Month(time.Now().AddDate(0, -1, 0)))
		if err := f.service.WithdrawAPIKey(f.ctx, f.student, key, "  "); domain.ErrorCode(err) != domain.CodeValidation {
			t.Fatalf("withdrawal accepted an empty reason: %v", err)
		}
		blocker := f.lockKey(t, key)
		withdrawn, approved := make(chan error, 1), make(chan error, 1)
		go func() { withdrawn <- f.service.WithdrawAPIKey(f.ctx, f.student, key, "  Fixture reason  ") }()
		f.waitForKeyWriters(t, 1, "%UPDATE api_keys k SET status='rejected'%")
		go func() { approved <- f.service.ReviewKeyAsMentor(f.ctx, f.mentor, key, true, "", 10000) }()
		f.waitForKeyWriters(t, 1, "%SELECT owner_user_id,review_mentor_id,status FROM api_keys%FOR UPDATE%")
		if err := blocker.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-withdrawn; err != nil {
			t.Fatal(err)
		}
		if err := <-approved; domain.ErrorCode(err) != domain.CodeInvalidTransition {
			t.Fatalf("approval after the competing withdrawal: %v", err)
		}
		f.assertBool(t, `SELECT k.status='rejected' AND k.key_hash IS NULL
			AND EXISTS(SELECT 1 FROM student_project_model_grants g
				WHERE g.project_id=k.project_id AND g.student_id=k.owner_user_id AND g.model_id=$2)
			AND EXISTS(SELECT 1 FROM api_key_month_credit_buckets WHERE api_key_id=k.id AND quota_milli=2000 AND charged_milli=125)
			AND EXISTS(SELECT 1 FROM api_key_audits WHERE api_key_id=k.id AND action='student_model_added')
			AND EXISTS(SELECT 1 FROM api_key_audits WHERE api_key_id=k.id AND action='student_withdrawn' AND comment='Fixture reason')
			AND NOT EXISTS(SELECT 1 FROM api_key_audits WHERE api_key_id=k.id AND action='mentor_approved')
			FROM api_keys k WHERE k.id=$1`, key, model)
		rows, err := f.service.StudentAPIKeys(f.ctx, f.student)
		if err != nil || len(rows) != 1 || rows[0].Progress.Current != "withdrawn" || rows[0].APIKey != nil {
			t.Fatalf("withdrawn history missing from list: count=%d error=%v", len(rows), err)
		}
	})
}

func (f lifecycleFixture) assertBool(t *testing.T, statement string, args ...any) {
	t.Helper()
	var ok bool
	if err := f.db.QueryRowContext(f.ctx, statement, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("fixture invariant failed: ok=%t error=%v", ok, err)
	}
}

func (f lifecycleFixture) lockKey(t *testing.T, key uuid.UUID) *sql.Tx {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.ExecContext(f.ctx, `SELECT id FROM api_keys WHERE id=$1 FOR UPDATE`, key); err != nil {
		t.Fatal(err)
	}
	return tx
}

func (f lifecycleFixture) waitForKeyWriters(t *testing.T, want int, queryLike string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var waiting int
		err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE $1`, queryLike).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
	}
	t.Fatalf("did not observe %d blocked Key writers", want)
}

func serveLifecycleRequest(ctx context.Context, server http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "https://school.example"+path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}
