package dataplane

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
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
