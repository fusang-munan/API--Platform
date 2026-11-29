package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/starprince1234/Nebula-api/internal/dataplane"
)

type databasePingStub struct{ err error }

func (s databasePingStub) PingContext(context.Context) error { return s.err }

type cachePingStub struct{ err error }

func (s cachePingStub) Ping(context.Context) error { return s.err }

func TestHealthEndpoints(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		path       string
		health     HealthDependencies
		wantStatus int
	}{
		{name: "liveness", path: "/health/live", wantStatus: http.StatusOK},
		{
			name: "ready", path: "/health/ready",
			health:     HealthDependencies{Database: databasePingStub{}, Cache: cachePingStub{}},
			wantStatus: http.StatusOK,
		},
		{
			name: "database unavailable", path: "/health/ready",
			health:     HealthDependencies{Database: databasePingStub{err: errors.New("offline")}, Cache: cachePingStub{}},
			wantStatus: http.StatusServiceUnavailable,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := NewServer(nil, nil, nil, (*dataplane.Gateway)(nil), test.health, Config{})
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			server.Handler().ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("expected status %d, got %d", test.wantStatus, response.Code)
			}
		})
	}
}

func TestReadinessRequiresSchemaAndIdentifiesRelease(t *testing.T) {
	server := NewServer(nil, nil, nil, nil, HealthDependencies{
		Database: databasePingStub{}, Cache: cachePingStub{}, Release: "fixture-release",
		Schema: func(context.Context) error { return errors.New("private migration detail") },
	}, Config{})
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(body, `"schema":"unavailable"`) || !strings.Contains(body, `"release":"fixture-release"`) ||
		strings.Contains(body, "private migration detail") {
		t.Fatalf("readiness returned %d %s", response.Code, body)
	}
}
