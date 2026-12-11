package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func TestStudentModelApplicationRequiresAvailableModelPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	teacher, teacherToken := f.account(t, "teacher")
	student, studentToken := f.account(t, "student")
	org, project, model := uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES($1,$2,'Fixture',now(),now())`, project, org)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now())`, project, student)
	mentor, _ := assignFixtureTurnMentor(t, f, org, project)
	const name, adapter = "fixture-application-price", "openai_responses"
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,$2::text,$2::text,'active',1000,now(),now())`, model, name)
	secret, err := f.manager.EncryptCredential("fixture-model-application")
	if err != nil {
		t.Fatal(err)
	}
	seedRoute := func(label, baseURL string) (uuid.UUID, uuid.UUID) {
		t.Helper()
		provider, key := uuid.New(), uuid.New()
		f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at)
			VALUES($1,$2,$3,now(),now())`, provider, label, baseURL)
		f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
			VALUES($1,$2,'Fixture',$3,now()-interval '1 minute',now()-interval '1 minute')`, key, provider, secret)
		f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,catalog_source,last_seen_at,synced_at,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,'key',now(),now(),now(),now())`, provider, key, name)
		f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,now(),now())`, model, provider, key, name, adapter)
		f.exec(t, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
			VALUES($1,$2,$3,$4,200,1,now(),now())`, provider, key, name, adapter)
		return provider, key
	}
	price := func(key uuid.UUID) {
		t.Helper()
		f.exec(t, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate)
			VALUES($1,$2,'school','manual','teacher',$3,1000000,2000000)`, key, name, teacher)
	}
	provider, key := seedRoute("Primary fixture", "https://api.beichenapi.com")
	const directory = "/api/v1/student/model-catalog"
	const applications = "/api/v1/student/model-applications"
	body := fmt.Sprintf(`{"project_id":%q,"mentor_id":%q,"school_model_id":%q}`, project, mentor, model)
	submit := func() *httptest.ResponseRecorder {
		return writeProviderRoutingHTTP(f, studentToken, http.MethodPost, applications, body)
	}
	reject := func(reason string) {
		t.Helper()
		page := readUsageHTTPData[controlplane.StudentCatalogPage](t, f.get(directory, studentToken))
		if page.Total != 0 {
			t.Fatalf("unavailable model appeared in the directory: %+v", page)
		}
		response := submit()
		var envelope struct {
			Error struct {
				Code    string            `json:"code"`
				Details map[string]string `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusConflict ||
			envelope.Error.Code != domain.CodeModelNotReady || envelope.Error.Details["reason_code"] != reason {
			t.Fatalf("want HTTP 409 MODEL_NOT_READY/%s, got %d: %s (%v)", reason, response.Code, response.Body, err)
		}
		var requests, audits int
		err := f.db.QueryRowContext(f.ctx, `SELECT
			(SELECT count(*) FROM student_model_applications WHERE student_id=$1 AND model_id=$2),
			(SELECT count(*) FROM project_access_audits WHERE student_id=$1 AND model_id=$2)`, student, model).
			Scan(&requests, &audits)
		if err != nil || requests != 0 || audits != 0 {
			t.Fatalf("unavailable submission changed data: requests=%d audits=%d (%v)", requests, audits, err)
		}
	}
	reject("quote_unavailable")
	candidates := readUsageHTTPData[controlplane.ModelCatalogPage](t, f.get(
		"/api/v1/teacher/provider-catalog-candidates?provider_id="+provider.String()+"&q="+name, teacherToken))
	if len(candidates.Items) != 1 || candidates.Items[0].ModelID != name {
		t.Fatalf("unpriced Key scan should stay queryable: %+v", candidates)
	}
	price(key)
	f.exec(t, `UPDATE provider_model_catalog SET catalog_source='website' WHERE credential_id=$1`, key)
	reject("route_unavailable")
	f.exec(t, `UPDATE provider_model_catalog SET catalog_source='key' WHERE credential_id=$1`, key)
	f.exec(t, `UPDATE provider_credentials SET status='inactive' WHERE id=$1`, key)
	reject("route_unavailable")
	f.exec(t, `UPDATE provider_credentials SET status='active' WHERE id=$1`, key)
	// A route without a verified prior pass has no grace period.
	f.exec(t, `UPDATE upstream_probes SET status_code=404,error_code='http_error',last_passed_at=NULL WHERE credential_id=$1`, key)
	reject("route_unavailable")

	backupProvider, backup := seedRoute("Backup fixture", "https://api.beichenapi.com/v1")
	price(backup)
	f.exec(t, `UPDATE provider_credentials SET updated_at=now()-interval '7 days' WHERE id=$1`, backup)
	f.exec(t, `WITH days AS (
	  SELECT date_trunc('day',now(),'Asia/Shanghai') - n*interval '1 day' + interval '10 hours' AS tested
	  FROM generate_series(1,3) n)
	INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,job_id,checked_at,
	  credential_revision,evidence_since,status_code,error_code,terminal_result)
	SELECT gen_random_uuid(),$1,c.id,$3,$4,gen_random_uuid(),tested,c.updated_at,c.updated_at,503,
	  'upstream_error','{"error_code":"upstream_error","duration_ms":1}'
	FROM days,provider_credentials c WHERE c.id=$2`, backupProvider, backup, name, adapter)
	f.exec(t, `UPDATE upstream_probes SET status_code=503,error_code='http_error',
	  last_passed_at=now()-interval '6 days' WHERE credential_id=$1`, backup)
	reject("route_unavailable")
	f.exec(t, `DELETE FROM beichen_probe_usage WHERE credential_id=$1
	  AND checked_at=(SELECT max(checked_at) FROM beichen_probe_usage WHERE credential_id=$1)`, backup)
	page := readUsageHTTPData[controlplane.StudentCatalogPage](t, f.get(directory, studentToken))
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].RawEntry["addable"] != true {
		t.Fatalf("priced grace route should restore the directory entry: %+v", page)
	}
	response := submit()
	var result struct {
		Data controlplane.ModelApplicationView `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusCreated ||
		result.Data.Status != "pending_mentor" || result.Data.SchoolModelID != model || result.Data.Mentor.ID != mentor {
		t.Fatalf("priced grace route should allow submission, got %d: %s (%v)", response.Code, response.Body, err)
	}
}

func TestBeichenStudentOffersAcrossRolesPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	teacher, teacherToken := f.account(t, "teacher")
	student, studentToken := f.account(t, "student")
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
	org, project, studentKey := uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES ($1,'Fixture',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES ($1,$2,'Fixture',now(),now())`, project, org)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,created_at)
		VALUES (gen_random_uuid(),$1,$2,now())`, project, student)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES ($1,$2,$3,'Fixture','active',digest($1::uuid::text,'sha256'),'fixture',now(),now(),now())`, studentKey, project, student)
	f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
		VALUES(gen_random_uuid(),$1,$2,$3,now())`, student, project, model)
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
			Models            []catalogItem `json:"models"`
			UnavailableGrants []catalogItem `json:"unavailable_grants"`
		} `json:"directory"`
	}
	compare := func(wantStatus string, wantProtocols ...string) (catalog.StudentOffers, []catalog.StudentRouteDiagnostic) {
		t.Helper()
		f.trace.take()
		student := readUsageHTTPData[struct {
			CommonModels []struct {
				ModelID         string                   `json:"model_id"`
				Offers          json.RawMessage          `json:"student_offers"`
				AllowedProjects []struct{ ID uuid.UUID } `json:"allowed_projects"`
			} `json:"common_models"`
			UnavailableGrants []struct {
				ModelID         string                   `json:"model_id"`
				Offers          json.RawMessage          `json:"student_offers"`
				AllowedProjects []struct{ ID uuid.UUID } `json:"allowed_projects"`
			} `json:"unavailable_grants"`
		}](t, f.get(studentPath, studentToken))
		browse := readUsageHTTPData[catalogPage](t, f.get(catalogPath, studentToken))
		search := readUsageHTTPData[catalogPage](t, f.get(catalogPath+"&q="+name, studentToken))
		view := readUsageHTTPData[beichen.Overview](t, f.get(teacherPath, teacherToken))
		listed := readUsageHTTPData[[]controlplane.ModelView](t, f.get("/api/v1/teacher/models", teacherToken))
		keys := readUsageHTTPData[[]controlplane.APIKeyView](t, f.get("/api/v1/student/api-keys", studentToken))
		for _, query := range f.trace.take() {
			lower := strings.ToLower(query)
			if strings.Contains(lower, "insert into") || strings.Contains(lower, "update ") || strings.Contains(lower, "delete from") {
				t.Fatalf("quote GET executed a mutation: %s", query)
			}
		}
		isAvailable := wantStatus == "stable"
		if isAvailable && (len(student.CommonModels) != 1 || student.CommonModels[0].ModelID != name ||
			len(student.CommonModels[0].AllowedProjects) != 1 || student.CommonModels[0].AllowedProjects[0].ID != project) {
			t.Fatalf("available fixture model missing from student response: %+v", student)
		}
		if !isAvailable && (len(student.CommonModels) != 0 || len(student.UnavailableGrants) != 1 ||
			student.UnavailableGrants[0].ModelID != name || len(student.UnavailableGrants[0].AllowedProjects) != 1 ||
			student.UnavailableGrants[0].AllowedProjects[0].ID != project) {
			t.Fatalf("unavailable grant must be returned separately: %+v", student)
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
		raw := json.RawMessage(nil)
		if isAvailable {
			raw = student.CommonModels[0].Offers
		} else {
			raw = student.UnavailableGrants[0].Offers
		}
		checkPublic(raw)
		var studentOffers catalog.StudentOffers
		if err := json.Unmarshal(raw, &studentOffers); err != nil {
			t.Fatalf("student offer missing or invalid: %v, %s", err, raw)
		}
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
		if len(keys) != 1 || (isAvailable && (len(keys[0].Models) != 1 || len(keys[0].UnavailableModels) != 0)) ||
			(!isAvailable && (len(keys[0].Models) != 0 || len(keys[0].UnavailableModels) != 1 ||
				keys[0].UnavailableModels[0].Addable == nil || *keys[0].UnavailableModels[0].Addable)) {
			t.Fatalf("Key must split current and unavailable authorized models: %+v", keys)
		}
		if !isAvailable {
			if len(listed) != 0 || len(browse.Items) != 0 || len(browse.Directory.Models) != 0 || len(search.Items) != 0 ||
				len(browse.Directory.UnavailableGrants) != 1 || string(browse.Directory.UnavailableGrants[0].Raw["addable"]) != "false" {
				t.Fatalf("unpriced model must be hidden with its existing grant readable: teacher=%+v browse=%+v search=%+v", listed, browse, search)
			}
			return studentOffers, teacherRow.StudentOfferRoutes
		}
		if len(listed) != 1 || listed[0].SchoolModelID != model || listed[0].Addable == nil || !*listed[0].Addable ||
			listed[0].StudentOffers == nil || listed[0].StudentOffers.Quotes[0].Version != unchanged.Quotes[0].Version ||
			listed[0].QuoteProviderID == "" {
			t.Fatalf("teacher list diverged from student pricing: %+v", listed)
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

	offers, routes := compare("stable", responses)
	if len(routes) != 3 || routes[0].Stable || routes[0].Quote != nil ||
		routes[1].Stable || routes[1].Quote == nil || !routes[1].DispatchEligible ||
		!slices.Contains(routes[1].Reasons, "probe_degraded") || !offers.Quotes[0].ProbeGrace ||
		offers.Quotes[0].RouteRef != routes[1].RouteRef {
		t.Fatalf("only the grace route has its own usable quote: %+v %+v", offers, routes)
	}
	f.exec(t, `UPDATE provider_model_catalog SET catalog_source='website' WHERE credential_id=$1`, keyB)
	probe(second, keyB, responses, 200)
	compare("temporarily_unavailable")
	f.exec(t, `UPDATE provider_model_catalog SET catalog_source='key' WHERE credential_id=$1`, keyB)
	probe(second, keyB, responses, 200)
	offers, routes = compare("stable", responses)
	listed := readUsageHTTPData[[]controlplane.ModelView](t, f.get("/api/v1/teacher/models", teacherToken))
	if len(listed) != 1 || listed[0].QuoteProviderID != second.String() {
		t.Fatalf("qualified backup quote must identify its actual provider: %+v", listed)
	}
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
	f.exec(t, `UPDATE provider_credentials SET status='inactive' WHERE id=ANY($1::uuid[])`, []uuid.UUID{keyA, keyB, keyC, keyD})
	plaza := readUsageHTTPData[struct {
		CommonModels      []controlplane.ModelView `json:"common_models"`
		LibraryModels     []controlplane.ModelView `json:"library_models"`
		UnavailableGrants []controlplane.ModelView `json:"unavailable_grants"`
	}](t, f.get(studentPath, studentToken))
	if len(plaza.CommonModels) != 0 || len(plaza.LibraryModels) != 0 || len(plaza.UnavailableGrants) != 1 ||
		plaza.UnavailableGrants[0].ModelID != name || plaza.UnavailableGrants[0].AllowedProjects == nil ||
		len(*plaza.UnavailableGrants[0].AllowedProjects) != 1 ||
		(*plaza.UnavailableGrants[0].AllowedProjects)[0].ID != project {
		t.Fatalf("stopped suppliers erased an active grant: %+v", plaza)
	}
}
