package dataplane_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	httpapi "github.com/starprince1234/Nebula-api/internal/api/http"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func TestStudentKeyModelAuthorizationPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	manager, err := security.NewManager([]byte("fixture-signing-key"), nil, []byte("fixture-api-pepper"), make([]byte, 32), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const studentKey = "fixture-student-key"
	const upstreamKey = "fixture-upstream-key"
	const existingModel = "gpt-fixture-existing"
	const newModel = "gpt-fixture-new"
	const libraryModel = "claude-fixture-new"
	sends := 0
	db, client, gateway := dataplane.NewBeichenActivationFixture(t, ctx, manager, func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.URL.Host != "fixture-upstream.test" {
			t.Fatalf("unexpected upstream host: %s", r.URL.Host)
		}
		var payload struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		var body string
		switch r.URL.Path {
		case "/v1/responses":
			if payload.Model != "fixture-responses" || r.Header.Get("Authorization") != "Bearer "+upstreamKey {
				t.Fatal("unexpected Responses model or credential")
			}
			body = `{"id":"fixture-response","status":"completed","usage":{"input_tokens":2,"output_tokens":1}}`
		case "/v1/messages":
			if payload.Model != "fixture-messages" || r.Header.Get("x-api-key") != upstreamKey {
				t.Fatal("unexpected Messages model or credential")
			}
			body = `{"id":"fixture-message","type":"message","usage":{"input_tokens":2,"output_tokens":1}}`
		default:
			t.Fatalf("unexpected upstream path: %s", r.URL.Path)
		}
		sends++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	db.SetMaxOpenConns(4)
	service := controlplane.NewService(client, db, nil, manager, nil, controlplane.Config{})
	server := httpapi.NewServer(service, manager, nil, gateway, httpapi.HealthDependencies{}, httpapi.Config{}).Handler()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}

	student, otherStudent, teacher := uuid.New(), uuid.New(), uuid.New()
	org, project, approvedProject, keyID, approvedKeyID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	providerID, credential := uuid.New(), uuid.New()
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Student','s@example.test','fixture','student',now(),now()),
		($2,'Other student','other@example.test','fixture','student',now(),now()),
		($3,'Teacher','t@example.test','fixture','teacher',now(),now())`, student, otherStudent, teacher)
	exec(`INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES
		(gen_random_uuid(),$1,now(),now()),(gen_random_uuid(),$2,now(),now())`, student, otherStudent)
	exec(`INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, otherStudent)
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture',now(),now())`, org)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at) VALUES
		($1,$3,'Course',10000,now(),now()),($2,$3,'Approved course',10000,now(),now())`, project, approvedProject, org)
	exec(`INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now())`, org, otherStudent)
	exec(`INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$3),($2,$3)`, project, approvedProject, otherStudent)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,10000,now())`, project, student)
	exec(`INSERT INTO api_keys(id,owner_user_id,project_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at) VALUES
		($1,$2,$3,'course','active',$4,'fixture',now(),now(),now()),
		($5,$2,$6,'approved','approved',NULL,NULL,NULL,now(),now())`,
		keyID, student, project, manager.HashAPIKey(studentKey), approvedKeyID, approvedProject)

	ciphertext, err := manager.EncryptCredential(upstreamKey)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO providers(id,name,base_url,created_at,updated_at)
		VALUES($1,'Fake upstream','https://fixture-upstream.test',now(),now())`, providerID)
	exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
		VALUES($1,$2,'Fake key',$3,now(),now())`, credential, providerID, ciphertext)
	addBinding := func(id, providerID, credential uuid.UUID, adapter, upstream string) {
		t.Helper()
		exec(`INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,now(),now(),now(),now())`, providerID, credential, upstream)
		exec(`INSERT INTO model_bindings(id,model_id,provider_id,upstream_model_name,adapter,credential_id,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,now(),now())`, id, providerID, upstream, adapter, credential)
	}
	addModel := func(publicID, status, adapter, upstream string, common bool) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO models(id,model_id,display_name,status,is_common,credit_multiplier_milli,created_at,updated_at)
			VALUES($1,$2::text,$2::text,$3,$4,1000,now(),now())`, id, publicID, status, common)
		if adapter != "" {
			addBinding(id, providerID, credential, adapter, upstream)
		}
		return id
	}
	oldID := addModel(existingModel, "active", "", "", true)
	newID := addModel(newModel, "active", "openai_responses", "fixture-responses", true)
	libraryID := addModel(libraryModel, "active", "anthropic", "fixture-messages", false)
	addModel("fixture-disabled", "inactive", "openai_responses", "fixture-disabled-upstream", true)
	addModel("fixture-no-route", "active", "", "", true)
	addModel("fixture-stale", "active", "openai_responses", "fixture-stale-upstream", true)
	exec(`UPDATE provider_model_catalog SET status='inactive' WHERE model_id='fixture-stale-upstream'`)
	linkModel := func(id uuid.UUID) {
		t.Helper()
		exec(`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
			VALUES(gen_random_uuid(),$1,$2,$3,now())`, student, project, id)
	}
	linkModel(oldID)
	var beichenProvider uuid.UUID
	if err := db.QueryRowContext(ctx, `SELECT id FROM providers WHERE base_url='https://api.beichenapi.com'`).Scan(&beichenProvider); err != nil {
		t.Fatal(err)
	}
	beichenCredential := uuid.New()
	exec(`INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
		VALUES($1,$2,'Stored probe fixture',$3,now(),now())`, beichenCredential, beichenProvider, ciphertext)
	exec(`INSERT INTO beichen_datasets(credential_id,kind,last_success) VALUES($1,'catalog',clock_timestamp())`, beichenCredential)
	seedProbe := func(id uuid.UUID, modelID string, status int, errorCode string) {
		t.Helper()
		addBinding(id, beichenProvider, beichenCredential, "openai_responses", modelID)
		exec(`INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate)
			VALUES($1,$2,'school','manual','teacher',$3,1000000,1000000)`, beichenCredential, modelID, teacher)
		exec(`INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at)
			VALUES($1,$2,$3,'openai_responses',$4,NULLIF($5,''),1,clock_timestamp())`, beichenProvider, beichenCredential, modelID, status, errorCode)
	}
	const failedModel = "gpt-fixture-failed"
	seedProbe(addModel(failedModel, "active", "", "", true), failedModel, 503, "http_error")
	legacyIDs := []string{existingModel}
	var verifiedIDs []string
	for i := 1; i <= 8; i++ {
		modelID := fmt.Sprintf("gpt-fixture-old-%d", i)
		id := addModel(modelID, "active", "", "", true)
		linkModel(id)
		legacyIDs = append(legacyIDs, modelID)
		if i <= 2 {
			seedProbe(id, modelID, 200, "")
			verifiedIDs = append(verifiedIDs, modelID)
		}
	}
	// The most recent probe can fail while an earlier successful probe still
	// verifies a different protocol for the same model.
	exec(`INSERT INTO model_bindings(id,model_id,provider_id,upstream_model_name,adapter,credential_id,created_at,updated_at)
		SELECT gen_random_uuid(),m.id,$1,m.model_id::text,'openai_compatible',$2,now(),now()
		FROM models m WHERE m.model_id=$3`, beichenProvider, beichenCredential, verifiedIDs[0])
	var latestProbe time.Time
	if err := db.QueryRowContext(ctx, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at)
		SELECT provider_id,credential_id,model,'openai_compatible',503,'http_error',1,checked_at+interval '1 second'
		FROM upstream_probes WHERE credential_id=$1 AND model=$2 AND protocol='openai_responses'
		RETURNING checked_at`, beichenCredential, verifiedIDs[0]).Scan(&latestProbe); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO api_key_audits (id,api_key_id,actor_user_id,action,comment,created_at)
		VALUES(gen_random_uuid(),$1,$2,'student_model_added',$3,now())`, keyID, student, existingModel)

	token := func(userID uuid.UUID, role string) string {
		t.Helper()
		jwt, _, err := manager.IssueAccessToken(userID, role)
		if err != nil {
			t.Fatal(err)
		}
		return jwt
	}
	studentToken := token(student, "student")
	serve := func(method, path, credential, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://school.example"+path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}
	requireStatus := func(rec *httptest.ResponseRecorder, status int) string {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("want status %d, got %d: %s", status, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	type gatewayModel struct {
		ID string `json:"id"`
		catalog.ModelAvailability
	}
	readGateway := func(query string) []gatewayModel {
		t.Helper()
		rec := serve("GET", "/v1/models"+query, studentKey, "")
		var response struct{ Data []gatewayModel }
		if err := json.Unmarshal([]byte(requireStatus(rec, 200)), &response); err != nil {
			t.Fatal(err)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("model list is cacheable")
		}
		return response.Data
	}
	modelList := func() []string {
		t.Helper()
		models := readGateway("")
		ids := make([]string, 0, len(models))
		for _, item := range models {
			ids = append(ids, item.ID)
		}
		return ids
	}
	readCodex := func(query string) []string {
		t.Helper()
		rec := serve("GET", "/v1/codex/model_catalog"+query, studentKey, "")
		var response struct{ Models []struct{ Slug string } }
		if err := json.Unmarshal([]byte(requireStatus(rec, 200)), &response); err != nil {
			t.Fatal(err)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("Codex catalog is cacheable")
		}
		ids := make([]string, 0, len(response.Models))
		for _, item := range response.Models {
			ids = append(ids, item.Slug)
		}
		return ids
	}
	keyPath := "/api/v1/student/api-keys/" + keyID.String()
	endpoint := keyPath + "/models"
	removeEndpoint := endpoint + "/remove"
	newBody := `{"model_ids":["gpt-fixture-new","gpt-fixture-new"]}`
	responsesBody := `{"model":"gpt-fixture-new","input":"offline fixture"}`
	if got := modelList(); !slices.Equal(got, verifiedIDs) {
		t.Fatalf("pre-grant models: %v", got)
	}
	if got := readCodex(""); !slices.Equal(got, verifiedIDs) {
		t.Fatalf("pre-grant Codex models: %v", got)
	}
	if got := readCodex("?include_unavailable=1"); !slices.Equal(got, legacyIDs) {
		t.Fatalf("Codex catalog omitted old authorizations: %v", got)
	}
	var keyDetail struct{ Data controlplane.APIKeyView }
	body := requireStatus(serve("GET", keyPath, studentToken, ""), 200)
	if err := json.Unmarshal([]byte(body), &keyDetail); err != nil {
		t.Fatal(err)
	}
	diagnostics := readGateway("?include_unavailable=1")
	allDetailModels := append(slices.Clone(keyDetail.Data.Models), keyDetail.Data.UnavailableModels...)
	if len(diagnostics) != 9 || len(keyDetail.Data.Models) != len(verifiedIDs) ||
		len(allDetailModels) != 9 || len(keyDetail.Data.UnavailableModels) != 9-len(verifiedIDs) {
		t.Fatalf("legacy links missing or not split in diagnostics/key detail: %d current=%d unavailable=%d diagnostics=%d",
			len(allDetailModels), len(keyDetail.Data.Models), len(keyDetail.Data.UnavailableModels), len(diagnostics))
	}
	detailByID := make(map[string]*catalog.ModelAvailability)
	for _, model := range allDetailModels {
		detailByID[model.ModelID] = model.ModelAvailability
	}
	for _, model := range diagnostics {
		want := catalog.AvailabilityMaintenance
		if slices.Contains(verifiedIDs, model.ID) {
			want = catalog.AvailabilityAvailable
		}
		detail := detailByID[model.ID]
		if detail == nil || model.Availability != want || detail.Availability != want ||
			!reflect.DeepEqual(detail.ProtocolSummary, model.ProtocolSummary) || !reflect.DeepEqual(detail.LastProbeAt, model.LastProbeAt) ||
			model.AvailabilityState != "" || detail.AvailabilityState != want {
			t.Fatalf("%s availability mismatch: gateway=%+v detail=%+v", model.ID, model.ModelAvailability, detailByID[model.ID])
		}
	}
	requireStatus(serve("GET", "/v1/models?include_unavailable=1", "invalid-fixture-key", ""), 401)
	requireStatus(serve("POST", "/v1/responses", studentKey, responsesBody), 400)
	for _, path := range []string{endpoint, removeEndpoint, "/api/v1/student/api-keys/" + approvedKeyID.String() + "/models"} {
		if body := requireStatus(serve("POST", path, studentToken, newBody), 410); !strings.Contains(body, "STUDENT_MODEL_WRITE_RETIRED") {
			t.Fatalf("legacy write did not return its retirement code: %s", body)
		}
	}
	requireStatus(serve("POST", endpoint, token(otherStudent, "student"), newBody), 410)
	requireStatus(serve("POST", endpoint, token(teacher, "teacher"), newBody), 403)
	if got := modelList(); !slices.Equal(got, verifiedIDs) || sends != 0 {
		t.Fatalf("legacy writes changed grants or dispatch: %v %d", got, sends)
	}
	mentorToken := token(otherStudent, "mentor")
	change := func(model uuid.UUID, action string, want int) {
		t.Helper()
		path := "/api/v1/mentor/projects/" + project.String() + "/members/" + student.String() + "/model-grants/" + model.String() + "/" + action
		requireStatus(serve("POST", path, mentorToken, `{"comment":"fixture"}`), want)
	}
	change(newID, "grant", 204)
	change(newID, "grant", 204)
	change(libraryID, "grant", 204)
	if !slices.Contains(modelList(), newModel) || !slices.Contains(readCodex(""), newModel) {
		t.Fatal("the new grant did not enter both gateway directories")
	}
	requireStatus(serve("POST", "/v1/responses", studentKey, responsesBody), 200)
	requireStatus(serve("POST", "/v1/messages", studentKey, `{"model":"claude-fixture-new","max_tokens":8,"messages":[{"role":"user","content":"offline fixture"}]}`), 200)

	catalogBody := requireStatus(serve("GET", "/api/v1/student/model-catalog?q=gpt-fixture-new", studentToken, ""), 200)
	var search struct {
		Data controlplane.StudentCatalogPage
	}
	if err := json.Unmarshal([]byte(catalogBody), &search); err != nil || len(search.Data.Items) != 1 {
		t.Fatalf("granted school model missing from student catalog: %s (%v)", catalogBody, err)
	}
	item := search.Data.Items[0]
	if item.SchoolModelID != newID.String() || item.AllowedProjects == nil || len(*item.AllowedProjects) != 1 || (*item.AllowedProjects)[0].ID != project {
		t.Fatalf("invalid allowed projects for the school model: %+v", item)
	}
	exec(`CREATE FUNCTION fail_grant_revocation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.action='revoked' THEN RAISE EXCEPTION 'fixture audit failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER fail_grant_revocation BEFORE INSERT ON project_access_audits FOR EACH ROW EXECUTE FUNCTION fail_grant_revocation()`)
	change(newID, "revoke", 503)
	if !slices.Contains(modelList(), newModel) {
		t.Fatal("an audit failure did not roll back revocation")
	}
	exec(`DROP TRIGGER fail_grant_revocation ON project_access_audits`)
	change(newID, "revoke", 204)
	change(newID, "revoke", 204)
	if body := requireStatus(serve("POST", "/v1/responses", studentKey, responsesBody), 400); !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("revoked model did not fail routing: %s", body)
	}
	if slices.Contains(modelList(), newModel) || slices.Contains(readCodex(""), newModel) || sends != 2 {
		t.Fatalf("revocation leaked through a directory or reached upstream: %d", sends)
	}
	var grantedAudits, revokedAudits int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE action='granted'),count(*) FILTER (WHERE action='revoked')
		FROM project_access_audits WHERE model_id=$1`, newID).Scan(&grantedAudits, &revokedAudits); err != nil || grantedAudits != 1 || revokedAudits != 1 {
		t.Fatalf("idempotency and rollback audit counts: %d %d (%v)", grantedAudits, revokedAudits, err)
	}
}
