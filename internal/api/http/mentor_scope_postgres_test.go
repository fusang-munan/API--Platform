package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestMentorProjectAuthorizationHTTPPostgres(t *testing.T) {
	org, studentOnly, priorDirect, priorApproved := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	mentor, applicant, teacher := uuid.New(), uuid.New(), uuid.New()
	model, call, turn, mentorKey, pending := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	approval := uuid.New()
	membershipSince := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	seeded := false
	f := newUsageHTTPFixture(t, func(f *usageHTTPFixture, migration string) {
		if !strings.HasPrefix(migration, "0077_") {
			return
		}
		seeded = true
		for id, role := range map[uuid.UUID]string{mentor: "student", applicant: "student", teacher: "teacher"} {
			f.exec(t, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
				VALUES ($1,$2,$3,'fixture',$4,$5,$5)`, id, role, id.String()+"@example.test", role, membershipSince.Add(-time.Hour))
		}
		f.exec(t, `INSERT INTO student_profiles(id,user_id,created_at,updated_at)
			VALUES (gen_random_uuid(),$1,$3,$3),(gen_random_uuid(),$2,$3,$3)`, mentor, applicant, membershipSince)
		f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
			VALUES (gen_random_uuid(),$1,$2,$2)`, mentor, membershipSince.Add(-time.Minute))
		f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES ($1,'Fixture',now(),now())`, org)
		f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at)
			VALUES (gen_random_uuid(),$1,$2,$3)`, org, mentor, membershipSince)
		for i, project := range []uuid.UUID{studentOnly, priorDirect, priorApproved} {
			f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
				VALUES ($1,$2,$3,100000,now(),now())`, project, org, fmt.Sprintf("Fixture %d", i))
			quota := int64(0)
			if project == studentOnly {
				quota = 20000
			}
			f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
				VALUES (gen_random_uuid(),$1,$2,$3,$4)`, project, mentor, quota, membershipSince)
		}
		// The first project has an old, removed approval followed by a
		// genuine student enrollment. The third approval is still current.
		f.exec(t, `INSERT INTO mentor_project_applications(id,project_id,mentor_id,status,reviewed_by,reviewed_at,created_at)
			VALUES (gen_random_uuid(),$1,$3,'approved',$4,$5,$5),
			       (gen_random_uuid(),$2,$3,'approved',$4,$6,$6)`,
			studentOnly, priorApproved, mentor, teacher, membershipSince.Add(-time.Minute), membershipSince.Add(time.Second))
		// The second project's direct assignment predates this student's own Key.
		directMemberKey := uuid.New()
		f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
			VALUES ($1,$2,$3,'Mentor as student','active',digest($1::uuid::text,'sha256'),'fixture',$5,$5,$5),
			       ($4,$6,$3,'Direct mentor as student','active',digest($4::uuid::text,'sha256'),'fixture',$5,$7,$5)`,
			mentorKey, studentOnly, mentor, directMemberKey, membershipSince, priorDirect, membershipSince.Add(time.Second))
		f.exec(t, `INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,created_at)
			VALUES (gen_random_uuid(),$1,$3,'mentor_approved',$4),(gen_random_uuid(),$2,$3,'mentor_approved',$5)`,
			mentorKey, directMemberKey, teacher, membershipSince, membershipSince.Add(time.Second))
	})
	if !seeded {
		t.Fatal("fixture did not exercise the forward migration")
	}
	tokenFor := func(id uuid.UUID, role string) string {
		t.Helper()
		token, _, err := f.manager.IssueAccessToken(id, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	mentorJWT, studentJWT, teacherJWT := tokenFor(mentor, "mentor"), tokenFor(mentor, "student"), tokenFor(teacher, "teacher")
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES ($1,'fixture','Fixture','active',1000,now(),now())`, model)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,created_at,updated_at)
		VALUES ($1,$2,$3,'Pending','pending_mentor',now(),now())`, pending, studentOnly, applicant)
	f.exec(t, `INSERT INTO gateway_call_turns(id,project_id,user_id,api_key_id,model_id,project_name,user_name,api_key_name,
		model_name,root_prompt,root_prompt_bytes,started_at,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,'Project','Student','Key','Model','fixture',7,now(),now(),now())`,
		turn, studentOnly, applicant, pending, model)
	f.exec(t, `INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
		credit_milli,turn_id,created_at)
		VALUES ($1,$1::uuid::text,$2,$3,$4,$5,$6,$7,'Organization','Project','Student','Key','Model',
			'openai_responses','/fixture',0,0,$8,now())`,
		call, usage.Month(time.Now()), org, studentOnly, applicant, pending, model, turn)
	f.exec(t, `INSERT INTO monitored_inputs(id,call_id,project_id,user_id,source,content,content_bytes,visible,created_at)
		VALUES (gen_random_uuid(),$1,$2,$3,'fixture','fixture',7,true,now())`, call, studentOnly, applicant)

	get := func(path, token string) *httptest.ResponseRecorder { return f.get("/api/v1"+path, token) }
	httpWrite := func(method, path, bearer string, body any) *httptest.ResponseRecorder {
		return authHTTP(f.handler, method, "/api/v1"+path, bearer, nil, body, nil)
	}
	review := "/mentor/api-key-reviews/" + pending.String()
	details := []string{
		"/mentor/projects/" + studentOnly.String() + "/usage",
		"/mentor/call-logs/" + call.String(),
		"/mentor/call-turns/" + turn.String(),
		"/mentor/input-monitor/" + call.String(),
		review,
	}
	for _, path := range details {
		expectAuthStatus(t, get(path, mentorJWT), 404)
	}
	for path, fixtureID := range map[string]uuid.UUID{
		"/mentor/call-logs": call, "/mentor/call-turns": turn,
		"/mentor/input-monitor": call, "/mentor/api-key-reviews": pending,
	} {
		w := get(path, mentorJWT)
		expectAuthStatus(t, w, 200)
		if strings.Contains(w.Body.String(), fixtureID.String()) {
			t.Fatalf("unauthorized project data appeared in %s", path)
		}
	}
	intent := map[string]string{"monthly_credits": "5", "comment": "fixture"}
	expectAuthStatus(t, httpWrite(http.MethodPost, review+"/approve", mentorJWT, intent), 404)
	expectAuthStatus(t, httpWrite(http.MethodPost, review+"/reject", mentorJWT, intent), 404)
	for _, project := range []uuid.UUID{priorDirect, priorApproved} {
		expectAuthStatus(t, get("/mentor/projects/"+project.String()+"/usage", mentorJWT), 200)
	}
	teacherUsage := "/teacher/projects/" + studentOnly.String() + "/usage"
	expectAuthStatus(t, get(teacherUsage, teacherJWT), 200)

	assignment := "/teacher/projects/" + studentOnly.String() + "/mentors/" + mentor.String()
	expectAuthStatus(t, httpWrite(http.MethodPost, assignment, teacherJWT, nil), 204)
	for _, path := range details {
		expectAuthStatus(t, get(path, mentorJWT), 200)
	}
	// Losing the organization relationship blocks access even with an
	// assignment and active profile.
	f.exec(t, "DELETE FROM organization_members WHERE organization_id=$1 AND user_id=$2", org, mentor)
	expectAuthStatus(t, get(details[1], mentorJWT), 404)
	expectAuthStatus(t, httpWrite(http.MethodPost, review+"/approve", mentorJWT, intent), 404)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES (gen_random_uuid(),$1,$2,now())`, org, mentor)
	expectAuthStatus(t, httpWrite(http.MethodPost, review+"/approve", mentorJWT, intent), 204)
	expectAuthStatus(t, httpWrite(http.MethodDelete, assignment, teacherJWT, nil), 204)
	expectAuthStatus(t, get(details[1], mentorJWT), 404)
	expectAuthStatus(t, get(teacherUsage, teacherJWT), 200)
	w := get("/student/api-keys/"+mentorKey.String(), studentJWT)
	expectAuthStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), mentorKey.String()) {
		t.Fatal("removing the mentor assignment removed the student's existing Key access")
	}

	// The other existing assignment still works until the mentor profile is disabled.
	expectAuthStatus(t, get("/mentor/projects/"+priorApproved.String()+"/usage", mentorJWT), 200)
	f.exec(t, "UPDATE mentor_profiles SET status='disabled' WHERE user_id=$1", mentor)
	expectAuthStatus(t, get("/mentor/projects/"+priorApproved.String()+"/usage", mentorJWT), 403)
	expectAuthStatus(t, get(teacherUsage, teacherJWT), 200)

	// Teacher approval of a pending project application creates the explicit
	// assignment even when the applicant is already a student member.
	f.exec(t, "UPDATE mentor_profiles SET status='active' WHERE user_id=$1", mentor)
	f.exec(t, `INSERT INTO mentor_project_applications(id,project_id,mentor_id,status,created_at)
		VALUES ($1,$2,$3,'pending',now())`, approval, studentOnly, mentor)
	expectAuthStatus(t, httpWrite(http.MethodPost, "/teacher/mentor-project-applications/"+approval.String()+"/approve", teacherJWT, nil), 204)
	expectAuthStatus(t, get(details[1], mentorJWT), 200)
}
