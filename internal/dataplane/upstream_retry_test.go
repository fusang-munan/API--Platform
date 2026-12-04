package dataplane

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

func TestUpstreamHTTPRetryable(t *testing.T) {
	t.Parallel()
	for _, status := range []int{429} {
		if !upstreamHTTPRetryable(status) {
			t.Fatalf("expected %d to be retryable", status)
		}
	}
	for _, status := range []int{200, 400, 401, 404, 408, 500, 502, 503, 504} {
		if upstreamHTTPRetryable(status) {
			t.Fatalf("expected %d not to be retryable", status)
		}
	}
}

func TestGatewayOnlyAdvancesToBackupWhenReplayIsSafe(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		retryAfter         string
		failsBeforeConnect bool
		wantStatus         int
		backup             bool
	}{
		{"connection refused", 0, "", true, 200, true},
		{"upstream rate limit", 429, "0", false, 200, true},
		{"rate limit still in effect", 429, "10", false, 429, false},
		{"upstream may have generated", 503, "", false, 503, false},
		// 401/403/404 are rejections before generation. Replaying the same
		// body on another route cannot duplicate upstream work.
		{"authentication rejected", 401, "", false, 200, true},
		{"permission rejected", 403, "", false, 200, true},
		{"model not found", 404, "", false, 200, true},
		{"other client error is not a route rejection", 400, "", false, 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hosts []string
			g := Gateway{client: &http.Client{Transport: retryTestTransport(func(req *http.Request) (*http.Response, error) {
				hosts = append(hosts, req.URL.Host)
				if req.URL.Host == "primary.test" && tc.failsBeforeConnect {
					return nil, errors.New("fixture dial refused")
				}
				status := 200
				if req.URL.Host == "primary.test" {
					status = tc.status
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {tc.retryAfter}},
					Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})}}
			routeFor := func(host string) route {
				return route{Provider: &ent.Provider{BaseURL: "https://" + host},
					Binding: &ent.ModelBinding{UpstreamModelName: "fixture", Adapter: modelbinding.AdapterOpenaiCompatible}}
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			g.proxyHTTP(rec, req, nil, []route{routeFor("primary.test"), routeFor("backup.test")}, nil, nil)
			want := []string{"primary.test"}
			if tc.backup {
				want = append(want, "backup.test")
			}
			if rec.Code != tc.wantStatus || !slices.Equal(hosts, want) {
				t.Fatalf("status=%d attempts=%v, want %d %v", rec.Code, hosts, tc.wantStatus, want)
			}
		})
	}
}

type retryTestTransport func(*http.Request) (*http.Response, error)

func (fn retryTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestUpstreamRetryAfterDateAndSeconds(t *testing.T) {
	now := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	for _, value := range []string{"3", now.Add(3 * time.Second).Format(http.TimeFormat)} {
		if wait := upstreamRetryDelay(1, value, now); wait != 3*time.Second {
			t.Fatalf("%s should postpone the next attempt for 3 seconds, got %s", value, wait)
		}
	}
}
