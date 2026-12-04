package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestTeacherMemberQuotaRequiresAuthentication(t *testing.T) {
	s := NewServer(nil, nil, nil, nil, HealthDependencies{}, Config{})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPatch,
		"https://school.example/api/v1/teacher/projects/018a0000-0000-7000-8000-000000000001/members/018a0000-0000-7000-8000-000000000002/monthly-credit-quota", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestTeacherMemberQuotaTopUpRejectsOutdatedAmount(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	projectID, studentID, teacherID := uuid.New(), uuid.New(), uuid.New()
	now := time.Now()
	month := usage.Month(now)
	mock.ExpectBegin()
	expectTeacherMemberQuotaScope(mock, projectID, teacherID, studentID)
	mock.ExpectExec(`INSERT INTO project_month_credit_buckets`).WithArgs(projectID, month, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT id FROM project_month_credit_buckets.*FOR UPDATE`).WithArgs(projectID, month).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(uuid.New()))
	mock.ExpectQuery(`SELECT clock_timestamp`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
	mock.ExpectQuery(`SELECT monthly_credit_quota_milli,teacher_quota_ceiling_milli FROM project_members.*FOR UPDATE`).
		WithArgs(projectID, studentID).WillReturnRows(sqlmock.NewRows([]string{"quota", "teacher_ceiling"}).AddRow(120000, 120000))
	mock.ExpectRollback()

	s := &Server{service: controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(identityKey, controlplane.Identity{UserID: teacherID, Role: "teacher"}) })
	router.PATCH("/projects/:project_id/members/:user_id/monthly-credit-quota", s.updateTeacherMemberQuota)
	req := httptest.NewRequest(http.MethodPatch, "/projects/"+projectID.String()+"/members/"+studentID.String()+"/monthly-credit-quota",
		strings.NewReader(`{"monthly_credits":"110","expected_monthly_credits":"120","increase_only":true,"month":"`+month.Add(8*time.Hour).Format("2006-01")+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"INVALID_STATE_TRANSITION"`) {
		t.Fatalf("expected conflict for a stale top-up, got %d %s", w.Code, w.Body)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTeacherMemberQuotaRejectsMonthChangedWhileWaiting(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	projectID, studentID, teacherID := uuid.New(), uuid.New(), uuid.New()
	month := usage.Month(time.Now())
	mock.ExpectBegin()
	expectTeacherMemberQuotaScope(mock, projectID, teacherID, studentID)
	mock.ExpectExec(`INSERT INTO project_month_credit_buckets`).WithArgs(projectID, month, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT id FROM project_month_credit_buckets.*FOR UPDATE`).WithArgs(projectID, month).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(uuid.New()))
	mock.ExpectQuery(`SELECT clock_timestamp`).
		WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(usage.MonthEnd(month)))
	mock.ExpectRollback()

	s := &Server{service: controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(identityKey, controlplane.Identity{UserID: teacherID, Role: "teacher"}) })
	router.PATCH("/projects/:project_id/members/:user_id/monthly-credit-quota", s.updateTeacherMemberQuota)
	req := httptest.NewRequest(http.MethodPatch, "/projects/"+projectID.String()+"/members/"+studentID.String()+"/monthly-credit-quota",
		strings.NewReader(`{"monthly_credits":"110","expected_monthly_credits":"100","month":"`+beijingMonth(month)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "账月已变化") {
		t.Fatalf("the old-month adjustment must roll back after waiting, got %d %s", w.Code, w.Body)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectTeacherMemberQuotaScope(mock sqlmock.Sqlmock, projectID, teacherID, studentID uuid.UUID) {
	mock.ExpectQuery(`SELECT p.organization_id FROM projects p.*FOR NO KEY UPDATE OF p`).
		WithArgs(projectID).WillReturnRows(sqlmock.NewRows([]string{"organization_id"}).AddRow(uuid.New()))
	mock.ExpectQuery(`SELECT id FROM users .*role='teacher'.*FOR SHARE`).
		WithArgs(teacherID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(teacherID))
	mock.ExpectQuery(`SELECT u.id FROM users u.*JOIN student_profiles.*FOR SHARE OF u,sp`).
		WithArgs(studentID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(studentID))
}
