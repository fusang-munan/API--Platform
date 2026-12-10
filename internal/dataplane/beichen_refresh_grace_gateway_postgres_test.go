package dataplane

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func graceRequest(t *testing.T, ctx context.Context, f beichenGatewayFixture, id string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/responses",
		strings.NewReader(fmt.Sprintf(`{"model":%q,"max_output_tokens":5,"input":"fixture"}`, publicModel))).
		WithContext(usage.WithRequestID(ctx, id))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+studentKey)
	w := httptest.NewRecorder()
	serveGatewayFixture(t, f.gateway, w, r, false)
	return w
}

func graceUpstreamCounter(t *testing.T, f beichenGatewayFixture) *atomic.Int32 {
	t.Helper()
	count := &atomic.Int32{}
	f.gateway.client.Transport = beichenGatewayTestTransport(func(*http.Request) (*http.Response, error) {
		count.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"status":"completed","usage":{"input_tokens":1,"output_tokens":1}}`))}, nil
	})
	return count
}

func TestBeichenGatewayRejectsPreDispatchRouteChangePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name   string
		change string
	}{
		{"key revision", `UPDATE provider_credentials SET updated_at=clock_timestamp() WHERE id='%s'`},
		{"group", `UPDATE beichen_panel_access SET group_id=6 WHERE credential_id='%s'`},
		{"no price", `UPDATE provider_model_catalog SET status='inactive' WHERE credential_id='%s'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBeichenGatewayFixture(t, ctx)
			if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier)
VALUES($1,0.6)`, f.credential); err != nil {
				t.Fatal(err)
			}
			if tc.name == "group" {
				if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_panel_access
(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
SELECT id,5,42,decode('0b','hex'),$2,updated_at FROM provider_credentials WHERE id=$1`,
					f.credential, f.teacher); err != nil {
					t.Fatal(err)
				}
			}
			change := fmt.Sprintf(tc.change, f.credential)
			if _, err := f.db.ExecContext(ctx, `CREATE FUNCTION beichen_route_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  `+change+`;
  RETURN NEW;
END $$`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.ExecContext(ctx, `CREATE TRIGGER beichen_route_change BEFORE INSERT ON gateway_call_attempts
FOR EACH ROW EXECUTE FUNCTION beichen_route_change()`); err != nil {
				t.Fatal(err)
			}
			sent := graceUpstreamCounter(t, f)
			id := "grace-route-change-" + strings.ReplaceAll(tc.name, " ", "-")
			w := graceRequest(t, ctx, f, id)
			if sent.Load() != 0 || w.Code == http.StatusOK {
				t.Fatalf("stale route reached upstream: calls=%d status=%d body=%s", sent.Load(), w.Code, w.Body)
			}
			var dispatched bool
			if err := f.db.QueryRowContext(ctx, `SELECT beichen_dispatch_at IS NOT NULL
FROM gateway_calls WHERE request_id=$1`, id).Scan(&dispatched); err != nil || dispatched {
				t.Fatalf("stale route was recorded as dispatched: %t status=%d body=%s (%v)", dispatched, w.Code, w.Body, err)
			}
		})
	}
}

// A stale first candidate must not block a healthy second candidate. The
// failover records and settles with the second Key, never the changed first
// Key, and never sends the request through the stale route.
func TestBeichenGatewayReroutesAfterPreDispatchRouteChangePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name   string
		change string
	}{
		{"key revision", `UPDATE provider_credentials SET updated_at=clock_timestamp() WHERE id='%s'`},
		{"group", `UPDATE beichen_panel_access SET group_id=6 WHERE credential_id='%s'`},
		{"quote revoked", `INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision)
SELECT id,clock_timestamp(),updated_at FROM provider_credentials WHERE id='%s'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBeichenGatewayFixture(t, ctx)
			backupProvider, backupCredential, backupBinding := uuid.New(), uuid.New(), uuid.New()
			backupSecret := "fixture-backup-key"
			ciphertext, err := f.gateway.security.EncryptCredential(backupSecret)
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range []struct {
				query string
				args  []any
			}{
				{`INSERT INTO providers(id,name,base_url,created_at,updated_at)
VALUES($1,'Fixture Beichen backup','https://api.beichenapi.com',now(),now())`, []any{backupProvider}},
				{`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'backup',$3,now(),now())`, []any{backupCredential, backupProvider, ciphertext}},
				{`INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,now(),now(),now(),now())`, []any{backupProvider, backupCredential, upstreamModel}},
				{`INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at)
SELECT $1,m.id,$2,$3,$4,'openai_responses',200,now(),now() FROM models m WHERE m.model_id=$5`,
					[]any{backupBinding, backupProvider, backupCredential, upstreamModel, publicModel}},
				{`INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
VALUES($1,now()-interval '1 hour',0.5)`, []any{backupCredential}},
				{`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,
input_rate,output_rate,cache_read_rate,cache_write_rate)
VALUES($1,$2,'upstream','base','billing',now()-interval '1 hour',3000000,5000000,0,0)`,
					[]any{backupCredential, upstreamModel}},
			} {
				if _, err := f.db.ExecContext(ctx, statement.query, statement.args...); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier)
VALUES($1,now()-interval '1 hour',0.6)`, f.credential); err != nil {
				t.Fatal(err)
			}
			if tc.name == "quote revoked" {
				seedStrictPrice(t, ctx, f, 20*time.Minute, "")
			}
			if tc.name == "group" {
				if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_panel_access
(credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
SELECT id,5,42,decode('0b','hex'),$2,updated_at FROM provider_credentials WHERE id=$1`,
					f.credential, f.teacher); err != nil {
					t.Fatal(err)
				}
			}
			change := fmt.Sprintf(tc.change, f.credential)
			if _, err := f.db.ExecContext(ctx, `CREATE FUNCTION beichen_route_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  `+change+`;
  RETURN NEW;
END $$`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.ExecContext(ctx, `CREATE TRIGGER beichen_route_change BEFORE INSERT ON gateway_call_attempts
FOR EACH ROW EXECUTE FUNCTION beichen_route_change()`); err != nil {
				t.Fatal(err)
			}
			var sent atomic.Int32
			var usedKey atomic.Value
			f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
				sent.Add(1)
				usedKey.Store(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
				httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"id":"resp_failover","model":%q,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"input_tokens_details":{"cached_tokens":0}}}`, upstreamModel)))}, nil
			})
			id := "grace-reroute-" + strings.ReplaceAll(tc.name, " ", "-")
			w := graceRequest(t, ctx, f, id)
			if w.Code != http.StatusOK || sent.Load() != 1 {
				t.Fatalf("healthy backup was not used: calls=%d status=%d body=%s", sent.Load(), w.Code, w.Body)
			}
			if key, _ := usedKey.Load().(string); key != backupSecret {
				t.Fatalf("sent through the changed Key %q instead of the backup", key)
			}
			var provider, credential, binding uuid.UUID
			var state, exact, mode, review, kind, dispatchCredential string
			var promptTokens, completionTokens, cacheHit, cacheMiss, cacheWrite sql.NullInt64
			var quote string
			var dispatchMissing bool
			if err := f.db.QueryRowContext(ctx, `SELECT provider_id,provider_credential_id,binding_id,beichen_state,
COALESCE(trim_scale(beichen_credit_exact)::text,''),COALESCE(beichen_dispatch_quote->>'mode',''),
COALESCE(beichen_review_reason,''),beichen_dispatch_at IS NULL,COALESCE(beichen_dispatch_kind,''),
COALESCE(beichen_dispatch_credential_id::text,''),prompt_tokens,completion_tokens,cache_hit_tokens,
cache_miss_tokens,cache_write_tokens,COALESCE(beichen_dispatch_quote::text,'')
FROM gateway_calls WHERE request_id=$1`, id).Scan(&provider, &credential, &binding, &state, &exact, &mode, &review,
				&dispatchMissing, &kind, &dispatchCredential, &promptTokens, &completionTokens,
				&cacheHit, &cacheMiss, &cacheWrite, &quote); err != nil {
				t.Fatal(err)
			}
			if provider != backupProvider || credential != backupCredential || binding != backupBinding ||
				state != "charged" || exact != "0.0004" || mode != "follow" {
				t.Fatalf("settlement did not use the backup snapshot: provider=%s credential=%s binding=%s state=%s exact=%q mode=%q review=%q dispatch_missing=%t kind=%q dispatch_credential=%q prompt=%v output=%v cache=%v/%v/%v quote=%s",
					provider, credential, binding, state, exact, mode, review, dispatchMissing, kind, dispatchCredential,
					promptTokens, completionTokens, cacheHit, cacheMiss, cacheWrite, quote)
			}
		})
	}
}

func seedStrictPrice(t *testing.T, ctx context.Context, f beichenGatewayFixture, expires time.Duration, failure string) {
	t.Helper()
	if _, err := f.db.ExecContext(ctx, `UPDATE provider_credentials SET updated_at=clock_timestamp()-interval '2 hours' WHERE id=$1`, f.credential); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, `WITH rate AS (
  INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
  VALUES($1,clock_timestamp()-interval '41 minutes',0.6,5,false)
  RETURNING credential_id,id,effective_at
), quote AS (
  INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,
    multiplier_version,model_pricing,credential_ciphertext_sha256)
  SELECT r.credential_id,r.effective_at,c.updated_at,5,clock_timestamp()+make_interval(secs=>$2::double precision),r.id,
    jsonb_build_object($3::text,'{"input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"cache_write_price":0}'::jsonb),
    sha256(c.credential_ciphertext)
  FROM rate r JOIN provider_credentials c ON c.id=r.credential_id
)
INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,group_id,
  input_rate,output_rate,cache_read_rate,cache_write_rate)
SELECT credential_id,$3,'upstream','base','panel',effective_at,5,2000000,4000000,0,0
FROM beichen_multiplier_versions WHERE credential_id=$1 AND group_id=5`, f.credential, expires.Seconds(), upstreamModel); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_datasets(credential_id,kind,last_success,last_error)
VALUES($1,'billing',clock_timestamp(),NULLIF($2,''))
ON CONFLICT(credential_id,kind) DO UPDATE SET last_success=EXCLUDED.last_success,last_error=EXCLUDED.last_error`,
		f.credential, failure); err != nil {
		t.Fatal(err)
	}
}

func TestBeichenGatewayHonorsStrictPriceExpiryPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("expired price is rejected", func(t *testing.T) {
		f := newBeichenGatewayFixture(t, ctx)
		seedStrictPrice(t, ctx, f, -time.Minute, "HTTP 503")
		sent := graceUpstreamCounter(t, f)
		w := graceRequest(t, ctx, f, "strict-expired-price")
		if w.Code == http.StatusOK || sent.Load() != 0 {
			t.Fatalf("expired price reached upstream: calls=%d status=%d body=%s", sent.Load(), w.Code, w.Body)
		}
		var dispatched bool
		if err := f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_calls WHERE request_id='strict-expired-price' AND beichen_dispatch_at IS NOT NULL)`).
			Scan(&dispatched); err != nil || dispatched {
			t.Fatalf("expired price was recorded as dispatched: %t (%v)", dispatched, err)
		}
	})

	t.Run("unexpired price survives a billing 503", func(t *testing.T) {
		f := newBeichenGatewayFixture(t, ctx)
		seedStrictPrice(t, ctx, f, 20*time.Minute, "HTTP 503")
		var sent atomic.Int32
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"id":"resp_strict","model":%q,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`, upstreamModel)))}, nil
		})
		w := graceRequest(t, ctx, f, "strict-live-price")
		if w.Code != http.StatusOK || sent.Load() != 1 {
			t.Fatalf("unexpired price should still dispatch after 503: calls=%d status=%d body=%s", sent.Load(), w.Code, w.Body)
		}
		var state, mode string
		if err := f.db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(beichen_dispatch_quote->>'mode','')
FROM gateway_calls WHERE request_id='strict-live-price'`).Scan(&state, &mode); err != nil || state != "charged" || mode != "follow" {
			t.Fatalf("unexpired quote was not used normally: state=%q mode=%q (%v)", state, mode, err)
		}
	})

	t.Run("complete manual price overrides a derived price", func(t *testing.T) {
		f := newBeichenGatewayFixture(t, ctx)
		seedStrictPrice(t, ctx, f, 20*time.Minute, "")
		if _, err := f.db.ExecContext(ctx, `UPDATE beichen_price_versions SET source='derived_from_usage'
WHERE credential_id=$1 AND source='panel'`, f.credential); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,
input_rate,output_rate,cache_read_rate,cache_write_rate,effective_at)
VALUES($1,$2,'school','manual','teacher',$3,1000000,2000000,0,0,clock_timestamp()-interval '1 minute')`,
			f.credential, upstreamModel, f.teacher); err != nil {
			t.Fatal(err)
		}
		var sent atomic.Int32
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"id":"resp_manual","model":%q,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`, upstreamModel)))}, nil
		})
		w := graceRequest(t, ctx, f, "strict-manual-over-derived")
		if w.Code != http.StatusOK || sent.Load() != 1 {
			t.Fatalf("manual price was blocked by derived price: calls=%d status=%d body=%s", sent.Load(), w.Code, w.Body)
		}
		var state, exact, source string
		if err := f.db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(trim_scale(beichen_credit_exact)::text,''),
COALESCE(beichen_base_source,'') FROM gateway_calls WHERE request_id='strict-manual-over-derived'`).
			Scan(&state, &exact, &source); err != nil || state != "charged" || exact != "0.000003" || source != "teacher_manual_price" {
			t.Fatalf("manual price did not take precedence: state=%q exact=%q source=%q (%v)", state, exact, source, err)
		}
	})

	t.Run("expired catalog grace", func(t *testing.T) {
		f := newBeichenGatewayFixture(t, ctx)
		if _, err := f.db.ExecContext(ctx, `INSERT INTO beichen_datasets(credential_id,kind,last_success,catalog_complete_at,last_error)
VALUES($1,'catalog',clock_timestamp()-interval '73 hours',clock_timestamp()-interval '73 hours','HTTP 503')`, f.credential); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ExecContext(ctx, `UPDATE provider_model_catalog SET last_seen_at=clock_timestamp()-interval '73 hours'
WHERE credential_id=$1`, f.credential); err != nil {
			t.Fatal(err)
		}
		sent := graceUpstreamCounter(t, f)
		w := graceRequest(t, ctx, f, "grace-expired-catalog")
		if sent.Load() != 0 || w.Code == http.StatusOK {
			t.Fatalf("expired catalog reached upstream: calls=%d status=%d body=%s", sent.Load(), w.Code, w.Body)
		}
	})
}

func TestBeichenGatewayConditionalQuoteExpiresBeforeDispatchPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedStrictPrice(t, ctx, f, 20*time.Minute, "")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM beichen_price_versions WHERE credential_id=$1`, f.credential)
	exec(`UPDATE beichen_panel_snapshots SET model_pricing=jsonb_build_object($2::text,$3::jsonb)
WHERE credential_id=$1`, f.credential, upstreamModel,
		`{"billing_mode":"token","intervals":[{"min_tokens":0,"input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"cache_write_price":0}]}`)
	sent := 0
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		sent++
		httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
		return gatewayFailoverResponse(http.StatusOK, "application/json", gatewayFailoverBeichenBody), nil
	})
	if w := graceRequest(t, ctx, f, "conditional-live"); w.Code != http.StatusOK || sent != 1 {
		t.Fatalf("valid conditional quote: status=%d sends=%d", w.Code, sent)
	}
	var state string
	if err := f.db.QueryRowContext(ctx, `SELECT beichen_state FROM gateway_calls WHERE request_id='conditional-live'`).
		Scan(&state); err != nil || state != "charged" {
		t.Fatalf("valid conditional quote did not settle: state=%s err=%v", state, err)
	}
	exec(`CREATE FUNCTION expire_conditional_quote() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE beichen_panel_snapshots SET expires_at=clock_timestamp()
  WHERE credential_id IN (SELECT id FROM provider_credentials WHERE provider_id=NEW.provider_id);
  RETURN NEW;
END $$;
CREATE TRIGGER expire_conditional_quote AFTER INSERT ON gateway_call_attempts
FOR EACH ROW EXECUTE FUNCTION expire_conditional_quote()`)
	w := graceRequest(t, ctx, f, "conditional-expired")
	if w.Code != http.StatusBadGateway || sent != 1 {
		t.Fatalf("expired conditional quote: status=%d sends=%d", w.Code, sent)
	}
	assertGraceDispatchReleased(t, ctx, f, "conditional-expired")
}

func TestBeichenGatewayRechecksAfterConnectionWaitPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		http2        bool
	}{
		{"HTTP/1.1 Key revision", `UPDATE provider_credentials SET updated_at=clock_timestamp() WHERE id=$1`, false},
		{"HTTP/2 quote expiry", `UPDATE beichen_panel_snapshots SET expires_at=clock_timestamp() WHERE credential_id=$1`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			f := newBeichenGatewayFixture(t, ctx)
			seedStrictPrice(t, ctx, f, 20*time.Minute, "")
			var sent atomic.Int32
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sent.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			upstream.EnableHTTP2 = tc.http2
			upstream.StartTLS()
			defer upstream.Close()
			transport := upstream.Client().Transport.(*http.Transport).Clone()
			defer transport.CloseIdleConnections()
			transport.TLSClientConfig.ServerName = "127.0.0.1"
			changeResult := make(chan error, 1)
			transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				_, err := f.db.ExecContext(ctx, tc.change, f.credential)
				changeResult <- err
				if err != nil {
					return nil, err
				}
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			}
			f.gateway.client.Transport = transport
			const id = "route-change-in-dial"
			w := graceRequest(t, ctx, f, id)
			select {
			case err := <-changeResult:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("fixture did not change evidence during TCP dial")
			}
			if w.Code != http.StatusBadGateway || sent.Load() != 0 {
				t.Fatalf("changed route: status=%d sends=%d", w.Code, sent.Load())
			}
			assertGraceDispatchReleased(t, ctx, f, id)
		})
	}
	t.Run("WebSocket Key revision", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedStrictPrice(t, ctx, f, 20*time.Minute, "")
		addIntegrityRealtimeBinding(t, ctx, f)
		var upgrades atomic.Int32
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upgrades.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer upstream.Close()
		UseGatewayWebSocketFixture(f.gateway, upstream)
		dial := f.gateway.dialer.NetDialContext
		changed := make(chan error, 1)
		f.gateway.dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			_, err := f.db.ExecContext(ctx, `UPDATE provider_credentials SET updated_at=clock_timestamp() WHERE id=$1`, f.credential)
			changed <- err
			if err != nil {
				return nil, err
			}
			return dial(ctx, network, address)
		}
		front := httptest.NewServer(f.gateway)
		defer front.Close()
		conn, response, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+
			"/v1/realtime?model="+publicModel, http.Header{"Authorization": {"Bearer " + studentKey}})
		if conn != nil {
			_ = conn.Close()
		}
		if response != nil {
			_ = response.Body.Close()
		}
		if err == nil || response == nil || response.StatusCode != http.StatusBadGateway || upgrades.Load() != 0 {
			t.Fatalf("rotated Key reached upstream handshake: upgrades=%d error=%v", upgrades.Load(), err)
		}
		select {
		case err := <-changed:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("fixture did not change the Key during TCP dial")
		}
	})
}

func TestBeichenGatewayWebsiteGroupChangesCatalogGracePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedStrictPrice(t, ctx, f, 20*time.Minute, "")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,
input_rate,output_rate,cache_read_rate,cache_write_rate,effective_at)
VALUES($1,$2,'school','manual','teacher',$3,1000000,2000000,0,0,clock_timestamp())`, f.credential, upstreamModel, f.teacher)
	exec(`UPDATE provider_model_catalog SET last_seen_at=clock_timestamp()-interval '1 hour' WHERE credential_id=$1`, f.credential)
	exec(`INSERT INTO beichen_datasets(credential_id,kind,last_success) VALUES($1,'catalog',clock_timestamp()-interval '1 hour')`, f.credential)
	var revision time.Time
	if err := f.db.QueryRowContext(ctx, `SELECT updated_at FROM provider_credentials WHERE id=$1`,
		f.credential).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := catalog.SaveBeichenKeyScan(ctx, tx, f.provider, f.credential, revision, time.Now().UTC(),
		catalog.BeichenModelSnapshot{}, catalog.BeichenHTTPStatus(http.StatusServiceUnavailable)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sent := graceUpstreamCounter(t, f)
	if w := graceRequest(t, ctx, f, "manual-before-group-change"); w.Code != http.StatusOK || sent.Load() != 1 {
		t.Fatalf("manual with active directory grace: status=%d sends=%d", w.Code, sent.Load())
	}
	exec(`INSERT INTO beichen_website_catalogs(credential_id,credential_revision,group_id,checked_at,models)
VALUES($1,$2,6,clock_timestamp(),ARRAY[$3::text])`, f.credential, revision, upstreamModel)
	w := graceRequest(t, ctx, f, "manual-after-group-change")
	if w.Code != http.StatusServiceUnavailable || sent.Load() != 1 {
		t.Fatalf("old group directory was used with a manual price: status=%d sends=%d", w.Code, sent.Load())
	}
	exec(`UPDATE provider_model_catalog SET catalog_source='website' WHERE credential_id=$1`, f.credential)
	w = graceRequest(t, ctx, f, "website-only-after-group-change")
	if w.Code != http.StatusServiceUnavailable || sent.Load() != 1 {
		t.Fatalf("website-only directory bypassed the group boundary: status=%d sends=%d", w.Code, sent.Load())
	}
}

func TestBeichenRealtimeBlocksStaleInputPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	seedStrictPrice(t, ctx, f, 20*time.Minute, "")
	addIntegrityRealtimeBinding(t, ctx, f)
	frames := make(chan []byte, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(
			`{"type":"session.created","session":{"turn_detection":{"type":"server_vad","create_response":true}}}`))
		_, frame, err := conn.ReadMessage()
		if err != nil || rawString(jsonObject(frame)["type"]) != "session.update" {
			frames <- frame
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.updated"}`))
		_, frame, _ = conn.ReadMessage()
		frames <- frame
	}))
	defer upstream.Close()
	UseGatewayWebSocketFixture(f.gateway, upstream)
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
		t.Fatalf("expected live Realtime connection: %q %v", frame, err)
	}
	if _, err := f.db.ExecContext(ctx, `WITH new_time AS (
  UPDATE beichen_panel_snapshots SET effective_at=statement_timestamp() WHERE credential_id=$1
  RETURNING effective_at
)
UPDATE beichen_price_versions SET effective_at=(SELECT effective_at FROM new_time)
WHERE credential_id=$1 AND source='panel'`, f.credential); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{}}`)); err != nil {
		t.Fatal(err)
	}
	if _, frame, err := conn.ReadMessage(); err != nil || rawString(jsonObject(frame)["type"]) != "session.updated" {
		t.Fatalf("same-group quote refresh interrupted the Realtime connection: %q %v", frame, err)
	}
	if _, err := f.db.ExecContext(ctx, `UPDATE beichen_panel_snapshots SET expires_at=clock_timestamp()
WHERE credential_id=$1`, f.credential); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input_audio_buffer.append","audio":"AA=="}`)); err != nil {
		t.Fatal(err)
	}
	if _, frame, err := conn.ReadMessage(); err != nil || !strings.Contains(string(frame), "upstream_unavailable") {
		t.Fatalf("expected route rejection before forwarding audio: %q %v", frame, err)
	}
	select {
	case frame := <-frames:
		if len(frame) != 0 {
			t.Fatalf("upstream received input with an expired quote: %s", frame)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var calls int
	if err := f.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls`).Scan(&calls); err != nil || calls != 0 {
		t.Fatalf("rejected Realtime input created a call: count=%d err=%v", calls, err)
	}
}

func assertGraceDispatchReleased(t *testing.T, ctx context.Context, f beichenGatewayFixture, id string) {
	t.Helper()
	var state string
	var sent, prepared bool
	if err := f.db.QueryRowContext(ctx, `SELECT beichen_state,sent_at IS NOT NULL,beichen_dispatch_at IS NOT NULL
FROM gateway_calls WHERE request_id=$1`, id).Scan(&state, &sent, &prepared); err != nil ||
		state != "released" || sent || prepared {
		t.Fatalf("state=%s sent=%t prepared=%t err=%v", state, sent, prepared, err)
	}
}
