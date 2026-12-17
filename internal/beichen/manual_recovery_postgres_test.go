package beichen

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
)

func TestManualRecoveryAfterCatalogAndProbeDenialPostgres(t *testing.T) {
	ctx, db, s, job := newKeyScanFixture(t)
	provider, key, school := job.provider, job.credential, uuid.New()
	const secret, bearer, model = "sk-fixture-scan-key", "fixture-recovery-session", "gpt-fixture-recovery"
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "50")
	if err := s.ConfigureWebSessionTokens("recovery@example.test", bearer, "fixture-refresh", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) { t.Helper(); execCatalogTestSQL(t, ctx, db, q, args...) }
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2::text,$2::text,'active',1000,now(),now())`, school, model)
	exec(`INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,$4,'openai_compatible',1,now(),now())`, school, provider, key, model)
	entries := []catalog.ProviderEntry{{ID: model, SupportedProtocols: []string{"openai_compatible"}}}
	saveCatalogFixture(t, ctx, db, provider, key, entries, nil)
	var probeStatus atomic.Int32
	probeStatus.Store(402)
	s.probeClient.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			return nil, errors.New("unexpected probe key")
		}
		if probeStatus.Load() == 402 {
			response := scanResponse(402, `{"error":{"type":"payment_required"}}`)
			response.Header.Set("Retry-After", "3600")
			return response, nil
		}
		if status := int(probeStatus.Load()); status != 200 {
			return scanResponse(status, `{"error":{"type":"permission_error"}}`), nil
		}
		if r.URL.Path == "/v1/responses" {
			return scanResponse(200, `{"id":"resp_fixture","object":"response","output":[]}`), nil
		}
		return scanResponse(200, `{"choices":[{}]}`), nil
	})
	probe := func() {
		t.Helper()
		s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
		view, err := s.LatestProbes(ctx, provider)
		if err != nil || view.Run.State != "completed" {
			t.Fatalf("probe run: %+v, %v", view.Run, err)
		}
	}
	s.runProbeJob(ctx, queueProbeRetryTestJob(t, ctx, s, provider))
	if view, err := s.LatestProbes(ctx, provider); err != nil || view.Run.ErrorCode == nil ||
		*view.Run.ErrorCode != "retry_after" || view.Run.NextAttempt == nil {
		t.Fatalf("missing payment cooldown: %+v %v", view.Run, err)
	}
	probeStatus.Store(403)
	probe()
	exec(`UPDATE beichen_probe_usage SET retry_at=now()+interval '1 hour',evidence_since=NULL,group_id=NULL WHERE credential_id=$1`, key)
	// The pre-denial catalog is large enough to exceed the former 1,000 character limit.
	for i := range 55 {
		entries = append(entries, catalog.ProviderEntry{ID: fmt.Sprintf("previously-listed-model-%03d", i)})
	}
	saveCatalogFixture(t, ctx, db, provider, key, entries, nil)
	for _, body := range []string{`{"error":{"type":"GROUP_NOT_ALLOWED"}}`, `{"error":{"type":"permission_error"}}`} {
		s.client.Transport = panelTransport(func(*http.Request) (*http.Response, error) { return scanResponse(403, body), nil })
		if err := s.RescanCatalog(ctx, provider, key); err == nil {
			t.Fatal("denied scan accepted")
		}
	}
	checkMarkers := func(want int, rejected bool) {
		t.Helper()
		var markers int
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT
  (SELECT count(*) FROM maintenance_state WHERE name IN ('beichen_catalog_auth/'||$1::uuid::text,'beichen_group_denial/'||$1::uuid::text)),
  (SELECT COALESCE(detail->>'probe_auth_rejected','false')='true' FROM upstream_probes
   WHERE credential_id=$1 AND model=$2 AND protocol='openai_compatible')`, key, model).Scan(&markers, &blocked)
		if err != nil || markers != want || blocked != rejected {
			t.Fatalf("catalog markers=%d, probe rejection=%t, err=%v", markers, blocked, err)
		}
	}
	checkMarkers(2, true)
	if _, hasTargets, err := s.listProbeTargets(ctx, probeJob{provider: provider, force: true, startedAt: time.Now()}); err != nil || hasTargets {
		t.Fatalf("real catalog refusal must block dispatch until rescan: targets=%t err=%v", hasTargets, err)
	}
	// A broken second Key must not prevent the first Key from recovering.
	second, err := switchTestManager(t).EncryptCredential("sk-fixture-still-denied")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE provider_credentials SET status='active',credential_ciphertext=$1 WHERE label='GM1'`, second)
	var scans, deniedScans atomic.Int32
	directory := websiteGroupFixture(7, "1.25", `{"name":"gpt-fixture-recovery","pricing":{"input_price":0.000002,"output_price":0.000006,"cache_read_price":0,"cache_write_price":0}}`)
	s.client.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case modelsPath:
			if r.Header.Get("Authorization") != "Bearer "+secret {
				deniedScans.Add(1)
				return scanResponse(401, `{"error":{"type":"unauthorized"}}`), nil
			}
			scans.Add(1)
			return scanResponse(200, `{"code":null,"data":[{"id":"gpt-fixture-recovery","supported_protocols":[]}]}`), nil
		case "/api/v1/keys":
			return scanResponse(200, websiteKeyListFixture(secret, "Gemini", 41, 7)), nil
		case "/api/v1/channels/available":
			return scanResponse(200, directory), nil
		case "/api/v1/groups/rates":
			return scanResponse(403, "{}"), nil
		case billingPath:
			return scanResponse(404, "{}"), nil
		case "/api/v1/usage":
			return scanResponse(200, emptyWebsiteUsageFixture), nil
		}
		return nil, errors.New("unexpected metadata request")
	})
	if err := s.Sync(ctx, provider); err == nil || scans.Load() != 1 || deniedScans.Load() != 1 {
		t.Fatalf("partial sync: %v, scans=%d denied=%d", err, scans.Load(), deniedScans.Load())
	}
	checkMarkers(0, true)
	var priced, current bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM beichen_panel_snapshots
  WHERE credential_id=$1 AND expires_at>now() AND jsonb_typeof(model_pricing->$2)='object'),
  EXISTS(SELECT 1 FROM beichen_website_key_sync WHERE provider_id=$3 AND status='current')`, key, model, provider).Scan(&priced, &current); err != nil || !priced || !current {
		t.Fatalf("price=%t inventory=%t err=%v", priced, current, err)
	}
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	check := func(want bool) {
		t.Helper()
		options, err := catalog.LoadPublishedProtocolsWithStudentOffers(ctx, client, []uuid.UUID{school}, s.crypto)
		view := catalog.SummarizeModelAvailability(model, entmodel.StatusActive, options[school])
		if err != nil || view.AddableForProtocol("openai_compatible") != want {
			t.Fatalf("expected addable=%t: %+v %+v, %v", want, view, options[school], err)
		}
	}
	probe()
	checkMarkers(0, true)
	check(false)
	probeStatus.Store(200)
	probe()
	checkMarkers(0, false)
	check(true)
	var attempts, calls int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM beichen_probe_usage),(SELECT count(*) FROM gateway_calls)`).Scan(&attempts, &calls); err != nil || attempts != 6 || calls != 0 {
		t.Fatalf("school attempts=%d student calls=%d err=%v", attempts, calls, err)
	}
}

func TestLegacyProbeProtocolMetadata(t *testing.T) {
	for _, raw := range []string{`{}`, `{"supported_protocols":null}`, `{"supported_protocols":[]}`, `{"supported_protocols":["openai_embeddings"]}`} {
		entry, err := probeCatalogEntry("gpt-fixture", []byte(raw), nil)
		if err != nil || slices.Contains(catalog.RegisteredProtocols(entry), "openai_compatible") == strings.Contains(raw, "embeddings") {
			t.Fatalf("unexpected protocols for %s: %+v %v", raw, entry, err)
		}
	}
}
