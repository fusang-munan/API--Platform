package dataplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestGatewayIntegritySSEKeepsAdmissionUntilDisconnectPostgres(t *testing.T) {
	t.Setenv("NEBULA_STUDENT_CONCURRENCY_LIMIT", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	const chunk = "data: {\"type\":\"response.output_text.delta\",\"response_id\":\"fixture-partial\",\"delta\":\"hello\",\"usage\":{\"input_tokens\":7}}\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chunk)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	if _, err := f.db.ExecContext(ctx, "UPDATE providers SET base_url=$2 WHERE id=$1", f.provider, upstream.URL); err != nil {
		t.Fatal(err)
	}
	SetGatewayFixtureHTTP(f.gateway, upstream)
	firstDone := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-ID") == "fixture-sse-stream" {
			defer close(firstDone)
		}
		f.gateway.ServeHTTP(w, r)
	}))
	defer front.Close()
	clientCtx, disconnect := context.WithCancel(ctx)
	defer disconnect()
	request := func(ctx context.Context, id string) *http.Request {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/responses",
			strings.NewReader(`{"model":"fixture-public","stream":true,"input":"fixture"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+studentKey)
		r.Header.Set("X-Request-ID", id)
		return r
	}
	first, err := front.Client().Do(request(clientCtx, "fixture-sse-stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Body.Close()
	data := make([]byte, len(chunk))
	if _, err := io.ReadFull(first.Body, data); err != nil || string(data) != chunk {
		t.Fatalf("first output was not flushed: %q %v", data, err)
	}
	var pending bool
	err = f.db.QueryRowContext(ctx, `SELECT c.billing_state='pending' AND a.status='connecting'
		FROM gateway_calls c JOIN gateway_call_attempts a ON c.id=a.call_id WHERE c.request_id='fixture-sse-stream'`).Scan(&pending)
	if err != nil || !pending {
		t.Fatalf("first output released admission: %t %v", pending, err)
	}
	second, err := front.Client().Do(request(ctx, "fixture-sse-concurrent"))
	if err != nil {
		t.Fatal(err)
	}
	defer second.Body.Close()
	if second.StatusCode != http.StatusTooManyRequests || second.Header.Get("X-Nebula-Error-Code") != usage.StudentConcurrencyExceeded {
		t.Fatalf("second stream accepted: %d %q", second.StatusCode, second.Header.Get("X-Nebula-Error-Code"))
	}
	disconnect()
	select {
	case <-firstDone:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var saved bool
	err = f.db.QueryRowContext(ctx, `SELECT billing_state='charged' AND credit_milli=1250 AND usage_state='interrupted'
		AND prompt_tokens=7 AND upstream_response_id='fixture-partial' FROM gateway_calls WHERE request_id='fixture-sse-stream'`).Scan(&saved)
	if err != nil || !saved {
		t.Fatalf("disconnect lost observed output or usage: %t %v", saved, err)
	}
}

func TestGatewayIntegrityWebSocketPostgres(t *testing.T) {
	t.Run("Responses terminal and error without created", func(t *testing.T) {
		t.Setenv("NEBULA_STUDENT_CONCURRENCY_LIMIT", "1")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedIntegrityBeichenPrice(t, ctx, f)
		g := f.gateway
		g.firstFrameWait = 120 * time.Millisecond
		g.leaseInterval = 25 * time.Millisecond
		results := make(chan error, 1)
		allowClose := make(chan struct{})
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Sec-WebSocket-Protocol"); got != "responses" || r.Header.Get("Cookie") != "" {
				results <- fmt.Errorf("upstream subprotocol or headers not filtered")
				w.WriteHeader(400)
				return
			}
			upgrader := websocket.Upgrader{Subprotocols: []string{"responses"}}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				results <- err
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, _, err = conn.ReadMessage(); err != nil {
				results <- err
				return
			}
			// The lease should advance before any response terminal event.
			var initial, current time.Time
			err = f.db.QueryRowContext(ctx, `SELECT lease_expires_at FROM gateway_calls WHERE request_id='fixture-ws'`).Scan(&initial)
			current = initial
			for deadline := time.Now().Add(2 * time.Second); err == nil && !current.After(initial) && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
				err = f.db.QueryRowContext(ctx, `SELECT lease_expires_at FROM gateway_calls WHERE request_id='fixture-ws' AND billing_state='pending'`).Scan(&current)
			}
			if err != nil || !current.After(initial) {
				results <- fmt.Errorf("response did not renew admission: %v", err)
				return
			}
			err = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","error":{"event_id":"fixture-first","code":"rate_limit_exceeded"}}`))
			if err == nil {
				_, _, err = conn.ReadMessage()
			}
			if err == nil {
				err = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"fixture-terminal","status":"completed","model":"fixture-g3","usage":{"input_tokens":9,"output_tokens":2,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}}`))
			}
			if err == nil {
				select {
				case <-allowClose:
				case <-ctx.Done():
					results <- ctx.Err()
					return
				}
				err = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "fixture close reason"), time.Now().Add(time.Second))
			}
			if err == nil {
				_, _, closed := conn.ReadMessage()
				if !websocket.IsCloseError(closed, websocket.CloseTryAgainLater) {
					err = fmt.Errorf("upstream did not receive the close acknowledgement: %v", closed)
				}
			}
			results <- err
		}))
		defer upstream.Close()
		UseGatewayWebSocketFixture(g, upstream)
		front := httptest.NewServer(g)
		defer front.Close()
		target := "ws" + strings.TrimPrefix(front.URL, "http") + "/v1/responses"
		dialer := websocket.Dialer{HandshakeTimeout: time.Second, Subprotocols: []string{"responses", "nebula-api-key." + studentKey}}
		headers := http.Header{"Cookie": {"fixture=private"}, "X-Request-ID": {"fixture-ws"}}
		idle, _, err := dialer.DialContext(ctx, target, headers)
		if err != nil {
			t.Fatal(err)
		}
		defer idle.Close()
		if blocked, response, err := dialer.DialContext(ctx, target, headers); err == nil || response == nil || response.StatusCode != http.StatusTooManyRequests {
			if blocked != nil {
				_ = blocked.Close()
			}
			t.Fatalf("parallel empty socket bypassed connection admission: %v", err)
		}
		_ = idle.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := idle.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
			t.Fatalf("empty socket was not closed: %v", err)
		}
		_ = idle.Close()
		dialDeadline := time.Now().Add(time.Second)
		var active *websocket.Conn
		for {
			var response *http.Response
			active, response, err = dialer.DialContext(ctx, target, headers)
			if err == nil || response == nil || response.StatusCode != 429 || time.Now().After(dialDeadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer active.Close()
		_ = active.SetReadDeadline(time.Now().Add(5 * time.Second))
		if active.Subprotocol() != "responses" {
			t.Fatalf("downstream did not select a protocol: %q", active.Subprotocol())
		}
		for i, eventID := range []string{"fixture-first", "fixture-second"} {
			if i == 1 {
				if err := active.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":false}`)); err != nil {
					t.Fatal(err)
				}
				_, invalid, err := active.ReadMessage()
				if err != nil || rawString(jsonObject(jsonObject(invalid)["error"])["code"]) != "invalid_response_create" {
					t.Fatalf("invalid model did not reject the frame: %s %v", invalid, err)
				}
				var rows int
				if err := f.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls`).Scan(&rows); err != nil || rows != 1 {
					t.Fatalf("invalid frame created a reservation: %d %v", rows, err)
				}
			}
			if err := active.WriteJSON(map[string]string{"type": "response.create", "event_id": eventID, "model": publicModel, "input": eventID}); err != nil {
				t.Fatal(err)
			}
			_, frame, err := active.ReadMessage()
			want := []string{"error", "response.completed"}[i]
			payload := jsonObject(frame)
			if err != nil || rawString(payload["type"]) != want ||
				(i == 0 && rawString(jsonObject(payload["error"])["code"]) != "rate_limit_exceeded") {
				select {
				case upstreamErr := <-results:
					t.Logf("fixture upstream: %v", upstreamErr)
				default:
				}
				t.Fatalf("response %d: %s %v, expected %s", i, frame, err, want)
			}
		}
		close(allowClose)
		var closeErr *websocket.CloseError
		if _, _, err := active.ReadMessage(); !errors.As(err, &closeErr) || closeErr.Code != websocket.CloseTryAgainLater || closeErr.Text != "fixture close reason" {
			t.Fatalf("upstream close result was lost: %v", err)
		}
		if err := <-results; err != nil {
			t.Fatal(err)
		}
		var rejected, completed, total int
		err = f.db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE c.outcome='upstream_failed' AND beichen_state='released' AND a.http_status=429),
			count(*) FILTER(WHERE c.outcome='succeeded' AND c.upstream_response_id='fixture-terminal' AND c.prompt_tokens=9),count(*)
			FROM gateway_calls c JOIN gateway_call_attempts a ON c.id=a.call_id`).Scan(&rejected, &completed, &total)
		if err != nil || rejected != 1 || completed != 1 || total != 2 {
			t.Fatalf("WebSocket rejected=%d completed=%d total=%d: %v", rejected, completed, total, err)
		}
	})

	t.Run("Realtime explicit upstream handshake rejection", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		if _, err := f.db.ExecContext(ctx, "UPDATE model_bindings SET adapter='openai_realtime' WHERE id=$1", f.binding); err != nil {
			t.Fatal(err)
		}
		seedIntegrityBeichenPrice(t, ctx, f)
		for _, status := range []int{401, 403, 429} {
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
			UseGatewayWebSocketFixture(f.gateway, upstream)
			r := httptest.NewRequest(http.MethodGet, "/v1/realtime?model="+publicModel, nil)
			r.Header.Set("Authorization", "Bearer "+studentKey)
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Sec-WebSocket-Version", "13")
			r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			w := httptest.NewRecorder()
			f.gateway.ServeHTTP(w, r)
			upstream.Close()
			if w.Code != http.StatusBadGateway {
				t.Fatalf("upstream HTTP %d became %d: %s", status, w.Code, w.Body.String())
			}
		}
		var exact, review int
		err := f.db.QueryRowContext(ctx, `SELECT count(DISTINCT a.http_status) FILTER(WHERE a.http_status IN (401,403,429)
				AND c.outcome='upstream_failed' AND c.beichen_state='released'),
			count(*) FILTER(WHERE c.beichen_state='pending_review')
			FROM gateway_calls c JOIN gateway_call_attempts a ON c.id=a.call_id`).Scan(&exact, &review)
		if err != nil || exact != 3 || review != 0 {
			t.Fatalf("Realtime handshake rejection exact=%d review=%d: %v", exact, review, err)
		}
	})
}

func TestGatewayIntegrityOrdinaryRealtimeManualAndAutomaticPostgres(t *testing.T) {
	t.Setenv("NEBULA_STUDENT_CONCURRENCY_LIMIT", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	if _, err := f.db.ExecContext(ctx, "UPDATE providers SET base_url='https://provider.example.test' WHERE id=$1", f.provider); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE model_bindings SET adapter='openai_realtime' WHERE id=$1", f.binding); err != nil {
		t.Fatal(err)
	}
	type generation struct{ input, id string }
	calls := []generation{
		{`{"type":"response.create","event_id":"fixture-manual"}`, "fixture-manual-response"},
		{`{"type":"input_audio_buffer.append","audio":"AA=="}`, "fixture-vad-response"},
	}
	sendTerminal := make(chan struct{})
	upstreamErr := make(chan error, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			upstreamErr <- err
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, []byte(
			`{"type":"session.created","session":{"turn_detection":{"type":"server_vad","create_response":true}}}`)); err != nil {
			upstreamErr <- err
			return
		}
		for _, call := range calls {
			_, data, err := conn.ReadMessage()
			if err != nil || string(data) != call.input {
				upstreamErr <- fmt.Errorf("Realtime client frame changed: %v", err)
				return
			}
			var inFlight int
			err = f.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls c JOIN gateway_call_attempts a ON a.call_id=c.id
				WHERE c.billing_state='pending' AND a.status='connecting'`).Scan(&inFlight)
			wantInFlight := 1
			if call.id == "fixture-vad-response" {
				wantInFlight = 0
			}
			if err != nil || inFlight != wantInFlight {
				upstreamErr <- fmt.Errorf("admission before %s: count=%d want=%d error=%v", call.id, inFlight, wantInFlight, err)
				return
			}
			err = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q}}`, call.id)))
			if err != nil {
				upstreamErr <- err
				return
			}
			if call.id == "fixture-vad-response" {
				for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
					err = f.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls c JOIN gateway_call_attempts a ON a.call_id=c.id
						WHERE c.billing_state='pending' AND a.status='connecting'`).Scan(&inFlight)
					if err == nil && inFlight == 1 {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if err != nil || inFlight != 1 {
					upstreamErr <- fmt.Errorf("VAD response was not admitted before forwarding: count=%d error=%v", inFlight, err)
					return
				}
			}
			select {
			case <-sendTerminal:
			case <-ctx.Done():
				upstreamErr <- ctx.Err()
				return
			}
			err = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.done","response":{"id":%q,"status":"completed","usage":{"input_tokens":5,"output_tokens":2,"input_token_details":{"cached_tokens":1}}}}`, call.id)))
			if err != nil {
				upstreamErr <- err
				return
			}
		}
		_, data, err := conn.ReadMessage()
		if err != nil || rawString(jsonObject(data)["type"]) != "session.update" {
			upstreamErr <- fmt.Errorf("missing VAD disable: %v", err)
			return
		}
		err = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.updated","session":{"turn_detection":null}}`))
		if err == nil {
			err = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done","response":{"id":"fixture-unassociated","status":"completed","usage":{"input_tokens":77,"output_tokens":55}}}`))
		}
		if err == nil {
			_, _, _ = conn.ReadMessage()
		}
		upstreamErr <- nil
	}))
	defer upstream.Close()
	UseGatewayWebSocketFixture(f.gateway, upstream)
	front := httptest.NewServer(f.gateway)
	defer front.Close()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/v1/realtime?model="+publicModel,
		http.Header{"Authorization": {"Bearer " + studentKey}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	if _, data, err := conn.ReadMessage(); err != nil || rawString(jsonObject(data)["type"]) != "session.created" {
		t.Fatalf("Realtime session was not established: %q %v", data, err)
	}
	for i, call := range calls {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(call.input)); err != nil {
			t.Fatal(err)
		}
		_, data, err := conn.ReadMessage()
		if err != nil || responsesEventID(jsonObject(data)) != call.id || rawString(jsonObject(data)["type"]) != "response.created" {
			t.Fatalf("missing created event for %s: %s %v", call.id, data, err)
		}
		var charged int
		err = f.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls WHERE billing_state='charged'`).Scan(&charged)
		if err != nil || charged != i {
			t.Fatalf("charged before terminal for %s: %d %v", call.id, charged, err)
		}
		select {
		case sendTerminal <- struct{}{}:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		_, data, err = conn.ReadMessage()
		if err != nil || responsesEventID(jsonObject(data)) != call.id || rawString(jsonObject(data)["type"]) != "response.done" {
			t.Fatalf("missing terminal event for %s: %s %v", call.id, data, err)
		}
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{"turn_detection":null}}`)); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.ReadMessage(); err != nil || rawString(jsonObject(data)["type"]) != "session.updated" {
		t.Fatalf("VAD disable was not acknowledged: %q %v", data, err)
	}
	_, frame, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(frame), "untracked_response") {
		t.Fatalf("unassociated response was forwarded: %q %v", frame, err)
	}
	_, _, err = conn.ReadMessage()
	if !websocket.IsCloseError(err, websocket.CloseInternalServerErr) {
		t.Fatalf("unassociated response close=%v", err)
	}
	if err := <-upstreamErr; err != nil {
		t.Fatal(err)
	}
	var charged, recorded int
	err = f.db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE billing_state='charged' AND credit_milli=1250
		AND prompt_tokens=5 AND completion_tokens=2 AND cache_hit_tokens=1),count(DISTINCT upstream_response_id)
		FROM gateway_calls WHERE protocol='openai_realtime'`).Scan(&charged, &recorded)
	if err != nil || charged != 2 || recorded != 2 {
		t.Fatalf("Realtime recorded=%d charged=%d: %v", recorded, charged, err)
	}
	var total int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM gateway_calls WHERE protocol='openai_realtime'").Scan(&total); err != nil || total != 2 {
		t.Fatalf("unassociated terminal created a row: total=%d error=%v", total, err)
	}
}

func TestGatewayIntegrityGeminiBodyAndCredentialStatusPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	if _, err := f.db.ExecContext(ctx, "UPDATE providers SET base_url='https://provider.example.test' WHERE id=$1", f.provider); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE model_bindings SET adapter='google_gemini_v1beta' WHERE id=$1", f.binding); err != nil {
		t.Fatal(err)
	}
	f.gateway.config.MaxRequestBytes = 16
	hits := 0
	f.gateway.client.Transport = beichenGatewayTestTransport(func(*http.Request) (*http.Response, error) {
		hits++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`))}, nil
	})
	for _, tc := range []struct {
		query, credential, body string
		stream                  bool
		want                    int
	}{
		{"?key=fixture", "", strings.Repeat(" ", 17), false, 400},
		{"", "invalid-fixture-key", strings.Repeat(" ", 17), false, 401},
		{"", studentKey, strings.Repeat(" ", 17), false, 413},
		{"", studentKey, strings.Repeat(" ", 17), true, 413},
		{"", studentKey, `{"contents":[`, false, 400},
		{"", studentKey, "", false, 400},
		{"", studentKey, `{"contents":[]}`, false, 200},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+publicModel+":generateContent"+tc.query, strings.NewReader(tc.body)).WithContext(ctx)
		if tc.stream {
			r.ContentLength = -1
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("x-goog-api-key", tc.credential)
		w := httptest.NewRecorder()
		f.gateway.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("body length=%d query=%t streamed=%t: status=%d want=%d body=%s", len(tc.body), tc.query != "", tc.stream, w.Code, tc.want, w.Body.String())
		}
	}
	var ledger int
	if err := f.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls`).Scan(&ledger); err != nil || ledger != 1 || hits != 1 {
		t.Fatalf("preflight reached admission or provider: ledger=%d hits=%d error=%v", ledger, hits, err)
	}
}

func seedIntegrityBeichenPrice(t *testing.T, ctx context.Context, f beichenGatewayFixture) {
	t.Helper()
	if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate)
		VALUES($1,$2,'school','manual','teacher',$3,1000000,1000000)`, f.credential, upstreamModel, f.teacher); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayIntegrityTerminalWriteReplayPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	f.db.SetMaxOpenConns(4) // Maintenance keeps its advisory lock on a dedicated connection.
	if _, err := f.db.ExecContext(ctx, `UPDATE providers SET base_url='https://fixture.example.test' WHERE id=$1`, f.provider); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, `CREATE FUNCTION fixture_reject_terminal() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture temporarily rejects terminal accounting'; END $$;
		CREATE TRIGGER fixture_reject_terminal BEFORE UPDATE OF billing_state ON gateway_calls
			FOR EACH ROW WHEN (OLD.billing_state='pending' AND NEW.billing_state='charged')
			EXECUTE FUNCTION fixture_reject_terminal();
		CREATE TRIGGER fixture_reject_queue BEFORE INSERT ON gateway_call_finalizations
			FOR EACH ROW EXECUTE FUNCTION fixture_reject_terminal();`); err != nil {
		t.Fatal(err)
	}
	f.gateway.client.Transport = beichenGatewayTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"fixture-replay\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"))}, nil
	})
	const requestID = "fixture-terminal-replay"
	send := func(id string) {
		t.Helper()
		r := usageGatewayRequest(ctx, "/v1/responses", id, `{"model":"fixture-public","stream":true}`)
		response := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, response, r, false)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "fixture-replay") ||
			strings.Contains(response.Body.String(), "billing_unavailable") {
			t.Fatalf("terminal write failure changed the client stream: %d %s", response.Code, response.Body.String())
		}
	}
	send(requestID)
	if _, err := f.db.ExecContext(ctx, `DROP TRIGGER fixture_reject_queue ON gateway_call_finalizations`); err != nil {
		t.Fatal(err)
	}
	var saved string
	for deadline := time.Now().Add(5 * time.Second); ; {
		err := f.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT q.terminal::text
			FROM gateway_call_finalizations q JOIN gateway_calls c ON c.id=q.call_id
			WHERE c.request_id=$1 AND c.billing_state='pending' AND q.terminal #>> '{Metrics,UpstreamResponseID}'='fixture-replay'),'')`, requestID).Scan(&saved)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("terminal evidence did not reach the persistent queue: %v", err)
		}
		if saved != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	const secondID = "fixture-terminal-replay-next"
	send(secondID)
	if _, err := f.db.ExecContext(ctx, `UPDATE gateway_calls SET lease_expires_at=now()-interval '1 hour' WHERE request_id=$1`, requestID); err != nil {
		t.Fatal(err)
	}
	if err := f.gateway.usage.RecoverExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, `DROP TRIGGER fixture_reject_terminal ON gateway_calls`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, `UPDATE gateway_call_finalizations q
		SET terminal='{"Metrics":{"PromptTokens":"invalid"}}'::jsonb FROM gateway_calls c WHERE c.id=q.call_id AND c.request_id=$1`, requestID); err != nil {
		t.Fatal(err)
	}
	if err := f.gateway.usage.RunMaintenance(ctx, false); err == nil {
		t.Fatal("malformed queue entry did not report its failure")
	}
	var isolated bool
	err := f.db.QueryRowContext(ctx, `SELECT q.failed_attempts=1 AND q.last_error_code='invalid_terminal_payload' AND q.retry_at>now()
		AND (SELECT billing_state='charged' AND prompt_tokens=10 FROM gateway_calls WHERE request_id=$2)
		FROM gateway_call_finalizations q JOIN gateway_calls c ON c.id=q.call_id WHERE c.request_id=$1`, requestID, secondID).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("bad queue entry interrupted the next call or lost its reason: %t %v", isolated, err)
	}
	if _, err := f.db.ExecContext(ctx, `UPDATE gateway_call_finalizations q SET terminal=$2::jsonb,retry_at=now()
		FROM gateway_calls c WHERE c.id=q.call_id AND c.request_id=$1`, requestID, saved); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.gateway.usage.RunMaintenance(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{requestID, secondID} {
		var applied bool
		err = f.db.QueryRowContext(ctx, `SELECT count(*)=1 AND count(*) FILTER (
			WHERE c.billing_state='charged' AND c.outcome='succeeded'
				AND c.prompt_tokens=10 AND c.completion_tokens=2 AND c.credit_milli=1250
				AND NOT EXISTS (SELECT 1 FROM gateway_call_finalizations q WHERE q.call_id=c.id)
		)=1 FROM gateway_calls c WHERE c.request_id=$1`, id).Scan(&applied)
		if err != nil || !applied {
			t.Fatalf("terminal replay did not settle %s exactly once: %t %v", id, applied, err)
		}
	}
	var cubeCorrect bool
	err = f.db.QueryRowContext(ctx, `SELECT count(*)=1 AND min(charged_milli)=2500 AND min(charged_count)=2
		FROM monthly_usage_cube WHERE model_id=(SELECT model_id FROM gateway_calls WHERE request_id=$1)`, requestID).Scan(&cubeCorrect)
	if err != nil || !cubeCorrect {
		t.Fatalf("terminal replay changed the monthly debit: %t %v", cubeCorrect, err)
	}
}
