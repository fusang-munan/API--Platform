package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func projectResponse[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	expectAuthStatus(t, w, status)
	var response struct{ Data T }
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response.Data
}

func expectMentorNotInOrganization(t *testing.T, w *httptest.ResponseRecorder, sensitive ...string) {
	t.Helper()
	expectAuthStatus(t, w, http.StatusConflict)
	body := w.Body.String()
	if !strings.Contains(body, `"code":"MENTOR_NOT_IN_ORGANIZATION"`) {
		t.Fatalf("expected MENTOR_NOT_IN_ORGANIZATION: %s", body)
	}
	if strings.Contains(body, `"data"`) {
		t.Fatalf("cross-organization rejection must not return data: %s", body)
	}
	for _, value := range sensitive {
		if value != "" && strings.Contains(body, value) {
			t.Fatalf("cross-organization rejection leaked %q: %s", value, body)
		}
	}
}

func projectWrite(f *usageHTTPFixture, method, path, token string, body any) *httptest.ResponseRecorder {
	return authHTTP(f.handler, method, "/api/v1"+path, token, nil, body, nil)
}

func createProjectOrganization(t *testing.T, f *usageHTTPFixture, teacher, name string) controlplane.OrganizationView {
	t.Helper()
	return projectResponse[controlplane.OrganizationView](t,
		projectWrite(f, http.MethodPost, "/teacher/organizations", teacher, map[string]string{"name": name}), 201)
}

func createQuotaProject(t *testing.T, f *usageHTTPFixture, teacher, organization, name string) controlplane.ProjectView {
	t.Helper()
	return projectResponse[controlplane.ProjectView](t, projectWrite(f, http.MethodPost, "/teacher/projects", teacher,
		map[string]string{"organization_id": organization, "name": name, "monthly_credit_quota": "100"}), 201)
}

func beijingMonth(value time.Time) string {
	return value.In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01")
}

func TestTeacherAtomicProjectAndBudgetHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, teacher := f.account(t, "teacher")
	_, otherTeacher := f.account(t, "teacher")
	first, _ := f.account(t, "student")
	zero, _ := f.account(t, "student")
	org := createProjectOrganization(t, f, teacher, "贷记组织")
	project := createQuotaProject(t, f, teacher, org.ID, "原项目")
	createQuotaProject(t, f, teacher, org.ID, "已占用名称")
	month := usage.Month(time.Now())
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at) VALUES
		(gen_random_uuid(),$1,$2,5000,now()),(gen_random_uuid(),$1,$3,0,now())`, project.ID, first, zero)
	f.exec(t, `INSERT INTO project_month_credit_buckets(id,project_id,month,quota_milli,allocated_milli,
		charged_milli,charged_milli_remainder,pending_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,100000,5000,6000,0.75,100,now(),now())`, project.ID, month)
	f.exec(t, `INSERT INTO project_member_month_credit_buckets(id,project_id,user_id,month,quota_milli,
		charged_milli,charged_milli_remainder,pending_milli,created_at,updated_at) VALUES
		(gen_random_uuid(),$1,$2,$4,5000,5000,0.4,100,now(),now()),
		(gen_random_uuid(),$1,$3,$4,0,1000,0.35,0,now(),now())`, project.ID, first, zero, month)
	f.exec(t, `INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
		credit_milli,billing_state,beichen_dispatch_kind,beichen_state,beichen_review_reason,unresolved_credit_milli,total_tokens,created_at)
		VALUES(gen_random_uuid(),'review-fixture',$1,$2,$3,$4,$5,$6,'组织','项目','学生','Key','模型',
		'openai_responses','/v1/responses',0,0,'failed','beichen','pending_review','fixture',10,1250,now())`,
		month, org.ID, project.ID, zero, uuid.New(), uuid.New())

	projectPath := "/teacher/projects/" + project.ID
	patchProject := func(token string, revision time.Time, name, amount string) *httptest.ResponseRecorder {
		return projectWrite(f, http.MethodPatch, projectPath, token, map[string]any{
			"expected_updated_at": revision, "name": name, "monthly_credit_quota": amount, "month": beijingMonth(month),
		})
	}
	check := func(name string, quota, audits int64) {
		t.Helper()
		var gotName string
		var defaultQuota, bucketQuota, count int64
		err := f.db.QueryRowContext(f.ctx, `SELECT p.name,p.monthly_credit_quota_milli,b.quota_milli,
			(SELECT count(*) FROM quota_adjustment_audits a WHERE a.owner_type='project' AND a.owner_id=p.id)
			FROM projects p JOIN project_month_credit_buckets b ON b.project_id=p.id AND b.month=$2
			WHERE p.id=$1`, project.ID, month).Scan(&gotName, &defaultQuota, &bucketQuota, &count)
		if err != nil || gotName != name || defaultQuota != quota || bucketQuota != quota || count != audits {
			t.Fatalf("project transaction state: name=%q default=%d bucket=%d audits=%d err=%v", gotName, defaultQuota, bucketQuota, count, err)
		}
	}
	checkFloor := func(w *httptest.ResponseRecorder) {
		t.Helper()
		expectAuthStatus(t, w, http.StatusConflict)
		if !strings.Contains(w.Body.String(), `"code":"PROJECT_QUOTA_ALLOCATION_EXCEEDED"`) ||
			!strings.Contains(w.Body.String(), `"minimum":"16.101"`) {
			t.Fatalf("quota floor must include fractional debits, zero-quota debits and both reserves: %s", w.Body)
		}
	}
	checkFloor(patchProject(teacher, project.UpdatedAt, "额度失败时名称不变", "16.100"))
	check("原项目", 100000, 0)
	duplicate := patchProject(teacher, project.UpdatedAt, "已占用名称", "17")
	expectAuthStatus(t, duplicate, 409)
	if !strings.Contains(duplicate.Body.String(), `"code":"RESOURCE_NAME_CONFLICT"`) {
		t.Fatalf("expected duplicate-name conflict: %s", duplicate.Body.String())
	}
	check("原项目", 100000, 0)
	saved := projectResponse[controlplane.ProjectView](t, patchProject(teacher, project.UpdatedAt, "一起保存", "16.101"), 200)
	if !saved.UpdatedAt.After(project.UpdatedAt) || saved.MonthlyCreditQuota != "16.101" {
		t.Fatalf("saved project response: %+v", saved)
	}
	check("一起保存", 16101, 1)
	expectAuthStatus(t, patchProject(otherTeacher, project.UpdatedAt, "旧版本覆盖", "17"), 409)
	check("一起保存", 16101, 1)
	view := projectResponse[usage.ProjectUsage](t, f.get("/api/v1"+projectPath+"/usage", teacher), 200)
	if view.Spendable != "0.00025" || view.Pending != "10.100" || view.InFlightCredits != "0.100" ||
		view.PendingReviewCredits != "10.000" || view.PendingReviewCalls != 1 ||
		view.PendingReviewTokens == nil || *view.PendingReviewTokens != "1250" || len(view.Members) != 2 ||
		view.Members[0].Available != "0.000" || view.Members[1].Available != "0.000" {
		t.Fatalf("project reserves and spendable credits: %+v", view)
	}
	budgetPath := "/teacher/project-budgets/" + project.ID
	patchBudget := func(revision time.Time, billMonth, amount string) *httptest.ResponseRecorder {
		return projectWrite(f, http.MethodPatch, budgetPath, teacher, map[string]any{
			"expected_updated_at": revision, "month": billMonth, "monthly_credit_quota": amount,
		})
	}
	thisMonth := beijingMonth(month)
	expectAuthStatus(t, patchBudget(saved.UpdatedAt, beijingMonth(month.AddDate(0, -1, 0)), "17"), 409)
	check("一起保存", 16101, 1)
	budget := projectResponse[controlplane.ProjectBudgetView](t, patchBudget(saved.UpdatedAt, thisMonth, "17"), 200)
	if budget.Quota != "17.000" || budget.Month != thisMonth || !budget.UpdatedAt.After(saved.UpdatedAt) {
		t.Fatalf("single-field budget write: %+v", budget)
	}
	check("一起保存", 17000, 2)
	checkFloor(patchBudget(budget.UpdatedAt, thisMonth, "16.100"))
	check("一起保存", 17000, 2)
	atFloor := projectResponse[controlplane.ProjectBudgetView](t, patchBudget(budget.UpdatedAt, thisMonth, "16.101"), 200)
	if atFloor.Quota != "16.101" || atFloor.Available != "0.000" || !atFloor.UpdatedAt.After(budget.UpdatedAt) {
		t.Fatalf("single-field budget at the rounded floor: %+v", atFloor)
	}
	check("一起保存", 16101, 3)
}

func TestProjectPendingReviewCreditsHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	t.Setenv("NEBULA_STUDENT_PENDING_RESERVE_CREDITS", "10")
	t.Setenv("NEBULA_STUDENT_UNRESOLVED_CREDIT_LIMIT", "1000")
	_, teacher := f.account(t, "teacher")
	student, studentToken := f.account(t, "student")
	mentorID, _ := f.account(t, "student")
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, mentorID)
	mentor, _, err := f.manager.IssueAccessToken(mentorID, "mentor")
	if err != nil {
		t.Fatal(err)
	}
	org := createProjectOrganization(t, f, teacher, "待核预留组织")
	project := projectResponse[controlplane.ProjectView](t, projectWrite(f, http.MethodPost, "/teacher/projects", teacher,
		map[string]string{"organization_id": org.ID, "name": "待核预留项目", "monthly_credit_quota": "20"}), http.StatusCreated)
	projectPath := "/teacher/projects/" + project.ID
	expectAuthStatus(t, projectWrite(f, http.MethodPost, projectPath+"/mentors/"+mentorID.String(), teacher, nil), http.StatusNoContent)
	keyID, modelID := uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,15000,now())`, project.ID, student)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES($1,$2,$3,'Pending fixture','active','pending-fixture-hash','fixture',now(),now(),now())`, keyID, project.ID, student)
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'pending-fixture','Pending fixture','active',200,now(),now())`, modelID)
	f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, keyID, modelID)

	store := usage.NewStore(f.db)
	reserve := func(requestID string, routes ...usage.CallRoute) usage.Reservation {
		t.Helper()
		r, err := store.Reserve(f.ctx, keyID, modelID, requestID, "openai_responses", "/v1/responses",
			"", "", usage.CallCorrelation{}, routes...)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	reserve("b0-in-flight")
	route := usage.CallRoute{Beichen: true, CredentialID: uuid.New(), UpstreamModelName: "pending-fixture"}
	review := reserve("b0-pending", route)
	if err := store.PrepareDispatch(f.ctx, review.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now()
	totalTokens := int64(1250)
	if err := store.Finalize(f.ctx, review, false, "outcome_unknown", "", "", route, usage.CallMetrics{TotalTokens: &totalTokens}); err != nil {
		t.Fatal(err)
	}
	month := beijingMonth(review.Month)
	// Seed the previously settled debit in the buckets and the report aggregate.
	f.exec(t, `UPDATE project_month_credit_buckets SET charged_milli=1250,charged_milli_remainder=0.4
		WHERE project_id=$1 AND month=$2`, project.ID, review.Month)
	f.exec(t, `UPDATE project_member_month_credit_buckets SET charged_milli=1250,charged_milli_remainder=0.4
		WHERE project_id=$1 AND user_id=$2 AND month=$3`, project.ID, student, review.Month)
	f.exec(t, `UPDATE api_key_month_credit_buckets SET charged_milli=1250,charged_milli_remainder=0.4
		WHERE api_key_id=$1 AND month=$2`, keyID, review.Month)
	f.exec(t, `INSERT INTO monthly_usage_cube(id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,charged_milli,charged_milli_remainder,
		charged_count,zero_cost_count,created_at,updated_at)
		SELECT gen_random_uuid(),month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,1250,0.4,1,0,now(),now()
		FROM gateway_calls WHERE id=$1`, review.CallID)

	checkReserve := func(state string, wholeCredits int64) {
		t.Helper()
		var gotState string
		var gotCredits int64
		err := f.db.QueryRowContext(f.ctx, `SELECT beichen_state,unresolved_credit_milli FROM gateway_calls WHERE id=$1`, review.CallID).
			Scan(&gotState, &gotCredits)
		if err != nil || gotState != state || gotCredits != wholeCredits {
			t.Fatalf("reserve storage: got %q/%d, want %q/%d: %v", gotState, gotCredits, state, wholeCredits, err)
		}
	}
	checkReserve("pending_review", 10)

	type endpoint struct{ path, token string }
	reports := []endpoint{
		{projectPath + "/usage", teacher},
		{"/mentor/projects/" + project.ID + "/usage", mentor},
	}
	checkReports := func(reserve, pending, spendable, available, memberAvailable string, calls int64) {
		t.Helper()
		checkReport := func(path string, view usage.ProjectUsage) {
			t.Helper()
			if view.ProjectID != project.ID || view.Charged != "1.2504" || view.Pending != pending ||
				view.Spendable != spendable || view.Available != available || len(view.Members) != 1 ||
				view.PendingReview != (calls > 0) {
				t.Fatalf("%s project balance: %+v", path, view)
			}
			member := view.Members[0]
			if member.UserID != student.String() || member.Credits != "1.2504" || member.Pending != pending ||
				member.Available != memberAvailable || member.PendingReview != (calls > 0) {
				t.Fatalf("%s member balance: %+v", path, member)
			}
			for _, breakdown := range []usage.ProjectPendingBreakdown{view.ProjectPendingBreakdown, member.ProjectPendingBreakdown} {
				tokens := breakdown.PendingReviewTokens
				if breakdown.InFlightCredits != "0.200" || breakdown.PendingReviewCredits != reserve ||
					breakdown.PendingReviewCalls != calls || (tokens != nil) != (calls > 0) ||
					(tokens != nil && *tokens != "1250") {
					t.Fatalf("%s project/member reserves: %+v", path, breakdown)
				}
			}
			if len(member.Keys) != 1 {
				t.Fatalf("%s expected the member key: %+v", path, member.Keys)
			}
			pendingKey := member.Keys[0]
			if pendingKey.ID != keyID.String() || pendingKey.Used != "1.2504" ||
				pendingKey.PendingReviewCredits != reserve || pendingKey.PendingReview != (calls > 0) {
				t.Fatalf("%s pending key reserve and charge: %+v", path, pendingKey)
			}
		}
		for _, source := range reports {
			view := readUsageHTTPData[usage.ProjectUsage](t, f.get("/api/v1"+source.path+"?month="+month, source.token))
			checkReport(source.path, view)
		}
		const spendPath = "/api/v1/teacher/project-spend"
		spend := readUsageHTTPData[[]usage.ProjectUsage](t, f.get(spendPath+"?month="+month, teacher))
		if len(spend) != 1 {
			t.Fatalf("%s expected one project: %+v", spendPath, spend)
		}
		checkReport(spendPath, spend[0])
	}
	checkReports("10.000", "10.200", "8.5496", "5.000", "3.5496", 1)
	receiptPath := "/api/v1/student/usage/calls/" + review.RequestID
	receipt := readUsageHTTPData[usage.StudentCallReceipt](t, f.get(receiptPath, studentToken))
	if receipt.SettlementState != "pending_review" || receipt.PendingCredits == nil || *receipt.PendingCredits != "10" || receipt.ChargedCredits != nil {
		t.Fatalf("student receipt for the same pending call: %+v", receipt)
	}
	studentUsage := readUsageHTTPData[usage.StudentUsage](t, f.get("/api/v1/student/usage?month="+month, studentToken))
	if studentUsage.Totals.PendingReviewCredits != "10.000" || studentUsage.Totals.PendingReviewCalls != 1 {
		t.Fatalf("student pending totals: %+v", studentUsage.Totals)
	}
	teacherCallsPath := "/api/v1/teacher/usage/students/" + student.String() + "/calls?month=" + month +
		"&key_id=" + keyID.String() + "&model_id=pending-fixture"
	teacherCalls := readUsageHTTPData[usage.TeacherStudentUsageCallsPage](t, f.get(teacherCallsPath, teacher))
	var teacherReview *usage.TeacherStudentUsageCall
	for i := range teacherCalls.Items {
		if teacherCalls.Items[i].RequestID == review.RequestID {
			teacherReview = &teacherCalls.Items[i]
			break
		}
	}
	if teacherReview == nil || teacherReview.PendingCredits == nil || *teacherReview.PendingCredits != "10.000" || teacherReview.ChargedCredits != nil {
		t.Fatalf("teacher receipt for the same pending call: %+v", teacherCalls.Items)
	}

	for i, editor := range []endpoint{
		{projectPath + "/members/" + student.String() + "/monthly-credit-quota", teacher},
		{"/mentor/api-keys/" + keyID.String() + "/monthly-credit-quota", mentor},
	} {
		change := func(before, after string) *httptest.ResponseRecorder {
			return projectWrite(f, http.MethodPatch, editor.path, editor.token, map[string]string{
				"month": month, "expected_monthly_credits": before, "monthly_credits": after,
			})
		}
		if i > 0 {
			expectAuthStatus(t, change("11.451", "15.000"), http.StatusConflict)
			expectAuthStatus(t, projectWrite(f, http.MethodPatch, projectPath+"/members/"+student.String()+"/monthly-credit-quota",
				teacher, map[string]string{"month": month, "expected_monthly_credits": "11.451",
					"expected_teacher_quota_ceiling": "11.451", "monthly_credits": "15.000"}), http.StatusNoContent)
			expectAuthStatus(t, change("11.451", "15.000"), http.StatusNoContent)
		}
		below := change("15.000", "11.450")
		expectAuthStatus(t, below, http.StatusBadRequest)
		if !strings.Contains(below.Body.String(), `"code":"VALIDATION_ERROR"`) {
			t.Fatalf("%s should reject spending below the exact member commitment: %s", editor.path, below.Body)
		}
		expectAuthStatus(t, change("15.000", "11.451"), http.StatusNoContent)
		stale := change("15.000", "11.451")
		expectAuthStatus(t, stale, http.StatusConflict)
		if !strings.Contains(stale.Body.String(), `"current_monthly_credits":"11.451"`) {
			t.Fatalf("%s should report the saved member quota after a retry: %s", editor.path, stale.Body)
		}
	}
	checkReports("10.000", "10.200", "8.5496", "8.549", "0.0006", 1)
	editBudget := func(amount string) *httptest.ResponseRecorder {
		return projectWrite(f, http.MethodPatch, "/teacher/project-budgets/"+project.ID, teacher, map[string]any{
			"expected_updated_at": project.UpdatedAt, "month": month, "monthly_credit_quota": amount,
		})
	}
	belowBudget := editBudget("11.450")
	expectAuthStatus(t, belowBudget, http.StatusConflict)
	if !strings.Contains(belowBudget.Body.String(), `"minimum":"11.451"`) {
		t.Fatalf("project budget should have the rounded settlement and reserve floor: %s", belowBudget.Body)
	}
	budget := readUsageHTTPData[controlplane.ProjectBudgetView](t, editBudget("11.451"))
	if budget.Quota != "11.451" || budget.PendingReviewCredits != "10.000" || budget.Spendable != "0.0006" {
		t.Fatalf("project budget at the rounded floor: %+v", budget)
	}

	route.UpstreamStatus = http.StatusBadRequest
	for range 2 {
		if err := store.Finalize(f.ctx, review, false, "upstream_failed", "", "", route, usage.CallMetrics{}); err != nil {
			t.Fatal(err)
		}
	}
	checkReserve("released", 0)
	checkReports("0.000", "0.200", "10.0006", "0.000", "10.0006", 0)
	receipt = readUsageHTTPData[usage.StudentCallReceipt](t, f.get(receiptPath, studentToken))
	if receipt.SettlementState != "released" || receipt.PendingCredits != nil || receipt.ChargedCredits != nil {
		t.Fatalf("released receipt: %+v", receipt)
	}
}

func TestTeacherHistoricalProjectReportsHTTPPostgres(t *testing.T) {
	oldMonth := usage.Month(time.Now().AddDate(0, -2, 0))
	beforeMonth := oldMonth.Add(-time.Hour)
	orgID, completeID, oldCallID, oldKeyID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	var stopped uuid.UUID
	f := newUsageHTTPFixture(t, func(f *usageHTTPFixture, migration string) {
		if migration != "0069_student_unresolved_exposure.sql" {
			return
		}
		stopped, _ = f.account(t, "student")
		f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'历史组织',$2,$2)`, orgID, beforeMonth)
		f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
			VALUES($1,$2,'完整项目',100000,$3,$3)`, completeID, orgID, beforeMonth)
		f.exec(t, `INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
			organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
			credit_milli,billing_state,beichen_dispatch_kind,beichen_state,beichen_review_reason,created_at)
			VALUES($1,'historical-review',$2,$3,$4,$5,$6,$7,'历史组织','完整项目','学生','Key','模型',
			'openai_responses','/v1/responses',0,0,'failed','beichen','pending_review','missing_terminal_usage',$2)`,
			oldCallID, oldMonth, orgID, completeID, stopped, oldKeyID, uuid.New())
	})
	var backfilledCredits int64
	if err := f.db.QueryRowContext(f.ctx, `SELECT unresolved_credit_milli FROM gateway_calls WHERE id=$1`, oldCallID).
		Scan(&backfilledCredits); err != nil || backfilledCredits != 10 {
		t.Fatalf("migration 0069 should save 10 whole credits for the original review: %d, %v", backfilledCredits, err)
	}
	_, teacher := f.account(t, "teacher")
	late, _ := f.account(t, "student")
	missing := createQuotaProject(t, f, teacher, orgID.String(), "月桶缺失")
	lateProject := createQuotaProject(t, f, teacher, orgID.String(), "后来创建")
	f.exec(t, `UPDATE projects SET created_at=$1 WHERE id=$2`, beforeMonth, missing.ID)
	f.exec(t, `UPDATE student_profiles SET status='disabled' WHERE user_id=$1`, stopped)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at) VALUES
		(gen_random_uuid(),$1,$2,70000,$4),(gen_random_uuid(),$1,$3,10000,now())`, completeID, stopped, late, beforeMonth)
	f.exec(t, `INSERT INTO project_month_credit_buckets(id,project_id,month,quota_milli,allocated_milli,charged_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,100000,40000,85000,now(),now())`, completeID, oldMonth)
	f.exec(t, `INSERT INTO project_member_month_credit_buckets(id,project_id,user_id,month,quota_milli,charged_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,$3,40000,1000,now(),now()),
		      (gen_random_uuid(),$1,$4,$3,10000,0,now(),now())`, completeID, stopped, oldMonth, late)
	f.exec(t, `INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
		credit_milli,billing_state,beichen_dispatch_kind,beichen_state,beichen_review_reason,created_at)
		SELECT gen_random_uuid(),'zero-review',$2,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
		credit_milli,billing_state,beichen_dispatch_kind,beichen_state,beichen_review_reason,now() FROM gateway_calls WHERE id=$1`,
		oldCallID, usage.Month(time.Now()))
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,revoked_at,created_at,updated_at)
		VALUES($1,$2,$3,'历史 Key','inactive','historical-review-hash','fixture',$4,now(),$4,now())`, oldKeyID, completeID, stopped, beforeMonth)
	f.exec(t, `INSERT INTO api_key_month_credit_buckets(id,api_key_id,project_id,month,quota_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,$3,0,now(),now())`, oldKeyID, completeID, oldMonth)

	for _, endpoint := range []string{"project-spend", "project-budgets"} {
		w := f.get("/api/v1/teacher/"+endpoint+"?month="+beijingMonth(oldMonth), teacher)
		expectAuthStatus(t, w, 200)
		var response struct {
			Data []json.RawMessage
			Meta struct {
				Partial bool
				Errors  []controlplane.ProjectReadError
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if !response.Meta.Partial || len(response.Meta.Errors) != 1 || response.Meta.Errors[0].ProjectID != missing.ID ||
			len(response.Data) != 1 || !strings.Contains(string(response.Data[0]), completeID.String()) ||
			strings.Contains(w.Body.String(), lateProject.ID) {
			t.Fatalf("%s must keep healthy rows and disclose the failed one: %s", endpoint, w.Body.String())
		}
		var balance usage.ProjectBalance
		if err := json.Unmarshal(response.Data[0], &balance); err != nil {
			t.Fatal(err)
		}
		if balance.PendingReviewCredits != "10.000" || balance.PendingReviewCalls != 1 ||
			balance.PendingReviewTokens != nil || balance.Spendable != "5.000" {
			t.Fatalf("%s historical reserves and balance: %+v", endpoint, balance)
		}
	}
	path := "/api/v1/teacher/projects/"
	view := projectResponse[usage.ProjectUsage](t, f.get(path+completeID.String()+"/usage?month="+beijingMonth(oldMonth), teacher), 200)
	if len(view.Members) != 1 || view.Members[0].UserID != stopped.String() ||
		view.Members[0].Quota != "40.000" || view.Members[0].Available != "5.000" || view.Allocated != "40.000" ||
		view.Members[0].StudentStatus != "disabled" || view.Members[0].IsStudent ||
		view.Members[0].PendingReviewCredits != "10.000" || view.Members[0].PendingReviewCalls != 1 ||
		view.Members[0].PendingReviewTokens != nil {
		t.Fatalf("historical student allocations/status/cap: %+v", view)
	}
	historicalKeys := view.Members[0].Keys
	if len(historicalKeys) != 1 || historicalKeys[0].ID != oldKeyID.String() ||
		!historicalKeys[0].PendingReview || historicalKeys[0].PendingReviewCredits != "10.000" {
		t.Fatalf("historical key must retain its backfilled reserve: %+v", historicalKeys)
	}
	expectAuthStatus(t, f.get(path+missing.ID+"/usage?month="+beijingMonth(oldMonth), teacher), 404)
	current := projectResponse[usage.ProjectUsage](t, f.get(path+completeID.String()+"/usage", teacher), 200)
	if len(current.Members) != 2 || current.Allocated != "80.000" {
		t.Fatalf("current allocations must include both members, including the disabled student: %+v", current)
	}
	if !current.PendingReview || current.PendingReviewCalls != 1 || current.PendingReviewCredits != "0.000" ||
		current.Pending != "0.000" || current.PendingReviewTokens != nil || current.Spendable != "100.000" {
		t.Fatalf("current month must count the zero-reserve review without borrowing the historical hold: %+v", current.ProjectBalance)
	}
	for _, member := range current.Members {
		if member.UserID != stopped.String() {
			continue
		}
		if !member.PendingReview || member.PendingReviewCalls != 1 || member.PendingReviewCredits != "0.000" ||
			member.PendingReviewTokens != nil || member.Available != "70.000" {
			t.Fatalf("current member zero-reserve review: %+v", member)
		}
		if len(member.Keys) != 1 || member.Keys[0].ID != oldKeyID.String() ||
			!member.Keys[0].PendingReview || member.Keys[0].PendingReviewCredits != "0.000" {
			t.Fatalf("current key must retain its own zero-reserve review: %+v", member.Keys)
		}
		return
	}
	t.Fatalf("missing member with the zero-reserve review: %+v", current.Members)
}

func TestTeacherMemberQuotaAndMentorRemovalHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, firstTeacher := f.account(t, "teacher")
	_, secondTeacher := f.account(t, "teacher")
	student, _ := f.account(t, "student")
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, student)
	org := createProjectOrganization(t, f, firstTeacher, "额度并发组织")
	project := createQuotaProject(t, f, firstTeacher, org.ID, "额度并发项目")
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,40000,now())`, project.ID, student)
	path := "/teacher/projects/" + project.ID
	assignment := path + "/mentors/" + student.String()
	expectAuthStatus(t, projectWrite(f, http.MethodPost, assignment, firstTeacher, nil), 204)
	change := func(teacher, month, before, after string) *httptest.ResponseRecorder {
		return projectWrite(f, http.MethodPatch, path+"/members/"+student.String()+"/monthly-credit-quota", teacher, map[string]string{
			"expected_monthly_credits": before, "monthly_credits": after, "month": month,
		})
	}
	now := time.Now()
	thisMonth := beijingMonth(now)
	expectAuthStatus(t, change(firstTeacher, beijingMonth(now.AddDate(0, -1, 0)), "40", "60"), 409)
	expectAuthStatus(t, projectWrite(f, http.MethodPatch, path+"/members/"+student.String()+"/monthly-credit-quota",
		firstTeacher, map[string]string{"monthly_credits": "60"}), 400)

	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(f.ctx, `SELECT id FROM projects WHERE id=$1 FOR NO KEY UPDATE`, project.ID); err != nil {
		t.Fatal(err)
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	go func() { results <- change(secondTeacher, thisMonth, "40", "60") }()
	go func() { results <- projectWrite(f, http.MethodDelete, assignment, firstTeacher, nil) }()
	select {
	case early := <-results:
		t.Fatalf("both writes must wait for the project lock, got %d", early.Code)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	receive := func() *httptest.ResponseRecorder {
		t.Helper()
		select {
		case w := <-results:
			return w
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent project writes did not complete")
			return nil
		}
	}
	expectAuthStatus(t, receive(), 204)
	expectAuthStatus(t, receive(), 204)

	go func() { results <- change(firstTeacher, thisMonth, "60", "70") }()
	go func() { results <- change(secondTeacher, thisMonth, "60", "80") }()
	first, second := receive(), receive()
	if first.Code == 409 {
		first, second = second, first
	}
	expectAuthStatus(t, first, 204)
	expectAuthStatus(t, second, 409)
	if !strings.Contains(second.Body.String(), "current_monthly_credits") {
		t.Fatalf("old member value conflict must identify the current balance: %s", second.Body.String())
	}
	var template, monthly, allocated, audits, assignments int64
	err = f.db.QueryRowContext(f.ctx, `SELECT pm.monthly_credit_quota_milli,mb.quota_milli,pb.allocated_milli,
		(SELECT count(*) FROM quota_adjustment_audits a WHERE a.project_id=pm.project_id AND a.owner_id=pm.user_id),
		(SELECT count(*) FROM project_mentor_assignments a WHERE a.project_id=pm.project_id AND a.user_id=pm.user_id)
		FROM project_members pm JOIN project_member_month_credit_buckets mb USING(project_id,user_id)
		JOIN project_month_credit_buckets pb ON pb.project_id=pm.project_id AND pb.month=mb.month
		WHERE pm.project_id=$1 AND pm.user_id=$2 AND mb.month=$3`,
		project.ID, student, usage.Month(now)).Scan(&template, &monthly, &allocated, &audits, &assignments)
	if err != nil || (template != 70000 && template != 80000) || template != monthly || template != allocated || audits != 2 || assignments != 0 {
		t.Fatalf("member quota after competing writes: template=%d month=%d allocation=%d audits=%d assignments=%d err=%v",
			template, monthly, allocated, audits, assignments, err)
	}
}

func TestTeacherOrganizationAndMentorApplicationScopeHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, teacher := f.account(t, "teacher")
	_, secondTeacher := f.account(t, "teacher")
	mentorID, _ := f.account(t, "student")
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, mentorID)
	mentor, _, err := f.manager.IssueAccessToken(mentorID, "mentor")
	if err != nil {
		t.Fatal(err)
	}
	allowed := createProjectOrganization(t, f, teacher, "已有导师指派")
	hidden := createProjectOrganization(t, f, teacher, "仅有学生成员")
	anchor := createQuotaProject(t, f, teacher, allowed.ID, "已指派项目")
	target := createQuotaProject(t, f, teacher, allowed.ID, "待申请项目")
	foreign := createQuotaProject(t, f, teacher, hidden.ID, "范围外项目")
	anchorAssignment := "/teacher/projects/" + anchor.ID + "/mentors/" + mentorID.String()
	expectAuthStatus(t, projectWrite(f, http.MethodPost, anchorAssignment, teacher, nil), 204)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now())`, hidden.ID, mentorID)

	orgs := projectResponse[[]controlplane.OrganizationView](t, f.get("/api/v1/mentor/organizations", mentor), 200)
	if len(orgs) != 1 || orgs[0].ID != allowed.ID {
		t.Fatalf("mentor organization scope: %+v", orgs)
	}
	mentorProjects := "/api/v1/mentor/organizations/"
	expectMentorNotInOrganization(t, f.get(mentorProjects+hidden.ID+"/projects", mentor), hidden.ID, hidden.Name, foreign.ID, foreign.Name)
	expectAuthStatus(t, f.get("/api/v1/mentor/projects/"+target.ID+"/usage", mentor), http.StatusNotFound)
	projects := projectResponse[[]controlplane.ProjectView](t, f.get(mentorProjects+allowed.ID+"/projects", mentor), 200)
	if len(projects) != 2 {
		t.Fatalf("available project metadata: %+v", projects)
	}
	for _, entry := range projects {
		if (entry.ID == target.ID && (entry.IsResponsible || entry.MonthlyCreditQuota != "")) ||
			(entry.ID == anchor.ID && (!entry.IsResponsible || entry.MonthlyCreditQuota != "100.000")) {
			t.Fatalf("project quota scope: %+v", projects)
		}
	}
	applicationPath := "/mentor/project-applications"
	expectMentorNotInOrganization(t, projectWrite(f, http.MethodPost, applicationPath, mentor,
		map[string]string{"project_id": foreign.ID}), foreign.ID, foreign.Name)
	expectMentorNotInOrganization(t, f.get("/api/v1/mentor/projects/"+foreign.ID+"/usage", mentor),
		foreign.ID, foreign.Name)
	app := projectResponse[controlplane.MentorProjectApplicationView](t,
		projectWrite(f, http.MethodPost, applicationPath, mentor, map[string]string{"project_id": target.ID}), 201)
	approve := "/teacher/mentor-project-applications/" + app.ID + "/approve"
	orgPath := "/teacher/organizations/" + allowed.ID
	off := projectResponse[controlplane.OrganizationView](t, projectWrite(f, http.MethodPatch, orgPath, secondTeacher, map[string]any{
		"status": "inactive", "expected_updated_at": allowed.UpdatedAt,
	}), 200)
	expectAuthStatus(t, projectWrite(f, http.MethodPatch, orgPath, teacher, map[string]any{
		"name": "教师草稿", "status": "active", "expected_updated_at": allowed.UpdatedAt,
	}), 409)
	renamed := projectResponse[controlplane.OrganizationView](t, projectWrite(f, http.MethodPatch, orgPath, teacher, map[string]any{
		"name": "教师草稿", "expected_updated_at": off.UpdatedAt,
	}), 200)
	if renamed.Status != "inactive" || renamed.Name != "教师草稿" {
		t.Fatalf("saving explicit fields must keep the current stopped state: %+v", renamed)
	}
	expectAuthStatus(t, projectWrite(f, http.MethodPost, approve, teacher, nil), 409)
	f.exec(t, `UPDATE organizations SET status='active' WHERE id=$1`, allowed.ID)
	f.exec(t, `UPDATE projects SET status='inactive' WHERE id=$1`, target.ID)
	expectAuthStatus(t, projectWrite(f, http.MethodPost, approve, teacher, nil), 409)
	f.exec(t, `UPDATE projects SET status='active' WHERE id=$1`, target.ID)
	f.exec(t, `UPDATE mentor_profiles SET status='disabled' WHERE user_id=$1`, mentorID)
	expectAuthStatus(t, projectWrite(f, http.MethodPost, approve, teacher, nil), 409)
	f.exec(t, `UPDATE mentor_profiles SET status='active' WHERE user_id=$1`, mentorID)
	expectAuthStatus(t, projectWrite(f, http.MethodDelete, anchorAssignment, teacher, nil), 204)
	expectAuthStatus(t, projectWrite(f, http.MethodPost, approve, teacher, nil), 409)
	expectAuthStatus(t, projectWrite(f, http.MethodPost, anchorAssignment, teacher, nil), 204)
	expectAuthStatus(t, projectWrite(f, http.MethodPost, approve, teacher, nil), 204)
	expectAuthStatus(t, f.get("/api/v1/mentor/projects/"+target.ID+"/usage", mentor), 200)
}
