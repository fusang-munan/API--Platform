package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func TestSensitiveIngressRequiresHTTPS(t *testing.T) {
	const control = "/api/v1/auth/refresh"
	handler := NewServer(&controlplane.Service{}, nil, nil, dataplane.NewGateway(nil, nil, nil, nil, dataplane.Config{}),
		HealthDependencies{}, Config{AllowLoopbackHTTP: true, TrustedHTTPSProxies: []netip.Prefix{netip.MustParsePrefix("172.30.10.4/32")}}).Handler()
	for _, tc := range []struct {
		name, method, target, peer string
		protos                     []string
		status                     int
	}{
		{"remote login", "POST", "http://school.example" + control, "198.51.100.1:222", nil, 426},
		{"private peer cannot assert HTTPS", "POST", "http://school.example" + control, "172.30.10.8:222", []string{"https"}, 426},
		{"trusted proxy", "POST", "http://school.example" + control, "172.30.10.4:222", []string{"https"}, 401},
		{"duplicate forwarded scheme", "POST", "http://school.example" + control, "172.30.10.4:222", []string{"https", "https"}, 426},
		{"combined forwarded scheme", "POST", "http://school.example" + control, "172.30.10.4:222", []string{"https,http"}, 426},
		{"trusted plain public host", "POST", "http://school.example" + control, "172.30.10.4:222", []string{"http"}, 426},
		{"trusted local Compose proxy", "POST", "http://127.0.0.1:25555" + control, "172.30.10.4:222", []string{"http"}, 401},
		{"trusted localhost Compose proxy", "POST", "http://localhost:25555" + control, "172.30.10.4:222", []string{"http"}, 401},
		{"native TLS", "POST", "https://school.example" + control, "198.51.100.1:222", nil, 401},
		{"direct local", "POST", "http://localhost:5173" + control, "127.0.0.1:222", nil, 401},
		{"direct IPv6 local", "POST", "http://[::1]:5173" + control, "[::1]:222", nil, 401},
		{"public host via loopback", "POST", "http://school.example" + control, "127.0.0.1:222", nil, 426},
		{"forged local host", "POST", "http://localhost" + control, "198.51.100.1:222", nil, 426},
		{"loopback HTTP through proxy", "POST", "http://localhost" + control, "127.0.0.1:222", []string{"http"}, 426},
		{"student Key claim", "POST", "http://school.example/api/v1/student/api-keys/fixture/claim", "198.51.100.1:222", nil, 426},
		{"model list", "GET", "http://school.example/v1/models", "198.51.100.1:222", nil, 426},
		{"Anthropic", "POST", "http://school.example/v1/messages", "198.51.100.1:222", nil, 426},
		{"Gemini", "POST", "http://school.example/v1beta/models/fixture:generateContent", "198.51.100.1:222", nil, 426},
		{"Cohere", "POST", "http://school.example/v2/rerank", "198.51.100.1:222", nil, 426},
		{"live stays available", "GET", "http://school.example/health/live", "198.51.100.1:222", nil, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			req.RemoteAddr = tc.peer
			for _, proto := range tc.protos {
				req.Header.Add("X-Forwarded-Proto", proto)
			}
			if tc.status == 426 {
				req.Header.Set("Authorization", "Bearer fixture-should-not-appear")
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("got status %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			if tc.status == 426 && (res.Header().Get("Cache-Control") != "private, no-store" ||
				!strings.Contains(res.Body.String(), "HTTPS") || strings.Contains(res.Body.String(), "fixture-should-not-appear")) {
				t.Fatalf("incomplete or unsafe HTTPS response: %s", res.Body)
			}
		})
	}
}

func TestAuthCacheControlAndScopedKeys(t *testing.T) {
	const origin = "https://school.example"
	handler := NewServer(&controlplane.Service{}, nil, nil, nil, HealthDependencies{},
		Config{AllowedOrigin: origin, ControlMaxRequestBytes: 32}).Handler()
	for _, tc := range []struct {
		method, path, body, origin string
		status                     int
	}{
		{"POST", "/session", `{"identity":"student"}`, "", 401},
		{"POST", "/refresh", "", "", 401},
		{"POST", "/refresh", "", "https://other.example", 403},
		{"POST", "/refresh", strings.Repeat(" ", 33), "", 413},
		{"OPTIONS", "/login", "", "https://other.example", 403},
		{"OPTIONS", "/session", "", origin, 204},
		{"GET", "", "", "", 404},
		{"POST", "/refresh/", "", "", 307},
	} {
		req := httptest.NewRequest(tc.method, origin+"/api/v1/auth"+tc.path, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status || res.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: status=%d, cache=%q, body=%s", tc.method, tc.path, res.Code, res.Header().Get("Cache-Control"), res.Body)
		}
	}

	manager, err := security.NewRuntimeManager(nil, nil, []byte("fixture-key-pepper"), nil, time.Minute, security.KeyRotation{})
	if err != nil {
		t.Fatal(err)
	}
	gate := dataplane.NewGateway(nil, nil, nil, manager, dataplane.Config{})
	handler = NewServer(nil, manager, nil, gate, HealthDependencies{}, Config{}).Handler()
	for path, status := range map[string]int{"/api/v1/me": 503, "/v1/models": 401, "/health/live": 200} {
		req := httptest.NewRequest("GET", origin+path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s: got %d, want %d", path, res.Code, status)
		}
	}
	manager, err = security.NewRuntimeManager([]byte("fixture-signing-key"), nil, nil, nil, time.Minute, security.KeyRotation{})
	if err != nil {
		t.Fatal(err)
	}
	handler = NewServer(nil, manager, nil, nil, HealthDependencies{}, Config{}).Handler()
	for _, tc := range []struct {
		method, path string
		status       int
	}{{"POST", "/api/v1/auth/refresh", 503}, {"GET", "/api/v1/me", 401}} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(tc.method, origin+tc.path, nil))
		if res.Code != tc.status {
			t.Fatalf("missing session-state key: %s got %d, want %d", tc.path, res.Code, tc.status)
		}
	}
}

func TestControlBodyTotalDeadline(t *testing.T) {
	handler := NewServer(&controlplane.Service{}, nil, nil, nil, HealthDependencies{},
		Config{AllowLoopbackHTTP: true, ControlMaxRequestBytes: 32, ControlBodyTimeout: 150 * time.Millisecond}).Handler()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	reader, writer := io.Pipe()
	defer writer.Close()
	req, err := http.NewRequest("POST", server.URL+"/api/v1/auth/session", reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 20
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 408 || !strings.Contains(string(data), "REQUEST_BODY_TIMEOUT") ||
		res.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("slow control request: status=%d, body=%s, error=%v", res.StatusCode, data, err)
	}
	req, err = http.NewRequest("POST", server.URL+"/api/v1/auth/session",
		io.NopCloser(strings.NewReader(strings.Repeat(" ", 33))))
	if err != nil {
		t.Fatal(err)
	}
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 413 || !strings.Contains(string(data), "REQUEST_BODY_TOO_LARGE") {
		t.Fatalf("oversized chunked control request: status=%d, body=%s, error=%v", res.StatusCode, data, err)
	}
}
