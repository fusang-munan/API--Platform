package httpapi

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func studentRecentRouter(s *Server, userID uuid.UUID) *gin.Engine {
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(identityKey, controlplane.Identity{UserID: userID, Role: "student"}) })
	router.GET("/api/v1/student/usage/recent", s.studentRecentCalls)
	return router
}

func TestStudentRecentCallsRejectsInvalidRangeAndLimit(t *testing.T) {
	router := studentRecentRouter(&Server{}, uuid.New())
	for _, path := range []string{
		"/api/v1/student/usage/recent?range=week",
		"/api/v1/student/usage/recent?range=ALL",
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"field":"range"`) ||
			w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{
		"/api/v1/student/usage/recent?limit=0",
		"/api/v1/student/usage/recent?limit=101",
		"/api/v1/student/usage/recent?limit=abc",
		"/api/v1/student/usage/recent?cursor=not-base64",
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"VALIDATION_ERROR"`) {
			t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body)
		}
	}
}

func TestStudentRecentCallsReturnsOwnCallFields(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	student := uuid.New()
	created := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT c.id,c.request_id,COALESCE(m.model_id,c.model_id::text,''),c.model_name,c.project_name")).
		WithArgs(student, sqlmock.AnyArg(), sqlmock.AnyArg(), 21).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "request_id", "model_id", "model_name", "project_name",
			"prompt_tokens", "completion_tokens", "cache_hit_tokens", "cache_write_tokens",
			"credits", "billing_state", "status", "created_at",
			"net_input", "evidence_output", "cache_read", "evidence_write", "known_total",
		}).AddRow(uuid.New(), "req-1", "gpt-5", "GPT-5", "项目一", 100, 20, int64(40), int64(5),
			"1.250", "charged", "succeeded", created, "55", "20", "40", "5", "120"))

	router := studentRecentRouter(&Server{service: controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})}, student)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/student/usage/recent?range=today&limit=20", nil))
	for _, part := range []string{`"items":[`, `"request_id":"req-1"`, `"model_id":"gpt-5"`, `"input_tokens":100`,
		`"output_tokens":20`, `"cache_read_tokens":40`, `"cache_write_tokens":5`, `"credits":"1.250"`, `"status":"succeeded"`,
		`"tokens":{"input":"55","output":"20","cache_read":"40","cache_write":"5","total":"120"}`,
		`"range":"today"`, `"range_start":`, `"range_end":`} {
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), part) {
			t.Fatalf("missing %s: status=%d body=%s", part, w.Code, w.Body)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStudentRecentContinuationKeepsFirstBeijingWindowAcrossMidnight(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	student := uuid.New()
	start := time.Date(2026, 11, 20, 16, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	lastOnFirstPage := end.Add(-time.Minute)
	olderInSameDay := start.Add(time.Hour)
	lastID, olderID := uuid.New(), uuid.New()
	cursor := usage.EncodeStudentRecentCursor(usage.StudentRecentCursor{
		Cursor: usage.Cursor{CreatedAt: lastOnFirstPage, ID: lastID}, Range: "today", RangeStart: &start, RangeEnd: &end,
	})
	mock.ExpectQuery(regexp.QuoteMeta("SELECT c.id,c.request_id,COALESCE(m.model_id,c.model_id::text,''),c.model_name,c.project_name")).
		WithArgs(student, start, end, lastOnFirstPage, lastID, 21).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "request_id", "model_id", "model_name", "project_name", "prompt_tokens", "completion_tokens",
			"cache_hit_tokens", "cache_write_tokens", "credits", "billing_state", "status", "created_at",
			"net_input", "evidence_output", "cache_read", "evidence_write", "known_total",
		}).AddRow(olderID, "older-today", "gpt-5", "GPT-5", "项目一", 10, 2, int64(0), int64(0),
			"0", "failed", "upstream_failed", olderInSameDay, nil, "2", "0", "0", "2"))

	router := studentRecentRouter(&Server{service: controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})}, student)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		"/api/v1/student/usage/recent?range=today&cursor="+cursor, nil))
	for _, part := range []string{`"request_id":"older-today"`, `"range_start":"2026-11-20T16:00:00Z"`, `"range_end":"2026-11-21T16:00:00Z"`} {
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), part) {
			t.Fatalf("continuation lost its original window: status=%d body=%s missing=%s", response.Code, response.Body, part)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStudentPersonalUsageResponsesAreNotStored(t *testing.T) {
	db, _, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	student := uuid.New()
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(identityKey, controlplane.Identity{UserID: student, Role: "student"}) })
	server := &Server{service: controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})}
	router.GET("/usage", server.studentUsage)
	router.GET("/receipt/:request_id", server.studentCallReceipt)
	for _, path := range []string{"/usage?month=2026-13", "/receipt/%2E"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s missing private no-store: headers=%v body=%s", path, response.Header(), response.Body)
		}
	}
}
