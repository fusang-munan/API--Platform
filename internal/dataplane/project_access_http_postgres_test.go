package dataplane_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	httpapi "github.com/starprince1234/Nebula-api/internal/api/http"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func TestProjectAccessReviewHTTPPostgres(t *testing.T) {
	f := newLifecycleFixture(t)
	teacher, secondMentor, outsideMentor, otherOrg := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Teacher','project-teacher@example.test','fixture','teacher',now(),now()),
		($2,'Second mentor','project-second@example.test','fixture','student',now(),now()),
		($3,'Outside mentor','project-outside@example.test','fixture','student',now(),now())`, teacher, secondMentor, outsideMentor)
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) SELECT gen_random_uuid(),id,now(),now() FROM users WHERE id IN ($1,$2,$3)`,
		secondMentor, f.student, outsideMentor)
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Second organization',now(),now())`, otherOrg)
	otherProject := f.addProject(t, "Other fixture", f.student)
	f.exec(t, `UPDATE projects SET organization_id=$2,name='Course' WHERE id=$1`, otherProject, otherOrg)
	outsideProject := f.addProject(t, "Outside", f.student)
	f.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND user_id=$2`, outsideProject, f.student)

	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"fixture","choices":[{"message":{"role":"assistant","content":"fixture"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	modelID, _, _, _ := f.addGatewayModel(t, upstream.URL, "openai_compatible")
	dataplane.SetGatewayFixtureHTTP(f.gateway, upstream)
	handler := httpapi.NewServer(f.service, f.manager, nil, f.gateway, httpapi.HealthDependencies{}, httpapi.Config{}).Handler()
	token := func(id uuid.UUID, role string) string {
		t.Helper()
		value, _, err := f.manager.IssueAccessToken(id, role)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	studentToken, selfMentor := token(f.student, "student"), token(f.student, "mentor")
	teacherToken, firstToken, secondToken := token(teacher, "teacher"), token(f.mentor, "mentor"), token(secondMentor, "mentor")
	outsideToken := token(outsideMentor, "mentor")
	respond := func(method, path, credential, body string) *httptest.ResponseRecorder {
		return serveLifecycleRequest(f.ctx, handler, method, "/api/v1"+path, credential, body)
	}
	call := func(method, path, credential, body string, want int) string {
		t.Helper()
		got := respond(method, path, credential, body)
		if got.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, got.Code, want, got.Body.String())
		}
		return got.Body.String()
	}
	teacherProject := func(id uuid.UUID) string { return "/teacher/projects/" + id.String() }
	call("POST", teacherProject(f.project)+"/mentors/"+secondMentor.String(), teacherToken, "", 204)
	call("POST", teacherProject(f.project)+"/mentors/"+f.student.String(), teacherToken, "", 204)
	call("POST", teacherProject(outsideProject)+"/mentors/"+outsideMentor.String(), teacherToken, "", 204)
	projectsPath := "/student/organizations/" + f.org.String() + "/projects"
	projectResponse := call("GET", projectsPath, studentToken, "", 200)
	if !strings.Contains(projectResponse, `"can_apply":true`) || !strings.Contains(projectResponse, secondMentor.String()) ||
		strings.Contains(projectResponse, "project-second@example.test") || strings.Contains(projectResponse, f.student.String()) {
		t.Fatalf("student mentor selector leaked or omitted data: %s", projectResponse)
	}
	var choices struct {
		Data []controlplane.StudentProjectView
	}
	if err := json.Unmarshal([]byte(call("GET", projectsPath+"?purpose=model", studentToken, "", 200)), &choices); err != nil {
		t.Fatal(err)
	}
	var selfCandidate, mainCandidate, outsideBlocked bool
	for _, project := range choices.Data {
		if project.ID == f.project.String() {
			mainCandidate = project.CanApply
			for _, mentor := range project.Mentors {
				selfCandidate = selfCandidate || (mentor.ID == f.student && mentor.IsSelf)
				if mentor.ID == outsideMentor {
					t.Fatal("model candidate from another project")
				}
			}
		}
		if project.ID == outsideProject.String() {
			outsideBlocked = !project.CanApply && project.ApplyBlockedReason == "STUDENT_PROJECT_ACCESS_INACTIVE"
		}
	}
	if !mainCandidate || !selfCandidate || !outsideBlocked {
		t.Fatalf("wrong eligibility for model application projects: %+v", choices.Data)
	}

	appBody := func(project, mentor uuid.UUID) string {
		return fmt.Sprintf(`{"project_id":%q,"mentor_id":%q,"school_model_id":%q,"note":"fixture"}`, project.String(), mentor.String(), modelID.String())
	}
	keyBody := func(org, project uuid.UUID, name string) string {
		return fmt.Sprintf(`{"organization_id":%q,"project_id":%q,"name":%q}`, org.String(), project.String(), name)
	}
	const apps, keys = "/student/model-applications", "/student/api-keys"
	call("POST", apps, studentToken, appBody(otherProject, f.mentor), 409)
	call("POST", teacherProject(otherProject)+"/mentors/"+f.student.String(), teacherToken, "", 204)
	call("POST", apps, studentToken, appBody(otherProject, f.mentor), 404)
	call("POST", keys, studentToken, keyBody(otherOrg, otherProject, "No independent mentor"), 409)
	call("POST", keys, studentToken, keyBody(otherOrg, f.project, "Wrong organization"), 404)
	call("POST", apps, studentToken, appBody(f.project, uuid.New()), 404)
	call("POST", apps, studentToken, appBody(f.project, outsideMentor), 404)
	if body := call("POST", apps, studentToken, appBody(outsideProject, outsideMentor), 409); !strings.Contains(body, `"reason":"STUDENT_PROJECT_ACCESS_INACTIVE"`) {
		t.Fatalf("cross-project submission must identify the missing membership: %s", body)
	}
	f.assertBool(t, `SELECT count(*)=2 FROM project_access_audits WHERE project_id=$1 AND action='submission_blocked'
		AND reason='PROJECT_HAS_NO_MENTOR' AND actor_user_id=$2 AND subject_id IS NULL`, otherProject, f.student)
	var app struct {
		Data controlplane.ModelApplicationView
	}
	result := call("POST", apps, studentToken, appBody(f.project, f.student), 201)
	if err := json.Unmarshal([]byte(result), &app); err != nil || app.Data.Mentor.ID != f.student || !app.Data.Mentor.IsSelf ||
		app.Data.Type != "model" || app.Data.Status != "pending_mentor" || app.Data.SchoolModelID != modelID {
		t.Fatalf("invalid model application: %s (%v)", result, err)
	}
	appID := app.Data.ID.String()
	review := "/mentor/model-reviews/" + appID
	fallback := "/teacher/model-reviews/" + appID
	reassign := func(mentor uuid.UUID) string {
		return fmt.Sprintf(`{"mentor_id":%q,"comment":"fixture reassignment"}`, mentor.String())
	}
	call("POST", review+"/approve", studentToken, "", 403)
	call("POST", review+"/reassign", outsideToken, reassign(outsideMentor), 404)
	call("POST", review+"/reassign", selfMentor, reassign(outsideMentor), 404)
	call("POST", review+"/reassign", selfMentor, reassign(f.mentor), 204)
	call("POST", apps, studentToken, appBody(f.project, f.mentor), 409)
	call("GET", review, secondToken, "", 404)
	call("POST", review+"/approve", secondToken, "", 404)
	call("POST", review+"/approve", outsideToken, "", 404)
	call("POST", review+"/approve", selfMentor, "", 404)
	call("POST", review+"/reassign", secondToken, reassign(secondMentor), 404)
	f.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND user_id=$2`, f.project, f.student)
	if body := call("GET", review, firstToken, "", 200); !strings.Contains(body, `"approval_blocked_reason":"STUDENT_PROJECT_ACCESS_INACTIVE"`) {
		t.Fatalf("model review should explain why approval is blocked: %s", body)
	}
	call("POST", review+"/approve", firstToken, "", 409)
	call("POST", fallback+"/approve", teacherToken, `{"comment":"not yet a fallback"}`, 409)
	secondGrantPath := "/mentor/projects/" + f.project.String() + "/members/" + f.student.String() + "/model-grants/" + modelID.String()

	var key struct{ Data controlplane.APIKeyView }
	result = call("POST", keys, studentToken, keyBody(f.org, f.project, "Student project key"), 201)
	if err := json.Unmarshal([]byte(result), &key); err != nil || key.Data.APIKey != nil || key.Data.Type != "key" {
		t.Fatalf("invalid key application: %s (%v)", result, err)
	}
	keyID := key.Data.ID
	mentorKey := "/mentor/api-key-reviews/" + keyID
	teacherKey := "/teacher/api-key-reviews/" + keyID
	call("POST", mentorKey+"/approve", selfMentor, `{"monthly_credits":"2"}`, 403)
	call("POST", teacherKey+"/reassign", teacherToken, reassign(f.student), 403)
	call("POST", fallback+"/reassign", teacherToken, reassign(outsideMentor), 404)
	call("POST", teacherKey+"/reassign", teacherToken, reassign(secondMentor), 204)
	call("POST", mentorKey+"/approve", firstToken, `{"monthly_credits":"2"}`, 404)
	call("POST", mentorKey+"/approve", secondToken, `{"monthly_credits":"2"}`, 204)
	call("POST", secondGrantPath+"/grant", secondToken, "", 409)

	call("DELETE", teacherProject(f.project)+"/mentors/"+f.mentor.String(), teacherToken, "", 204)
	if result := call("GET", fallback, teacherToken, "", 200); !strings.Contains(result, `"needs_reassignment":true`) {
		t.Fatalf("removed mentor was not marked for reassignment: %s", result)
	}
	call("POST", review+"/approve", firstToken, "", 404)
	call("POST", fallback+"/reassign", teacherToken, reassign(secondMentor), 204)
	var takeover struct {
		Data controlplane.ModelApplicationView
	}
	if err := json.Unmarshal([]byte(call("GET", review, selfMentor, "", 200)), &takeover); err != nil {
		t.Fatal(err)
	}
	if strings.Join(takeover.Data.AllowedActions, ",") != "reassign" || takeover.Data.ReassignmentMentors == nil {
		t.Fatalf("self takeover has incorrect candidates or actions: %+v", takeover.Data)
	}
	var mayTakeOver bool
	for _, candidate := range *takeover.Data.ReassignmentMentors {
		mayTakeOver = mayTakeOver || candidate.ID == f.student
		if candidate.ID == outsideMentor {
			t.Fatal("model takeover exposed an outside mentor")
		}
	}
	if !mayTakeOver {
		t.Fatal("model takeover omitted the applicant's qualified mentor identity")
	}
	call("POST", review+"/reassign", selfMentor, reassign(f.student), 204)
	call("POST", review+"/approve", secondToken, "", 404)
	call("DELETE", teacherProject(f.project)+"/mentors/"+f.student.String(), teacherToken, "", 204)
	call("POST", review+"/approve", selfMentor, "", 404)
	call("POST", teacherProject(f.project)+"/mentors/"+f.student.String(), teacherToken, "", 204)
	call("POST", review+"/approve", selfMentor, "", 204)
	result = call("GET", apps+"/"+appID, studentToken, "", 200)
	if err := json.Unmarshal([]byte(result), &app); err != nil || app.Data.Status != "approved" ||
		app.Data.ReviewedRole == nil || *app.Data.ReviewedRole != "mentor" || app.Data.ReviewedBy.UUID != f.student {
		t.Fatalf("self review lost the decision identity: %s (%v)", result, err)
	}
	f.assertBool(t, `SELECT count(*)=4 FROM project_access_audits WHERE subject_id=$1 AND student_id=$2 AND actor_user_id=$2
		AND ((action='submitted' AND actor_role='student') OR (action IN ('approved','reassigned') AND actor_role='mentor'))`,
		app.Data.ID, f.student)
	grantsPath := strings.TrimSuffix(secondGrantPath, "/"+modelID.String())
	call("GET", grantsPath, selfMentor, "", 200)
	call("GET", grantsPath, outsideToken, "", 404)
	call("POST", secondGrantPath+"/revoke", selfMentor, `{"comment":"self revoke"}`, 403)
	f.assertBool(t, `SELECT EXISTS(SELECT 1 FROM active_student_project_model_grants
		WHERE student_id=$1 AND project_id=$2 AND model_id=$3) AND NOT EXISTS(
		SELECT 1 FROM api_keys WHERE owner_user_id=$1 AND project_id=$2 AND status='active')`, f.student, f.project, modelID)

	claim := func(id string) string {
		t.Helper()
		body := call("POST", keys+"/"+id+"/claim", studentToken, "", 200)
		var row struct{ Data controlplane.ClaimView }
		if err := json.Unmarshal([]byte(body), &row); err != nil || row.Data.APIKey == "" {
			t.Fatal("missing claimed Key")
		}
		return row.Data.APIKey
	}
	secret := claim(keyID)
	f.exec(t, `UPDATE users SET role='mentor' WHERE id=$1`, f.student)
	var usage struct {
		Data struct {
			Members []struct {
				UserID        string `json:"user_id"`
				IsStudent     bool   `json:"is_student"`
				StudentStatus string `json:"student_status"`
			}
		}
	}
	result = call("GET", "/mentor/projects/"+f.project.String()+"/usage", selfMentor, "", 200)
	if err := json.Unmarshal([]byte(result), &usage); err != nil {
		t.Fatal(err)
	}
	var activeDualMember bool
	for _, member := range usage.Data.Members {
		if member.UserID == f.student.String() {
			activeDualMember = member.IsStudent && member.StudentStatus == "active"
		}
	}
	if !activeDualMember {
		t.Fatalf("the student's base mentor role hid the member row: %s", result)
	}
	for _, item := range []struct{ path, token string }{{keys + "/" + keyID + "/review", studentToken}, {teacherKey, teacherToken}} {
		data := call("GET", item.path, item.token, "", 200)
		if strings.Contains(data, secret) || strings.Contains(data, `"api_key":`) {
			t.Fatal("review disclosed a student Key")
		}
	}
	if !strings.Contains(call("GET", keys+"/"+keyID, studentToken, "", 200), secret) {
		t.Fatal("student could not read their own active credential")
	}
	memberQuota := func(role, actor, from, to string, status int) {
		t.Helper()
		path := fmt.Sprintf("/%s/projects/%s/members/%s/monthly-credit-quota", role, f.project, f.student)
		body := fmt.Sprintf(`{"month":%q,"expected_monthly_credits":%q,"monthly_credits":%q}`,
			time.Now().In(time.FixedZone("CST", 8*60*60)).Format("2006-01"), from, to)
		call("PATCH", path, actor, body, status)
	}
	memberQuota("teacher", teacherToken, "2", "0", 204)
	memberQuota("mentor", secondToken, "0", "1", 409)
	memberQuota("teacher", teacherToken, "0", "8", 204)
	memberQuota("mentor", secondToken, "0", "4", 204)
	memberQuota("mentor", secondToken, "4", "6", 204)
	memberQuota("mentor", secondToken, "6", "9", 409)
	memberQuota("mentor", selfMentor, "6", "7", 403)
	memberQuota("mentor", outsideToken, "6", "7", 404)
	f.assertBool(t, `SELECT monthly_credit_quota_milli=6000 AND teacher_quota_ceiling_milli=8000
		FROM project_members WHERE project_id=$1 AND user_id=$2`, f.project, f.student)

	legacy := f.addKey(t, otherProject, f.student, "Historic teacher review", domain.KeyPendingTeacher, "")
	call("POST", "/teacher/api-key-reviews/"+legacy.String()+"/approve", teacherToken, `{"comment":"No independent mentor","monthly_credits":"0"}`, 204)
	otherSecret := claim(legacy.String())
	// Only this schema permits a second current Key in the same project so
	// inheritance can be verified independently of the live-slot policy.
	f.exec(t, `DROP INDEX api_keys_owner_project_live, api_key_owner_user_id_project_id`)
	const sibling = "fixture-second-key-same-project"
	f.addKey(t, f.project, f.student, "Same project sibling", domain.KeyActive, sibling)
	for _, gatewayKey := range []string{secret, sibling} {
		for _, path := range []string{"/v1/models", "/v1/codex/model_catalog"} {
			rec := serveLifecycleRequest(f.ctx, handler, "GET", path, gatewayKey, "")
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "connection-model") {
				t.Fatalf("model grant did not apply to all project Keys: %d %s", rec.Code, rec.Body.String())
			}
		}
	}
	generate := func(credential string, status int) {
		t.Helper()
		got := serveLifecycleRequest(f.ctx, handler, "POST", "/v1/chat/completions", credential,
			`{"model":"connection-model","messages":[{"role":"user","content":"fixture"}]}`)
		if got.Code != status {
			t.Fatalf("gateway status %d, want %d: %s", got.Code, status, got.Body.String())
		}
	}
	generate(secret, 200)
	generate(sibling, 200)
	generate(otherSecret, 400)
	if hits.Load() != 2 {
		t.Fatal("cross-project request reached the mock upstream")
	}

	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, otherOrg, f.mentor)
	result = call("POST", apps, studentToken, appBody(otherProject, f.mentor), 201)
	if err := json.Unmarshal([]byte(result), &app); err != nil {
		t.Fatal(err)
	}
	call("DELETE", teacherProject(otherProject)+"/mentors/"+f.mentor.String(), teacherToken, "", 204)
	otherReview := "/teacher/model-reviews/" + app.Data.ID.String()
	call("POST", otherReview+"/approve", teacherToken, `{"comment":"Self mentor is still eligible"}`, 409)
	call("POST", otherReview+"/reassign", teacherToken, reassign(f.student), 204)
	call("DELETE", teacherProject(otherProject)+"/mentors/"+f.student.String(), teacherToken, "", 204)
	call("POST", otherReview+"/approve", teacherToken, `{"comment":"No project mentor"}`, 204)
	data := call("GET", "/student/model-catalog?q=connection-model", studentToken, "", 200)
	var catalog struct {
		Data controlplane.StudentCatalogPage
	}
	if err := json.Unmarshal([]byte(data), &catalog); err != nil || len(catalog.Data.Items) != 1 ||
		catalog.Data.Items[0].AllowedProjects == nil || len(*catalog.Data.Items[0].AllowedProjects) != 2 {
		t.Fatalf("same-name projects were not independently projected: %s (%v)", data, err)
	}
	generate(otherSecret, 429)
	call("POST", secondGrantPath+"/revoke", secondToken, `{"comment":"fixture revocation"}`, 204)
	generate(secret, 400)
	generate(sibling, 400)
	if hits.Load() != 2 {
		t.Fatal("revoked grants reached the mock upstream")
	}
	audits := call("GET", teacherProject(f.project)+"/access-audits", teacherToken, "", 200)
	for _, action := range []string{"reassigned", "mentor_approved", "approved", "revoked"} {
		if !strings.Contains(audits, `"action":"`+action+`"`) {
			t.Fatalf("missing %q audit: %s", action, audits)
		}
	}
	if !strings.Contains(audits, `"actor_role":"student"`) || !strings.Contains(audits, `"actor_role":"mentor"`) {
		t.Fatalf("audit API did not expose recorded identities: %s", audits)
	}

	result = call("POST", apps, studentToken, appBody(f.project, secondMentor), 201)
	if err := json.Unmarshal([]byte(result), &app); err != nil {
		t.Fatal(err)
	}
	competingID := app.Data.ID.String()
	results := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		results <- respond("POST", apps+"/"+competingID+"/withdraw", studentToken, `{"comment":"fixture cancellation"}`)
	}()
	go func() {
		results <- respond("POST", "/mentor/model-reviews/"+competingID+"/approve", secondToken, "")
	}()
	first, second := <-results, <-results
	if first.Code == 409 {
		first, second = second, first
	}
	if first.Code != 204 || second.Code != 409 {
		t.Fatalf("competing requests produced %d %s and %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	f.assertBool(t, `SELECT (status='approved')=EXISTS(SELECT 1 FROM active_student_project_model_grants g
		WHERE g.student_id=a.student_id AND g.project_id=a.project_id AND g.model_id=a.model_id)
		AND (SELECT count(*) FROM project_access_audits WHERE subject_id=a.id AND action IN ('approved','withdrawn'))=1
		FROM student_model_applications a WHERE a.id=$1`, app.Data.ID)
}
