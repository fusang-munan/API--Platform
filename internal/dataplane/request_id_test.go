package dataplane

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestGatewayRequestIDIsSafeAndUpstreamCannotAppendAnother(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	request.Header.Set("X-Request-ID", "student-call_12.a")
	response := httptest.NewRecorder()
	request = withGatewayRequestID(response, request)
	if got := usage.RequestID(request.Context()); got != "student-call_12.a" {
		t.Fatalf("ledger request ID = %q", got)
	}
	copyHeaders(response.Header(), http.Header{
		"x-request-id":     {"upstream-call", "upstream-duplicate"},
		"X-Upstream-Trace": {"trace-1"},
	})
	if got := response.Header().Values("X-Request-ID"); len(got) != 1 || got[0] != "student-call_12.a" {
		t.Fatalf("platform request ID was overwritten or duplicated: %#v", got)
	}
	if response.Header().Get("X-Upstream-Trace") != "trace-1" {
		t.Fatal("unrelated upstream headers must still pass through")
	}
}

func TestGatewayRequestIDReplacesUnsafeOrRepeatedClientValues(t *testing.T) {
	for _, values := range [][]string{{"."}, {"a/b"}, {"has\x00nul"}, {" padded"}, {"same", "same"}} {
		request := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		for _, value := range values {
			request.Header.Add("X-Request-ID", value)
		}
		response := httptest.NewRecorder()
		request = withGatewayRequestID(response, request)
		id := usage.RequestID(request.Context())
		if !usage.IsSafeRequestID(id) || response.Header().Get("X-Request-ID") != id || len(response.Header().Values("X-Request-ID")) != 1 {
			t.Fatalf("unsafe/repeated client ID was not replaced consistently: values=%q id=%q headers=%v", values, id, response.Header())
		}
	}
}
