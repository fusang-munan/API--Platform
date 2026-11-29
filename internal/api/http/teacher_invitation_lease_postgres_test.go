package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func TestTeacherInvitationLeaseMigrationPostgres(t *testing.T) {
	legacy, seeded := uuid.New(), false
	f := newUsageHTTPFixture(t, func(f *usageHTTPFixture, migration string) {
		if migration != "0084_teacher_invitation_lease.sql" {
			return
		}
		f.exec(t, `INSERT INTO users(id,name,email,password_hash,role,status,created_at,updated_at)
			VALUES($1,'Legacy invite',$2,'fixture','teacher','pending_invite',now(),now())`,
			legacy, legacy.String()+"@example.test")
		seeded = true
	})
	var reclaimable bool
	err := f.db.QueryRowContext(f.ctx, `SELECT teacher_invite_expires_at IS NULL FROM users WHERE id=$1`, legacy).Scan(&reclaimable)
	if !seeded || err != nil || !reclaimable {
		t.Fatalf("legacy invitation should have a reclaimable lease after 0084: seeded=%v reclaimable=%v err=%v", seeded, reclaimable, err)
	}
	if _, err := f.db.ExecContext(f.ctx, `UPDATE users SET status='active',teacher_invite_expires_at=now() WHERE id=$1`, legacy); err == nil {
		t.Fatal("an active teacher must never retain an invitation lease")
	}
}

func TestTeacherInvitationLeaseHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	_, inviter := f.account(t, "teacher")
	invite := func(email string) *httptest.ResponseRecorder {
		return authHTTP(f.handler, http.MethodPost, "/api/v1/teacher/invitations", inviter, nil, map[string]string{"email": email}, nil)
	}
	linkToken := func() string {
		t.Helper()
		_, token, ok := strings.Cut(f.mail.body, "/activate-teacher#token=")
		if !ok || token == "" {
			t.Fatal("invitation mail is missing an activation link")
		}
		return strings.TrimSpace(token)
	}
	activate := func(token, password string) *httptest.ResponseRecorder {
		return authHTTP(f.handler, http.MethodPost, authPath+"/teacher-invitations/activate", "", nil,
			map[string]string{"token": token, "password": password, "name": "Fixture Teacher"}, nil)
	}
	code := func(email string) *httptest.ResponseRecorder {
		return authHTTP(f.handler, http.MethodPost, authPath+"/verification-codes", "", nil,
			map[string]string{"email": email, "purpose": "student_registration"}, nil)
	}
	register := func(email string) {
		t.Helper()
		expectAuthStatus(t, code(email), 202)
		pin := regexp.MustCompile(`\b[0-9]{6}\b`).FindString(f.mail.body)
		expectAuthStatus(t, authHTTP(f.handler, http.MethodPost, authPath+"/register/student", "", nil, map[string]string{
			"email": email, "name": "Fixture Student", "password": authPassword, "verification_code": pin,
		}, nil), 201)
		var role, status string
		var profile, released bool
		err := f.db.QueryRowContext(f.ctx, `SELECT u.role,u.status,u.teacher_invite_expires_at IS NULL,
			EXISTS(SELECT 1 FROM student_profiles sp WHERE sp.user_id=u.id AND sp.status='active')
			FROM users u WHERE u.email=$1`, email).Scan(&role, &status, &released, &profile)
		if err != nil || role != "student" || status != "active" || !released || !profile {
			t.Fatalf("email was not reclaimed for the verified student: role=%q status=%q released=%v profile=%v err=%v",
				role, status, released, profile, err)
		}
	}

	t.Run("latest invitation activates once", func(t *testing.T) {
		email := uuid.NewString() + "@example.test"
		expectAuthStatus(t, invite(email), 202)
		previous := linkToken()
		expectAuthStatus(t, code(email), 409)
		expectAuthStatus(t, invite(email), 202)
		current := linkToken()
		if current == previous {
			t.Fatal("resend did not rotate the invitation")
		}
		expectAuthStatus(t, activate(previous, authNewPassword), 422)
		type attempt struct {
			password string
			response *httptest.ResponseRecorder
		}
		results := make(chan attempt, 2)
		for _, password := range []string{authPassword, authNewPassword} {
			go func() { results <- attempt{password, activate(current, password)} }()
		}
		var attempts []attempt
		for range 2 {
			select {
			case result := <-results:
				attempts = append(attempts, result)
			case <-time.After(5 * time.Second):
				t.Fatal("concurrent activation did not finish")
			}
		}
		if attempts[0].response.Code == 422 {
			attempts[0], attempts[1] = attempts[1], attempts[0]
		}
		expectAuthStatus(t, attempts[0].response, 201)
		expectAuthStatus(t, attempts[1].response, 422)
		var hash string
		var released bool
		err := f.db.QueryRowContext(f.ctx, `SELECT password_hash,teacher_invite_expires_at IS NULL FROM users
			WHERE email=$1 AND status='active'`, email).Scan(&hash, &released)
		if err != nil || !released || !security.VerifyPassword(hash, attempts[0].password) || security.VerifyPassword(hash, attempts[1].password) {
			t.Fatalf("the winning teacher password was overwritten or its lease was not released: %v", err)
		}
		expectAuthStatus(t, activate(previous, "FixturePassword3"), 422)
		expectAuthStatus(t, invite(email), 409)
	})

	t.Run("expired lease releases the email", func(t *testing.T) {
		email := uuid.NewString() + "@example.test"
		expectAuthStatus(t, invite(email), 202)
		token := linkToken()
		f.exec(t, `UPDATE users SET teacher_invite_expires_at=clock_timestamp()-interval '1 second' WHERE email=$1`, email)
		expectAuthStatus(t, activate(token, authPassword), 422)
		register(email)
		expectAuthStatus(t, activate(token, authPassword), 422)
	})

	t.Run("failed mail releases its lease", func(t *testing.T) {
		email := uuid.NewString() + "@example.test"
		f.mail.err = errors.New("fixture mail failure")
		result := invite(email)
		f.mail.err = nil
		expectAuthStatus(t, result, 503)
		token := linkToken()
		expectAuthStatus(t, activate(token, authPassword), 422)
		register(email)
	})
}
