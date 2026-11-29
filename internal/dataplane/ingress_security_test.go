package dataplane

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func TestGatewayBodyLimitsAndLegacyKeyPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newBeichenGatewayFixture(t, ctx)
	g := fixture.gateway
	next, err := security.NewRuntimeManager(nil, nil, []byte("fixture-key-pepper"), make([]byte, 32), time.Minute, security.KeyRotation{
		NextAPIKeyPepper: []byte("fixture-next-pepper"), NextEncryptionKey: bytes.Repeat([]byte{1}, 32),
		WriteNextAPIKey: true, WriteNextEncrypted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	g.security = next
	if _, err := g.activeAPIKey(ctx, studentKey); err != nil {
		t.Fatalf("old hash-only API key lookup: %v", err)
	}
	g.config.MaxRequestBytes = 32
	g.config.RequestBodyTimeout = 500 * time.Millisecond
	server := httptest.NewServer(g)
	defer server.Close()
	client := server.Client()
	client.Timeout = 4 * time.Second

	do := func(path, apiKey string, body io.Reader, length int64, status int, code string) {
		t.Helper()
		req, err := http.NewRequest("POST", server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = length
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || !strings.Contains(string(data), code) {
			t.Fatalf("%s: status=%d, data=%s, error=%v, want %d %s", path, res.StatusCode, data, err, status, code)
		}
	}
	const path = "/v1/responses"
	const oversizedLength = 33
	do(path, "", strings.NewReader(strings.Repeat(" ", oversizedLength)), oversizedLength, 401, "invalid_api_key")
	do(path, studentKey, strings.NewReader(strings.Repeat(" ", oversizedLength)), oversizedLength, 413, "request_body_too_large")
	do(path, studentKey, io.NopCloser(strings.NewReader(strings.Repeat(" ", oversizedLength))), -1, 413, "request_body_too_large")
	reader, writer := io.Pipe()
	defer writer.Close()
	do(path, studentKey, reader, 20, 408, "request_body_timeout")

	req, err := http.NewRequest("GET", server.URL+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+studentKey)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("bodyless request with existing Key got %d", res.StatusCode)
	}
}

func TestGatewayLargeBodySpoolKeepsLimitAndCleansUp(t *testing.T) {
	data := bytes.Repeat([]byte{7}, 2<<20)
	replay, err := captureBody(io.NopCloser(bytes.NewReader(data)), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	if replay.path == "" {
		t.Fatal("large body stayed in memory")
	}
	body, err := replay.Open()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("spooled body changed: %v", err)
	}
	if err := replay.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := replay.Open(); err == nil {
		t.Fatal("spool still exists after cleanup")
	}
	over, err := captureBody(io.NopCloser(bytes.NewReader(data)), int64(len(data)-1))
	var limit *http.MaxBytesError
	if !errors.As(err, &limit) {
		if over != nil {
			_ = over.Close()
		}
		t.Fatalf("oversized spool returned %v", err)
	}
}
