package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestBeichenPendingRetiredActionsHTTPPostgres(t *testing.T) {
	t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", "72h")
	t.Setenv("NEBULA_TERMINAL_PENDING_POLICY", "known_only")
	f := newUsageHTTPFixture(t)
	_, teacher := f.account(t, "teacher")
	studentID, student := f.account(t, "student")
	mentorID, _ := f.account(t, "student")
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES (gen_random_uuid(),$1,now(),now())`, mentorID)
	mentor, _, err := f.manager.IssueAccessToken(mentorID, "mentor")
	if err != nil {
		t.Fatal(err)
	}
	var provider uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM providers WHERE base_url='https://api.beichenapi.com'`).Scan(&provider); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO maintenance_state(id,name,last_success_at,created_at,updated_at)
		VALUES (gen_random_uuid(),'beichen-pending-settlement',now(),now(),now())`)

	base := "/api/v1/teacher/providers/" + provider.String() + "/beichen"
	read := func(t *testing.T, token string) *httptest.ResponseRecorder {
		t.Helper()
		w := f.get(base+"/reconciliation?range=day", token)
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("unexpected GET cache policy: %v", w.Header())
		}
		return w
	}
	checkRetiredPosts := func(t *testing.T) {
		t.Helper()
		for _, old := range []struct{ path, body string }{
			{"/pending-audit", `{"apply":false,"limit":200,"offset":0}`},
			{"/pending-audit", `{"apply":true,"limit":200,"offset":200,"preview_token":"e6e402819d888f133894d03c18dc9c77e78cd0b74d5323491f4875cad0e1604fa"}`},
			{"/resolve-terminal-pending", `{"confirm":true}`},
		} {
			for _, caller := range []struct {
				token string
				want  int
			}{
				{teacher, http.StatusGone}, {teacher, http.StatusGone},
				{student, http.StatusForbidden}, {mentor, http.StatusForbidden}, {"", http.StatusUnauthorized},
			} {
				req := httptest.NewRequest(http.MethodPost, "https://school.example"+base+old.path, strings.NewReader(old.body)).WithContext(f.ctx)
				req.Header.Set("Content-Type", "application/json")
				if caller.token != "" {
					req.Header.Set("Authorization", "Bearer "+caller.token)
				}
				f.trace.take()
				w := httptest.NewRecorder()
				f.handler.ServeHTTP(w, req)
				if w.Code != caller.want || w.Header().Get("Cache-Control") != "private, no-store" ||
					(caller.want == http.StatusGone && !strings.Contains(w.Body.String(), "BEICHEN_PENDING_ACTION_RETIRED")) {
					t.Fatalf("%s HTTP %d (want %d), headers %v, body %s", old.path, w.Code, caller.want, w.Header(), w.Body)
				}
				for _, statement := range f.trace.take() {
					if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(statement)), "SELECT ") ||
						strings.Contains(statement, "gateway_calls") || strings.Contains(statement, "beichen_pending_settlements") {
						t.Fatalf("retired action ran a non-authentication query: %s", statement)
					}
				}
			}
		}
	}

	t.Run("empty", func(t *testing.T) {
		before := pendingRetirementLedgerSnapshot(t, f)
		status := readUsageHTTPData[beichen.ReconciliationReport](t, read(t, teacher)).PendingSettlement
		if status.State != "running" || status.WindowSeconds != 259200 || status.PendingCalls != 0 || status.LastScanAt == nil {
			t.Fatalf("empty queue: %+v", status)
		}
		checkRetiredPosts(t)
		if after := pendingRetirementLedgerSnapshot(t, f); before != after {
			t.Fatal("reads or old actions changed the empty ledger")
		}
	})

	org, project, key, credential := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	month := usage.Month(time.Now())
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES ($1,'School',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,created_at,updated_at) VALUES ($1,$2,'Project',now(),now())`, project, org)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,created_at,updated_at)
		VALUES ($1,$2,$3,'Fixture',now(),now())`, key, project, studentID)
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
		VALUES ($1,$2,'Fixture','fixture',now(),now())`, credential, provider)
	f.exec(t, `
WITH project_balance AS (
	INSERT INTO project_month_credit_buckets(id,project_id,month,quota_milli,charged_milli,pending_milli,created_at,updated_at)
	VALUES (gen_random_uuid(),$1,$4,100000,1234,200,now(),now())
), member_balance AS (
	INSERT INTO project_member_month_credit_buckets(id,project_id,user_id,month,quota_milli,charged_milli,pending_milli,created_at,updated_at)
	VALUES (gen_random_uuid(),$1,$2,$4,80000,1234,200,now(),now())
)
INSERT INTO api_key_month_credit_buckets(id,api_key_id,project_id,month,quota_milli,charged_milli,pending_milli,created_at,updated_at)
VALUES (gen_random_uuid(),$3,$1,$4,80000,1234,200,now(),now())`, project, studentID, key, month)

	f.exec(t, `
WITH reviews AS (
	INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
	 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
	 created_at,sent_at,finalized_at,outcome,billing_state,usage_state,prompt_tokens,beichen_dispatch_kind,
	 beichen_dispatch_credential_id,beichen_dispatch_model,beichen_dispatch_at,beichen_state,beichen_review_reason,unresolved_credit_milli)
	SELECT gen_random_uuid(),'fixture-'||n,$1,$2,$3,$4,$5,gen_random_uuid(),CASE WHEN n=1 THEN $6::uuid END,
	 'School','Project','Student','Key','Model','openai_responses','/v1/responses',1000,0,
	 now()-interval '4 days',now()-interval '4 days',now()-interval '4 days','outcome_unknown','failed','interrupted',10,
	 'beichen',$7,'upstream',now()-interval '4 days','pending_review','missing_terminal_usage',10
	FROM generate_series(1,2) AS n RETURNING id,request_id
)
INSERT INTO beichen_pending_settlements(call_id,policy_version,pending_since,deadline_at,state,
	next_attempt_at,review_reason,consecutive_failures,error_code)
SELECT id,'beichen-evidence-close-v1',now()-interval '4 days',now()-interval '24 hours','retry',
	now()+interval '3 minutes','missing_terminal_usage',2,'postgres_23514'
FROM reviews WHERE request_id='fixture-1'`, month, org, project, studentID, key, provider, credential)

	t.Run("backlog", func(t *testing.T) {
		before := pendingRetirementLedgerSnapshot(t, f)
		for _, token := range []string{student, mentor} {
			w := read(t, token)
			if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "pending_settlement") {
				t.Fatalf("private queue leaked: HTTP %d %s", w.Code, w.Body)
			}
		}
		report := readUsageHTTPData[beichen.ReconciliationReport](t, read(t, teacher))
		status := report.PendingSettlement
		if report.Coverage.PendingCalls != 0 || status.State != "retrying" || status.PendingCalls != 2 ||
			status.OverdueCalls != 1 || status.RetryingCalls != 1 || status.NextRetryAt == nil {
			t.Fatalf("current queue should include older pending reviews even in today's report: %+v", status)
		}
		checkRetiredPosts(t)
		if after := pendingRetirementLedgerSnapshot(t, f); before != after {
			t.Fatal("reads or replayed POSTs changed calls, reserves, month buckets, receipts or audit")
		}
	})
}

func pendingRetirementLedgerSnapshot(t *testing.T, f *usageHTTPFixture) string {
	t.Helper()
	var snapshots []string
	for _, table := range []string{
		"gateway_calls", "gateway_call_finalizations", "gateway_call_turns", "beichen_call_receipts",
		"beichen_receipt_response_claims", "beichen_upstream_usage_rows", "beichen_pending_settlements",
		"project_month_credit_buckets", "project_member_month_credit_buckets", "api_key_month_credit_buckets",
		"monthly_usage_cube", "quota_adjustment_audits", "maintenance_state",
	} {
		var snapshot string
		err := f.db.QueryRowContext(f.ctx, `SELECT COALESCE(string_agg(row_data,'|' ORDER BY row_data),'') FROM
			(SELECT to_jsonb(r)::text || ':' || r.xmin::text AS row_data FROM `+table+` r) snapshot`).Scan(&snapshot)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		snapshots = append(snapshots, snapshot)
	}
	return strings.Join(snapshots, "\n")
}
