package dataplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type gatewayFailoverBackup struct {
	provider, credential, binding uuid.UUID
	name, baseURL, secret         string
}

// addGatewayFailoverBackup creates a second healthy route for the fixture
// model. It uses the ordinary provider path so the test covers the mixed
// Beichen-primary / legacy-backup shape from the review evidence.
func addGatewayFailoverBackup(t *testing.T, ctx context.Context, f beichenGatewayFixture) gatewayFailoverBackup {
	t.Helper()
	backup := gatewayFailoverBackup{
		provider: uuid.New(), credential: uuid.New(), binding: uuid.New(),
		name: "R2 Local Backup", baseURL: "https://backup.example.test", secret: "fixture-backup-key",
	}
	ciphertext, err := f.gateway.security.EncryptCredential(backup.secret)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		table string
		sql   string
		args  []any
	}{
		{"providers", "(id,name,base_url,created_at,updated_at) VALUES($1,$2,$3,now(),now())",
			[]any{backup.provider, backup.name, backup.baseURL}},
		{"provider_credentials", "(id,provider_id,label,credential_ciphertext,created_at,updated_at) VALUES($1,$2,'fixture',$3,now(),now())",
			[]any{backup.credential, backup.provider, ciphertext}},
		{"provider_model_catalog", "(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at) VALUES(gen_random_uuid(),$1,$2,$3,now(),now(),now(),now())",
			[]any{backup.provider, backup.credential, upstreamModel}},
		{"model_bindings", "(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at) SELECT $1,m.id,$2,$3,$4,'openai_responses',200,now(),now() FROM models m WHERE m.model_id=$5",
			[]any{backup.binding, backup.provider, backup.credential, upstreamModel, publicModel}},
	} {
		if _, err := f.db.ExecContext(ctx, "INSERT INTO "+row.table+" "+row.sql, row.args...); err != nil {
			t.Fatalf("seed failover %s: %v", row.table, err)
		}
	}
	return backup
}

func gatewayFailoverResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func gatewayFailoverRequest(ctx context.Context, id string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/responses",
		strings.NewReader(`{"model":"`+publicModel+`","input":"failover fixture"}`))
	r = r.WithContext(usage.WithRequestID(ctx, id))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+studentKey)
	return r
}

const gatewayFailoverSuccessBody = `{"id":"resp_failover_backup","model":"` + upstreamModel + `","status":"completed","usage":{"input_tokens":10,"output_tokens":2}}`

const gatewayFailoverBeichenBody = `{"id":"resp_failover_beichen","model":"` + upstreamModel + `","status":"completed","usage":{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`

func gatewayFailoverAttempt(t *testing.T, ctx context.Context, db *sql.DB, requestID string, index int) (provider string, state string, status sql.NullInt64) {
	t.Helper()
	err := db.QueryRowContext(ctx, `SELECT provider_name,status,http_status FROM gateway_call_attempts
		WHERE call_id=(SELECT id FROM gateway_calls WHERE request_id=$1)
		ORDER BY created_at,id OFFSET $2 LIMIT 1`, requestID, index).Scan(&provider, &state, &status)
	if err != nil {
		t.Fatalf("read attempt %d for %s: %v", index, requestID, err)
	}
	return provider, state, status
}

func TestGatewayFailoverPostgres(t *testing.T) {
	t.Run("primary auth rejection falls back to healthy backup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedIntegrityBeichenPrice(t, ctx, f)
		backup := addGatewayFailoverBackup(t, ctx, f)
		requestID := "failover-auth-" + uuid.NewString()
		var hits []string
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			hits = append(hits, r.URL.Host)
			switch r.URL.Host {
			case "api.beichenapi.com":
				return gatewayFailoverResponse(http.StatusUnauthorized, "application/json", `{"error":"fixture key revoked"}`), nil
			case "backup.example.test":
				if r.Header.Get("Authorization") != "Bearer "+backup.secret {
					t.Errorf("backup received the wrong credential: %q", r.Header.Get("Authorization"))
				}
				return gatewayFailoverResponse(http.StatusOK, "application/json", gatewayFailoverSuccessBody), nil
			default:
				return nil, fmt.Errorf("unexpected upstream host %q", r.URL.Host)
			}
		})
		w := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), false)
		if w.Code != http.StatusOK || w.Body.String() != gatewayFailoverSuccessBody {
			t.Fatalf("client saw status=%d body=%q", w.Code, w.Body.String())
		}
		if len(hits) != 2 || hits[0] != "api.beichenapi.com" || hits[1] != "backup.example.test" {
			t.Fatalf("upstream attempts=%v", hits)
		}
		provider, state, status := gatewayFailoverAttempt(t, ctx, f.db, requestID, 0)
		if provider != "Fixture Beichen" || state != "failed" || !status.Valid || status.Int64 != 401 {
			t.Fatalf("first attempt=%q/%q/%v", provider, state, status)
		}
		provider, state, status = gatewayFailoverAttempt(t, ctx, f.db, requestID, 1)
		if provider != backup.name || state != "succeeded" || !status.Valid || status.Int64 != 200 {
			t.Fatalf("second attempt=%q/%q/%v", provider, state, status)
		}
		assertGatewayFailoverAttemptCount(t, ctx, f.db, requestID, 2)
		var calls int
		var billing, beichen string
		var credit int64
		err := f.db.QueryRowContext(ctx, `SELECT count(*) OVER (),billing_state,beichen_state,credit_milli
			FROM gateway_calls WHERE request_id=$1`, requestID).Scan(&calls, &billing, &beichen, &credit)
		if err != nil || calls != 1 || billing != "charged" || beichen != "released" || credit != 1250 {
			t.Fatalf("ledger count=%d billing=%q beichen=%q credit=%d: %v", calls, billing, beichen, credit, err)
		}
		var chargedCount int64
		var chargedMilli string
		err = f.db.QueryRowContext(ctx, `SELECT charged_count,charged_milli::text FROM monthly_usage_cube
			WHERE api_key_id=(SELECT api_key_id FROM gateway_calls WHERE request_id=$1)`, requestID).Scan(&chargedCount, &chargedMilli)
		if err != nil || chargedCount != 1 || chargedMilli != "1250" {
			t.Fatalf("monthly charged_count=%d milli=%s: %v", chargedCount, chargedMilli, err)
		}
		var probeStatus int
		var failure string
		err = f.db.QueryRowContext(ctx, `SELECT status_code,detail->>'failure_code' FROM upstream_probes
			WHERE provider_id=$1 AND credential_id=$2 AND model=$3 AND protocol='openai_responses'`,
			f.provider, f.credential, upstreamModel).Scan(&probeStatus, &failure)
		if err != nil || probeStatus != 401 || failure != "credential_invalid" {
			t.Fatalf("health probe status=%d failure=%q: %v", probeStatus, failure, err)
		}
		var probeRequested sql.NullTime
		if err := f.db.QueryRowContext(ctx, `SELECT requested_at FROM beichen_probe_jobs WHERE provider_id=$1`, f.provider).Scan(&probeRequested); err != nil || !probeRequested.Valid {
			t.Fatalf("probe sweep not requested: %v %v", probeRequested, err)
		}
		// The rejected Key must not be selected again on the next request.
		w = httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID+"-next"), false)
		if w.Code != http.StatusOK || len(hits) != 3 || hits[2] != "backup.example.test" {
			t.Fatalf("next request status=%d attempts=%v", w.Code, hits)
		}
	})

	t.Run("primary connection failure falls back to healthy backup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedIntegrityBeichenPrice(t, ctx, f)
		backup := addGatewayFailoverBackup(t, ctx, f)
		requestID := "failover-dial-" + uuid.NewString()
		var hits []string
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			hits = append(hits, r.URL.Host)
			switch r.URL.Host {
			case "api.beichenapi.com":
				return nil, errors.New("fixture dial refused")
			case "backup.example.test":
				return gatewayFailoverResponse(http.StatusOK, "application/json", gatewayFailoverSuccessBody), nil
			default:
				return nil, fmt.Errorf("unexpected upstream host %q", r.URL.Host)
			}
		})
		w := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), false)
		if w.Code != http.StatusOK || w.Body.String() != gatewayFailoverSuccessBody {
			t.Fatalf("client saw status=%d body=%q", w.Code, w.Body.String())
		}
		if len(hits) != 2 || hits[0] != "api.beichenapi.com" || hits[1] != "backup.example.test" {
			t.Fatalf("upstream attempts=%v", hits)
		}
		provider, state, status := gatewayFailoverAttempt(t, ctx, f.db, requestID, 0)
		if provider != "Fixture Beichen" || state != "failed" || status.Valid {
			t.Fatalf("first attempt=%q/%q/%v", provider, state, status)
		}
		provider, state, status = gatewayFailoverAttempt(t, ctx, f.db, requestID, 1)
		if provider != backup.name || state != "succeeded" || !status.Valid || status.Int64 != 200 {
			t.Fatalf("second attempt=%q/%q/%v", provider, state, status)
		}
		assertGatewayFailoverAttemptCount(t, ctx, f.db, requestID, 2)
		var billing string
		var credit int64
		if err := f.db.QueryRowContext(ctx, `SELECT billing_state,credit_milli FROM gateway_calls WHERE request_id=$1`, requestID).Scan(&billing, &credit); err != nil || billing != "charged" || credit != 1250 {
			t.Fatalf("ledger billing=%q credit=%d: %v", billing, credit, err)
		}
		assertGatewayFailoverMonthly(t, ctx, f.db, requestID, 1, "1250")
	})

	t.Run("output before interruption never fails over", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedIntegrityBeichenPrice(t, ctx, f)
		addGatewayFailoverBackup(t, ctx, f)
		requestID := "failover-interrupted-" + uuid.NewString()
		var hits []string
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			hits = append(hits, r.URL.Host)
			switch r.URL.Host {
			case "api.beichenapi.com":
				return gatewayFailoverResponse(http.StatusOK, "text/event-stream",
					"data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"), nil
			case "backup.example.test":
				return nil, errors.New("backup must not be contacted after output")
			default:
				return nil, fmt.Errorf("unexpected upstream host %q", r.URL.Host)
			}
		})
		w := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), true)
		if len(hits) != 1 || hits[0] != "api.beichenapi.com" {
			t.Fatalf("upstream attempts=%v", hits)
		}
		provider, state, status := gatewayFailoverAttempt(t, ctx, f.db, requestID, 0)
		if provider != "Fixture Beichen" || state != "failed" || !status.Valid || status.Int64 != 200 {
			t.Fatalf("attempt=%q/%q/%v", provider, state, status)
		}
		assertGatewayFailoverAttemptCount(t, ctx, f.db, requestID, 1)
		var attempts int
		var billing, beichen string
		err := f.db.QueryRowContext(ctx, `SELECT count(*) OVER (),billing_state,beichen_state FROM gateway_calls WHERE request_id=$1`, requestID).
			Scan(&attempts, &billing, &beichen)
		if err != nil || attempts != 1 || billing != "failed" || beichen != "pending_review" {
			t.Fatalf("ledger count=%d billing=%q beichen=%q: %v", attempts, billing, beichen, err)
		}
		assertGatewayFailoverMonthly(t, ctx, f.db, requestID, 0, "0")
	})

	t.Run("legacy rejection falls back to Beichen backup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedIntegrityBeichenPrice(t, ctx, f)
		backup := addGatewayFailoverBackup(t, ctx, f)
		if _, err := f.db.ExecContext(ctx, `UPDATE model_bindings SET priority=50 WHERE id=$1`, backup.binding); err != nil {
			t.Fatal(err)
		}
		requestID := "failover-reverse-" + uuid.NewString()
		var hits []string
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			hits = append(hits, r.URL.Host)
			switch r.URL.Host {
			case "backup.example.test":
				return gatewayFailoverResponse(http.StatusUnauthorized, "application/json", `{"error":"fixture key revoked"}`), nil
			case "api.beichenapi.com":
				if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.WroteRequest != nil {
					trace.WroteRequest(httptrace.WroteRequestInfo{})
				}
				return gatewayFailoverResponse(http.StatusOK, "application/json", gatewayFailoverBeichenBody), nil
			default:
				return nil, fmt.Errorf("unexpected upstream host %q", r.URL.Host)
			}
		})
		w := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), false)
		if w.Code != http.StatusOK || len(hits) != 2 || hits[0] != "backup.example.test" || hits[1] != "api.beichenapi.com" {
			t.Fatalf("client status=%d attempts=%v body=%q", w.Code, hits, w.Body.String())
		}
		assertGatewayFailoverAttemptCount(t, ctx, f.db, requestID, 2)
		var billing, beichen string
		if err := f.db.QueryRowContext(ctx, `SELECT billing_state,beichen_state FROM gateway_calls WHERE request_id=$1`, requestID).
			Scan(&billing, &beichen); err != nil || billing != "charged" || beichen != "charged" {
			var kind, reason, category, message, model, quote string
			var dispatchAt, priceAt, sentAt sql.NullTime
			_ = f.db.QueryRowContext(ctx, `SELECT COALESCE(beichen_dispatch_kind,''),COALESCE(beichen_review_reason,''),
				COALESCE(error_category,''),COALESCE(error_message,''),COALESCE(beichen_dispatch_model,''),
				COALESCE(beichen_dispatch_quote::text,''),beichen_dispatch_at,beichen_price_at,sent_at FROM gateway_calls WHERE request_id=$1`, requestID).
				Scan(&kind, &reason, &category, &message, &model, &quote, &dispatchAt, &priceAt, &sentAt)
			t.Fatalf("ledger billing=%q beichen=%q kind=%q reason=%q category=%q message=%q model=%q quote=%s dispatch=%v price=%v sent=%v: %v",
				billing, beichen, kind, reason, category, message, model, quote, dispatchAt, priceAt, sentAt, err)
		}
		var count int64
		if err := f.db.QueryRowContext(ctx, `SELECT COALESCE(sum(charged_count),0) FROM monthly_usage_cube
			WHERE api_key_id=(SELECT api_key_id FROM gateway_calls WHERE request_id=$1)`, requestID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("monthly charged_count=%d: %v", count, err)
		}
	})

	t.Run("ordinary output before interruption bills once without failover", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		if _, err := f.db.ExecContext(ctx, `UPDATE providers SET base_url='https://primary.example.test' WHERE id=$1`, f.provider); err != nil {
			t.Fatal(err)
		}
		addGatewayFailoverBackup(t, ctx, f)
		requestID := "failover-ordinary-interrupted-" + uuid.NewString()
		var hits []string
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			hits = append(hits, r.URL.Host)
			switch r.URL.Host {
			case "primary.example.test":
				return gatewayFailoverResponse(http.StatusOK, "text/event-stream",
					"data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"), nil
			case "backup.example.test":
				return nil, errors.New("backup must not be contacted after output")
			default:
				return nil, fmt.Errorf("unexpected upstream host %q", r.URL.Host)
			}
		})
		w := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), true)
		if len(hits) != 1 || hits[0] != "primary.example.test" {
			t.Fatalf("upstream attempts=%v", hits)
		}
		assertGatewayFailoverAttemptCount(t, ctx, f.db, requestID, 1)
		var billing string
		var credit int64
		if err := f.db.QueryRowContext(ctx, `SELECT billing_state,credit_milli FROM gateway_calls WHERE request_id=$1`, requestID).
			Scan(&billing, &credit); err != nil || billing != "charged" || credit != 1250 {
			t.Fatalf("ledger billing=%q credit=%d: %v", billing, credit, err)
		}
		assertGatewayFailoverMonthly(t, ctx, f.db, requestID, 1, "1250")
	})

	t.Run("all routes rejected returns one explicit failure and no charge", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newBeichenGatewayFixture(t, ctx)
		seedIntegrityBeichenPrice(t, ctx, f)
		backup := addGatewayFailoverBackup(t, ctx, f)
		requestID := "failover-all-401-" + uuid.NewString()
		var hits []string
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			hits = append(hits, r.URL.Host)
			return gatewayFailoverResponse(http.StatusUnauthorized, "application/json", `{"error":"fixture key revoked"}`), nil
		})
		w := httptest.NewRecorder()
		serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), false)
		if w.Code != http.StatusBadGateway || len(hits) != 2 || hits[0] != "api.beichenapi.com" || hits[1] != "backup.example.test" {
			t.Fatalf("client status=%d attempts=%v body=%q", w.Code, hits, w.Body.String())
		}
		for _, want := range []string{"Fixture Beichen", backup.name, "HTTP 401"} {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("error summary %q does not mention %q", w.Body.String(), want)
			}
		}
		for index := 0; index < 2; index++ {
			_, state, status := gatewayFailoverAttempt(t, ctx, f.db, requestID, index)
			if state != "failed" || !status.Valid || status.Int64 != 401 {
				t.Fatalf("attempt %d=%q/%v", index, state, status)
			}
		}
		assertGatewayFailoverAttemptCount(t, ctx, f.db, requestID, 2)
		var billing, beichen string
		var credit int64
		if err := f.db.QueryRowContext(ctx, `SELECT billing_state,beichen_state,credit_milli FROM gateway_calls WHERE request_id=$1`, requestID).
			Scan(&billing, &beichen, &credit); err != nil || billing != "failed" || beichen != "released" || credit != 0 {
			t.Fatalf("ledger billing=%q beichen=%q credit=%d: %v", billing, beichen, credit, err)
		}
		var charged int64
		if err := f.db.QueryRowContext(ctx, `SELECT COALESCE(sum(charged_count),0) FROM monthly_usage_cube
			WHERE api_key_id=(SELECT api_key_id FROM gateway_calls WHERE request_id=$1)`, requestID).Scan(&charged); err != nil || charged != 0 {
			t.Fatalf("charged_count=%d: %v", charged, err)
		}
	})
}

func assertGatewayFailoverAttemptCount(t *testing.T, ctx context.Context, db *sql.DB, requestID string, want int) {
	t.Helper()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_call_attempts
		WHERE call_id=(SELECT id FROM gateway_calls WHERE request_id=$1)`, requestID).Scan(&count); err != nil || count != want {
		t.Fatalf("attempt count=%d want %d: %v", count, want, err)
	}
}

func assertGatewayFailoverMonthly(t *testing.T, ctx context.Context, db *sql.DB, requestID string, wantCount int64, wantMilli string) {
	t.Helper()
	var count int64
	var milli string
	err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(charged_count),0),COALESCE(sum(charged_milli),0)::text
		FROM monthly_usage_cube WHERE api_key_id=(SELECT api_key_id FROM gateway_calls WHERE request_id=$1)`, requestID).
		Scan(&count, &milli)
	if err != nil || count != wantCount || milli != wantMilli {
		t.Fatalf("monthly charged_count=%d milli=%s, want %d/%s: %v", count, milli, wantCount, wantMilli, err)
	}
}
