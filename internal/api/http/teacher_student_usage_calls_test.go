package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
)

func TestTeacherStudentUsageCallsValidatesScopeAndPagination(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	teacherID, studentID, keyID := uuid.New(), uuid.New(), uuid.New()
	server := &Server{service: controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(identityKey, controlplane.Identity{UserID: teacherID, Role: "teacher"})
	})
	router.GET("/api/v1/teacher/usage/students/:user_id/calls", server.teacherStudentUsageCalls)

	paths := []string{
		"/api/v1/teacher/usage/students/" + studentID.String() + "/calls?month=2025-02",
		"/api/v1/teacher/usage/students/" + studentID.String() + "/calls?month=2025-02&key_id=invalid&model_id=model",
		"/api/v1/teacher/usage/students/" + studentID.String() + "/calls?month=2025-02&key_id=" + keyID.String(),
		"/api/v1/teacher/usage/students/" + studentID.String() + "/calls?month=2025-02&key_id=" + keyID.String() + "&model_id=model&limit=101",
		"/api/v1/teacher/usage/students/" + studentID.String() + "/calls?month=2025-02&key_id=" + keyID.String() + "&model_id=model&cursor=bad",
	}
	for _, path := range paths {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", path, response.Code, response.Body)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
