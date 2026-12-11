package dataplane

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
)

func TestBeichenStudentOfferFollowsGatewayFailoverPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	backup := addGatewayFailoverBackup(t, ctx, f)
	exec(`UPDATE providers SET base_url='https://api.beichenapi.com/v1' WHERE id=$1`, backup.provider)
	exec(`INSERT INTO beichen_multiplier_versions(credential_id,multiplier) VALUES($1,0.5),($2,0.25)`, f.credential, backup.credential)
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
		VALUES($1,'G3',decode(repeat('ab',32),'hex'),false)`, backup.credential)
	var backupVersion int64
	if err := f.db.QueryRowContext(ctx, `
		INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,$2,'upstream','effective','billing',12345678,9876543,0,0) RETURNING id`, backup.credential, upstreamModel).Scan(&backupVersion); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,last_passed_at)
		VALUES($1,$2,$3,'openai_responses',200,NULL,1,clock_timestamp(),clock_timestamp()),
		      ($4,$5,$3,'openai_responses',200,NULL,1,clock_timestamp(),clock_timestamp())`,
		f.provider, f.credential, upstreamModel, backup.provider, backup.credential)
	offers, routes := readB2GatewayOffers(t, ctx, f)
	if len(offers.Quotes) != 1 || offers.Quotes[0].RouteRef != routes[0].RouteRef ||
		offers.Quotes[0].Bands[0].Rates.Input == nil || *offers.Quotes[0].Bands[0].Rates.Input != "100" {
		t.Fatalf("primary base rate must include the channel multiplier once: %+v routes=%+v", offers, routes)
	}
	exec(`UPDATE upstream_probes SET status_code=503,error_code='http_error',checked_at=clock_timestamp() WHERE credential_id=$1`, f.credential)
	offers, routes = readB2GatewayOffers(t, ctx, f)
	if offers.Status != "stable" || len(offers.Quotes) != 1 ||
		!routes[0].DispatchEligible || !routes[0].ProbeGrace || routes[0].Stable || routes[1].ProbeGrace || !routes[1].Stable ||
		offers.Quotes[0].RouteRef != routes[1].RouteRef || routes[1].CredentialID != backup.credential {
		t.Fatalf("expected the independent healthy Responses backup: %+v routes=%+v", offers, routes)
	}
	quote := offers.Quotes[0]
	rates := quote.Bands[0].Rates
	if rates.Input == nil || *rates.Input != "1358.02458" || rates.Output == nil || *rates.Output != "1086.41973" {
		t.Fatalf("effective rate was rounded or multiplied twice: %+v", rates)
	}
	requestID := "school-quote-failover-" + uuid.NewString()
	var attempts []string
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + upstreamKey:
			attempts = append(attempts, "primary")
			return gatewayFailoverResponse(http.StatusUnauthorized, "application/json", `{"error":"fixture rejection"}`), nil
		case "Bearer " + backup.secret:
			attempts = append(attempts, "backup")
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			// Dispatch has already stored the old quote at this point.
			exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,input_rate,output_rate,cache_read_rate,cache_write_rate)
				VALUES($1,$2,'upstream','effective','billing',22000000,33000000,0,0)`, backup.credential, upstreamModel)
			return gatewayFailoverResponse(http.StatusOK, "application/json", gatewayFailoverBeichenBody), nil
		default:
			return nil, fmt.Errorf("unexpected fake upstream credential")
		}
	})
	w := httptest.NewRecorder()
	serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID), false)
	if w.Code != http.StatusOK || !slices.Equal(attempts, []string{"backup"}) {
		t.Fatalf("fake dispatch did not prefer the healthy backup: HTTP %d attempts=%v body=%s", w.Code, attempts, w.Body)
	}
	var actual, state string
	var picked, binding uuid.UUID
	var version int64
	err := f.db.QueryRowContext(ctx, `SELECT COALESCE(trim_scale(student_credits)::text,''),billing_state,
		beichen_dispatch_credential_id,binding_id,(beichen_dispatch_quote->>'upstream_version')::bigint
		FROM gateway_calls WHERE request_id=$1`, requestID).Scan(&actual, &state, &picked, &binding, &version)
	if err != nil || state != "charged" || picked != backup.credential || binding != backup.binding || version != backupVersion ||
		actual != "0.01575308526" {
		t.Fatalf("dispatch snapshot or old-version ledger mismatch: %s %s %s %s %d (%v)", state, actual, picked, binding, version, err)
	}
	assertB2QuoteAmount(t, actual, quotePart{rates.Input, 10}, quotePart{rates.Output, 2})
	offers, _ = readB2GatewayOffers(t, ctx, f)
	if len(offers.Quotes) != 1 || offers.Quotes[0].RouteRef != quote.RouteRef || offers.Quotes[0].Version == quote.Version ||
		offers.Quotes[0].Bands[0].Rates.Input == nil || *offers.Quotes[0].Bands[0].Rates.Input != "2420" {
		t.Fatalf("subsequent reads must use the newly effective rate: %+v", offers)
	}
	exec(`UPDATE beichen_multiplier_versions SET stale_at=clock_timestamp() WHERE credential_id=$1`, backup.credential)
	offers, routes = readB2GatewayOffers(t, ctx, f)
	if offers.Status != "stable" || len(offers.Quotes) != 1 || !offers.Quotes[0].ProbeGrace ||
		offers.Quotes[0].RouteRef != routes[0].RouteRef || *offers.Quotes[0].Bands[0].Rates.Input != "100" {
		t.Fatalf("the priced grace route should win over the unpriced healthy route: %+v %+v", offers, routes)
	}
	attempts = nil
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		attempts = append(attempts, r.Header.Get("Authorization"))
		httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
		return gatewayFailoverResponse(http.StatusOK, "application/json", gatewayFailoverBeichenBody), nil
	})
	w = httptest.NewRecorder()
	serveGatewayFixture(t, f.gateway, w, gatewayFailoverRequest(ctx, requestID+"-grace"), false)
	if w.Code != http.StatusOK || !slices.Equal(attempts, []string{"Bearer " + upstreamKey}) {
		t.Fatalf("expected only the priced grace route at dispatch: HTTP %d attempts=%v body=%s", w.Code, attempts, w.Body)
	}
}

func TestBeichenStudentOfferConditionalGatewayPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE model_bindings SET adapter='anthropic' WHERE id=$1`, f.binding)
	exec(`UPDATE provider_credentials SET updated_at=now()-interval '3 minutes' WHERE id=$1`, f.credential)
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
		VALUES ($1,'G3',decode(repeat('ab',32),'hex'),false)`, f.credential)
	const terms = `{"billing_mode":"token","intervals":[
		{"min_tokens":100,"max_tokens":200,"input_price":0.000001000000000001,"output_price":0.000002,
		 "cache_read_price":0.0000004,"cache_write_price":0.000003,"cache_write_1h_price":0.000005}],
		 "reasoning_effort_multipliers":{"high":2,"medium":1.25}}`
	exec(`WITH rate AS (
		INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
		VALUES($1,0.5,10,now()-interval '2 minutes') RETURNING id,credential_id,effective_at
	) INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,
		multiplier_version,model_pricing,credential_ciphertext_sha256)
	  SELECT c.id,rate.effective_at,c.updated_at,10,now()+interval '10 minutes',rate.id,
		jsonb_build_object($2::text,$3::jsonb),sha256(c.credential_ciphertext)
	  FROM rate JOIN provider_credentials c ON c.id=rate.credential_id`, f.credential, upstreamModel, terms)
	exec(`INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at)
		VALUES($1,$2,$3,'anthropic',200,1,clock_timestamp())`, f.provider, f.credential, upstreamModel)
	read := func(status string) catalog.StudentOffers {
		t.Helper()
		offers, _ := readB2GatewayOffers(t, ctx, f)
		if offers.Status != status {
			t.Fatalf("unexpected offer state: %+v", offers)
		}
		return offers
	}
	offers := read("temporarily_unavailable")
	if offers.Reason != "limited_price" || len(offers.Quotes) != 1 || offers.RecommendedProtocol != "" ||
		offers.Quotes[0].PriceStatus != "limited" || offers.Quotes[0].ValidUntil == nil {
		t.Fatalf("higher-only quote did not retain its limited scope: %+v", offers)
	}
	quote := offers.Quotes[0]
	var medium catalog.StudentQuoteBand
	for _, band := range quote.Bands {
		if band.ReasoningEffort == "medium" {
			medium = band
		}
	}
	rates := medium.Rates
	if medium.MinInputTokens != 100 || medium.MaxInputTokens == nil || *medium.MaxInputTokens != 200 ||
		rates.Input == nil || *rates.Input != "68.75000000006875" || rates.CacheWrite5m == nil || *rates.CacheWrite5m != "206.25" ||
		rates.CacheWrite1h == nil || *rates.CacheWrite1h != "343.75" || rates.CacheWrite12h != nil ||
		!slices.Equal(medium.NotApplicable, []string{"cache_write"}) {
		t.Fatalf("cache or half-open tier pricing was lost: %+v", medium)
	}
	exec(`INSERT INTO beichen_datasets(credential_id,kind,last_error) VALUES($1,'prices','isolated renewal failed')`, f.credential)
	if renewed := read("temporarily_unavailable"); len(renewed.Quotes) != 1 || renewed.Quotes[0].Version != quote.Version {
		t.Fatalf("renewal failure discarded a current quote: %+v", renewed)
	}

	send := func(input int, wantState, wantSource, wantAmount string) string {
		t.Helper()
		f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != upstreamKey {
				return nil, fmt.Errorf("unexpected Anthropic fixture request")
			}
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			body := fmt.Sprintf(`{"id":"msg_fixture","model":%q,"stop_reason":"end_turn","usage":{
				"input_tokens":%d,"output_tokens":2,"cache_read_input_tokens":6,"cache_creation_input_tokens":24,
				"cache_creation":{"ephemeral_5m_input_tokens":11,"ephemeral_1h_input_tokens":13}}}`, upstreamModel, input)
			return gatewayFailoverResponse(http.StatusOK, "application/json", body), nil
		})
		w := httptest.NewRecorder()
		raw := `{"model":"` + publicModel + `","max_tokens":2,"messages":[{"role":"user","content":"fixture"}]}`
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+studentKey)
		r.Header.Set("Content-Type", "application/json")
		id := "school-quote-conditional-" + uuid.NewString()
		r.Header.Set("X-Request-Id", id)
		serveGatewayFixture(t, f.gateway, w, r.WithContext(ctx), false)
		if w.Code != 200 {
			t.Fatalf("expected gateway to preserve existing dispatch admission: %d %s", w.Code, w.Body)
		}
		var state, source, amount, reason string
		var snapshotVersion *int64
		err := f.db.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(beichen_base_source,''),
			COALESCE(trim_scale(student_credits)::text,''),COALESCE(beichen_review_reason,''),
			(beichen_dispatch_quote->>'condition_multiplier_version')::bigint
			FROM gateway_calls WHERE request_id=$1`, id).Scan(&state, &source, &amount, &reason, &snapshotVersion)
		if err != nil || snapshotVersion == nil || state != wantState || source != wantSource || amount != wantAmount {
			t.Fatalf("gateway ledger at input=%d: state=%s source=%s amount=%s reason=%s snapshot=%v (%v)",
				input, state, source, amount, reason, snapshotVersion, err)
		}
		if wantState == "pending_review" && reason != "missing_price_tier" {
			t.Fatalf("boundary did not go pending because of a missing tier: %q", reason)
		}
		return amount
	}
	send(69, "pending_review", "", "")
	amount := send(70, "charged", "gateway_usage_price", "0.0119900000000048125")
	assertB2QuoteAmount(t, amount, quotePart{rates.Input, 70}, quotePart{rates.Output, 2}, quotePart{rates.CacheRead, 6},
		quotePart{rates.CacheWrite5m, 11}, quotePart{rates.CacheWrite1h, 13})
	send(170, "pending_review", "", "")

	// An old manual rate may omit one component. Its follow option describes
	// the replacement for the entire request, including input and output.
	exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate,cache_read_rate)
		VALUES ($1,$2,'school','manual','teacher',$3,0,0,0)`, f.credential, upstreamModel, f.teacher)
	offers = read("stable")
	if len(offers.Quotes) != 1 || offers.Quotes[0].Source != "manual" || offers.Quotes[0].FollowOption == nil ||
		!slices.Equal(offers.Quotes[0].FollowOption.UnpricedParts, []string{"cache_write"}) ||
		!reflect.DeepEqual(offers.Quotes[0].FollowOption.Bands, quote.Bands) {
		t.Fatalf("manual cache gap must carry the entire applicable follow tariff: %+v", offers)
	}
	send(70, "charged", "gateway_usage_price", amount)
	exec(`UPDATE beichen_panel_snapshots SET expires_at=effective_at+interval '1 second' WHERE credential_id=$1`, f.credential)
	offers = read("stable")
	if len(offers.Quotes) != 1 || offers.Quotes[0].FollowOption != nil || offers.Quotes[0].ValidUntil != nil {
		t.Fatalf("expired follow conditions leaked into the still valid manual quote: %+v", offers)
	}
	exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id) VALUES($1,$2,'school','follow','teacher',$3)`,
		f.credential, upstreamModel, f.teacher)
	offers = read("temporarily_unavailable")
	if len(offers.Quotes) != 0 || offers.Reason != "price_missing" {
		t.Fatalf("expired price still displayed: %+v", offers)
	}
}

func readB2GatewayOffers(t *testing.T, ctx context.Context, f beichenGatewayFixture) (catalog.StudentOffers, []catalog.StudentRouteDiagnostic) {
	t.Helper()
	view, err := beichen.New(f.db, f.gateway.security).Overview(ctx, f.provider, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range view.ModelCatalog {
		if row.SchoolModel != publicModel || row.SchoolModelID == nil {
			continue
		}
		options, err := catalog.LoadPublishedProtocolsWithStudentOffers(ctx, f.gateway.db, []uuid.UUID{*row.SchoolModelID}, f.gateway.security)
		if err != nil {
			t.Fatal(err)
		}
		student := catalog.SummarizeModelAvailability(publicModel, entmodel.StatusActive, options[*row.SchoolModelID])
		student.SetStudentState(publicModel, entmodel.StatusActive, nil)
		if student.StudentOffers == nil {
			t.Fatal("student projection missing the teacher fixture's published model")
		}
		for i := range row.StudentOffers.Quotes {
			row.StudentOffers.Quotes[i].QuotedAt = time.Time{}
		}
		for i := range student.StudentOffers.Quotes {
			student.StudentOffers.Quotes[i].QuotedAt = time.Time{}
		}
		if !reflect.DeepEqual(row.StudentOffers, *student.StudentOffers) {
			teacherJSON, _ := json.Marshal(row.StudentOffers)
			studentJSON, _ := json.Marshal(student.StudentOffers)
			t.Fatalf("shared quote drift: teacher=%s student=%s", teacherJSON, studentJSON)
		}
		return row.StudentOffers, row.StudentOfferRoutes
	}
	t.Fatalf("teacher fixture missing %s", publicModel)
	return catalog.StudentOffers{}, nil
}

type quotePart struct {
	rate   *string
	tokens int64
}

func assertB2QuoteAmount(t *testing.T, ledger string, parts ...quotePart) {
	t.Helper()
	total := new(big.Rat)
	for _, part := range parts {
		if part.rate == nil {
			t.Fatal("quoted component is missing")
		}
		rate, ok := new(big.Rat).SetString(*part.rate)
		if !ok {
			t.Fatalf("invalid exact display rate %q", *part.rate)
		}
		total.Add(total, rate.Mul(rate, big.NewRat(part.tokens, 1_000_000)))
	}
	charged, ok := new(big.Rat).SetString(ledger)
	if !ok || total.Cmp(charged) != 0 {
		t.Fatalf("display rates imply %s, ledger booked %s", total, ledger)
	}
}
