package usage

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTeacherStudentUsageCallsPostgres(t *testing.T) {
	ctx, db := newBeichenLedgerTestDB(t)
	exec := func(query string, args ...any) {
		t.Helper()
		ledgerTestExec(t, ctx, db, query, args...)
	}
	student, org, project, key, model := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	month := Month(time.Date(2025, 2, 10, 0, 0, 0, 0, shanghai))
	exec(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Usage student','usage-calls@example.test','fixture','student',now(),now())`, student)
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Usage school',now(),now())`, org)
	exec(`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
		VALUES($1,$2,'Usage project',100000,now(),now())`, project, org)
	exec(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,100000,'2025-01-01T00:00:00Z')`, project, student)
	exec(`INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
		VALUES($1,$2,$3,'Historical Key','active',digest($1::uuid::text,'sha256'),'fixture',now(),
		'2025-01-01T00:00:00Z','2025-01-01T00:00:00Z')`, key, project, student)
	exec(`INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'usage-model','Usage model','active',1000,now(),now())`, model)

	insertCall := func(id uuid.UUID, created time.Time, billing, outcome, beichenState string,
		credits, baseCredits, baseSource, multiplier, details string,
		prompt, completion, total, cacheRead, cacheMiss, cacheWrite any, usageState string) {
		t.Helper()
		exec(`INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
			organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,
			multiplier_milli,credit_milli,billing_state,outcome,beichen_dispatch_kind,beichen_state,
			beichen_credit_exact,beichen_base_credits,beichen_base_source,beichen_school_multiplier,pricing_detail,
			created_at,prompt_tokens,completion_tokens,total_tokens,cache_hit_tokens,cache_miss_tokens,cache_write_tokens,usage_state)
			VALUES($1,$1::uuid::text,$2,$3,$4,$5,$6,$7,'Usage school','Usage project','Usage student','Historical Key',
			'Usage model','openai_responses','/v1/responses',1000,1100,$8,$9,'beichen',$10,
			NULLIF($11,'')::numeric,NULLIF($12,'')::numeric,NULLIF($13,''),NULLIF($14,'')::numeric,$15::jsonb,
			$16,$17,$18,$19,$20,$21,$22,$23)`,
			id, month, org, project, student, key, model, billing, outcome, beichenState,
			credits, baseCredits, baseSource, multiplier, details, created,
			prompt, completion, total, cacheRead, cacheMiss, cacheWrite, usageState)
	}

	successID, failedID, responseID, credentialID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	successAt := month.Add(2 * time.Hour)
	failedAt := month.Add(time.Hour)
	insertCall(successID, successAt, "charged", "succeeded", "charged", "1.100", "1.000",
		"receipt_actual_cost", "1.10", `{"amount_source":"receipt_actual_cost","base_credits":"1.000"}`,
		100, 20, 120, 30, 70, 0, "reported")
	insertCall(failedID, failedAt, "failed", "upstream_failed", "released", "", "", "", "", `{}`,
		nil, 2, 2, nil, nil, nil, "partial")
	exec(`INSERT INTO beichen_receipt_response_claims(response_id,first_call_id) VALUES($1,$2)`, responseID, successID)
	exec(`UPDATE gateway_calls SET beichen_receipt_response_id=$2,beichen_receipt_api_key_id=42,
		beichen_dispatch_credential_id=$3,beichen_dispatch_model='upstream-model',sent_at=$4,finalized_at=$4 WHERE id=$1`,
		successID, responseID, credentialID, successAt)
	exec(`INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,api_key_id,model,occurred_at,
		actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied,base_credits,school_multiplier)
		VALUES(1,$1,$2,$3,42,'upstream-model',$4,0.011,70,20,30,0,1.100,true,1.000,1.10)`,
		successID, credentialID, responseID, successAt)

	store := NewStore(db)
	scope := TeacherStudentUsageScope{Month: month, ProjectID: uuid.NullUUID{UUID: project, Valid: true}}
	query := TeacherStudentUsageCallsQuery{TeacherStudentUsageScope: scope, APIKeyID: key,
		ModelID: "usage-model", Limit: 1}
	first, err := store.TeacherStudentUsageCalls(ctx, student, query)
	if err != nil || len(first.Items) != 1 || first.NextCursor == nil {
		t.Fatalf("first call page = %+v, %v", first, err)
	}
	call := first.Items[0]
	if call.ID != successID.String() || call.ModelID != "usage-model" || call.ChargedCredits == nil || *call.ChargedCredits != "1.1" ||
		call.BaseCredits == nil || *call.BaseCredits != "1" || call.BaseSource == nil || *call.BaseSource != "receipt_actual_cost" ||
		call.SchoolMultiplier == nil || *call.SchoolMultiplier != "1.10" || call.ActualCost == nil || *call.ActualCost != "0.011" ||
		call.AmountSource == nil || *call.AmountSource != "receipt_actual_cost" || call.ReceiptApplied == nil || !*call.ReceiptApplied {
		t.Fatalf("single-call receipt evidence is incomplete: %+v", call)
	}
	if call.Tokens.Input == nil || *call.Tokens.Input != "70" || call.Tokens.Output == nil || *call.Tokens.Output != "20" ||
		call.Tokens.CacheRead == nil || *call.Tokens.CacheRead != "30" || call.Tokens.CacheWrite == nil || *call.Tokens.CacheWrite != "0" ||
		call.Tokens.Total == nil || *call.Tokens.Total != "120" {
		t.Fatalf("single-call token evidence changed: %+v", call.Tokens)
	}

	cursor, err := DecodeCursor(*first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	query.Cursor = cursor
	second, err := store.TeacherStudentUsageCalls(ctx, student, query)
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != failedID.String() ||
		second.Items[0].ChargedCredits != nil || second.Items[0].Tokens.Total == nil || *second.Items[0].Tokens.Total != "2" {
		t.Fatalf("failed call must stay uncharged while known tokens remain visible: %+v, %v", second, err)
	}

	studentUsage, err := store.StudentUsage(ctx, student, month)
	if err != nil {
		t.Fatal(err)
	}
	teacherUsage, err := store.TeacherStudentUsage(ctx, student, scope)
	if err != nil {
		t.Fatal(err)
	}
	if studentUsage.Totals.Credits != teacherUsage.Totals.Credits || studentUsage.Totals.Calls != teacherUsage.Totals.Calls ||
		!reflect.DeepEqual(studentUsage.Totals.Tokens, teacherUsage.Totals.Tokens) {
		t.Fatalf("same-month student/teacher totals disagree: student=%+v teacher=%+v", studentUsage.Totals, teacherUsage.Totals)
	}
	recent, err := store.StudentRecentCallsWindow(ctx, student, "all", nil, nil, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range recent.Items {
		if call.ID == failedID.String() {
			if call.Credits != nil || call.Tokens.Total == nil || *call.Tokens.Total != "2" {
				t.Fatalf("failed call showed a debit or lost known Token total: %+v", call)
			}
			return
		}
	}
	t.Fatalf("failed call %s missing from student's recent calls: %+v", failedID, recent.Items)
}
