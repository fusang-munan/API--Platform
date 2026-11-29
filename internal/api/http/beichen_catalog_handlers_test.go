package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
)

func catalogHandlerRouter(s *Server, actor uuid.UUID) *gin.Engine {
	router := gin.New()
	router.Use(cors("https://console.example.test"), func(c *gin.Context) {
		c.Set(identityKey, controlplane.Identity{UserID: actor, Role: "teacher"})
	})
	group := router.Group("/providers/:provider_id/beichen")
	group.GET("/aliases", s.beichenModelAliases)
	group.PUT("/aliases", s.beichenModelAliases)
	group.POST("/rebind", s.rebindBeichenModels)
	group.POST("/catalog/rescan", s.rescanBeichenCatalog)
	group.GET("/channel-switch", s.beichenChannelSwitch)
	group.POST("/channel-switch", s.confirmBeichenChannelSwitch)
	group.POST("/sync", s.syncBeichen)
	return router
}

func TestBeichenCatalogMaintenanceRejectsInvalidRequests(t *testing.T) {
	router := catalogHandlerRouter(&Server{service: controlplane.NewService(nil, nil, nil, nil, nil, controlplane.Config{})}, uuid.New())
	prefix := "/providers/" + uuid.NewString() + "/beichen"
	for _, tc := range []struct{ method, path, body string }{
		{"PUT", "/aliases", `{"upstream_model":"one","school_model":"school"}`},
		{"PUT", "/aliases", `{"credential_id":null,"upstream_model":"one"}`},
		{"PUT", "/aliases", `{"credential_id":"invalid","upstream_model":"one","school_model":"school"}`},
		{"PUT", "/aliases", `{"credential_id":null,"upstream_model":"one","school_model":42}`},
		{"PUT", "/aliases", `{"credential_id":null,"upstream_model":" one","school_model":null}`},
		{"POST", "/catalog/rescan", `{"credential_id":"invalid"}`},
		{"POST", "/catalog/rescan", `{"credential_id":"00000000-0000-4000-8000-000000000001","unexpected":true}`},
		{"POST", "/rebind", `{}`},
		{"POST", "/rebind", `{"preview":false}`},
		{"POST", "/rebind", `{"preview":false,"preview_token":"invalid"}`},
		{"POST", "/rebind", `{"preview":true,"preview_token":"restore/invalid"}`},
		{"POST", "/rebind?preview=other", ``},
		{"POST", "/rebind?preview=true&preview=false", ``},
		{"POST", "/rebind?preview=false", `{"preview":true}`},
		{"GET", "/channel-switch?from_credential_id=wrong", ``},
		{"GET", "/channel-switch?to_credential_id=a&to_credential_id=b", ``},
		{"POST", "/channel-switch", `{"from_credential_id":"wrong"}`},
		{"POST", "/channel-switch", `{}`},
		{"POST", "/channel-switch", `{"retire":true}`},
		{"POST", "/sync", `{"credential_id":"wrong"}`},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(tc.method, prefix+tc.path, strings.NewReader(tc.body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s %s 无效请求状态码为 %d", tc.method, tc.path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	preflight := httptest.NewRequest(http.MethodOptions, prefix+"/aliases", nil)
	preflight.Header.Set("Origin", "https://console.example.test")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodPut)
	router.ServeHTTP(w, preflight)
	if w.Code != http.StatusNoContent || !strings.Contains(w.Header().Get("Access-Control-Allow-Methods"), "PUT") {
		t.Fatal("浏览器跨域预检应允许 PUT")
	}
}

func TestBeichenChannelSwitchRequiresTeacherRouteAuthentication(t *testing.T) {
	router := NewServer(nil, nil, nil, nil, HealthDependencies{}, Config{}).Handler()
	path := "/api/v1/teacher/providers/" + uuid.NewString() + "/beichen/channel-switch"
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, "https://school.example"+path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: 匿名渠道操作状态为 %d", method, w.Code)
		}
	}
}

func TestBeichenCatalogMaintenanceAliasAndPreviewContracts(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	provider, credential := uuid.New(), uuid.New()
	service := controlplane.NewService(nil, db, nil, nil, nil, controlplane.Config{})
	router := catalogHandlerRouter(&Server{service: service}, uuid.New())
	prefix := "/providers/" + provider.String() + "/beichen"
	bindingColumns := []string{"binding", "model", "school", "adapter", "key", "label", "upstream", "priority", "status"}
	catalogColumns := []string{"upstream", "key", "label", "raw", "protocols", "current", "probes", "alias", "school", "name", "fixed_price", "price_terms"}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT p.id FROM providers p").WithArgs(provider).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(provider))
	mock.ExpectQuery("SELECT DISTINCT ON").WithArgs(provider).
		WillReturnRows(sqlmock.NewRows([]string{"credential_id", "upstream_model", "school_model"}).AddRow(credential, "one", "school"))
	mock.ExpectCommit()
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, prefix+"/aliases", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-store" ||
		!strings.Contains(w.Body.String(), `"school_model":"school"`) {
		t.Fatal("别名读回响应契约错误")
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT p.id FROM providers p").WithArgs(provider).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(provider))
	mock.ExpectQuery("SELECT b.id, b.model_id").WithArgs(provider, nil).WillReturnRows(sqlmock.NewRows(bindingColumns))
	mock.ExpectQuery("SELECT model_id,adapter,max").WithArgs(provider).WillReturnRows(sqlmock.NewRows([]string{"model_id"}))
	mock.ExpectQuery("SELECT a.model,k.credential_id").WithArgs(provider, nil).WillReturnRows(sqlmock.NewRows(catalogColumns))
	evidence := `[{"credential_id":"` + credential.String() + `","credential_revision":"2026-11-27T07:00:00Z","group_id":10,
		"catalog_observed_at":"2026-11-27T07:01:00Z","evidence_since":"2026-11-27T07:00:00Z"}]`
	mock.ExpectQuery("SELECT p.status='active' AND .*COALESCE").WithArgs(provider, nil).
		WillReturnRows(sqlmock.NewRows([]string{"ready", "versions"}).AddRow(true, []byte(evidence)))
	mock.ExpectCommit()
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, prefix+"/rebind?preview=true", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"preview":true`) ||
		!strings.Contains(w.Body.String(), `"changes":[]`) || !strings.Contains(w.Body.String(), `"evidence_versions":[`) ||
		!strings.Contains(w.Body.String(), `"group_id":10,"catalog_observed_at":"2026-11-27T07:01:00Z"`) {
		t.Fatalf("绑定重建预览响应契约错误: %d %s", w.Code, w.Body.String())
	}

	school, binding := uuid.New(), uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT p.id FROM providers p").WithArgs(provider).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(provider))
	mock.ExpectQuery("SELECT b.id, b.model_id").WithArgs(provider, school).
		WillReturnRows(sqlmock.NewRows(bindingColumns).
			AddRow(binding, school, "school", "openai_responses", uuid.New(), "old fixture", "one", 7, "inactive"))
	mock.ExpectQuery("SELECT a.model,k.credential_id").WithArgs(provider, credential).
		WillReturnRows(sqlmock.NewRows(catalogColumns).
			AddRow("one", credential, "new fixture", []byte("{}"), []byte(`["openai_responses"]`), true, []byte("{}"), false, nil, nil, true, nil))
	mock.ExpectQuery("SELECT p.status='active' AND .*COALESCE").WithArgs(provider, credential).
		WillReturnRows(sqlmock.NewRows([]string{"ready", "versions"}).AddRow(true, []byte(evidence)))
	mock.ExpectCommit()
	selector := "restore/" + school.String() + "/" + credential.String()
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, prefix+"/rebind",
		strings.NewReader(`{"preview":true,"preview_token":"`+selector+`"}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"action":"enable"`) ||
		!strings.Contains(w.Body.String(), `"preview_token":"`+selector+"/") {
		t.Fatalf("定向恢复预览响应契约错误: %d %s", w.Code, w.Body.String())
	}

	unpricedSchool := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT p.id FROM providers p").WithArgs(provider).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(provider))
	mock.ExpectQuery("SELECT b.id, b.model_id").WithArgs(provider, nil).
		WillReturnRows(sqlmock.NewRows(bindingColumns).
			AddRow(binding, school, "school", "openai_chat", credential, "G3", "one", 7, "active").
			AddRow(uuid.New(), unpricedSchool, "unpriced", "openai_chat", credential, "G3", "two", 7, "active"))
	mock.ExpectQuery("SELECT model_id,adapter,max").WithArgs(provider).
		WillReturnRows(sqlmock.NewRows([]string{"model_id", "adapter", "priority"}))
	mock.ExpectQuery("SELECT a.model,k.credential_id").WithArgs(provider, nil).
		WillReturnRows(sqlmock.NewRows(catalogColumns).
			AddRow("one", credential, "G3", []byte("{}"), []byte(`["openai_responses"]`), true, []byte("{}"), false, nil, nil, true, nil).
			AddRow("two", credential, "G3", []byte("{}"), []byte(`["openai_responses"]`), true, []byte("{}"), false, nil, nil, false, nil))
	mock.ExpectQuery("SELECT p.status='active' AND .*COALESCE").WithArgs(provider, nil).
		WillReturnRows(sqlmock.NewRows([]string{"ready", "versions"}).AddRow(true, []byte(evidence)))
	mock.ExpectCommit()
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, prefix+"/rebind?preview=true", nil))
	var response struct {
		Data beichen.RebindPlan `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); w.Code != http.StatusOK || err != nil {
		t.Fatalf("混合报价预览响应错误: %d %s (%v)", w.Code, w.Body.String(), err)
	}
	if changes := response.Data.Changes; len(changes) != 1 || changes[0].ModelID != school ||
		changes[0].Action != "add" || changes[0].Adapter != "openai_responses" || changes[0].After.UpstreamModel != "one" {
		t.Fatalf("仅应给有报价的模型新增线路: %+v", changes)
	}
	if skipped := response.Data.Skipped; len(skipped) != 1 || skipped[0].SchoolModel != "unpriced" ||
		skipped[0].Adapter != "openai_responses" || skipped[0].Code != "missing_price" || skipped[0].Message == "" {
		t.Fatalf("缺少单项报价阻断: %+v", skipped)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
