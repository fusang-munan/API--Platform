package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const teacherModelsPath = "/api/v1/teacher/models"
const teacherBindingsPath = "/api/v1/teacher/model-bindings"

type teacherModelHTTPDetail struct {
	Model    controlplane.ModelView
	Bindings []controlplane.BindingView
}

func expectModelHTTP(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || code != "" && !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("want HTTP %d %s, got %d: %s", status, code, response.Code, response.Body)
	}
}

// The public gateway intentionally rejects loopback destinations. Tests still
// need a real gateway request, so replace only its HTTP client with the local
// test server transport.
func useLocalGatewayTransport(t *testing.T, gateway *dataplane.Gateway, client *http.Client) {
	t.Helper()
	field := reflect.ValueOf(gateway).Elem().FieldByName("client")
	if !field.IsValid() {
		t.Fatal("gateway client field is missing")
	}
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(client))
}

func seedOrdinaryModelProvider(t *testing.T, f *usageHTTPFixture, name, baseURL string, upstreams ...string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	provider, credential := uuid.New(), uuid.New()
	secret, err := f.manager.EncryptCredential("synthetic-provider-key")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at) VALUES($1,$2,$3,now(),now())`, provider, name, baseURL)
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'test key',$3,now(),now())`, credential, provider, secret)
	for _, upstream := range upstreams {
		f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,now(),now(),now(),now())`, provider, credential, upstream)
	}
	return provider, credential
}

func TestTeacherModelBindingSaveHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, token := f.account(t, "teacher")
	const modelName = "atomic-binding"
	model := uuid.New()
	first, firstKey := seedOrdinaryModelProvider(t, f, "First line", "https://first.example.test", "first-upstream")
	second, secondKey := seedOrdinaryModelProvider(t, f, "Second line", "https://second.example.test", "second-upstream")
	third, _ := seedOrdinaryModelProvider(t, f, "Third line", "https://third.example.test", "third-upstream")
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2,'Atomic binding','active',1000,now(),now())`, model, modelName)
	firstBinding := uuid.New()
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at)
VALUES($1,$2,$3,$4,'first-upstream','openai_compatible',now(),now())`, firstBinding, model, first, firstKey)
	detail := func(key uuid.UUID) teacherModelHTTPDetail {
		return readUsageHTTPData[teacherModelHTTPDetail](t, f.get(teacherModelsPath+"/detail?model_id="+modelName+"&credential_id="+key.String(), token))
	}
	body := func(provider uuid.UUID, name string, revisions map[string]string) string {
		revisionJSON, err := json.Marshal(revisions)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"model_id":%q,"provider_id":%q,"upstream_model_name":%q,
"probed_adapters":["openai_compatible","openai_responses"],"expected_binding_revisions":%s}`,
			modelName, provider, name, revisionJSON)
	}
	post := func(payload string) *httptest.ResponseRecorder {
		return writeProviderRoutingHTTP(f, token, http.MethodPost, teacherBindingsPath, payload)
	}
	snapshot := detail(secondKey)
	if len(snapshot.Bindings) != 0 || snapshot.Model.BindingRevisions["openai_compatible"] == "" {
		t.Fatalf("filtered details did not version the whole model: %+v", snapshot)
	}
	payload := body(second, "second-upstream", snapshot.Model.BindingRevisions)
	f.exec(t, `ALTER TABLE model_bindings ADD CONSTRAINT fixture_reject_second_adapter
CHECK (upstream_model_name<>'second-upstream' OR adapter<>'openai_responses')`)
	expectModelHTTP(t, post(payload), http.StatusConflict, domain.CodeNameConflict)
	var unchanged bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*)=1 AND bool_and(id=$2 AND status='active')
FROM model_bindings WHERE model_id=$1`, model, firstBinding).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("second write failure left a partial batch: %v, unchanged=%t", err, unchanged)
	}
	f.exec(t, `ALTER TABLE model_bindings DROP CONSTRAINT fixture_reject_second_adapter`)
	expectModelHTTP(t, post(payload), http.StatusCreated, "")
	current := detail(secondKey)
	if len(current.Bindings) != 2 || slices.ContainsFunc(current.Bindings, func(binding controlplane.BindingView) bool { return binding.Status != "active" }) {
		t.Fatalf("batch retry did not activate both protocols: %+v", current.Bindings)
	}

	requests := []string{body(first, "first-upstream", current.Model.BindingRevisions), body(third, "third-upstream", current.Model.BindingRevisions)}
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, len(requests))
	for _, payload := range requests {
		go func() { <-start; results <- post(payload) }()
	}
	close(start)
	created := 0
	for range requests {
		w := <-results
		if w.Code == http.StatusCreated {
			created++
			continue
		}
		expectModelHTTP(t, w, http.StatusConflict, domain.CodeInvalidTransition)
	}
	var oneWinner bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*)=2 AND count(DISTINCT adapter)=2 AND count(DISTINCT provider_id)=1 AND bool_and(provider_id<>$2)
FROM model_bindings WHERE model_id=$1 AND status='active'`, model, second).Scan(&oneWinner); err != nil || !oneWinner || created != 1 {
		t.Fatalf("concurrent switch must have one winner with both routes: created=%d, winner=%t, error=%v", created, oneWinner, err)
	}

	// Existing data can have two routes on one adapter. Even with another
	// protocol available, concurrent revocations must keep one of these lines.
	var winningChat uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM model_bindings WHERE model_id=$1 AND adapter='openai_compatible' AND status='active'`, model).Scan(&winningChat); err != nil {
		t.Fatal(err)
	}
	var secondChat uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `UPDATE model_bindings SET status='active',updated_at=now()
WHERE model_id=$1 AND provider_id=$2 AND adapter='openai_compatible' RETURNING id`, model, second).Scan(&secondChat); err != nil {
		t.Fatal(err)
	}
	current = detail(secondKey)
	revisions, err := json.Marshal(current.Model.BindingRevisions)
	if err != nil {
		t.Fatal(err)
	}
	patch := fmt.Sprintf(`{"status":"inactive","expected_binding_revisions":%s}`, revisions)
	start = make(chan struct{})
	for _, binding := range []uuid.UUID{winningChat, secondChat} {
		go func() {
			<-start
			results <- writeProviderRoutingHTTP(f, token, http.MethodPatch, teacherBindingsPath+"/"+binding.String(), patch)
		}()
	}
	close(start)
	updated := 0
	for range 2 {
		w := <-results
		if w.Code == http.StatusOK {
			updated++
			continue
		}
		expectModelHTTP(t, w, http.StatusConflict, domain.CodeInvalidTransition)
	}
	var activeChat int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM model_bindings WHERE model_id=$1 AND adapter='openai_compatible' AND status='active'`, model).Scan(&activeChat); err != nil || activeChat != 1 || updated != 1 {
		t.Fatalf("one concurrent retirement must succeed and leave one route: active=%d, updated=%d, error=%v", activeChat, updated, err)
	}

	var responses uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM model_bindings WHERE model_id=$1 AND adapter='openai_responses' AND status='active'`, model).Scan(&responses); err != nil {
		t.Fatal(err)
	}
	linePath := teacherBindingsPath + "/" + responses.String()
	expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPatch, linePath,
		fmt.Sprintf(`{"priority":10,"expected_binding_revisions":%s}`, revisions)), http.StatusOK, "")

	// Older clients omit the revision map. Hold the row lock until both writes
	// have taken their server-side snapshot, then release both into contention.
	lock, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(f.ctx, `SELECT id FROM models WHERE id=$1 FOR UPDATE`, model); err != nil {
		t.Fatal(err)
	}
	f.trace.take()
	for _, patch := range []string{`{"priority":20}`, `{"priority":30}`} {
		go func() { results <- writeProviderRoutingHTTP(f, token, http.MethodPatch, linePath, patch) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	waiting := 0
	for waiting < 2 && time.Now().Before(deadline) {
		for _, statement := range f.trace.take() {
			if strings.Contains(statement, `FROM "models"`) && strings.Contains(statement, "FOR UPDATE") {
				waiting++
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if waiting != 2 {
		t.Fatalf("expected both legacy requests to try the model lock, got %d", waiting)
	}
	if err := lock.Commit(); err != nil {
		t.Fatal(err)
	}
	updated = 0
	for range 2 {
		w := <-results
		if w.Code == http.StatusOK {
			updated++
			continue
		}
		expectModelHTTP(t, w, http.StatusConflict, domain.CodeInvalidTransition)
	}
	if updated != 1 {
		t.Fatalf("legacy requests from the same state had %d successes", updated)
	}
}

func seedModelBillingAccount(t *testing.T, f *usageHTTPFixture, model uuid.UUID, legacyGrant bool) (project, key uuid.UUID, bearer, studentToken string) {
	t.Helper()
	student, studentToken := f.account(t, "student")
	org, project, key := uuid.New(), uuid.New(), uuid.New()
	bearer, prefix, hash, err := f.manager.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,$2,now(),now())`,
		org, "History school "+uuid.NewString())
	f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
VALUES($1,$2,'History project',100000,now(),now())`, project, org)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
VALUES(gen_random_uuid(),$1,$2,50000,now())`, project, student)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
VALUES($1,$2,$3,'History key','active',$4,$5,now(),now(),now())`, key, project, student, hash, prefix)
	if legacyGrant {
		f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, student)
		f.exec(t, `INSERT INTO api_key_models(id,api_key_id,model_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, key, model)
	} else {
		f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
			VALUES(gen_random_uuid(),$1,$2,$3,now())`, student, project, model)
	}
	return project, key, bearer, studentToken
}

func TestOrdinaryCatalogResetKeepsModelHistoryHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	teacher, token := f.account(t, "teacher")
	var snapshot atomic.Value
	snapshot.Store(`{"data":[{"id":"still-listed","supported_protocols":["openai_responses"]}]}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(snapshot.Load().(string)))
	}))
	defer upstream.Close()
	provider, credential := seedOrdinaryModelProvider(t, f, "Reset provider", upstream.URL, "old-upstream", "uncalled", "has-alternative", "still-listed")
	alternate, alternateKey := seedOrdinaryModelProvider(t, f, "Other provider", "https://other.example.test", "has-alternative")
	model, unused, shared, listed, orphan := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at) VALUES
($1,'historical-model','Original history name','active',1250,now(),now()),
($2,'uncalled','Granted without calls','active',1500,now(),now()),
($3,'has-alternative','Other route','active',1000,now(),now()),
($4,'still-listed','Still listed','active',1000,now(),now()),
($5,'standalone-draft','Unrelated draft','pending_configuration',NULL,now(),now())`, model, unused, shared, listed, orphan)
	binding, unusedBinding := uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at) VALUES
($1,$2,$6,$7,'old-upstream','openai_responses',now(),now()),
($3,$4,$6,NULL,'uncalled','openai_responses',now(),now()),
(gen_random_uuid(),$5,$6,$7,'has-alternative','openai_responses',now(),now()),
(gen_random_uuid(),$5,$8,$9,'has-alternative','openai_compatible',now(),now()),
(gen_random_uuid(),$10,$6,$7,'still-listed','openai_responses',now(),now())`,
		binding, model, unusedBinding, unused, shared, provider, credential, alternate, alternateKey, listed)
	project, key, gatewayKey, studentToken := seedModelBillingAccount(t, f, model, false)
	f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, key, unused)
	f.exec(t, `INSERT INTO model_multiplier_audits(id,model_id,actor_user_id,old_multiplier_milli,new_multiplier_milli,reason,created_at) VALUES
(gen_random_uuid(),$1,$3,1000,1250,'previous price',now()), (gen_random_uuid(),$2,$3,1000,1500,'previous price',now())`, model, unused, teacher)
	store := usage.NewStore(f.db)
	reserved, err := store.Reserve(f.ctx, key, model, "before-catalog-reset", "openai_responses", "/v1/responses", "", "", usage.CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	callRoute := usage.CallRoute{ProviderID: provider, BindingID: binding, CredentialID: credential, ProviderName: "Reset provider", UpstreamModelName: "old-upstream"}
	if err := store.Finalize(f.ctx, reserved, true, "succeeded", "", "", callRoute, usage.CallMetrics{}); err != nil {
		t.Fatal(err)
	}
	reset := func() *httptest.ResponseRecorder {
		return writeProviderRoutingHTTP(f, token, http.MethodPost, "/api/v1/teacher/providers/"+provider.String()+"/reset-catalog", "")
	}
	f.exec(t, `ALTER TABLE models ADD CONSTRAINT fixture_reject_history_retirement CHECK (model_id<>'historical-model' OR status='active')`)
	expectModelHTTP(t, reset(), http.StatusServiceUnavailable, domain.CodeDependencyUnavailable)
	var unchanged bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT
(SELECT status='active' FROM provider_model_catalog WHERE credential_id=$1 AND model_id='old-upstream') AND
(SELECT status='active' FROM model_bindings WHERE id=$2)`, credential, binding).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("failed reset must roll back the directory and bindings: %t, %v", unchanged, err)
	}
	f.exec(t, `ALTER TABLE models DROP CONSTRAINT fixture_reject_history_retirement`)
	expectModelHTTP(t, reset(), http.StatusOK, "")
	var preserved bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT
(SELECT status='inactive' AND credit_multiplier_milli=1250 FROM models WHERE id=$1) AND
(SELECT status='inactive' AND credit_multiplier_milli=1500 FROM models WHERE id=$2) AND
(SELECT status='active' FROM models WHERE id=$3) AND
(SELECT status='pending_configuration' AND credit_multiplier_milli IS NULL FROM models WHERE id=$4) AND
(SELECT status='pending_configuration' FROM models WHERE id=$5) AND
(SELECT count(*)=2 AND bool_and(status='inactive') FROM model_bindings WHERE id IN ($6,$7)) AND
(SELECT count(*)=2 FROM student_project_model_grants g JOIN api_keys k
 ON k.owner_user_id=g.student_id AND k.project_id=g.project_id WHERE k.id=$8 AND g.model_id IN ($1,$2)) AND
(SELECT count(*)=2 FROM model_multiplier_audits WHERE model_id IN ($1,$2)) AND
(SELECT binding_id=$6 AND credit_milli=1250 FROM gateway_calls WHERE id=$9)`,
		model, unused, shared, listed, orphan, binding, unusedBinding, key, reserved.CallID).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("reset changed historical identities or an unrelated route: preserved=%t, %v", preserved, err)
	}
	expectModelHTTP(t, writeProviderRoutingHTTP(f, gatewayKey, http.MethodPost, "/v1/responses", `{"model":"historical-model","input":"fixture"}`),
		http.StatusServiceUnavailable, "model_unavailable")
	models := readUsageHTTPData[[]controlplane.ModelView](t, f.get(teacherModelsPath, token))
	if slices.ContainsFunc(models, func(row controlplane.ModelView) bool {
		return row.ModelID == "historical-model"
	}) {
		t.Fatalf("default teacher list included the retired model: %+v", models)
	}
	detail := readUsageHTTPData[teacherModelHTTPDetail](t, f.get(teacherModelsPath+"/detail?model_id=historical-model", token))
	if detail.Model.SchoolModelID != model || detail.Model.Status != "inactive" ||
		detail.Model.CreditMultiplier == nil || *detail.Model.CreditMultiplier != "1.25" {
		t.Fatalf("retired configuration must remain readable by model ID: %+v", detail.Model)
	}
	teacherUsage := readUsageHTTPData[usage.ProjectUsage](t, f.get("/api/v1/teacher/projects/"+project.String()+"/usage", token))
	studentUsage := readUsageHTTPData[usage.StudentUsage](t, f.get("/api/v1/student/usage", studentToken))
	if len(teacherUsage.Models) != 1 || teacherUsage.Models[0].ID != "historical-model" || teacherUsage.Models[0].Credits != "1.250" ||
		len(studentUsage.Models) != 1 || studentUsage.Models[0].ID != "historical-model" || studentUsage.Models[0].Credits != "1.250" {
		t.Fatalf("model breakdown or student ledger lost the charge: %+v / %+v", teacherUsage.Models, studentUsage.Models)
	}

	snapshot.Store(`{"success":false,"data":[{"id":"erroneous-model"}]}`)
	expectModelHTTP(t, reset(), http.StatusServiceUnavailable, domain.CodeDependencyUnavailable)
	if err := f.db.QueryRowContext(f.ctx, `SELECT status='active' FROM provider_model_catalog WHERE credential_id=$1 AND model_id='still-listed'`, credential).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("an upstream error erased a valid catalog snapshot: %t, %v", unchanged, err)
	}
	snapshot.Store(`{"data":[]}`)
	expectModelHTTP(t, reset(), http.StatusOK, "")
	expectModelHTTP(t, reset(), http.StatusOK, "")
	if err := f.db.QueryRowContext(f.ctx, `SELECT status='inactive' FROM models WHERE id=$1`, listed).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("complete empty catalog failed to retire its last model: %t, %v", preserved, err)
	}
}

func TestTeacherModelMultiplierHTTPPostgres(t *testing.T) {
	legacy := uuid.New()
	legacySubcent, legacyExtraPrecision := uuid.New(), uuid.New()
	var key uuid.UUID
	var gatewayKey, studentToken string
	var seeded bool
	f := newUsageHTTPFixture(t, func(f *usageHTTPFixture, migration string) {
		if migration != "0087_positive_published_model_multiplier.sql" {
			return
		}
		seeded = true
		actor, _ := f.account(t, "teacher")
		f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,'legacy-zero','Legacy zero','active',0,now(),now()),
($2,'legacy-subcent','Legacy subcent','active',1,now(),now()),
($3,'legacy-extra-precision','Legacy extra precision','active',1251,now(),now())`,
			legacy, legacySubcent, legacyExtraPrecision)
		project, oldKey, bearer, session := seedModelBillingAccount(t, f, legacy, true)
		key, gatewayKey, studentToken = oldKey, bearer, session
		f.exec(t, `INSERT INTO model_multiplier_audits(id,model_id,actor_user_id,old_multiplier_milli,new_multiplier_milli,reason,created_at)
VALUES(gen_random_uuid(),$1,$2,1000,0,'historical free price',now())`, legacy, actor)
		f.exec(t, `INSERT INTO monthly_usage_cube(id,month,organization_id,project_id,user_id,api_key_id,model_id,
organization_name,project_name,user_name,api_key_name,model_name,zero_cost_count,created_at,updated_at)
SELECT gen_random_uuid(),$1,p.organization_id,p.id,k.owner_user_id,k.id,$4,'School','Project','Student','Key','Legacy zero',1,now(),now()
FROM projects p JOIN api_keys k ON k.project_id=p.id WHERE p.id=$2 AND k.id=$3`, usage.Month(time.Now()), project, key, legacy)
	})
	if !seeded {
		t.Fatal("legacy rows must be inserted before the positive multiplier migration")
	}
	var legacyInvalidInactive bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*)=2 AND bool_and(status='inactive')
FROM models WHERE id IN ($1,$2) AND credit_multiplier_milli IN (1,1251)`, legacySubcent, legacyExtraPrecision).Scan(&legacyInvalidInactive); err != nil || !legacyInvalidInactive {
		t.Fatalf("migration did not deactivate old sub-cent or excess-precision prices: %t, %v", legacyInvalidInactive, err)
	}
	_, token := f.account(t, "teacher")
	provider, credential := seedOrdinaryModelProvider(t, f, "Multiplier provider", "https://multiplier.example.test", "legacy-zero")
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,'legacy-zero','openai_responses',now(),now())`, legacy, provider, credential)
	detail := func() controlplane.ModelView {
		return readUsageHTTPData[teacherModelHTTPDetail](t, f.get(teacherModelsPath+"/detail?model_id=legacy-zero", token)).Model
	}
	if model := detail(); model.Status != "inactive" || model.CreditMultiplier == nil || *model.CreditMultiplier != "0.00" {
		t.Fatalf("legacy price was replaced or still published: %+v", model)
	}
	view := readUsageHTTPData[usage.StudentUsage](t, f.get("/api/v1/student/usage", studentToken))
	if len(view.Models) != 1 || view.Models[0].ID != "legacy-zero" || view.Models[0].Calls != 1 || view.Models[0].Credits != "0.000" {
		t.Fatalf("zero-cost history changed on upgrade: %+v", view.Models)
	}
	expectModelHTTP(t, writeProviderRoutingHTTP(f, gatewayKey, http.MethodPost, "/v1/responses", `{"model":"legacy-zero","input":"fixture"}`),
		http.StatusBadRequest, "model_not_allowed")
	patchPath := teacherModelsPath + "/configuration"
	for _, invalid := range []string{"0", "0.00", "-1", "0.001", "0.004", "1.251", ""} {
		payload := fmt.Sprintf(`{"model_id":"attempted-create","display_name":"Invalid rate","credit_multiplier":%q}`, invalid)
		expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPost, teacherModelsPath, payload), http.StatusBadRequest, domain.CodeValidation)
		payload = fmt.Sprintf(`{"model_id":"legacy-zero","credit_multiplier":%q}`, invalid)
		expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPatch, patchPath, payload), http.StatusBadRequest, domain.CodeValidation)
	}
	expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPost, teacherModelsPath,
		`{"model_id":"positive-draft","display_name":"Positive rate","credit_multiplier":"0.01"}`), http.StatusCreated, "")
	expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPatch, patchPath, `{"model_id":"legacy-zero","status":"active"}`),
		http.StatusConflict, domain.CodeModelNotReady)
	_, err := f.db.ExecContext(f.ctx, "UPDATE models SET status='active' WHERE id=$1", legacy)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "active_model_requires_credit_multiplier" {
		t.Fatalf("database did not reject legacy zero activation: %v", err)
	}
	expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPatch, patchPath, `{"model_id":"legacy-zero","status":"active","credit_multiplier":"0.01"}`),
		http.StatusOK, "")
	expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPatch, patchPath, `{"model_id":"legacy-zero","credit_multiplier":"0.00"}`),
		http.StatusBadRequest, domain.CodeValidation)
	expectModelHTTP(t, writeProviderRoutingHTTP(f, gatewayKey, http.MethodPost, "/v1/responses", `{"model":"legacy-zero","input":"fixture"}`),
		http.StatusBadRequest, "model_not_allowed")
	var grantPath string
	if err := f.db.QueryRowContext(f.ctx, `SELECT '/api/v1/teacher/projects/' || project_id::text || '/members/' ||
		owner_user_id::text || '/model-grants/' || $2::uuid::text || '/grant' FROM api_keys WHERE id=$1`,
		key, legacy).Scan(&grantPath); err != nil {
		t.Fatal(err)
	}
	expectModelHTTP(t, writeProviderRoutingHTTP(f, token, http.MethodPost, grantPath, `{"comment":"fixture teacher fallback"}`),
		http.StatusNoContent, "")
	store := usage.NewStore(f.db)
	reserved, err := store.Reserve(f.ctx, key, legacy, "normal-after-price-fix", "openai_responses", "/v1/responses", "", "", usage.CallCorrelation{})
	if err != nil || reserved.MultiplierMilli != 10 {
		t.Fatalf("reactivated model must reserve 0.01 credits: %v, multiplier=%d", err, reserved.MultiplierMilli)
	}
	reserved.MultiplierMilli = 0 // Simulate a reservation from before the upgrade.
	if _, err := store.StartAttempt(f.ctx, reserved, usage.CallRoute{}, 0); domain.ErrorCode(err) != domain.CodeModelNotReady {
		t.Fatalf("zero-rate legacy reservation reached the attempt writer: %v", err)
	}
	var audits int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM model_multiplier_audits WHERE model_id=$1`, legacy).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("historical audit or the price correction was lost: %d, %v", audits, err)
	}
}

func TestTeacherModelEnableValidatesStoredMultiplierHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, token := f.account(t, "teacher")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_price_fixture","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	useLocalGatewayTransport(t, f.gateway, upstream.Client())
	provider, credential := seedOrdinaryModelProvider(t, f, "Stored multiplier provider", upstream.URL,
		"stored-subcent", "stored-extra-precision", "stored-minimum", "stored-two-decimal")

	type enableCase struct {
		name, upstream, value, message string
		milli                          int64
		wantStatus                     int
		wantCode                       string
	}
	cases := []enableCase{
		{name: "stored-subcent", upstream: "stored-subcent", value: "0.001", milli: 1,
			wantStatus: http.StatusConflict, wantCode: domain.CodeModelNotReady, message: "倍率 0.001 低于 0.01，请先修正"},
		{name: "stored-extra-precision", upstream: "stored-extra-precision", value: "1.251", milli: 1251,
			wantStatus: http.StatusConflict, wantCode: domain.CodeModelNotReady, message: "倍率 1.251 超过两位小数，请先修正"},
		{name: "stored-minimum", upstream: "stored-minimum", value: "0.01", milli: 10,
			wantStatus: http.StatusOK},
		{name: "stored-two-decimal", upstream: "stored-two-decimal", value: "1.25", milli: 1250,
			wantStatus: http.StatusOK},
	}
	type enabledFixture struct {
		model, key uuid.UUID
		bearer     string
	}
	accounts := make(map[string]enabledFixture)
	enabled := make(map[string]enabledFixture)
	patchPath := teacherModelsPath + "/configuration"
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			model := uuid.New()
			f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2::citext,$2::text,'inactive',$3,now(),now())`, model, test.name, test.milli)
			f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,$4,'openai_responses',now(),now())`, model, provider, credential, test.upstream)
			_, key, bearer, _ := seedModelBillingAccount(t, f, model, false)
			var keyStatus, ownerStatus, profileStatus string
			var storedHash []byte
			if err := f.db.QueryRowContext(f.ctx, `SELECT k.status,u.status,sp.status,k.key_hash
FROM api_keys k JOIN users u ON u.id=k.owner_user_id JOIN student_profiles sp ON sp.user_id=u.id
WHERE k.id=$1`, key).Scan(&keyStatus, &ownerStatus, &profileStatus, &storedHash); err != nil {
				t.Fatal(err)
			}
			if keyStatus != "active" || ownerStatus != "active" || profileStatus != "active" || !bytes.Equal(storedHash, f.manager.HashAPIKey(bearer)) {
				t.Fatalf("key fixture cannot authenticate: key=%s owner=%s profile=%s hash=%t", keyStatus, ownerStatus, profileStatus, bytes.Equal(storedHash, f.manager.HashAPIKey(bearer)))
			}
			accounts[test.name] = enabledFixture{model: model, key: key, bearer: bearer}
			response := writeProviderRoutingHTTP(f, token, http.MethodPatch, patchPath,
				fmt.Sprintf(`{"model_id":%q,"status":"active"}`, test.name))
			expectModelHTTP(t, response, test.wantStatus, test.wantCode)
			var status string
			var stored int64
			if err := f.db.QueryRowContext(f.ctx, `SELECT status,credit_multiplier_milli FROM models WHERE id=$1`, model).Scan(&status, &stored); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: HTTP %d, database status=%s, multiplier_milli=%d", test.value, response.Code, status, stored)
			if test.wantStatus != http.StatusOK {
				if !strings.Contains(response.Body.String(), test.message) || status != "inactive" || stored != test.milli {
					t.Fatalf("invalid stored multiplier was published: status=%s stored=%d body=%s", status, stored, response.Body)
				}
				_, dbErr := f.db.ExecContext(f.ctx, `UPDATE models SET status='active' WHERE id=$1`, model)
				var pgErr *pgconn.PgError
				if !errors.As(dbErr, &pgErr) || pgErr.ConstraintName != "active_model_requires_credit_multiplier" {
					t.Fatalf("database accepted invalid active multiplier %s: %v", test.value, dbErr)
				}
				return
			}
			if status != "active" || stored != test.milli {
				t.Fatalf("valid stored multiplier changed during enable: status=%s stored=%d", status, stored)
			}
			enabled[test.name] = accounts[test.name]
		})
	}

	call := func(test enableCase) {
		t.Helper()
		fixture := enabled[test.name]
		response := writeProviderRoutingHTTP(f, fixture.bearer, http.MethodPost, "/v1/responses",
			fmt.Sprintf(`{"model":%q,"input":"price fixture"}`, test.name))
		if response.Code != http.StatusOK {
			t.Fatalf("gateway call with %s multiplier: %d %s", test.value, response.Code, response.Body)
		}
		var multiplier, credit int64
		var billingState string
		if err := f.db.QueryRowContext(f.ctx, `SELECT multiplier_milli,credit_milli,billing_state
FROM gateway_calls WHERE api_key_id=$1 AND model_id=$2 ORDER BY created_at DESC,id DESC LIMIT 1`, fixture.key, fixture.model).
			Scan(&multiplier, &credit, &billingState); err != nil {
			t.Fatal(err)
		}
		if multiplier != test.milli || credit != test.milli || billingState != "charged" {
			t.Fatalf("call with %s was not charged at the enabled rate: multiplier=%d credit=%d state=%s",
				test.value, multiplier, credit, billingState)
		}
		t.Logf("%s: real gateway call HTTP %d, multiplier_milli=%d, credit_milli=%d, billing_state=%s",
			test.value, response.Code, multiplier, credit, billingState)
	}
	call(cases[2])
	call(cases[3])

	for _, test := range cases[:2] {
		t.Run("fix "+test.name, func(t *testing.T) {
			corrected := "0.01"
			milli := int64(10)
			if test.value == "1.251" {
				corrected, milli = "1.25", 1250
			}
			response := writeProviderRoutingHTTP(f, token, http.MethodPatch, patchPath,
				fmt.Sprintf(`{"model_id":%q,"status":"active","credit_multiplier":%q}`, test.name, corrected))
			expectModelHTTP(t, response, http.StatusOK, "")
			enabled[test.name] = accounts[test.name]
			call(enableCase{name: test.name, value: corrected, milli: milli})
		})
	}
}
