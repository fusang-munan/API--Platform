package dataplane

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

func addIntegrityRealtimeBinding(t *testing.T, ctx context.Context, f beichenGatewayFixture) uuid.UUID {
	t.Helper()
	var modelID uuid.UUID
	if err := f.db.QueryRowContext(ctx, "SELECT model_id FROM model_bindings WHERE id=$1", f.binding).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	binding := uuid.New()
	if _, err := f.db.ExecContext(ctx, `INSERT INTO model_bindings
		(id,model_id,provider_id,credential_id,adapter,upstream_model_name,created_at,updated_at)
		VALUES($1,$2,$3,$4,'openai_realtime',$5,now(),now())`,
		binding, modelID, f.provider, f.credential, upstreamModel); err != nil {
		t.Fatal(err)
	}
	return binding
}

func TestGatewayIntegrityRealtimeIdleAndUnsolicitedPostgres(t *testing.T) {
	t.Setenv("NEBULA_STUDENT_CONCURRENCY_LIMIT", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	if _, err := f.db.ExecContext(ctx, "UPDATE providers SET base_url='https://provider.example.test' WHERE id=$1", f.provider); err != nil {
		t.Fatal(err)
	}
	addIntegrityRealtimeBinding(t, ctx, f)
	release := make(chan struct{})
	upstreamErr := make(chan error, 1)
	var httpHits atomic.Int64
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			httpHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"fixture-http-after-idle","status":"completed","usage":{"input_tokens":4,"output_tokens":2}}`)
			return
		}
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			upstreamErr <- err
			return
		}
		defer conn.Close()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","session":{"turn_detection":null}}`)); err != nil {
			upstreamErr <- err
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			upstreamErr <- ctx.Err()
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"fixture-unsolicited"}}`))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done","response":{"id":"fixture-unsolicited","status":"completed","usage":{"input_tokens":12,"output_tokens":3}}}`))
		_, _, err = conn.ReadMessage()
		upstreamErr <- err
	}))
	defer upstream.Close()
	UseGatewayWebSocketFixture(f.gateway, upstream)
	f.gateway.client.Transport = beichenGatewayTestTransport(func(*http.Request) (*http.Response, error) {
		httpHits.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"id":"fixture-http-after-idle","status":"completed","usage":{"input_tokens":4,"output_tokens":2}}`))}, nil
	})
	front := httptest.NewServer(f.gateway)
	defer front.Close()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+
		"/v1/realtime?model="+publicModel, http.Header{"Authorization": {"Bearer " + studentKey}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, frame, err := conn.ReadMessage(); err != nil || rawString(jsonObject(frame)["type"]) != "session.created" {
		t.Fatalf("session was not established: %q %v", frame, err)
	}
	var pending, sent int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*),count(sent_at) FROM gateway_calls").Scan(&pending, &sent); err != nil || pending != 0 || sent != 0 {
		t.Fatalf("idle Realtime consumed generation admission: pending=%d sent=%d error=%v", pending, sent, err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/responses",
		strings.NewReader(`{"model":"fixture-public","input":"fixture"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+studentKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := front.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || httpHits.Load() != 1 {
		t.Fatalf("idle socket blocked HTTP: status=%d hits=%d", response.StatusCode, httpHits.Load())
	}
	close(release)
	_, frame, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(frame), "untracked_response") {
		t.Fatalf("unsolicited generation was not rejected: %q %v", frame, err)
	}
	_, _, err = conn.ReadMessage()
	if !websocket.IsCloseError(err, websocket.CloseInternalServerErr) {
		t.Fatalf("unsolicited generation close=%v", err)
	}
	select {
	case <-upstreamErr:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var leaked int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM gateway_calls WHERE protocol='openai_realtime'").Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("unsolicited generation created %d ledger rows: %v", leaked, err)
	}
}

func TestGatewayIntegritySocketProtocolNegotiationPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	if _, err := f.db.ExecContext(ctx, "UPDATE providers SET base_url='https://provider.example.test' WHERE id=$1", f.provider); err != nil {
		t.Fatal(err)
	}
	addIntegrityRealtimeBinding(t, ctx, f)

	t.Run("Realtime selects the upstream offer downstream", func(t *testing.T) {
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := websocket.Upgrader{Subprotocols: []string{"review-second"}}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","session":{"turn_detection":null}}`))
			_, _, _ = conn.ReadMessage()
		}))
		defer upstream.Close()
		UseGatewayWebSocketFixture(f.gateway, upstream)
		front := httptest.NewServer(f.gateway)
		defer front.Close()
		dialer := websocket.Dialer{Subprotocols: []string{"review-first", "review-second"}}
		conn, _, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+
			"/v1/realtime?model="+publicModel, http.Header{"Authorization": {"Bearer " + studentKey}})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if conn.Subprotocol() != "review-second" {
			t.Fatalf("downstream protocol=%q", conn.Subprotocol())
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("Realtime rejects no upstream selection", func(t *testing.T) {
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err == nil {
				_ = conn.Close()
			}
		}))
		defer upstream.Close()
		UseGatewayWebSocketFixture(f.gateway, upstream)
		front := httptest.NewServer(f.gateway)
		defer front.Close()
		dialer := websocket.Dialer{Subprotocols: []string{"review-first"}}
		_, response, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+
			"/v1/realtime?model="+publicModel, http.Header{"Authorization": {"Bearer " + studentKey}})
		if response != nil {
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "subprotocol_mismatch") {
				t.Fatalf("protocol rejection status=%d body=%s", response.StatusCode, body)
			}
		} else if err == nil {
			t.Fatal("protocol mismatch was accepted")
		}
	})

	t.Run("Responses closes a mismatched upstream without forwarding", func(t *testing.T) {
		upstreamProtocol := make(chan string, 1)
		business := make(chan []byte, 1)
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := websocket.Upgrader{Subprotocols: []string{"review-second"}}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			upstreamProtocol <- conn.Subprotocol()
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_, data, err := conn.ReadMessage()
			if err == nil {
				business <- data
			}
		}))
		defer upstream.Close()
		UseGatewayWebSocketFixture(f.gateway, upstream)
		front := httptest.NewServer(f.gateway)
		defer front.Close()
		dialer := websocket.Dialer{Subprotocols: []string{"review-first", "review-second"}}
		conn, _, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/v1/responses",
			http.Header{"Authorization": {"Bearer " + studentKey}})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := conn.WriteJSON(map[string]string{"type": "response.create", "model": publicModel, "input": "fixture"}); err != nil {
			t.Fatal(err)
		}
		select {
		case protocol := <-upstreamProtocol:
			if protocol != "" {
				t.Fatalf("upstream unexpectedly selected %q", protocol)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		_, frame, err := conn.ReadMessage()
		if err != nil || !strings.Contains(string(frame), "subprotocol_mismatch") {
			t.Fatalf("mismatch was not rejected: %q %v", frame, err)
		}
		_, _, err = conn.ReadMessage()
		if !websocket.IsCloseError(err, websocket.CloseProtocolError) {
			t.Fatalf("mismatch close=%v", err)
		}
		select {
		case data := <-business:
			t.Fatalf("mismatched business frame was forwarded: %s", data)
		case <-time.After(100 * time.Millisecond):
		}
		var rows int
		if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM gateway_calls WHERE protocol='openai_responses'").Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("mismatch created %d rows: %v", rows, err)
		}
	})
}
