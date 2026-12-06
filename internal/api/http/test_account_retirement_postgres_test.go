package httpapi

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
)

func TestRetiredTestAccountAuthAndReviewHandoffHTTPPostgres(t *testing.T) {
	f := newAuthHTTPFixture(t)
	h := f.handler
	retired, email := f.student(t)
	teacherID, teacher := f.account(t, "teacher")
	studentID, student := f.account(t, "student")
	replacement, _ := f.account(t, "student")
	org, project, availableProject, model := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	retiredKey, studentKey, retiredApplication, studentApplication := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES
		(gen_random_uuid(),$1,now(),now()),(gen_random_uuid(),$2,now(),now())`, retired, replacement)
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Org',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES($1,$3,'Handoff',now(),now()),($2,$3,'Available',now(),now())`, project, availableProject, org)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, retired)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, replacement)
	f.exec(t, `INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, project, retired)
	f.exec(t, `INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, availableProject, replacement)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, project, studentID)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, availableProject, studentID)
	f.exec(t, `INSERT INTO mentor_project_applications(id,project_id,mentor_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, project, retired)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,review_mentor_id,name,status,created_at,updated_at)
		VALUES($1,$3,$4,NULL,'Test Key','pending_mentor',now(),now()),
		      ($2,$3,$5,$4,'Student Key','pending_teacher',now(),now())`, retiredKey, studentKey, project, retired, studentID)
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'handoff-model','Handoff Model','active',1000,now(),now())`, model)
	f.exec(t, `INSERT INTO student_model_applications(id,student_id,project_id,model_id,mentor_id,status,created_at,updated_at)
		VALUES($1,$5,$3,$4,$7,'pending_mentor',now(),now()),($2,$6,$3,$4,$5,'pending_mentor',now(),now())`,
		retiredApplication, studentApplication, project, model, retired, studentID, replacement)

	request := func(method, path, token string, body any) *httptest.ResponseRecorder {
		return authHTTP(h, method, "/api/v1"+path, token, nil, body, nil)
	}
	teacherProject := "/teacher/projects/" + project.String()
	candidates := func() []controlplane.MentorCandidateView {
		t.Helper()
		return readUsageHTTPData[[]controlplane.MentorCandidateView](t, request("GET", teacherProject+"/mentor-candidates", teacher, nil))
	}
	if before := candidates(); len(before) != 2 {
		t.Fatalf("initial mentor candidates: %+v", before)
	}
	session := authSession(h, loginChallenge(t, h, email, authPassword), "mentor")
	expectAuthStatus(t, session, http.StatusOK)
	access := authAccess(t, session)
	refresh := authCookie(t, session, refreshCookieName)
	challenge := loginChallenge(t, h, email, authPassword)
	if _, err := f.db.ExecContext(f.ctx, "SELECT retire_test_account($1,'explicit',false)", retired); err == nil {
		t.Fatal("retirement succeeded while the account was the only mentor on an enabled project")
	}
	expectAuthStatus(t, request("POST", teacherProject+"/mentors/"+replacement.String(), teacher, nil), http.StatusNoContent)
	f.exec(t, "SELECT retire_test_account($1,'explicit',false)", retired)
	expectAuthStatus(t, authHTTP(h, "POST", authPath+"/login", "", nil, map[string]string{
		"email": email, "password": authPassword,
	}, nil), http.StatusForbidden)
	expectAuthStatus(t, request("GET", "/me", access, nil), http.StatusUnauthorized)
	expectAuthStatus(t, authRefresh(h, refresh), http.StatusUnauthorized)
	expectAuthStatus(t, authSession(h, challenge, "student"), http.StatusUnauthorized)
	if after := candidates(); len(after) != 1 || after[0].ID != replacement.String() {
		t.Fatalf("retired account leaked into candidates: %+v", after)
	}
	expectAuthStatus(t, request("POST", "/teacher/students/"+retired.String()+"/mentor-profile", teacher, nil), http.StatusNotFound)
	expectAuthStatus(t, request("POST", teacherProject+"/mentors/"+retired.String(), teacher, nil), http.StatusNotFound)

	studentProjects := "/student/organizations/" + org.String() + "/projects"
	listed := readUsageHTTPData[[]controlplane.StudentProjectView](t, request("GET", studentProjects, student, nil))
	if len(listed) != 2 {
		t.Fatalf("unexpected student projects after handoff: %+v", listed)
	}
	for _, item := range listed {
		if !item.HasMentor || len(item.Mentors) != 1 || item.Mentors[0].ID != replacement {
			t.Fatalf("retired mentor leaked or replacement missing in %+v", item)
		}
	}
	keyReviews := "/teacher/api-key-reviews"
	keys := readUsageHTTPData[[]controlplane.APIKeyView](t, request("GET", keyReviews, teacher, nil))
	if len(keys) != 1 || keys[0].ID != studentKey.String() || !slices.Contains(keys[0].AllowedActions, "reassign") {
		t.Fatalf("Key queue did not expose the handoff: %+v", keys)
	}
	oldKey := readUsageHTTPData[controlplane.APIKeyView](t, request("GET", keyReviews+"/"+retiredKey.String(), teacher, nil))
	if oldKey.Applicant.ID != retired.String() || len(oldKey.AllowedActions) != 0 {
		t.Fatalf("retired Key detail lost ownership or exposed actions: %+v", oldKey)
	}
	modelReviews := "/teacher/model-reviews"
	models := readUsageHTTPData[[]controlplane.ModelApplicationView](t, request("GET", modelReviews, teacher, nil))
	if len(models) != 1 || models[0].ID != studentApplication || !slices.Contains(models[0].AllowedActions, "reassign") {
		t.Fatalf("model queue did not expose the handoff: %+v", models)
	}
	oldModel := readUsageHTTPData[controlplane.ModelApplicationView](t, request("GET", modelReviews+"/"+retiredApplication.String(), teacher, nil))
	if oldModel.StudentID != retired || len(oldModel.AllowedActions) != 0 {
		t.Fatalf("retired model application lost ownership or exposed actions: %+v", oldModel)
	}
	pendingMentorApps := readUsageHTTPData[[]controlplane.MentorProjectApplicationView](t,
		request("GET", "/teacher/mentor-project-applications?status=pending", teacher, nil))
	history := readUsageHTTPData[[]controlplane.MentorProjectApplicationView](t,
		request("GET", "/teacher/mentor-project-applications", teacher, nil))
	if len(pendingMentorApps) != 0 || len(history) != 1 || history[0].Mentor.ID != retired.String() {
		t.Fatalf("mentor application pending=%+v history=%+v", pendingMentorApps, history)
	}

	modelDetail := modelReviews + "/" + studentApplication.String()
	item := readUsageHTTPData[controlplane.ModelApplicationView](t, request("GET", modelDetail, teacher, nil))
	if item.ReassignmentMentors == nil || len(*item.ReassignmentMentors) != 1 || (*item.ReassignmentMentors)[0].ID != replacement {
		t.Fatalf("reassignment dropdown did not isolate the eligible mentor: %+v", item)
	}
	expectAuthStatus(t, request("POST", modelDetail+"/reassign", teacher, map[string]string{
		"mentor_id": replacement.String(), "comment": "移交待审申请",
	}), http.StatusNoContent)
	item = readUsageHTTPData[controlplane.ModelApplicationView](t, request("GET", modelDetail, teacher, nil))
	if item.Mentor.ID != replacement || item.NeedsReassignment {
		t.Fatalf("pending application did not reach the replacement: %+v", item)
	}
	var actor uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT actor_user_id FROM project_access_audits
		WHERE subject_id=$1 AND action='reassigned' AND previous_mentor_id=$2`, studentApplication, retired).Scan(&actor); err != nil || actor != teacherID {
		t.Fatalf("handoff audit missing: %v", err)
	}
	expectAuthStatus(t, request("POST", "/student/api-keys", student, map[string]string{
		"name": "After handoff", "organization_id": org.String(), "project_id": availableProject.String(),
	}), http.StatusCreated)
}

func TestRetiredTestAccountGatewayKeyPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	student, _ := f.account(t, "student")
	key, prefix, hash, err := f.manager.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	org, project, keyID := uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Org',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,created_at,updated_at) VALUES($1,$2,'Project',now(),now())`, project, org)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, student)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, project, student)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES($1,$2,$3,'Test Key','active',$4,$5,now(),now(),now())`, keyID, project, student, hash, prefix)
	if got := f.get("/v1/models", key); got.Code != http.StatusOK {
		t.Fatalf("fixture Key failed before retirement: %d %s", got.Code, got.Body)
	}
	f.exec(t, "SELECT retire_test_account($1,'explicit',false)", student)
	if got := f.get("/v1/models", key); got.Code != http.StatusUnauthorized {
		t.Fatalf("gateway accepted an old Key after retirement: %d %s", got.Code, got.Body)
	}
	var status string
	if err := f.db.QueryRowContext(f.ctx, "SELECT status FROM api_keys WHERE id=$1 AND owner_user_id=$2", keyID, student).
		Scan(&status); err != nil || status != "active" {
		t.Fatalf("Key history was changed: %s, %v", status, err)
	}
}
