package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

const panelManagementPath = "/api/v1/teacher/providers/00000000-0000-4000-8000-000000000001/beichen/access/00000000-0000-4000-8000-000000000002"

func TestPanelAccessRoutesRequireAuthentication(t *testing.T) {
	server := NewServer(nil, nil, nil, nil, HealthDependencies{}, Config{})
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, httptest.NewRequest(method, "https://school.example"+panelManagementPath, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status %d, want 401", method, w.Code)
		}
	}
}

func TestPanelAccessHTTPProtection(t *testing.T) {
	const allowed = "https://school.example"
	const secret = "private-panel-test-fixture"
	const validBody = `{"enabled":true,"group_id":1,"token":"` + secret + `"}`
	server := NewServer(nil, nil, nil, nil, HealthDependencies{}, Config{
		AllowedOrigin: allowed, TrustedHTTPSProxies: []netip.Prefix{netip.MustParsePrefix("172.30.10.4/32")},
	})
	server.engine = gin.New()
	server.engine.PATCH("/api/v1/teacher/providers/:provider_id/beichen/access/:credential_id", server.beichenPanelAccess)
	handler := server.Handler()
	for _, tc := range []struct {
		name, url, peer, origin, proto, body, errorText string
		status                                          int
	}{
		{"plain HTTP", "http://school.example", "", allowed, "", validBody, "HTTPS_REQUIRED", http.StatusUpgradeRequired},
		{"spoofed public peer", "http://school.example", "203.0.113.2:45678", allowed, "https", validBody, "HTTPS_REQUIRED", http.StatusUpgradeRequired},
		{"spoofed loopback", "http://school.example", "127.0.0.1:45678", allowed, "https", validBody, "HTTPS_REQUIRED", http.StatusUpgradeRequired},
		{"wrong origin", "http://backend", "172.30.10.4:45678", "https://other.example", "https", validBody, "可信 HTTPS", http.StatusBadRequest},
		{"TLS unknown field", allowed, "", "", "", `{"enabled":true,"unknown":"` + secret + `"}`, "invalid request body", http.StatusBadRequest},
		{"TLS trailing object", allowed, "", "", "", validBody + `{}`, "invalid request body", http.StatusBadRequest},
		{"TLS missing enabled", allowed, "", "", "", `{"token":"` + secret + `"}`, "请指定采价授权状态", http.StatusBadRequest},
		{"TLS numeric key ID", allowed, "", "", "", `{"upstream_key_id":42,"token":"` + secret + `"}`, "请指定采价授权状态", http.StatusBadRequest},
		{"TLS nonnumeric key ID", allowed, "", "", "", `{"enabled":true,"upstream_key_id":"42","token":"` + secret + `"}`, "invalid request body", http.StatusBadRequest},
		{"proxied HTTPS", "http://backend", "172.30.10.4:45678", allowed, "https", `{"token":"` + secret + `"}`, "请指定采价授权状态", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, tc.url+panelManagementPath, strings.NewReader(tc.body))
			if tc.peer != "" {
				req.RemoteAddr = tc.peer
			}
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("X-Forwarded-Proto", tc.proto)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.errorText) ||
				strings.Contains(w.Body.String(), secret) || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("status %d, missing expected validation response or no-store", w.Code)
			}
		})
	}
}
