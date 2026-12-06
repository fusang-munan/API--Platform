package dataplane

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestGatewayUsagePersistsFourProtocolsPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedIntegrityBeichenPrice(t, ctx, f)
	const chat = `{"model":"fixture-public","messages":[{"role":"user","content":"hello"}]}`
	const responses = `{"model":"fixture-public","input":"hello"}`
	const messages = `{"model":"fixture-public","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
	const gemini = `{"contents":[{"parts":[{"text":"hello"}]}]}`
	const chatUsage = `{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":1,"cache_write_tokens":0}}`
	const responsesUsage = `{"input_tokens":10,"output_tokens":2,"total_tokens":12,"input_tokens_details":{"cached_tokens":1,"cache_write_tokens":0}}`
	const anthropicUsage = `{"input_tokens":5,"output_tokens":2,"total_tokens":12,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}`
	const geminiUsage = `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"cachedContentTokenCount":1}`

	for _, row := range []struct {
		name, adapter, path, request, contentType, body string
		input, output, total, read, write, uncached     int64
		state, reason                                   string
	}{
		{"chat-json", "openai_compatible", "/v1/chat/completions", chat, "application/json",
			`{"model":"fixture-g3","choices":[{"finish_reason":"stop"}],"usage":` + chatUsage + "}",
			10, 2, 12, 1, 0, 9, "reported", ""},
		{"chat-sse", "openai_compatible", "/v1/chat/completions", chat, "text/event-stream",
			"data: " + `{"id":"chat","model":"fixture-g3","choices":[{"finish_reason":"stop"}]}` + "\n" +
				"data: " + `{"id":"chat","model":"fixture-g3","choices":[],"usage":` + chatUsage + "}\n" + "data: [DONE]",
			10, 2, 12, 1, 0, 9, "reported", ""},
		{"chat-usage-disabled", "openai_compatible", "/v1/chat/completions",
			strings.TrimSuffix(chat, "}") + `,"stream":true,"stream_options":{"include_usage":false}}`, "text/event-stream",
			"data: " + `{"model":"fixture-g3","choices":[{"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n",
			-1, -1, -1, -1, -1, -1, "missing", "usage_not_reported"},
		{"responses-json", "openai_responses", "/v1/responses", responses, "text/event-stream",
			`{"status":"completed","model":"fixture-g3","usage":` + responsesUsage + "}",
			10, 2, 12, 1, 0, 9, "reported", ""},
		{"responses-mislabeled-sse", "openai_responses", "/v1/responses", responses, "application/json",
			"\xef\xbb\xbf: prelude\r\n\r\nevent: response.completed\r\ndata: " +
				`{"response":{"id":"resp_tail","status":"completed","model":"fixture-g3","usage":` + responsesUsage + "}}",
			10, 2, 12, 1, 0, 9, "reported", ""},
		{"responses-ambiguous-split", "openai_responses", "/v1/responses", responses, "application/json",
			`{"status":"completed","model":"fixture-g3","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12,"input_tokens_details":{"cached_tokens":1}}}`,
			10, 2, 12, 1, -1, -1, "partial", "token_breakdown_unconfirmed"},
		{"anthropic-json", "anthropic", "/v1/messages", messages, "application/json",
			`{"model":"fixture-g3","stop_reason":"end_turn","usage":` + anthropicUsage + "}",
			5, 2, 12, 3, 2, 5, "reported", ""},
		{"anthropic-sse", "anthropic", "/v1/messages", messages, "text/event-stream",
			"data: " + `{"type":"message_start","message":{"id":"msg_fixture","model":"fixture-g3","usage":{"input_tokens":5,"output_tokens":0,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}` + "\n\n" +
				"data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2,"total_tokens":12}}` + "\n\n" +
				"event: message_stop\ndata: {}",
			5, 2, 12, 3, 2, 5, "reported", ""},
		{"anthropic-start-zero", "anthropic", "/v1/messages", messages, "text/event-stream",
			"data: " + `{"type":"message_start","message":{"id":"msg_zero","model":"fixture-g3","usage":{"input_tokens":5,"output_tokens":0}}}` + "\n\n" +
				"data: " + `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
				"data: " + `{"type":"message_stop"}`,
			5, -1, -1, -1, -1, 5, "partial", "terminal_usage_incomplete"},
		{"gemini-json-array", "google_gemini_v1beta", "/v1beta/models/fixture-public:streamGenerateContent", gemini, "application/json",
			`[{"modelVersion":"fixture-g3","candidates":[{"finishReason":"STOP"}]},{"usageMetadata":` + geminiUsage + "}]",
			10, 2, 12, 1, -1, 9, "partial", "cache_write_not_in_usage_metadata"},
		{"gemini-sse", "google_gemini_v1beta", "/v1beta/models/fixture-public:streamGenerateContent?alt=sse", gemini, "text/event-stream",
			"data: " + `{"modelVersion":"fixture-g3","candidates":[{"finishReason":"STOP"}]}` + "\n\n" + "data: " + `{"usageMetadata":` + geminiUsage + "}",
			10, 2, 12, 1, -1, 9, "partial", "cache_write_not_in_usage_metadata"},
		{"gemini-cache-read-missing", "google_gemini_v1beta", "/v1beta/models/fixture-public:streamGenerateContent?alt=sse", gemini, "text/event-stream",
			"data: " + `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`,
			10, 2, 12, -1, -1, -1, "partial", "cache_read_not_in_usage_metadata"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := f.db.ExecContext(ctx, `UPDATE model_bindings SET adapter=$2 WHERE id=$1`, f.binding, row.adapter); err != nil {
				t.Fatal(err)
			}
			f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {row.contentType}},
					Body: io.NopCloser(strings.NewReader(row.body))}, nil
			})
			request := usageGatewayRequest(ctx, row.path, row.name, row.request)
			response := httptest.NewRecorder()
			serveGatewayFixture(t, f.gateway, response, request, false)
			if response.Code != http.StatusOK || response.Body.String() != row.body || response.Header().Get("Content-Type") != row.contentType {
				t.Fatalf("upstream response changed: HTTP %d %q", response.Code, response.Body.String())
			}
			var recorded bool
			err := f.db.QueryRowContext(ctx, `SELECT count(*)=1 AND bool_and(
				protocol=$2 AND model_id=(SELECT id FROM models WHERE model_id='fixture-public')
				AND upstream_model_name='fixture-g3' AND provider_credential_id=$3 AND outcome='succeeded'
				AND COALESCE(prompt_tokens,-1)=$4 AND COALESCE(completion_tokens,-1)=$5 AND COALESCE(total_tokens,-1)=$6
				AND COALESCE(cache_hit_tokens,-1)=$7 AND COALESCE(cache_write_tokens,-1)=$8 AND COALESCE(cache_miss_tokens,-1)=$9
				AND usage_state=$10 AND COALESCE(usage_reason,'')=$11) FROM gateway_calls WHERE request_id=$1`,
				row.name, row.adapter, f.credential, row.input, row.output, row.total, row.read, row.write, row.uncached, row.state, row.reason).Scan(&recorded)
			if err != nil || !recorded {
				var state, reason, counters string
				_ = f.db.QueryRowContext(ctx, `SELECT COALESCE(usage_state,''),COALESCE(usage_reason,''),
					json_build_array(prompt_tokens,completion_tokens,total_tokens,cache_hit_tokens,cache_write_tokens,cache_miss_tokens)::text
					FROM gateway_calls WHERE request_id=$1`, row.name).Scan(&state, &reason, &counters)
				t.Fatalf("usage did not match on one call: %t, %v · %s %s %s", recorded, err, state, reason, counters)
			}
		})
	}
}

func TestGatewayUsageSSETailAfterDownstreamWriteFailurePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedIntegrityBeichenPrice(t, ctx, f)
	for _, tail := range []bool{true, false} {
		t.Run(fmt.Sprint("terminal=", tail), func(t *testing.T) {
			const prelude = "data: {\"type\":\"response.output_text.delta\",\"response_id\":\"resp_usage\",\"delta\":\"hi\",\"usage\":{\"input_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":1,\"cache_write_tokens\":0}}}\n\n"
			const terminal = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_usage\",\"status\":\"completed\",\"model\":\"fixture-g3\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12,\"prompt_cache_miss_tokens\":10}}}"
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			go func() {
				_, _ = io.WriteString(writer, prelude)
				if tail {
					_, _ = io.WriteString(writer, terminal)
					_ = writer.Close()
				}
			}()
			f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
			})
			id := fmt.Sprintf("usage-tail-%t", tail)
			r := usageGatewayRequest(ctx, "/v1/responses", id, `{"model":"fixture-public","stream":true}`)
			w := &disconnectWriter{ResponseRecorder: httptest.NewRecorder(), failWrite: true}
			start := time.Now()
			serveGatewayFixture(t, f.gateway, w, r, false)
			if w.writes != 1 || time.Since(start) > 4*time.Second {
				t.Fatalf("bounded observation did not stop: downstream writes=%d", w.writes)
			}
			var output, uncached sql.NullInt64
			var state, reason string
			err := f.db.QueryRowContext(ctx, `SELECT completion_tokens,cache_miss_tokens,usage_state,COALESCE(usage_reason,'')
				FROM gateway_calls WHERE request_id=$1 AND prompt_tokens=10`, id).Scan(&output, &uncached, &state, &reason)
			if err != nil || tail && (output != (sql.NullInt64{Int64: 2, Valid: true}) || state != "reported") ||
				!tail && (output.Valid || uncached != (sql.NullInt64{Int64: 9, Valid: true}) ||
					state != "interrupted" || reason != "usage_observation_timeout") {
				t.Fatalf("after disconnect: output=%v uncached=%v state=%q reason=%q: %v", output, uncached, state, reason, err)
			}
		})
	}
}

func TestGatewayUsageDeclaredJSONSSETailHasHardDeadlinePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedIntegrityBeichenPrice(t, ctx, f)
	f.gateway.disconnectGrace = 15 * time.Second
	const prelude = "data: {\"type\":\"response.output_text.delta\",\"response_id\":\"resp_plain\",\"delta\":\"hi\",\"usage\":{\"input_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":1,\"cache_write_tokens\":0}}}\n\n"
	const terminal = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_plain\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12}}}\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, prelude)
		w.(http.Flusher).Flush()
		time.Sleep(1500 * time.Millisecond)
		_, _ = io.WriteString(w, terminal)
		w.(http.Flusher).Flush()
	}))
	defer upstream.Close()
	address, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		request := r.Clone(r.Context())
		request.URL.Scheme, request.URL.Host, request.Host = address.Scheme, address.Host, address.Host
		return upstream.Client().Transport.RoundTrip(request)
	})
	front := httptest.NewServer(f.gateway)
	defer front.Close()
	clientCtx, disconnect := context.WithCancel(ctx)
	defer disconnect()
	request, err := http.NewRequestWithContext(clientCtx, http.MethodPost, front.URL+"/v1/responses",
		strings.NewReader(`{"model":"fixture-public","stream":false}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+studentKey)
	request.Header.Set("X-Request-ID", "usage-declared-json")
	response, err := front.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	got := make([]byte, len(prelude))
	if _, err := io.ReadFull(response.Body, got); err != nil || string(got) != prelude {
		t.Fatalf("prelude was not forwarded: %q %v", got, err)
	}
	start := time.Now()
	disconnect()
	deadline := time.Now().Add(time.Second)
	for {
		var complete, interrupted bool
		var output sql.NullInt64
		err := f.db.QueryRowContext(ctx, `SELECT usage_state='interrupted',completion_tokens,
			COALESCE(usage_reason,'') IN ('response_interrupted','usage_observation_timeout')
			FROM gateway_calls WHERE request_id='usage-declared-json'`).Scan(&interrupted, &output, &complete)
		if err == nil && interrupted && !output.Valid && complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("declared JSON stream recorded after the hard deadline: interrupted=%t output=%v complete=%t err=%v", interrupted, output, complete, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("tail observation exceeded its hard deadline: %s", elapsed)
	} else {
		t.Logf("declared JSON SSE tail stopped after %s", elapsed)
	}
}

func TestGatewayUsageResponsesWebSocketTailPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedIntegrityBeichenPrice(t, ctx, f)
	closedClient := make(chan struct{})
	upstreamError := make(chan error, 1)
	const prelude = `{"type":"response.output_text.delta","delta":"hi"}`
	terminal := func(id string) string {
		return fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","model":"fixture-g3",
			"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12,"prompt_cache_miss_tokens":10}}}`, id)
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrade := websocket.Upgrader{}
		conn, err := upgrade.Upgrade(w, r, nil)
		if err != nil {
			upstreamError <- err
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		write := func(s string) error { return conn.WriteMessage(websocket.TextMessage, []byte(s)) }
		_, _, err = conn.ReadMessage()
		if err == nil {
			err = write(prelude)
		}
		if err == nil {
			err = write(terminal("ws-first"))
		}
		if err == nil {
			err = write(terminal("ws-first"))
		}
		if err == nil {
			_, _, err = conn.ReadMessage()
		}
		if err == nil {
			err = write(prelude)
		}
		if err == nil {
			select {
			case <-closedClient:
				time.Sleep(30 * time.Millisecond)
				err = write(terminal("ws-second"))
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		upstreamError <- err
	}))
	defer upstream.Close()
	UseGatewayWebSocketFixture(f.gateway, upstream)
	front := httptest.NewServer(f.gateway)
	defer front.Close()
	client, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/v1/responses",
		http.Header{"Authorization": {"Bearer " + studentKey}, "X-Request-ID": {"ws-usage"}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	create := []byte(`{"type":"response.create","model":"fixture-public","input":"hello"}`)
	for i, want := range [][]string{{prelude, terminal("ws-first")}, {prelude}} {
		if err := client.WriteMessage(websocket.TextMessage, create); err != nil {
			t.Fatal(err)
		}
		for _, frame := range want {
			if _, body, err := client.ReadMessage(); err != nil || string(body) != frame {
				t.Fatalf("WS turn %d, frame=%s err=%v", i, body, err)
			}
		}
	}
	_ = client.Close()
	close(closedClient)
	if err := <-upstreamError; err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		var all, recorded int
		err := f.db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE usage_state='reported'
			AND prompt_tokens=10 AND completion_tokens=2 AND total_tokens=12
			AND upstream_response_id IN ('ws-first','ws-second') AND upstream_model_name='fixture-g3')
			FROM gateway_calls WHERE protocol='openai_responses'`).Scan(&all, &recorded)
		if err != nil || all > 2 || time.Now().After(deadline) {
			t.Fatalf("WebSocket calls=%d recorded=%d: %v", all, recorded, err)
		}
		if all == 2 && recorded == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGatewayUsageDeclaredJSONResponseKeepsBaselineGracePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedIntegrityBeichenPrice(t, ctx, f)
	f.gateway.disconnectGrace = 15 * time.Second
	const body = `{"model":"fixture-g3","status":"completed","usage":{"input_tokens":4415,"output_tokens":2326,"total_tokens":6741,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body[:20])
		w.(http.Flusher).Flush()
		close(started)
		time.Sleep(800 * time.Millisecond)
		_, _ = io.WriteString(w, body[20:])
	}))
	defer upstream.Close()
	address, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		request := r.Clone(r.Context())
		request.URL.Scheme, request.URL.Host, request.Host = address.Scheme, address.Host, address.Host
		return upstream.Client().Transport.RoundTrip(request)
	})
	front := httptest.NewServer(f.gateway)
	defer front.Close()
	clientCtx, disconnect := context.WithCancel(ctx)
	defer disconnect()
	request, err := http.NewRequestWithContext(clientCtx, http.MethodPost, front.URL+"/v1/responses",
		strings.NewReader(`{"model":"fixture-public","stream":false}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+studentKey)
	request.Header.Set("X-Request-ID", "usage-json-baseline")
	result := make(chan error, 1)
	go func() {
		response, err := front.Client().Do(request)
		if err == nil {
			_ = response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("upstream JSON prefix did not start")
	}
	disconnect()
	<-result
	deadline := time.Now().Add(4 * time.Second)
	for {
		var charged bool
		err := f.db.QueryRowContext(ctx, `SELECT billing_state='charged' AND outcome='succeeded'
			AND prompt_tokens=4415 AND completion_tokens=2326 AND total_tokens=6741
			FROM gateway_calls WHERE request_id='usage-json-baseline'`).Scan(&charged)
		if err == nil && charged {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("real JSON lost its baseline cancellation grace: charged=%t err=%v", charged, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type slowCloseBody struct {
	io.Reader
	delay time.Duration
}

func (b *slowCloseBody) Close() error {
	time.Sleep(b.delay)
	return nil
}

func TestGatewayUsageTerminalWriteDoesNotWaitForBodyClosePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedIntegrityBeichenPrice(t, ctx, f)
	const body = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_slow_close\",\"status\":\"completed\",\"model\":\"fixture-g3\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12,\"input_tokens_details\":{\"cached_tokens\":1,\"cache_write_tokens\":0}}}}\n\n"
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		return &http.Response{StatusCode: http.StatusOK,
			Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body:   &slowCloseBody{Reader: strings.NewReader(body), delay: 700 * time.Millisecond}}, nil
	})
	request := usageGatewayRequest(ctx, "/v1/responses", "usage-slow-close", `{"model":"fixture-public","stream":true}`)
	recorded := httptest.NewRecorder()
	start := time.Now()
	serveGatewayFixture(t, f.gateway, recorded, request, false)
	elapsed := time.Since(start)
	if elapsed >= 600*time.Millisecond {
		t.Fatalf("terminal write waited for upstream Close: %s", elapsed)
	}
	var charged bool
	err := f.db.QueryRowContext(ctx, `SELECT usage_state='reported' AND completion_tokens=2
		FROM gateway_calls WHERE request_id='usage-slow-close'`).Scan(&charged)
	if err != nil || !charged {
		var state, reason, counters, category, message string
		_ = f.db.QueryRowContext(ctx, `SELECT COALESCE(billing_state,''),COALESCE(usage_reason,''),
			json_build_array(prompt_tokens,completion_tokens,total_tokens,credit_milli)::text,
			COALESCE(error_category,''),COALESCE(error_message,'')
			FROM gateway_calls WHERE request_id='usage-slow-close'`).Scan(&state, &reason, &counters, &category, &message)
		t.Fatalf("usage was not persisted before slow Close finished: %t %v · %s %s %s %s %s", charged, err, state, reason, counters, category, message)
	}
	t.Logf("terminal usage persisted in %s while Close was still pending", elapsed)
}

func usageGatewayRequest(ctx context.Context, path, id, body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+studentKey)
	request.Header.Set("X-Request-ID", id)
	return request
}
