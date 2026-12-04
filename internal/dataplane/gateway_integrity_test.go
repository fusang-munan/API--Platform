package dataplane

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

func TestGatewayIntegrityPublicDialPolicy(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.1.1", "224.0.0.1",
		"::1", "fc00::1", "fe80::1", "ff02::1", "::ffff:127.0.0.1"} {
		if publicUpstreamAddress(netip.MustParseAddr(address)) {
			t.Errorf("outbound policy permitted %s", address)
		}
	}
	for _, address := range []string{"93.184.216.34", "2606:4700:4700::1111"} {
		if !publicUpstreamAddress(netip.MustParseAddr(address)) {
			t.Errorf("outbound policy rejected public address %s", address)
		}
	}
	gateway := NewGateway(nil, nil, nil, Config{ConnectTimeout: time.Second})
	if _, err := gateway.client.Transport.(*http.Transport).DialContext(context.Background(), "tcp", "127.0.0.1:1"); !errors.Is(err, errUpstreamAddress) {
		t.Fatalf("default HTTP dial returned %v, expected address refusal", err)
	}
	if _, err := gateway.dialer.NetDialContext(context.Background(), "tcp", "[::1]:1"); !errors.Is(err, errUpstreamAddress) {
		t.Fatalf("default WebSocket dial returned %v, expected address refusal", err)
	}
}

func TestGatewayIntegrityRedirectStopsBeforeForwarding(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1beta/models/fixture:generateContent"} {
		t.Run(path, func(t *testing.T) {
			candidate := route{Binding: &ent.ModelBinding{Adapter: adapterForPath(path), UpstreamModelName: "fixture"},
				Provider: &ent.Provider{BaseURL: "https://provider.example.test"}, Credential: "fixture-provider-key"}
			calls := 0
			gateway := &Gateway{client: &http.Client{Transport: beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "provider.example.test" {
					t.Errorf("unexpected upstream destination %q", r.URL.Host)
				}
				return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"https://other.example.test/"}},
					Body: io.NopCloser(strings.NewReader(""))}, nil
			})}}
			w := httptest.NewRecorder()
			gateway.proxyHTTP(w, httptest.NewRequest(http.MethodPost, path, nil), nil, []route{candidate}, nil, nil)
			if calls != 1 || w.Code != http.StatusBadGateway || w.Header().Get("Location") != "" {
				t.Fatalf("redirect policies: calls=%d status=%d location=%q", calls, w.Code, w.Header().Get("Location"))
			}
		})
	}
}

func TestGatewayIntegrityResponseIdleAndReadError(t *testing.T) {
	for _, idle := range []bool{false, true} {
		reader, writer := io.Pipe()
		var body io.ReadCloser = io.NopCloser(errorReader{})
		if idle {
			body = reader
		}
		gateway := &Gateway{bodyIdleTimeout: 25 * time.Millisecond, client: &http.Client{Transport: responseTransport{
			response: &http.Response{StatusCode: 200, Header: make(http.Header), Body: body},
		}}}
		candidate := route{Binding: &ent.ModelBinding{Adapter: modelbinding.AdapterOpenaiVideo}, Provider: &ent.Provider{BaseURL: "https://provider.example.test"}}
		w := httptest.NewRecorder()
		gateway.proxyHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/fixture", nil), nil, []route{candidate}, nil, nil)
		_ = writer.Close()
		_ = reader.Close()
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "upstream_response_interrupted") {
			t.Fatalf("idle=%t status=%d body=%s", idle, w.Code, w.Body.String())
		}
	}
}

func TestGatewayIntegrityHandshakeAndHeaders(t *testing.T) {
	gateway := &Gateway{config: Config{AllowedOrigin: "https://app.example.test"}}
	for _, tc := range []struct {
		method, origin, version string
		want                    int
	}{
		{"POST", "", "13", 405},
		{"GET", "https://api.example.test", "13", 403},
		{"GET", "https://app.example.test", "12", 400},
	} {
		r := httptest.NewRequest(tc.method, "http://api.example.test/v1/realtime", nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Sec-WebSocket-Version", tc.version)
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("handshake %v: got %d", tc, w.Code)
		}
	}
	source := http.Header{}
	for _, field := range []string{"Cookie", "x-api-key", "x-goog-api-key", "Forwarded", "X-Forwarded-For", "X-Real-IP", "X-Internal-Identity", "Authorization"} {
		source.Set(field, "fixture-local-identity")
	}
	source.Set("Connection", "Keep-Alive, X-Internal-Identity")
	source.Set("OpenAI-Beta", "fixture-beta")
	source.Set("Sec-WebSocket-Protocol", "realtime, nebula-api-key.fixture, openai-insecure-api-key.fixture")
	r := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	r.Header = source
	got := upstreamWebSocketHeaders(source, "fixture-provider-key")
	if len(got) != 2 || got.Get("Authorization") != "Bearer fixture-provider-key" || got.Get("OpenAI-Beta") != "fixture-beta" {
		t.Fatalf("unexpected outgoing headers: %v", got)
	}
	protocols := upstreamSocketProtocols(r)
	if len(protocols) != 1 || protocols[0] != "realtime" {
		t.Fatalf("unexpected protocols: %v", protocols)
	}
}

func TestGatewayIntegrityAuthDependencyStatus(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("x-api-key", "fixture-anthropic")
	r.Header.Set("Authorization", "Bearer fixture-bearer")
	for _, databaseErr := range []error{errInvalidAPIKey, errors.New("fixture database unavailable")} {
		_, err := authenticateAPIKey(r, func(key string) (*ent.APIKey, error) {
			if key == "fixture-anthropic" {
				return nil, databaseErr
			}
			return nil, errInvalidAPIKey
		})
		w := httptest.NewRecorder()
		writeGatewayAuthenticationError(w, r.URL.Path, err)
		want := http.StatusServiceUnavailable
		if errors.Is(databaseErr, errInvalidAPIKey) {
			want = http.StatusUnauthorized
		}
		if w.Code != want {
			t.Fatalf("authentication returned %d, expected %d", w.Code, want)
		}
	}
	if status, _, code, _ := modelCallRejection(errors.New("fixture ledger unavailable")); status != http.StatusServiceUnavailable || code != "billing_unavailable" {
		t.Fatalf("ledger failure returned %d %s", status, code)
	}
}

func TestGatewayIntegrityMultipartMetadataAndMedia(t *testing.T) {
	replay, err := captureBody(io.NopCloser(strings.NewReader("--fixture\r\ninvalid header\r\n\r\ncontent\r\n--fixture--\r\n")), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	if metadata := extractCallCorrelation("/v1/images/edits", "multipart/form-data; boundary=fixture", replay, nil); metadata.TaskKey != "" {
		t.Fatalf("malformed part returned correlation %+v", metadata)
	}
	for _, tc := range []struct {
		adapter modelbinding.Adapter
		event   string
	}{
		{modelbinding.AdapterOpenaiImages, "image_generation.completed"},
		{modelbinding.AdapterOpenaiAudio, "transcript.text.done"},
	} {
		observer := sseObserver{adapter: tc.adapter}
		observer.observe([]byte("event: " + tc.event + "\ndata: {\"usage\":{\"input_tokens\":4,\"output_tokens\":2}}\n\n"))
		if !observer.terminal || !observer.billable() || !tokenIs(observer.metrics.PromptTokens, 4) || !tokenIs(observer.metrics.CompletionTokens, 2) {
			t.Fatalf("media terminal %s: %+v", tc.event, observer)
		}
	}
	cohere := parseJSONResponseMetrics(modelbinding.AdapterCohereRerankV2, []byte(`{"meta":{"billed_units":{"search_units":2}}}`))
	if !tokenIs(cohere.BilledSearchUnits, 2) || cohere.HasTokenUsage() {
		t.Fatalf("Cohere billing units were not kept separately: %+v", cohere)
	}
}
