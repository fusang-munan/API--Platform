package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
)

func TestStudentUsageReadRoutesSetNoStoreBeforeAuthRejections(t *testing.T) {
	server := NewServer(nil, nil, nil, nil, HealthDependencies{}, Config{})
	for _, path := range []string{
		"/api/v1/student/usage?month=2026-10",
		"/api/v1/student/usage/calls/req-safe",
	} {
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://school.example"+path, nil))
		if w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("anonymous %s: status=%d cache=%q body=%s", path, w.Code, w.Header().Get("Cache-Control"), w.Body)
		}
	}

	// Keep the same middleware order as registerControlPlane: no-store runs
	// before role rejection, so a teacher's 403 is not cacheable either.
	router := gin.New()
	usage := router.Group("/api/v1/student/usage", privateNoStore, func(c *gin.Context) {
		c.Set(identityKey, controlplane.Identity{UserID: uuid.New(), Role: "teacher"})
	}, requireRole("student"))
	usage.GET("", (&Server{}).studentUsage)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/student/usage", nil))
	if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("teacher role rejection: status=%d cache=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body)
	}
}

func TestStudentUsageTeacherRoleRejectionIsPrivateNoStorePostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, token := f.account(t, "teacher")
	w := f.get("/api/v1/student/usage?month=2026-10", token)
	if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("teacher accessing student usage: status=%d cache=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body)
	}
}
