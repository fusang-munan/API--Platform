package httpapi

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
)

func TestBeichenStudentOffersAcrossRolesPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	teacher, teacherToken := f.account(t, "teacher")
	_, studentToken := f.account(t, "student")
	const name = "fixture-shared-price"
	const responses, anthropic = "openai_responses", "anthropic"
	first, second := uuid.New(), uuid.New()
	keyA, keyB, keyC, keyD := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	model := uuid.New()
	f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at) VALUES
		($1,'First key','https://api.beichenapi.com',now(),now()),
		($2,'Backup key','https://api.beichenapi.com/v1',now(),now())`, first, second)
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,is_common,created_at,updated_at)
		VALUES ($1,$2::text,$2::text,'active',1000,true,now(),now())`, model, name)
	seedCredential := func(provider, key uuid.UUID, secret string) {
		t.Helper()
		ciphertext, err := f.manager.EncryptCredential(secret)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
			VALUES($1,$2,$3,$4,now()-interval '7 hours',now()-interval '7 hours')`, key, provider, secret, ciphertext)
		f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,now(),now(),now(),now())`, provider, key, name)
	}
	seedCredential(first, keyA, "fixture-primary-secret")
	seedCredential(second, keyB, "fixture-backup-secret")
	seedCredential(first, keyC, "fixture-other-protocol-secret")
	seedCredential(second, keyD, "fixture-rebind-secret")
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,$3,$4,'openai_responses',1,now(),now()),
		      (gen_random_uuid(),$1,$5,$6,$4,'openai_responses',2,now(),now()),
		      (gen_random_uuid(),$1,$2,$7,$4,'anthropic',3,now(),now())`, model, first, keyA, name, second, keyB, keyC)
	manual := func(key uuid.UUID, input int64) {
		t.Helper()
		f.exec(t, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
			VALUES($1,$2,'school','manual','teacher',$3,$4,0,0,0)`, key, name, teacher, input)
	}
	probe := func(provider, key uuid.UUID, protocol string, status int) {
		t.Helper()
		f.exec(t, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,last_passed_at)
			VALUES($1,$2,$3,$4,$5,CASE WHEN $5=200 THEN NULL ELSE 'http_error' END,1,clock_timestamp(),clock_timestamp())
			ON CONFLICT (provider_id,credential_id,model,protocol) DO UPDATE
			SET checked_at=excluded.checked_at,status_code=excluded.status_code,error_code=excluded.error_code,
			    last_passed_at=CASE WHEN excluded.status_code=200 THEN excluded.checked_at ELSE upstream_probes.last_passed_at END`,
			provider, key, name, protocol, status)
	}
	manual(keyB, 0)
	probe(first, keyA, responses, 200)
	probe(second, keyB, responses, 200)
	probe(second, keyB, responses, 503)
	const studentPath = "/api/v1/student/models"
	const catalogPath = "/api/v1/student/model-catalog?page_size=1"
	teacherPath := "/api/v1/teacher/providers/" + first.String() + "/beichen"
	type catalogItem struct {
		ModelID string                     `json:"model_id"`
		Raw     map[string]json.RawMessage `json:"raw_entry"`
	}
	type catalogPage struct {
		Items     []catalogItem `json:"items"`
		Directory *struct {
			Models []catalogItem `json:"models"`
		} `json:"directory"`
	}
	compare := func(wantStatus string, wantProtocols ...string) (catalog.StudentOffers, []catalog.StudentRouteDiagnostic) {
		t.Helper()
		f.trace.take()
		student := readUsageHTTPData[struct {
			CommonModels []struct {
				ModelID string          `json:"model_id"`
				Offers  json.RawMessage `json:"student_offers"`
			} `json:"common_models"`
		}](t, f.get(studentPath, studentToken))
		browse := readUsageHTTPData[catalogPage](t, f.get(catalogPath, studentToken))
		search := readUsageHTTPData[catalogPage](t, f.get(catalogPath+"&q="+name, studentToken))
		view := readUsageHTTPData[beichen.Overview](t, f.get(teacherPath, teacherToken))
		for _, query := range f.trace.take() {
			lower := strings.ToLower(query)
			if strings.Contains(lower, "insert into") || strings.Contains(lower, "update ") || strings.Contains(lower, "delete from") {
				t.Fatalf("quote GET executed a mutation: %s", query)
			}
		}
		if len(student.CommonModels) != 1 || student.CommonModels[0].ModelID != name {
			t.Fatalf("fixture model missing from student response: %+v", student)
		}
		privateFields := []string{keyA.String(), keyB.String(), keyC.String(), keyD.String(),
			"credential_id", "credential_revision", "binding_id", "group_id", "dispatch_eligible", "probe_checked_at",
			"ciphertext", "fixture-backup-secret", "school_multiplier", "upstream_input"}
		checkPublic := func(raw json.RawMessage) {
			for _, private := range privateFields {
				if strings.Contains(string(raw), private) {
					t.Fatalf("student offer contains a private field or value %q: %s", private, raw)
				}
			}
		}
		raw := student.CommonModels[0].Offers
		checkPublic(raw)
		var studentOffers catalog.StudentOffers
		if err := json.Unmarshal(raw, &studentOffers); err != nil {
			t.Fatalf("student offer missing or invalid: %v, %s", err, raw)
		}
		var teacherRow *beichen.CatalogModel
		for i := range view.ModelCatalog {
			if view.ModelCatalog[i].SchoolModelID != nil && *view.ModelCatalog[i].SchoolModelID == model {
				teacherRow = &view.ModelCatalog[i]
				break
			}
		}
		if teacherRow == nil {
			t.Fatalf("teacher has no row for the published model: %+v", view.ModelCatalog)
		}
		teacherOffers := teacherRow.StudentOffers
		if studentOffers.Status != wantStatus || len(studentOffers.Quotes) != len(wantProtocols) ||
			studentOffers.Scope != "school_reference" || studentOffers.ModelID != name {
			t.Fatalf("unexpected student offers: %+v", studentOffers)
		}
		for i, protocol := range wantProtocols {
			if studentOffers.Quotes[i].Protocol != protocol || studentOffers.Quotes[i].QuotedAt.IsZero() {
				t.Fatalf("quote %d: %+v", i, studentOffers.Quotes[i])
			}
		}
		unchanged := studentOffers
		unchanged.Quotes = slices.Clone(studentOffers.Quotes)
		for i := range unchanged.Quotes {
			unchanged.Quotes[i].QuotedAt = time.Time{}
		}
		for i := range teacherOffers.Quotes {
			teacherOffers.Quotes[i].QuotedAt = time.Time{}
		}
		if !reflect.DeepEqual(unchanged, teacherOffers) {
			t.Fatalf("shared quote/eligibility diverged: student=%+v teacher=%+v", unchanged, teacherOffers)
		}
		if browse.Directory == nil || search.Directory != nil {
			t.Fatalf("unexpected full directory coverage: browse=%+v search=%+v", browse, search)
		}
		for _, items := range [][]catalogItem{browse.Items, browse.Directory.Models, search.Items} {
			if len(items) != 1 || items[0].ModelID != name {
				t.Fatalf("fixture model missing from student catalog: %+v", items)
			}
			offer := items[0].Raw["student_offers"]
			if _, hasRoutes := items[0].Raw["student_offer_routes"]; hasRoutes {
				t.Fatalf("student catalog contains teacher route diagnostics: %s", offer)
			}
			checkPublic(offer)
			var decoded catalog.StudentOffers
			if err := json.Unmarshal(offer, &decoded); err != nil {
				t.Fatalf("student catalog offer missing or invalid: %v, %s", err, offer)
			}
			for i := range decoded.Quotes {
				if decoded.Quotes[i].QuotedAt.IsZero() {
					t.Fatal("student catalog quote omitted its read time")
				}
				decoded.Quotes[i].QuotedAt = time.Time{}
			}
			if !reflect.DeepEqual(decoded, unchanged) {
				t.Fatalf("catalog differs from the shared school quote: catalog=%+v student=%+v", decoded, unchanged)
			}
		}
		return studentOffers, teacherRow.StudentOfferRoutes
	}

	_, routes := compare("temporarily_unavailable")
	if len(routes) != 3 || routes[0].Stable || routes[0].Quote != nil ||
		routes[1].Stable || routes[1].Quote == nil || !routes[1].DispatchEligible ||
		!slices.Contains(routes[1].Reasons, "probe_degraded") {
		t.Fatalf("a passing unpriced line and a degraded priced line must stay separate: %+v", routes)
	}
	probe(second, keyB, responses, 200)
	offers, routes := compare("stable", responses)
	zero := offers.Quotes[0]
	if zero.Source != "manual" || zero.RouteRef != routes[1].RouteRef ||
		zero.Bands[0].Rates.Input == nil || *zero.Bands[0].Rates.Input != "0" ||
		zero.Bands[0].Rates.Output == nil || *zero.Bands[0].Rates.Output != "0" {
		t.Fatalf("healthy backup manual zero quote lost: %+v routes=%+v", zero, routes)
	}
	// Prove protocol selection cannot substitute the Anthropic price for a Responses outage.
	manual(keyC, 2_123_456)
	probe(first, keyC, anthropic, 200)
	ciphertext, err := f.manager.EncryptCredential("fixture-backup-replacement")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE provider_credentials SET credential_ciphertext=$2,updated_at=clock_timestamp() WHERE id=$1`, keyB, ciphertext)
	offers, _ = compare("stable", anthropic)
	if offers.Quotes[0].Bands[0].Rates.Input == nil || *offers.Quotes[0].Bands[0].Rates.Input != "2.123456" {
		t.Fatalf("wrong Anthropic rate after Responses Key change: %+v", offers.Quotes[0])
	}
	f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1`, keyB)
	compare("stable", anthropic)
	probe(second, keyB, responses, 200)
	offers, _ = compare("stable", responses, anthropic)
	beforeGroup := offers.Quotes[0]
	if beforeGroup.RouteRef == zero.RouteRef || beforeGroup.Version == zero.Version {
		t.Fatal("the same binding inherited the previous Key's route or quote identity")
	}
	f.exec(t, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier,group_id,effective_at)
		VALUES ($1,0.5,10,clock_timestamp()),($1,0.6,11,clock_timestamp()+interval '1 microsecond')`, keyB)
	compare("stable", anthropic)
	f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1`, keyB)
	probe(second, keyB, responses, 200)
	offers, _ = compare("stable", responses, anthropic)
	afterGroup := offers.Quotes[0]
	if afterGroup.RouteRef == beforeGroup.RouteRef || afterGroup.Version == beforeGroup.Version {
		t.Fatal("the same Key inherited the previous group's offer identity")
	}
	f.exec(t, `UPDATE upstream_probes SET checked_at=now()-interval '6 hours',last_passed_at=now()-interval '6 hours'
		WHERE credential_id=$1 AND protocol='anthropic'`, keyC)
	offers, routes = compare("stable", responses, anthropic)
	if !slices.ContainsFunc(routes, func(route catalog.StudentRouteDiagnostic) bool {
		return route.Protocol == anthropic && route.DispatchEligible && route.ProbeState == "passed" && route.Stable
	}) {
		t.Fatalf("elapsed time without observed failures must preserve a verified offer: %+v", routes)
	}
	manual(keyD, 3_000_001)
	probe(second, keyD, responses, 200)
	f.exec(t, `UPDATE model_bindings SET credential_id=$2,updated_at=clock_timestamp()
		WHERE model_id=$1 AND provider_id=$3`, model, keyD, second)
	offers, _ = compare("stable", responses, anthropic)
	rebound := offers.Quotes[0]
	if rebound.Version == afterGroup.Version || rebound.RouteRef == afterGroup.RouteRef ||
		rebound.Bands[0].Rates.Input == nil || *rebound.Bands[0].Rates.Input != "3.000001" {
		t.Fatalf("replacement binding failed to use its own offer: %+v", rebound)
	}
	if response := f.get(teacherPath, studentToken); response.Code != http.StatusForbidden {
		t.Fatalf("student retrieved teacher route diagnostics: HTTP %d", response.Code)
	}
}
