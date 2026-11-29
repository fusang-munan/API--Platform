package usage

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
)

func TestUsageJSONContractUsesSnakeCase(t *testing.T) {
	t.Parallel()
	reviewTokens := "9007199254740993"
	raw, err := json.Marshal(ProjectUsage{
		ProjectID: "project", ProjectName: "Project",
		ProjectBalance: ProjectBalance{
			Month: "2024-02", Quota: "20.000", Spendable: "18.300", Pending: "0.700", PendingReview: true,
			ProjectPendingBreakdown: ProjectPendingBreakdown{
				InFlightCredits: "0.200", PendingReviewCredits: "0.500", PendingReviewCalls: 1, PendingReviewTokens: &reviewTokens,
			},
		},
		Members: []MemberUsage{{
			UserID: "user", UserName: "User", Quota: "2.000", Available: "1.000", Pending: "0.7",
			StudentStatus: "disabled",
			Keys:          []KeyMemberUsage{{ID: "key", Used: "1.000", Models: []ProjectModelUsage{{UsageSlice: UsageSlice{ID: "model", Name: "Free"}}}}},
			FreeModels:    []UsageSlice{{ID: "model", Name: "Free", Credits: "0.000", Calls: 3}},
		}},
		Models: []ProjectModelUsage{}, FreeModels: []UsageSlice{{ID: "model", Name: "Free", Credits: "0.000", Calls: 3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Count(text, `"beichen_actual_cost":null`) != 2 || strings.Count(text, `"beichen_unmatched_calls":0`) != 2 {
		t.Fatalf("missing receipt fields on member or key model: %s", text)
	}
	for _, field := range []string{
		`"project_id"`, `"project_name"`, `"quota":"20.000"`, `"members"`, `"user_id"`, `"pending":"0.7"`,
		`"keys"`, `"models"`, `"free_models"`, `"calls":3`,
		`"month":"2024-02"`, `"spendable":"18.300"`, `"pending_review":true`, `"in_flight_credits":"0.200"`,
		`"pending_review_credits":"0.500"`, `"pending_review_calls":1`, `"pending_review_tokens":"9007199254740993"`,
		`"pending_review_tokens":null`, `"student_status":"disabled"`,
	} {
		if !strings.Contains(text, field) {
			t.Fatalf("missing %s in %s", field, text)
		}
	}
	for _, legacy := range []string{`"ProjectID"`, `"Quota"`, `"Members"`, `"Models"`, `"ProjectBalance"`, `"ProjectPendingBreakdown"`} {
		if strings.Contains(text, legacy) {
			t.Fatalf("legacy field %s leaked in %s", legacy, text)
		}
	}
}

func TestProjectUsageIncludesMemberPendingCredits(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	project, member := uuid.New(), uuid.New()
	month := Month(time.Date(2024, 2, 15, 0, 0, 0, 0, time.UTC))
	monthEnd := MonthEnd(month)
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(projectBalanceSQL)).WithArgs(project, month, false, monthEnd).
		WillReturnRows(sqlmock.NewRows([]string{"quota", "allocated", "charged", "pending", "inflight", "review", "review_calls", "review_tokens", "spendable", "available", "minimum"}).
			AddRow("10", "5", "1.25", "0.7", "0.2", "0.5", 1, nil, "8.05", "5", 5000))
	mock.ExpectQuery(`SELECT name FROM projects WHERE id=\$1`).WithArgs(project).
		WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("测试项目"))
	mock.ExpectQuery(`SELECT u.id,u.name,m.quota`).WithArgs(project, month, false, monthEnd, "8.050").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "quota", "available", "charged", "pending", "inflight", "review", "review_calls", "review_tokens", "student_status"}).
			AddRow(member, "测试学生", 5000, "3.05", "1.25", "0.7", "0.2", "0.5", 1, nil, "active"))
	mock.ExpectQuery(`SELECT c.user_id,m.model_id,c.model_name,sum`).WithArgs(project, month).
		WillReturnRows(sqlmock.NewRows([]string{"user", "model", "name", "calls"}))
	mock.ExpectQuery(`SELECT k.owner_user_id,k.id,k.name,k.status`).WithArgs(project, month, false).
		WillReturnRows(sqlmock.NewRows([]string{"user", "key", "name", "status", "used", "review"}))
	mock.ExpectQuery(regexp.QuoteMeta(projectModelUsageSQL)).WithArgs(project, month).
		WillReturnRows(sqlmock.NewRows([]string{"user", "key", "model", "name", "credits", "calls", "actual", "unmatched", "base", "booked", "factor", "source"}))
	mock.ExpectCommit()
	got, err := NewStore(db).ProjectUsage(context.Background(), project, month)
	if err != nil || len(got.Members) != 1 {
		t.Fatalf("成员待核金额未保留: %+v, err=%v", got, err)
	}
	m := got.Members[0]
	if m.Pending != "0.700" || m.Available != "3.050" || m.Quota != "5.000" || !m.IsStudent ||
		m.InFlightCredits != "0.200" || m.PendingReviewCredits != "0.500" || !m.PendingReview ||
		m.PendingReviewCalls != 1 || m.PendingReviewTokens != nil {
		t.Fatalf("成员预留分项或可用额不正确: %+v", m)
	}
	if got.ProjectName != "测试项目" || got.Spendable != "8.050" || got.Pending != m.Pending || !got.PendingReview {
		t.Fatalf("项目汇总预留或可用额不正确: %+v", got.ProjectBalance)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCallAndInputJSONContractsUseSnakeCase(t *testing.T) {
	t.Parallel()
	for _, value := range []any{CallLog{RequestID: "request", APIKeyID: "key", BillingState: "charged"}, InputMonitorItem{CallID: "call", ContentBytes: 42}} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if strings.Contains(text, `"RequestID"`) || strings.Contains(text, `"CallID"`) || strings.Contains(text, `"ContentBytes"`) {
			t.Fatalf("Go field name leaked in %s", text)
		}
	}
}

func TestSummarizeMemberFreeModelsEqualsMemberSums(t *testing.T) {
	t.Parallel()
	members := []MemberUsage{
		{FreeModels: []UsageSlice{{ID: "model-a", Name: "A", Credits: "0.000", Calls: 2}, {ID: "model-b", Name: "B", Credits: "0.000", Calls: 1}}},
		{FreeModels: []UsageSlice{{ID: "model-a", Name: "A", Credits: "0.000", Calls: 3}}},
	}
	totals := summarizeMemberFreeModels(members)
	if len(totals) != 2 || totals[0].ID != "model-a" || totals[0].Calls != 5 || totals[1].ID != "model-b" || totals[1].Calls != 1 {
		t.Fatalf("unexpected free model totals: %#v", totals)
	}
}

func TestMentorCallLogsDisplaysExactCreditsAndPendingReview(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	mentorID := uuid.New()
	now := time.Now()
	rows := sqlmock.NewRows([]string{
		"id", "request_id", "project_id", "project_name", "user_id", "user_name", "api_key_id", "api_key_name",
		"model_id", "model_name", "provider_name", "protocol", "path", "multiplier", "credits",
		"billing_state", "outcome", "error_category", "error_message", "created_at",
	})
	rows.AddRow(uuid.New(), "exact", uuid.New(), "Project", uuid.New(), "Student", uuid.New(), "Key",
		"model", "Model", "Provider", "anthropic", "/v1/messages", 1000, "0.00000000000001", "charged", "succeeded", "", "", now)
	rows.AddRow(uuid.New(), "pending", uuid.New(), "Project", uuid.New(), "Student", uuid.New(), "Key",
		"model", "Model", "Provider", "anthropic", "/v1/messages", 1000, "0", "pending_review", "pending_review", "", "", now)
	rows.AddRow(uuid.New(), "legacy", uuid.New(), "Project", uuid.New(), "Student", uuid.New(), "Key",
		"model", "Model", "Provider", "anthropic", "/v1/messages", 1000, "1.2", "charged", "succeeded", "", "", now)
	mock.ExpectQuery(regexp.QuoteMeta(callDisplayCreditsSQL)+","+regexp.QuoteMeta(callDisplayBillingSQL)+","+regexp.QuoteMeta(callDisplayOutcomeSQL)).
		WithArgs(mentorID, 51).WillReturnRows(rows)

	logs, err := NewStore(database).MentorCallLogs(context.Background(), mentorID, LogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.Items) != 3 || logs.Items[0].Credits != "0.00000000000001" || logs.Items[2].Credits != "1.200" ||
		logs.Items[1].Credits != "0.000" || logs.Items[1].BillingState != "pending_review" || logs.Items[1].Outcome != "pending_review" {
		t.Fatalf("unexpected call logs: %#v", logs.Items)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestApproveKeyBindsProjectBucketMonth(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	store := NewStore(database)
	teacherID, keyID, projectID, ownerID, organizationID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	month := Month(time.Now())

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT project_id FROM api_keys WHERE id=$1`)).
		WithArgs(keyID).
		WillReturnRows(sqlmock.NewRows([]string{"project_id"}).AddRow(projectID))
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT p.organization_id FROM projects p JOIN organizations o ON o.id=p.organization_id WHERE p.id=$1 AND p.status='active' AND o.status='active' FOR UPDATE OF p FOR SHARE OF o`)).
		WithArgs(projectID).
		WillReturnRows(sqlmock.NewRows([]string{"organization_id"}).AddRow(organizationID))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT true FROM active_project_mentors WHERE project_id=$1 AND user_id=$2 FOR SHARE`)).
		WithArgs(projectID, teacherID).
		WillReturnRows(sqlmock.NewRows([]string{"allowed"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT owner_user_id FROM api_keys WHERE id=$1 AND project_id=$2 AND status='pending_mentor' FOR UPDATE`)).
		WithArgs(keyID, projectID).
		WillReturnRows(sqlmock.NewRows([]string{"owner_user_id"}).AddRow(ownerID))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO project_month_credit_buckets`)).
		WithArgs(projectID, month, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT quota_milli,allocated_milli FROM project_month_credit_buckets WHERE project_id=$1 AND month=$2 FOR UPDATE`)).
		WithArgs(projectID, month).
		WillReturnRows(sqlmock.NewRows([]string{"quota_milli", "allocated_milli"}).AddRow(int64(20_000_000), int64(0)))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT monthly_credit_quota_milli,teacher_quota_assigned FROM project_members WHERE project_id=$1 AND user_id=$2`)).
		WithArgs(projectID, ownerID).
		WillReturnRows(sqlmock.NewRows([]string{"monthly_credit_quota_milli", "teacher_quota_assigned"}).AddRow(int64(500000), true))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE api_keys SET monthly_credit_quota_milli=0,mentor_monthly_credit_quota_milli=$1,status='approved',updated_at=$2 WHERE id=$3 AND status='pending_mentor'`)).
		WithArgs(int64(500_000), sqlmock.AnyArg(), keyID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,$3) ON CONFLICT(organization_id,user_id) DO NOTHING`)).
		WithArgs(organizationID, ownerID, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at) VALUES(gen_random_uuid(),$1,$2,$3,$4) ON CONFLICT(project_id,user_id) DO UPDATE SET monthly_credit_quota_milli=EXCLUDED.monthly_credit_quota_milli`)).
		WithArgs(projectID, ownerID, int64(500_000), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE project_month_credit_buckets pb`)).
		WithArgs(projectID, month, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO project_member_month_credit_buckets`)).
		WithArgs(projectID, ownerID, month, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO api_key_month_credit_buckets(id,api_key_id,project_id,month,quota_milli,allocation_active,charged_milli,pending_milli,created_at,updated_at) VALUES(gen_random_uuid(),$1,$2,$3,0,true,0,0,$4,$4) ON CONFLICT(api_key_id,month) DO UPDATE SET quota_milli=0,allocation_active=true,updated_at=EXCLUDED.updated_at`)).
		WithArgs(keyID, projectID, month, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,comment,created_at) VALUES(gen_random_uuid(),$1,$2,'mentor_approved',NULLIF($3,''),$4)`)).
		WithArgs(keyID, teacherID, "", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	approvedOwnerID, err := store.ApproveKey(context.Background(), teacherID, keyID, 100_000, "")
	if err != nil {
		t.Fatalf("approve key: %v", err)
	}
	if approvedOwnerID != ownerID {
		t.Fatalf("approved owner = %s, want %s", approvedOwnerID, ownerID)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRunMaintenanceUsesTypedHeartbeatParameters(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	store := NewStore(database)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT pg_try_advisory_lock($1)`)).
		WithArgs(int64(7_823_409_118)).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO project_month_credit_buckets`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO project_member_month_credit_buckets`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO api_key_month_credit_buckets`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	callColumns := []string{"id", "request_id", "month", "organization_id", "project_id", "user_id", "api_key_id", "model_id",
		"organization_name", "project_name", "user_name", "api_key_name", "model_name", "multiplier_milli", "turn_id", "call_index"}
	mock.ExpectQuery(`SELECT c.id,c.request_id,c.month.*q.terminal FROM gateway_call_finalizations q JOIN gateway_calls c ON c.id=q.call_id WHERE q.retry_at<=now\(\) ORDER BY q.retry_at,q.call_id LIMIT 100`).
		WillReturnRows(sqlmock.NewRows(append(append([]string(nil), callColumns...), "terminal")))
	mock.ExpectQuery(`SELECT id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,.*call_index.*sent_at IS NOT NULL FROM gateway_calls WHERE billing_state='pending'.*AND NOT EXISTS \(SELECT 1 FROM gateway_call_finalizations q WHERE q.call_id=gateway_calls.id\) ORDER BY lease_expires_at LIMIT 100`).
		WillReturnRows(sqlmock.NewRows(append(callColumns, "sent")))
	mock.ExpectExec(`INSERT INTO maintenance_state`).
		WithArgs("credit-maintenance-recovery", "").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT pg_advisory_unlock($1)`)).
		WithArgs(int64(7_823_409_118)).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	if err := store.RunMaintenance(context.Background(), false); err != nil {
		t.Fatalf("run maintenance: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
