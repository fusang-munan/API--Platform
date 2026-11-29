package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/cache"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
)

const (
	authPath        = "/api/v1/auth"
	authSchoolURL   = "https://school.example:8443"
	authPassword    = "Fixture1234"
	authNewPassword = "NewFixture1234"
)

type capturedAuthMail struct {
	body string
	err  error
}

func (m *capturedAuthMail) Send(_ context.Context, _, _, body string) error {
	m.body = body
	return m.err
}

type authHTTPFixture struct {
	*usageHTTPFixture
	store *cache.Store
	redis *redis.Client
	mail  *capturedAuthMail
}

func newAuthHTTPFixture(t *testing.T) *authHTTPFixture {
	t.Helper()
	address := os.Getenv("NEBULA_TEST_REDIS")
	if address == "" {
		t.Skip("requires a disposable local Redis instance")
	}
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal("invalid test Redis URL")
	}
	ip := net.ParseIP(parsed.Hostname())
	if parsed.Scheme != "redis" || ip == nil || (!ip.IsLoopback() && !ip.IsPrivate()) || parsed.Path != "/0" {
		t.Fatal("requires explicitly isolated private Redis database 0")
	}
	options, err := redis.ParseURL(address)
	if err != nil {
		t.Fatal("invalid test Redis options")
	}
	store, err := cache.New(address, 100)
	if err != nil {
		t.Fatal("create test Redis client")
	}
	t.Cleanup(func() { _ = store.Close() })
	raw := redis.NewClient(options)
	t.Cleanup(func() { _ = raw.Close() })
	database := newUsageHTTPFixture(t)
	authContext, cancelAuth := context.WithTimeout(context.Background(), 4*time.Minute)
	database.ctx = authContext
	t.Cleanup(cancelAuth)
	if err := store.Ping(database.ctx); err != nil {
		t.Fatal("isolated test Redis did not respond")
	}
	fixture := &authHTTPFixture{usageHTTPFixture: database, store: store, redis: raw, mail: &capturedAuthMail{}}
	fixture.handler = fixture.server(store, fixture.manager, time.Minute)
	return fixture
}

func (f *authHTTPFixture) server(store *cache.Store, manager *security.Manager, accessTTL time.Duration) http.Handler {
	return f.serverWithHeartbeat(store, manager, accessTTL, 100*time.Millisecond)
}

func (f *authHTTPFixture) serverWithHeartbeat(store *cache.Store, manager *security.Manager, accessTTL, heartbeat time.Duration) http.Handler {
	repo := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, f.db)))
	service := controlplane.NewService(repo, f.db, store, manager, f.mail, controlplane.Config{
		AccessTTL: accessTTL, RefreshTTL: time.Minute, VerificationTTL: time.Minute,
		SendCooldown: time.Minute, MaxAttempts: 5, Lockout: time.Minute, InvitationTTL: time.Minute,
		PublicAppURL: "https://default.example",
	})
	return NewServer(service, manager, store, nil, HealthDependencies{}, Config{
		CookieSecure: true, RefreshTTL: time.Minute, AllowedOrigin: authSchoolURL, SSEHeartbeat: heartbeat, AllowLoopbackHTTP: true,
	}).Handler()
}

func authRequest(method, path, bearer string, cookie *http.Cookie, body any, headers http.Header) *http.Request {
	payload, _ := json.Marshal(body)
	req := httptest.NewRequest(method, authSchoolURL+path, nil)
	if body != nil {
		req = httptest.NewRequest(method, authSchoolURL+path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for name, values := range headers {
		req.Header[name] = values
	}
	return req
}

func authHTTP(h http.Handler, method, path, bearer string, cookie *http.Cookie, body any, headers http.Header) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, authRequest(method, path, bearer, cookie, body, headers))
	return w
}

type flushedRefreshWriter struct {
	http.ResponseWriter
	release <-chan struct{}
	status  int
}

func (w *flushedRefreshWriter) WriteHeader(status int) {
	w.status = status
}

func (w *flushedRefreshWriter) Write(p []byte) (int, error) {
	// Let the HTTP client read the full body while the handler is still
	// inside Write, before any response cleanup can run.
	w.Header().Set("Content-Length", strconv.Itoa(len(p)))
	w.ResponseWriter.WriteHeader(w.status)
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, err
	}
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return n, err
	}
	<-w.release
	return n, nil
}

func expectAuthStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		var reply struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		t.Fatalf("HTTP %d want %d (%s %s)", w.Code, want, reply.Error.Code, reply.Error.Message)
	}
}

func authCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == name && cookie.Value != "" && cookie.Secure && cookie.HttpOnly && cookie.SameSite == http.SameSiteLaxMode {
			return cookie
		}
	}
	t.Fatalf("missing protected %s cookie", name)
	return nil
}

func authAccess(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	session := readUsageHTTPData[controlplane.SessionView](t, w)
	if session.AccessToken == "" || session.Identity == "" || len(session.Identities) == 0 {
		t.Fatal("missing session fields")
	}
	return session.AccessToken
}

func (f *authHTTPFixture) student(t *testing.T) (uuid.UUID, string) {
	t.Helper()
	id, _ := f.account(t, "student")
	hash, err := security.HashPassword(authPassword)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE users SET password_hash=$2 WHERE id=$1", id, hash)
	return id, id.String() + "@example.test"
}

func loginChallenge(t *testing.T, h http.Handler, email, password string) *http.Cookie {
	t.Helper()
	w := authHTTP(h, "POST", authPath+"/login", "", nil, map[string]string{
		"email": email, "password": password,
	}, nil)
	expectAuthStatus(t, w, 200)
	return authCookie(t, w, loginChallengeCookieName)
}

func authSession(h http.Handler, challenge *http.Cookie, identity string) *httptest.ResponseRecorder {
	return authHTTP(h, "POST", authPath+"/session", "", challenge, map[string]string{"identity": identity}, nil)
}

func authRefresh(h http.Handler, cookie *http.Cookie) *httptest.ResponseRecorder {
	return authHTTP(h, "POST", authPath+"/refresh", "", cookie, nil, nil)
}

func TestAuthRefreshAndLogoutHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	id, email := f.student(t)
	h := f.handler
	open := func() *httptest.ResponseRecorder {
		return authSession(h, loginChallenge(t, h, email, authPassword), "student")
	}
	me := func(access string) *httptest.ResponseRecorder {
		return authHTTP(h, "GET", "/api/v1/me", access, nil, nil, nil)
	}
	t.Run("unfinished rotation returns 409 without revoking the family", func(t *testing.T) {
		first := open()
		old := authCookie(t, first, refreshCookieName)
		oldHash := cache.HashKey(f.manager.HashAuthState(old.Value))
		nextHash := cache.HashKey(f.manager.HashAuthState(uuid.NewString()))
		// Stop the fixture state between rotation and completion, then call
		// the real HTTP endpoint with the same cookie.
		if err := f.store.RotateSession(f.ctx, oldHash, nextHash, time.Minute, time.Minute); err != nil {
			t.Fatal(err)
		}
		overlap := authRefresh(h, old)
		expectAuthStatus(t, overlap, 409)
		if !strings.Contains(overlap.Body.String(), "REFRESH_IN_PROGRESS") || overlap.Header().Get("Set-Cookie") != "" {
			t.Fatal("unfinished rotation did not return the expected conflict")
		}
		expectAuthStatus(t, me(authAccess(t, first)), 200)
	})
	t.Run("visible 200 rejects immediate sequential replay", func(t *testing.T) {
		first := open()
		old := authCookie(t, first, refreshCookieName)
		other := authAccess(t, open())
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Flush-Refresh") == "true" {
				w = &flushedRefreshWriter{ResponseWriter: w, release: release}
			}
			h.ServeHTTP(w, r)
		}))
		defer srv.Close()
		defer close(release)
		refresh := func(cookie *http.Cookie, flush bool) (*http.Response, []byte) {
			ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+authPath+"/refresh", nil)
			if err != nil {
				t.Fatal(err)
			}
			if flush {
				req.Header.Set("X-Test-Flush-Refresh", "true")
				req.Close = true
			}
			req.AddCookie(cookie)
			response, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			return response, body
		}
		rotated, body := refresh(old, true)
		if rotated.StatusCode != http.StatusOK {
			t.Fatalf("first refresh returned %d, want 200", rotated.StatusCode)
		}
		replay, _ := refresh(old, false)
		if replay.StatusCode != http.StatusUnauthorized {
			t.Fatalf("immediate sequential replay returned %d, want 401", replay.StatusCode)
		}
		if replay.Header.Get("Set-Cookie") != "" {
			t.Fatal("rejected refresh overwrote the current cookie")
		}
		var envelope struct {
			Data controlplane.SessionView `json:"data"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatal(err)
		}
		access := envelope.Data.AccessToken
		var next *http.Cookie
		for _, cookie := range rotated.Cookies() {
			if cookie.Name == refreshCookieName && cookie.Value != "" {
				next = cookie
			}
		}
		if access == "" || next == nil {
			t.Fatal("first refresh did not return a complete successor session")
		}
		completedKey := "auth:refresh:used:" + cache.HashKey(f.manager.HashAuthState(old.Value)) + ":completed"
		if present, err := f.redis.Exists(f.ctx, completedKey).Result(); err != nil || present != 1 {
			t.Fatalf("successful refresh did not record completion: %v", err)
		}

		expectAuthStatus(t, me(access), 401)
		expectAuthStatus(t, me(authAccess(t, first)), 401)
		expectAuthStatus(t, authRefresh(h, next), 401)
		expectAuthStatus(t, me(other), 200)
	})
	t.Run("logout with a just-rotated cookie", func(t *testing.T) {
		old := authCookie(t, open(), refreshCookieName)
		rotated := authRefresh(h, old)
		access, next := authAccess(t, rotated), authCookie(t, rotated, refreshCookieName)
		w := authHTTP(h, "POST", authPath+"/logout", "", old, nil, nil)
		expectAuthStatus(t, w, 204)
		if cookies := w.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge >= 0 {
			t.Fatal("successful logout did not clear the cookie")
		}
		expectAuthStatus(t, authRefresh(h, next), 401)
		expectAuthStatus(t, me(access), 401)
	})
	t.Run("logout and refresh arrive together", func(t *testing.T) {
		login := open()
		initial := authAccess(t, login)
		old := authCookie(t, login, refreshCookieName)
		rotated := make(chan *httptest.ResponseRecorder, 1)
		go func() { rotated <- authRefresh(h, old) }()
		expectAuthStatus(t, authHTTP(h, "POST", authPath+"/logout", "", old, nil, nil), 204)
		result := <-rotated
		if result.Code == 200 {
			expectAuthStatus(t, me(authAccess(t, result)), 401)
			expectAuthStatus(t, authRefresh(h, authCookie(t, result, refreshCookieName)), 401)
		} else {
			expectAuthStatus(t, result, 401)
		}
		expectAuthStatus(t, me(initial), 401)
	})
	t.Run("legacy refresh and used records", func(t *testing.T) {
		raw := "fixture-" + uuid.NewString()
		hash := cache.HashKey(f.manager.HashAuthState(raw))
		old := &http.Cookie{Name: refreshCookieName, Value: raw}
		payload, _ := json.Marshal(map[string]string{
			"user_id": id.String(), "family_id": uuid.NewString(), "identity": "student",
		})
		if err := f.redis.Set(f.ctx, "auth:refresh:"+hash, payload, time.Minute).Err(); err != nil {
			t.Fatal("write fixture refresh record")
		}
		rotated := authRefresh(h, old)
		access, next := authAccess(t, rotated), authCookie(t, rotated, refreshCookieName)
		usedRaw := "fixture-" + uuid.NewString()
		usedHash := cache.HashKey(f.manager.HashAuthState(usedRaw))
		if err := f.redis.Set(f.ctx, "auth:refresh:used:"+usedHash, payload, time.Minute).Err(); err != nil {
			t.Fatal("write fixture used refresh record")
		}
		expectAuthStatus(t, authRefresh(h, &http.Cookie{Name: refreshCookieName, Value: usedRaw}), 401)
		expectAuthStatus(t, authRefresh(h, next), 401)
		expectAuthStatus(t, me(access), 401)
	})
	t.Run("legacy access cannot use its longer original expiry", func(t *testing.T) {
		now := time.Now()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, security.AccessClaims{
			Role: "student", RegisteredClaims: jwt.RegisteredClaims{
				Issuer: "nebula", Subject: id.String(), Audience: jwt.ClaimStrings{"nebula-control"},
				IssuedAt:  jwt.NewNumericDate(now.Add(-6 * time.Minute)),
				ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
			},
		}).SignedString(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		expectAuthStatus(t, me(token), 401)
	})
	t.Run("logout with current bearer and no cookie", func(t *testing.T) {
		login := open()
		access, cookie := authAccess(t, login), authCookie(t, login, refreshCookieName)
		expectAuthStatus(t, authHTTP(h, "POST", authPath+"/logout", access, nil, nil, nil), 204)
		expectAuthStatus(t, me(access), 401)
		expectAuthStatus(t, authRefresh(h, cookie), 401)
	})
}

func TestAuthChallengeAndPasswordResetHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	id, email := f.student(t)
	h := f.handler
	initial := loginChallenge(t, h, email, authPassword)
	responses := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			responses <- authSession(h, initial, "student")
		}()
	}
	close(start)
	one, two := <-responses, <-responses
	if one.Code == 401 {
		one, two = two, one
	}
	access := authAccess(t, one)
	old := authCookie(t, one, refreshCookieName)
	expectAuthStatus(t, two, 401)
	if two.Header().Get("Set-Cookie") != "" {
		t.Fatal("duplicate challenge modified the browser cookies")
	}
	pending := loginChallenge(t, h, email, authPassword)
	legacyJWT, _, err := f.manager.IssueAccessToken(id, "student")
	if err != nil {
		t.Fatal(err)
	}
	expectAuthStatus(t, authHTTP(h, "GET", "/api/v1/me", legacyJWT, nil, nil, nil), 200)
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/password/forgot", "", nil, map[string]string{"email": email}, nil), 202)
	code := regexp.MustCompile(`\b[0-9]{6}\b`).FindString(f.mail.body)
	if code == "" {
		t.Fatal("missing reset code in fixture mail")
	}

	// Block the password write after the one-time code was accepted, then
	// disconnect only this handler's Redis client as the database commits.
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(f.ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	var blockerPID int
	if err := tx.QueryRowContext(f.ctx, "SELECT pg_backend_pid()").Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	reset := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reset <- authHTTP(h, "POST", authPath+"/password/reset", "", nil, map[string]string{
			"email": email, "verification_code": code, "new_password": authNewPassword,
		}, nil)
	}()
	deadline := time.Now().Add(4 * time.Second)
	for {
		var waiting bool
		err := f.db.QueryRowContext(f.ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND $1 = ANY(pg_blocking_pids(pid)) AND strpos(query, 'UPDATE users') > 0
			)
		`, blockerPID).Scan(&waiting)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("password reset did not reach the database write: %v", err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	liveStore, err := cache.New(os.Getenv("NEBULA_TEST_REDIS"), 100)
	if err != nil {
		t.Fatal("open fresh isolated Redis connection")
	}
	defer liveStore.Close()
	live := f.server(liveStore, f.manager, time.Minute)
	duringReset := make(chan *httptest.ResponseRecorder, 2)
	go func() { duringReset <- authSession(live, pending, "student") }()
	go func() { duringReset <- authRefresh(live, old) }()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	expectAuthStatus(t, <-reset, 204)
	var resetAudits int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM auth_audits
		WHERE event='password_reset' AND outcome='succeeded' AND user_id=$1`, id).Scan(&resetAudits); err != nil || resetAudits != 1 {
		t.Fatalf("password reset audit = %d, %v", resetAudits, err)
	}
	expectAuthStatus(t, <-duringReset, 401)
	expectAuthStatus(t, <-duringReset, 401)
	expectAuthStatus(t, authSession(live, pending, "student"), 401)
	expectAuthStatus(t, authRefresh(live, old), 401)
	expectAuthStatus(t, authHTTP(live, "GET", "/api/v1/me", access, nil, nil, nil), 401)
	expectAuthStatus(t, authHTTP(live, "GET", "/api/v1/me", legacyJWT, nil, nil, nil), 401)
	authAccess(t, authSession(live, loginChallenge(t, live, email, authNewPassword), "student"))
}

func TestAuthOriginAndDependencyIsolationHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	_, email := f.student(t)
	h := f.handler
	challenge := loginChallenge(t, h, email, authPassword)
	badOrigin := http.Header{"Origin": {"https://sibling.example"}, "Sec-Fetch-Site": {"same-site"}}
	w := authHTTP(h, "POST", authPath+"/session", "", challenge, map[string]string{"identity": "student"}, badOrigin)
	expectAuthStatus(t, w, 403)
	good := authHTTP(h, "POST", authPath+"/session", "", challenge, map[string]string{"identity": "student"},
		http.Header{"Sec-Fetch-Site": {"same-origin"}})
	cookie := authCookie(t, good, refreshCookieName)
	for _, headers := range []http.Header{
		badOrigin,
		{"Sec-Fetch-Site": {"cross-site"}},
		{"Sec-Fetch-Site": {"same-site"}},
		{"Origin": {"null"}},
		{"Origin": {authSchoolURL, "https://sibling.example"}},
	} {
		for _, path := range []string{"/refresh", "/logout"} {
			w := authHTTP(h, "POST", authPath+path, "", cookie, nil, headers)
			expectAuthStatus(t, w, 403)
			if w.Header().Get("Set-Cookie") != "" {
				t.Fatal("blocked origin modified the browser cookie")
			}
		}
	}
	configuredOrigin := http.Header{"Origin": {authSchoolURL}, "Sec-Fetch-Site": {"same-site"}}
	current := authHTTP(h, "POST", authPath+"/refresh", "", cookie, nil, configuredOrigin)
	cookie = authCookie(t, current, refreshCookieName)
	pending := loginChallenge(t, h, email, authPassword)
	broken, err := cache.New(os.Getenv("NEBULA_TEST_REDIS"), 100)
	if err != nil {
		t.Fatal("open isolated test Redis client")
	}
	_ = broken.Close()
	down := f.server(broken, f.manager, time.Minute)
	for _, w := range []*httptest.ResponseRecorder{
		authSession(down, pending, "student"),
		authRefresh(down, cookie),
		authHTTP(down, "POST", authPath+"/logout", "", cookie, nil, nil),
		authHTTP(down, "POST", authPath+"/teacher-invitations/activate", "", nil,
			map[string]string{"token": "fixture", "name": "Fixture", "password": authPassword}, nil),
	} {
		expectAuthStatus(t, w, 503)
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("dependency failure modified the browser cookies")
		}
	}
	authAccess(t, authSession(h, pending, "student"))
	authAccess(t, authRefresh(h, cookie))
}

func TestAuthRegisterAndTeacherInvitationHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	h := f.handler
	email := uuid.NewString() + "@example.test"
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/verification-codes", "", nil, map[string]string{
		"email": email, "purpose": "student_registration",
	}, nil), 202)
	code := regexp.MustCompile(`\b[0-9]{6}\b`).FindString(f.mail.body)
	input := map[string]string{"email": email, "name": "Fixture", "password": authPassword, "verification_code": code}
	f.exec(t, "ALTER TABLE student_profiles ADD CONSTRAINT fixture_reject_registration CHECK (false) NOT VALID")
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/register/student", "", nil, input, nil), 503)
	f.exec(t, "ALTER TABLE student_profiles DROP CONSTRAINT fixture_reject_registration")
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/register/student", "", nil, input, nil), 201)
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/register/student", "", nil, input, nil), 409)

	_, teacher := f.account(t, "teacher")
	invited := uuid.NewString() + "@example.test"
	expectAuthStatus(t, authHTTP(h, "POST", "/api/v1/teacher/invitations", teacher, nil, map[string]string{"email": invited}, nil), 202)
	_, inviteLink, ok := strings.Cut(f.mail.body, authSchoolURL+"/activate-teacher#token=")
	if !ok || strings.TrimSpace(inviteLink) == "" {
		t.Fatal("invitation did not point to the school HTTPS activation page")
	}
	activation := map[string]string{"token": strings.TrimSpace(inviteLink), "name": "Invited Teacher", "password": authPassword}
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/teacher-invitations/activate", "", nil, activation, nil), 201)
	var activationAudits int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM auth_audits
		WHERE event='teacher_activation' AND outcome='succeeded' AND email=$1`, invited).Scan(&activationAudits); err != nil || activationAudits != 1 {
		t.Fatalf("teacher activation audit = %d, %v", activationAudits, err)
	}
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/teacher-invitations/activate", "", nil, activation, nil), 422)
	teacherSession := authSession(h, loginChallenge(t, h, invited, authPassword), "teacher")
	expectAuthStatus(t, authHTTP(h, "GET", "/api/v1/teacher/projects", authAccess(t, teacherSession), nil, nil, nil), 200)
}

func TestAuthLoginAuditHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	id, email := f.student(t)
	h := f.handler
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/login", "", nil, map[string]string{
		"email": email, "password": "DefinitelyWrong123",
	}, nil), 401)
	var failed int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM auth_audits
		WHERE event='login' AND outcome='failed' AND user_id=$1 AND failure_code=$2`,
		id, "INVALID_CREDENTIALS").Scan(&failed); err != nil || failed != 1 {
		t.Fatalf("failed login audit = %d, %v", failed, err)
	}
	loginChallenge(t, h, email, authPassword)
	var succeeded int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM auth_audits
		WHERE event='login' AND outcome='succeeded' AND user_id=$1`, id).Scan(&succeeded); err != nil || succeeded != 1 {
		t.Fatalf("successful login audit = %d, %v", succeeded, err)
	}
}

func TestAuthEventsRevalidationHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	for _, reason := range []string{"account", "identity", "logout", "expiry", "blocked permission check"} {
		t.Run(reason, func(t *testing.T) {
			id, email := f.student(t)
			handler := f.handler
			role := "student"
			switch reason {
			case "identity":
				f.exec(t, "INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())", id)
				role = "mentor"
			case "expiry":
				key := make([]byte, 32)
				manager, err := security.NewManager(key, key, key, key, 2*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				handler = f.server(f.store, manager, 2*time.Second)
			}
			session := authSession(handler, loginChallenge(t, handler, email, authPassword), role)
			srv := httptest.NewServer(handler)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+authAccess(t, session))
			response, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
				t.Fatalf("event stream did not connect (%d)", response.StatusCode)
			}
			reader := bufio.NewReader(response.Body)
			line, err := reader.ReadString('\n')
			if err != nil || !strings.Contains(line, "heartbeat") {
				t.Fatalf("event stream did not send a heartbeat: %v", err)
			}
			switch reason {
			case "account":
				f.exec(t, "UPDATE users SET status='disabled' WHERE id=$1", id)
			case "identity":
				f.exec(t, "UPDATE mentor_profiles SET status='disabled' WHERE user_id=$1", id)
			case "logout":
				cookie := authCookie(t, session, refreshCookieName)
				expectAuthStatus(t, authHTTP(handler, "POST", authPath+"/logout", "", cookie, nil, nil), 204)
			case "blocked permission check":
				tx, err := f.db.BeginTx(f.ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := tx.ExecContext(ctx, "LOCK TABLE users IN ACCESS EXCLUSIVE MODE"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := io.ReadAll(reader); err != nil {
				t.Fatal(fmt.Errorf("event stream should close after %s changes: %w", reason, err))
			}
		})
	}
}

func TestAuthEventsPermissionDeadlineHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	for _, setting := range []struct {
		name      string
		heartbeat time.Duration
	}{
		{"default", 0},
		{"configured-15s", 15 * time.Second},
	} {
		handler := f.serverWithHeartbeat(f.store, f.manager, time.Minute, setting.heartbeat)
		for _, reason := range []string{"account", "identity", "logout"} {
			t.Run(setting.name+"/"+reason, func(t *testing.T) {
				t.Parallel()
				id, email := f.student(t)
				role := "student"
				if reason == "identity" {
					f.exec(t, "INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())", id)
					role = "mentor"
				}
				session := authSession(handler, loginChallenge(t, handler, email, authPassword), role)
				access := authAccess(t, session)
				claims, err := f.manager.ParseAccessToken(access)
				if err != nil || claims.FamilyID == "" {
					t.Fatalf("session did not include a refresh family: %v", err)
				}
				var sessionCookie *http.Cookie
				if reason == "logout" {
					sessionCookie = authCookie(t, session, refreshCookieName)
				}
				srv := httptest.NewServer(handler)
				defer srv.Close()
				ctx, cancel := context.WithTimeout(f.ctx, 32*time.Second)
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+access)
				response, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
					t.Fatalf("event stream did not connect (%d)", response.StatusCode)
				}
				reader := bufio.NewReader(response.Body)
				if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, "heartbeat") {
					t.Fatalf("event stream did not send its first heartbeat: %v", err)
				}

				// Revoke just after a successful permission check to measure
				// nearly a full interval. Include the revocation call itself.
				revokedAt := time.Now()
				switch reason {
				case "account":
					f.exec(t, "UPDATE users SET status='disabled' WHERE id=$1", id)
				case "identity":
					f.exec(t, "UPDATE mentor_profiles SET status='disabled' WHERE user_id=$1", id)
				case "logout":
					expectAuthStatus(t, authHTTP(handler, "POST", authPath+"/logout", "", sessionCookie, nil, nil), 204)
					if present, err := f.redis.Exists(f.ctx, "auth:refresh:family:revoked:"+claims.FamilyID).Result(); err != nil || present != 1 {
						t.Fatalf("logout did not record the access-token family: %v", err)
					}
				}
				_, readErr := io.Copy(io.Discard, reader)
				elapsed := time.Since(revokedAt)
				if readErr != nil {
					t.Fatalf("event stream ended with an error before server close: %v", readErr)
				}
				if ctx.Err() != nil {
					t.Fatal("event stream reached the client timeout instead of the permission check")
				}
				if elapsed > 15*time.Second {
					t.Fatalf("%s revocation closed SSE after %s, want <=15s", reason, elapsed)
				}
				t.Logf("%s revocation closed SSE after %s", reason, elapsed)
			})
		}
	}
}
