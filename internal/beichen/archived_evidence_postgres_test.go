package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestArchivedEvidenceCategoriesAndAmountsPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	key := keys[0]
	at, _ := time.Parse(time.RFC3339, "2026-11-19T15:59:59Z")
	student := uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
 VALUES ($1,'合成学生','ledger@example.test','fixture','student',now(),now())`, student)
	call := func(model, state, detail string, sent, finished time.Time) (uuid.UUID, uuid.UUID) {
		t.Helper()
		id, response := uuid.New(), uuid.New()
		execCatalogTestSQL(t, ctx, db, `
INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
 created_at,sent_at,finalized_at,outcome,billing_state,beichen_state,beichen_credit_exact,beichen_dispatch_kind,
 beichen_dispatch_credential_id,beichen_dispatch_model,pricing_detail,student_credits,actual_credits,student_cap_milli,beichen_review_reason)
VALUES($1::uuid,$1::uuid::text,$2,gen_random_uuid(),gen_random_uuid(),$3,gen_random_uuid(),gen_random_uuid(),$4,
 'School','Project','合成学生','Key',$5::text,'anthropic','/v1/messages',1000,2000,
 $6,$6,$7,'succeeded',CASE WHEN $8::text='charged' THEN 'charged' ELSE 'pending' END,$8,
 CASE WHEN $8='charged' THEN 2 END,'beichen',$9,$5::text,$10::jsonb,
 CASE WHEN $8='charged' THEN 2 END,CASE WHEN $8='charged' THEN 7 END,2000,
 CASE WHEN $8='pending_review' THEN 'missing_terminal_usage' END)`,
			id, usage.Month(sent), student, provider, model, sent, finished, state, key, detail)
		execCatalogTestSQL(t, ctx, db, `UPDATE gateway_calls SET beichen_receipt_response_id=$2,beichen_receipt_api_key_id=41 WHERE id=$1`, id, response)
		execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id) VALUES($1,$2)`, response, id)
		return id, response
	}
	_, capped := call("capped", "charged", `{"base_credits":"6.75"}`, at, at.Add(2*time.Second))
	settled, verified := call("verified", "charged", `{"base_credits":"invalid older annotation"}`, at, at.Add(2*time.Second))
	pendingCall, pending := call("pending", "pending_review", `{}`, at, at.Add(2*time.Second))
	execCatalogTestSQL(t, ctx, db, "UPDATE gateway_calls SET beichen_school_multiplier=1.10 WHERE id=$1", pendingCall)
	_, mismatch := call("mismatch", "charged", `{}`, at, at)
	_, outside := call("outside", "charged", `{}`, at.Add(-3*time.Minute), at.Add(-3*time.Minute))
	_, duplicate := call("duplicate", "charged", `{}`, at, at)
	_, _ = call("nearby", "pending_review", `{}`, at, at)
	afterMidnight := at.Add(time.Second)
	type fixture struct {
		row   int64
		model string
		id    uuid.UUID
		cost  *string
	}
	zero, positive, bad := "0", "0.025", "NaN"
	for _, f := range []fixture{
		{1, "capped", capped, &positive}, {2, "verified", verified, &zero}, {3, "pending", pending, nil},
		{4, "OTHER", mismatch, &positive}, {5, "outside", outside, nil}, {6, "duplicate", duplicate, &positive},
		{7, "duplicate", duplicate, &positive}, {8, "nearby", uuid.Nil, nil}, {9, "external", uuid.New(), &bad},
	} {
		var request any
		if f.id != uuid.Nil {
			request = "client:" + f.id.String()
		}
		insertLedgerArchive(t, ctx, db, provider, key, 13, f.row, f.model, afterMidnight, request, f.cost)
	}
	pendingAt := afterMidnight.Add(10 * time.Second)
	execCatalogTestSQL(t, ctx, db, `UPDATE gateway_calls SET sent_at=$2,finalized_at=$2::timestamptz+interval '2 seconds'
 WHERE id=$1`, pendingCall, pendingAt)
	execCatalogTestSQL(t, ctx, db, `UPDATE beichen_upstream_usage_rows SET occurred_at=$1
 WHERE upstream_user_id=13 AND row_id=3`, pendingAt)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,api_key_id,model,occurred_at,
 actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied)
 VALUES(2,$1,$2,$3,41,'verified',$4,0,0,0,0,0,2,false)`, settled, key, verified, afterMidnight)

	svc := New(db, nil)
	period := afterMidnight.Add(time.Hour)
	report, err := svc.Reconciliation(ctx, provider, "day", period)
	if err != nil {
		t.Fatal(err)
	}
	for category, want := range map[string]int64{
		archiveConflict: 2, archiveLocalCall: 2, archiveIdentity: 2, archiveCandidate: 1, archiveNoEvidence: 1,
	} {
		if got := report.UnmatchedCounts[category]; got != want {
			t.Fatalf("category %s = %d, want %d: %+v", category, got, want, report.UnmatchedUpstream)
		}
	}
	if report.UnmatchedTotal != 8 || report.PendingSettlement.PendingCalls != 2 || report.PendingSettlement.AwaitingEnrollment != 2 ||
		report.UnmatchedReasons["outside_window"] != 1 || report.UnmatchedReasons["invalid_actual_cost"] != 1 {
		t.Fatalf("账日原因或实时队列计数错误: %+v", report)
	}
	if !slices.ContainsFunc(report.UnmatchedUpstream, func(row UnmatchedUpstreamRow) bool {
		return row.Model == "outside" && reportDecimal(row.TimeOffset) == "61" && slices.Contains(row.ReasonCodes, "outside_window")
	}) {
		t.Fatal("时间窗口外的行缺少实际偏移")
	}
	filtered, err := svc.ReconciliationPage(ctx, provider, "day", "observed", "", period, archiveLocalCall)
	if err != nil || filtered.UnmatchedTotal != 8 || filtered.UnmatchedFiltered != 2 ||
		len(filtered.UnmatchedUpstream) != 2 || len(filtered.UnmatchedBreakdown) != 2 {
		t.Fatalf("分类读数及按原单位汇总错误: %+v, %v", filtered, err)
	}
	receipts, err := svc.ArchivedReceipts(ctx, provider, afterMidnight.In(beijing).Format(dayLayout), "")
	if err != nil || len(receipts.Items) != 9 {
		t.Fatalf("receipts: %+v, %v", receipts, err)
	}
	byModel := map[string]ArchivedReceipt{}
	for _, row := range receipts.Items {
		byModel[row.Model] = row
	}
	a, b, c, d := byModel["capped"], byModel["verified"], byModel["pending"], byModel["external"]
	if reportDecimal(a.ChargedCredits) != "2" || reportDecimal(a.BaseCredits) != "6.75" ||
		reportDecimal(a.ActualCost) != positive || a.DifferenceCredits != nil || a.Matched || a.SchoolStatus != "charged" ||
		!slices.Contains(a.ReasonCodes, "receipt_unverified") {
		t.Errorf("已扣未核实回执的已知金额或封顶基础积分错误: %+v", a)
	}
	if !b.Matched || reportDecimal(b.ActualCost) != "0" || reportDecimal(b.DifferenceCredits) != "2" ||
		reportDecimal(b.BaseCredits) != "7" || c.SchoolStatus != "pending" || c.ChargedCredits != nil ||
		d.ActualCost != nil || !slices.Contains(d.ReasonCodes, "invalid_actual_cost") {
		t.Errorf("零金额、待入账或坏金额隔离错误: verified=%+v pending=%+v invalid=%+v", b, c, d)
	}
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,
 provider_id,credential_id,channel,model,occurred_at,cost_details)
 SELECT 13,n,41,$1,$2,'Gemini','different-external-model',$3,'{}' FROM generate_series(10,1535) n`,
		provider, key, afterMidnight)
	first, err := svc.ReconciliationPage(ctx, provider, "day", "observed", "", period, archiveNoEvidence)
	if err != nil || first.UnmatchedTotal != 1534 || first.UnmatchedFiltered != 1527 ||
		len(first.UnmatchedUpstream) != 50 || first.UnmatchedNextCursor == nil {
		t.Fatalf("首个筛选结果应保留 1,534 笔总数及游标: total=%d filtered=%d rows=%d, %v",
			first.UnmatchedTotal, first.UnmatchedFiltered, len(first.UnmatchedUpstream), err)
	}
	next, err := svc.ReconciliationPage(ctx, provider, "day", "observed", *first.UnmatchedNextCursor, period, archiveNoEvidence)
	if err != nil || len(next.UnmatchedUpstream) != 50 || next.UnmatchedUpstream[0].RowID != "1485" {
		t.Fatalf("分类翻页重复或跳过: rows=%d, %v", len(next.UnmatchedUpstream), err)
	}
	if _, err := svc.ReconciliationPage(ctx, provider, "day", "observed", *first.UnmatchedNextCursor, period, archiveConflict); err == nil {
		t.Fatal("跨类别游标应失效")
	}
	execCatalogTestSQL(t, ctx, db, "ALTER VIEW beichen_probe_expenses_current RENAME TO unavailable_probe_expenses")
	degraded, err := svc.ReconciliationPage(ctx, provider, "day", "observed", "", period, archiveNoEvidence)
	if err != nil || degraded.UnmatchedCounts != nil || degraded.UnmatchedCategory != "" ||
		degraded.UnmatchedTotal != 1534 || len(degraded.UnmatchedUpstream) != 50 || degraded.SchoolProbeExpenses != nil {
		t.Fatalf("分类读失败时应返回原列表: total=%d category=%s, %v", degraded.UnmatchedTotal, degraded.UnmatchedCategory, err)
	}
}

func TestSchoolProbeExpensesPostgres(t *testing.T) {
	ctx, db, provider, actor, keys := newActionsPostgres(t)
	key := keys[0]
	var revision time.Time
	if err := db.QueryRowContext(ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_panel_access
 (credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
 VALUES ($1,1,41,'fixture',$2,$3)`, key, actor, revision)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_provision_channels
 (credential_id,channel,key_fingerprint,discover_ids,upstream_user_id,checked_at)
 VALUES ($1,'Gemini',sha256('fixture'::bytea),true,13,clock_timestamp())`, key)
	svc := New(db, nil)
	probeA := svc.BeginManualProbe(ctx, provider, key, revision, "probe", "anthropic")
	probeB := svc.BeginManualProbe(ctx, provider, key, revision, "probe-retry", "anthropic")
	probeC := svc.BeginManualProbe(ctx, provider, key, revision, "probe-ambiguous", "anthropic")
	resA, resB, resC := uuid.New(), uuid.New(), uuid.New()
	svc.FinishProbeReceipt(ctx, probeA, resA, 504, "upstream_error")
	svc.FinishProbeReceipt(ctx, probeB, resB, 200, "")
	svc.FinishProbeReceipt(ctx, probeC, resC, 200, "")
	count := func(query string, want int) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(ctx, query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d, want %d, err=%v", query, got, want, err)
		}
	}
	count("SELECT count(*) FROM beichen_probe_usage WHERE receipt_upstream_user_id=13 AND receipt_upstream_key_id=41 AND receipt_response_id IS NOT NULL", 3)
	at := time.Now().UTC()
	amount := "0.011"
	insertLedgerArchive(t, ctx, db, provider, key, 13, 11, "probe", at, "client:"+resA.String(), &amount)
	insertLedgerArchive(t, ctx, db, provider, key, 13, 12, "PROBE-RETRY", at, "client:"+resB.String(), nil)
	insertLedgerArchive(t, ctx, db, provider, key, 13, 13, "probe-ambiguous", at, "client:"+resC.String(), &amount)
	insertLedgerArchive(t, ctx, db, provider, key, 14, 13, "probe-ambiguous", at, "client:"+resC.String(), &amount)
	for i := 0; i < 2; i++ {
		if err := svc.reconcileProbeExpenses(ctx); err != nil {
			t.Fatal(err)
		}
	}
	count("SELECT count(*) FROM beichen_probe_expenses", 2)
	count("SELECT count(*) FROM gateway_calls", 0)
	count("SELECT count(*) FROM monthly_usage_cube", 0)
	count("SELECT count(*) FROM project_month_credit_buckets", 0)
	execCatalogTestSQL(t, ctx, db, "UPDATE beichen_upstream_usage_rows SET actual_cost=0.019 WHERE upstream_user_id=13 AND row_id=11")
	report, err := svc.Reconciliation(ctx, provider, "day", at)
	expenses := report.SchoolProbeExpenses
	if err != nil || expenses == nil || expenses.Rows != 2 || expenses.UnknownCosts != 1 || reportDecimal(expenses.KnownAmount) != "0.019" ||
		report.UnmatchedTotal != 2 || report.UnmatchedCounts[archiveConflict] != 2 || report.PendingSettlement.PendingCalls != 0 {
		t.Fatalf("探活更正、歧义或独立队列计数错误: %+v, %v", report, err)
	}
	page, err := svc.ArchivedReceipts(ctx, provider, at.In(beijing).Format(dayLayout), "")
	if err != nil || !slices.ContainsFunc(page.Items, func(row ArchivedReceipt) bool {
		return row.RowID == "11" && row.SchoolStatus == "school_probe" && row.ProbeCostCorrected &&
			reportDecimal(row.ProbeID) == probeA.String() && row.ChargedCredits == nil && row.DifferenceCredits == nil
	}) {
		t.Fatalf("逐笔探活凭证未显示: %+v, %v", page, err)
	}
	// A late student claim revokes the visible expense and does not mutate its confirmation.
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id) VALUES($1,$2)`, resA, uuid.New())
	count("SELECT count(*) FROM beichen_probe_expenses_current", 1)
	count("SELECT count(*) FROM beichen_probe_expenses WHERE confirmed_actual_cost=0.011", 1)
}

func TestArchivedReceiptAccountScopedConflictAndFallbackPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	key := keys[0]
	at := time.Date(2026, 11, 19, 23, 59, 58, 0, time.UTC)
	student := uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
 VALUES ($1,'同号学生','same-row@example.test','fixture','student',now(),now())`, student)
	insert := func(model string, account, row int64, response uuid.UUID, studentCredits string) uuid.UUID {
		t.Helper()
		call := uuid.New()
		execCatalogTestSQL(t, ctx, db, `
INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
 created_at,sent_at,finalized_at,outcome,billing_state,beichen_state,beichen_credit_exact,beichen_dispatch_kind,
 beichen_dispatch_credential_id,beichen_dispatch_model,pricing_detail,student_credits,actual_credits,beichen_school_multiplier)
VALUES($1::uuid,$1::uuid::text,$2,gen_random_uuid(),gen_random_uuid(),$3,gen_random_uuid(),gen_random_uuid(),$4,
 'School','Project','同号学生','Key',$5::text,'anthropic','/v1/messages',1000,2000,
 $6,$6,$7,'succeeded','charged','charged',$8::numeric,'beichen',$9,$5::text,'{}'::jsonb,$8::numeric,2,1)`,
			call, usage.Month(at), student, provider, model, at, at.Add(2*time.Second), studentCredits, key)
		execCatalogTestSQL(t, ctx, db, `UPDATE gateway_calls SET beichen_receipt_response_id=$2,
 beichen_receipt_api_key_id=41 WHERE id=$1`, call, response)
		execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id)
 VALUES($1,$2)`, response, call)
		insertLedgerArchive(t, ctx, db, provider, key, account, row, model, at, "client:"+response.String(), ptr("0.02"))
		return call
	}
	response13, response14, responseConflict := uuid.New(), uuid.New(), uuid.New()
	call13 := insert("shared-row", 13, 501, response13, "2")
	insert("shared-row", 14, 501, response14, "2")
	conflictCall := insert("student-probe-conflict", 14, 601, responseConflict, "3")
	pendingCall := insert("pending", 13, 701, uuid.New(), "2")
	execCatalogTestSQL(t, ctx, db, `UPDATE gateway_calls SET
 beichen_state='pending_review',billing_state='pending',beichen_credit_exact=NULL,beichen_review_reason='missing_terminal_usage',
 student_credits=NULL,actual_credits=NULL,beichen_school_multiplier=1.10 WHERE id=$1`, pendingCall)
	insertReceipt := func(row int64, account int64, callID uuid.UUID, response uuid.UUID, model string) {
		t.Helper()
		execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,
 api_key_id,model,occurred_at,actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied,
 upstream_user_id)
 VALUES($1,$2,$3,$4,41,$5,$6,0.02,0,0,0,0,2,false,$7)`,
			row, callID, key, response, model, at, account)
	}
	insertReceipt(501, 13, call13, response13, "shared-row")
	insertReceipt(601, 14, conflictCall, responseConflict, "student-probe-conflict")
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,checked_at,
 receipt_response_id,receipt_sent_at,receipt_finished_at,receipt_upstream_user_id,receipt_upstream_key_id,manual_diagnostic)
 VALUES($1,$2,$3,'student-probe-conflict','anthropic',$4,$5,$4,$6,14,41,true)`,
		uuid.New(), provider, key, at, responseConflict, at.Add(2*time.Second))

	svc := New(db, nil)
	page, err := svc.ArchivedReceipts(ctx, provider, at.In(beijing).Format(dayLayout), "")
	if err != nil {
		t.Fatal(err)
	}
	byAccount := map[string]ArchivedReceipt{}
	for _, row := range page.Items {
		byAccount[row.Model+":"+row.UpstreamUserID] = row
	}
	newAccount, oldAccount := byAccount["shared-row:14"], byAccount["shared-row:13"]
	if newAccount.Category != archiveLocalCall || newAccount.ChargedCredits == nil ||
		reportDecimal(newAccount.ChargedCredits) != "2" || newAccount.Matched || newAccount.DifferenceCredits != nil ||
		slices.Contains(newAccount.ReasonCodes, "receipt_row_conflict") {
		t.Fatalf("另一官网账号的同号回执不得遮挡校内实扣: %+v", newAccount)
	}
	if oldAccount.Category != "verified" || !oldAccount.Matched || reportDecimal(oldAccount.DifferenceCredits) != "0" {
		t.Fatalf("本账号回执应继续核实: %+v", oldAccount)
	}
	conflict := byAccount["student-probe-conflict:14"]
	if conflict.Category != archiveConflict || conflict.ActualCost == nil || reportDecimal(conflict.ActualCost) != "0.02" ||
		conflict.Matched || conflict.DifferenceCredits != nil || !slices.Contains(conflict.ReasonCodes, "student_probe_conflict") {
		t.Fatalf("学生和探活同号应先隔离正式差额: %+v", conflict)
	}

	execCatalogTestSQL(t, ctx, db, "ALTER VIEW beichen_probe_expenses_current RENAME TO unavailable_probe_expenses")
	fallback, err := svc.ArchivedReceipts(ctx, provider, at.In(beijing).Format(dayLayout), "")
	if err != nil {
		t.Fatal(err)
	}
	var degradedLocal, degradedPending, degradedConflict bool
	for _, row := range fallback.Items {
		switch row.Model {
		case "shared-row":
			if row.UpstreamUserID == "14" {
				degradedLocal = true
				if row.ChargedCredits == nil || reportDecimal(row.ChargedCredits) != "2" ||
					row.BaseCredits == nil || reportDecimal(row.BaseCredits) != "2" ||
					row.ActualCost == nil || reportDecimal(row.ActualCost) != "0.02" ||
					row.SchoolMultiplier == nil || *row.SchoolMultiplier != "1" || row.SchoolStatus != "charged" ||
					row.Matched || row.DifferenceCredits != nil {
					t.Fatalf("降级页丢失唯一校内调用金额: %+v", row)
				}
			}
		case "pending":
			degradedPending = true
			if row.SchoolStatus != "pending" || row.ChargedCredits != nil ||
				row.SchoolMultiplier == nil || *row.SchoolMultiplier != "1.10" {
				t.Fatalf("降级页丢失待入账状态: %+v", row)
			}
		case "student-probe-conflict":
			degradedConflict = true
			if row.Matched || row.DifferenceCredits != nil || row.ActualCost == nil || reportDecimal(row.ActualCost) != "0.02" {
				t.Fatalf("诊断降级不得跨过证据门槛生成差额: %+v", row)
			}
		}
	}
	if !degradedLocal || !degradedPending || !degradedConflict {
		models := make([]string, 0, len(fallback.Items))
		for _, row := range fallback.Items {
			models = append(models, row.Model+":"+row.UpstreamUserID)
		}
		t.Fatalf("降级页缺少唯一调用、待入账或冲突流水: local=%t pending=%t conflict=%t models=%v",
			degradedLocal, degradedPending, degradedConflict, models)
	}
}

func TestReboundWebsiteAccountDoesNotBlockProbeExpensePostgres(t *testing.T) {
	ctx, db, provider, actor, keys := newActionsPostgres(t)
	key := keys[0]
	var revision time.Time
	if err := db.QueryRowContext(ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_panel_access
 (credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
 VALUES ($1,1,41,'fixture',$2,$3)`, key, actor, revision)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_provision_channels
 (credential_id,channel,key_fingerprint,discover_ids,upstream_user_id,checked_at)
 VALUES ($1,'Gemini',sha256('fixture'::bytea),true,13,clock_timestamp())`, key)
	at := time.Now().UTC()
	student := uuid.New()
	oldResponse, newResponse := uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
 VALUES ($1,'换绑学生','rebind@example.test','fixture','student',now(),now())`, student)
	oldCall := uuid.New()
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
 created_at,sent_at,finalized_at,outcome,billing_state,beichen_state,beichen_credit_exact,beichen_dispatch_kind,
 beichen_dispatch_credential_id,beichen_dispatch_model,pricing_detail,student_credits,actual_credits,beichen_receipt_response_id,
 beichen_receipt_api_key_id)
VALUES($1::uuid,$1::uuid::text,$2,gen_random_uuid(),gen_random_uuid(),$3,gen_random_uuid(),gen_random_uuid(),$4,
 'School','Project','换绑学生','Key','rebind-probe','anthropic','/v1/messages',1000,4000,
 $5,$5,$6,'succeeded','charged','charged',4,'beichen',$7,'rebind-probe','{}',4,4,$8,41)`,
		oldCall, usage.Month(at), student, provider, at, at.Add(2*time.Second), key, oldResponse)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id) VALUES($1,$2)`,
		oldResponse, oldCall)
	insertLedgerArchive(t, ctx, db, provider, key, 13, 21, "rebind-probe", at, "client:"+oldResponse.String(), ptr("0.04"))
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,
 api_key_id,model,occurred_at,actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied,
 upstream_user_id)
 VALUES(21,$1,$2,$3,41,'rebind-probe',$4,0.04,0,0,0,0,4,false,13)`, oldCall, key, oldResponse, at)
	execCatalogTestSQL(t, ctx, db, "UPDATE beichen_provision_channels SET upstream_user_id=14 WHERE credential_id=$1", key)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,upstream_user_id)
 VALUES($1,$2,41,14) ON CONFLICT(credential_id,upstream_key_id,revision) DO UPDATE SET upstream_user_id=14`, key, revision)

	svc := New(db, nil)
	probe := svc.BeginManualProbe(ctx, provider, key, revision, "rebind-probe", "anthropic")
	svc.FinishProbeReceipt(ctx, probe, newResponse, 200, "")
	insertLedgerArchive(t, ctx, db, provider, key, 14, 21, "rebind-probe", at, "client:"+newResponse.String(), ptr("0.04"))
	if err := svc.reconcileProbeExpenses(ctx); err != nil {
		t.Fatal(err)
	}
	var confirmed int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM beichen_probe_expenses e
 WHERE e.upstream_user_id=14 AND e.row_id=21 AND e.probe_id=$1`, probe).Scan(&confirmed); err != nil || confirmed != 1 {
		t.Fatalf("新官网账号探活被旧账号同号回执挡住: confirmed=%d, %v", confirmed, err)
	}
	confirmedAmount, currentAmount, err := probeExpenseAmounts(ctx, db, provider, 14, 21, probe)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyProbeExpenseAmounts(confirmedAmount, currentAmount); err != nil {
		t.Fatalf("新账号探活金额错误: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE beichen_probe_expenses SET confirmed_actual_cost=NULL WHERE probe_id=$1", probe); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	confirmedAmount, currentAmount, err = probeExpenseAmounts(ctx, tx, provider, 14, 21, probe)
	if err != nil || verifyProbeExpenseAmounts(confirmedAmount, currentAmount) == nil {
		_ = tx.Rollback()
		t.Fatalf("确认金额为空时断言未失败: confirmed=%v current=%v, %v", confirmedAmount, currentAmount, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE beichen_upstream_usage_rows SET actual_cost=NULL
 WHERE upstream_user_id=14 AND row_id=21`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	confirmedAmount, currentAmount, err = probeExpenseAmounts(ctx, tx, provider, 14, 21, probe)
	if err != nil || verifyProbeExpenseAmounts(confirmedAmount, currentAmount) == nil {
		_ = tx.Rollback()
		t.Fatalf("当前金额为空时断言未失败: confirmed=%v current=%v, %v", confirmedAmount, currentAmount, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestSameAccountReceiptOccupiesProbeRowPostgres(t *testing.T) {
	ctx, db, provider, actor, keys := newActionsPostgres(t)
	key := keys[0]
	var revision time.Time
	if err := db.QueryRowContext(ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_panel_access
 (credential_id,group_id,upstream_key_id,token_ciphertext,updated_by,updated_at)
 VALUES ($1,1,41,'fixture',$2,$3)`, key, actor, revision)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_provision_channels
 (credential_id,channel,key_fingerprint,discover_ids,upstream_user_id,checked_at)
 VALUES ($1,'Gemini',sha256('fixture'::bytea),true,13,clock_timestamp())`, key)
	at := time.Now().UTC().Truncate(time.Microsecond)
	newResponse, oldResponse := uuid.New(), uuid.New()
	student, callID := uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
 VALUES ($1,'占用学生','occupied@example.test','fixture','student',now(),now())`, student)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
 created_at,sent_at,finalized_at,outcome,billing_state,beichen_state,beichen_credit_exact,beichen_dispatch_kind,
 beichen_dispatch_credential_id,beichen_dispatch_model,beichen_receipt_response_id,beichen_receipt_api_key_id,
 beichen_receipt_panel_revision,student_credits,actual_credits)
VALUES($1::uuid,$1::uuid::text,$2,gen_random_uuid(),gen_random_uuid(),$3,gen_random_uuid(),gen_random_uuid(),$4,
 'School','Project','占用学生','Key','occupied-row','anthropic','/v1/messages',1000,4000,
 $5,$5,$6,'succeeded','charged','charged',4,'beichen',$7,'occupied-row',$8,41,$9,4,4)`,
		callID, usage.Month(at), student, provider, at, at.Add(2*time.Second), key, oldResponse, revision)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id)
 VALUES($1,$2)`, oldResponse, callID)

	// Exercise the real receipt write before the archive worker. With no archive
	// row yet, this path must not guess an account from the row number.
	receipt := usage.BeichenReceipt{ResponseID: oldResponse, RowID: 31, APIKeyID: 41, Model: "occupied-row",
		ActualCost: "0.04", OccurredAt: at}
	if applied, err := usage.NewStore(db).ApplyBeichenReceipt(ctx, key, receipt); err != nil || applied {
		t.Fatalf("receipt-first write failed: applied=%t, %v", applied, err)
	}
	var account *int64
	if err := db.QueryRowContext(ctx, "SELECT upstream_user_id FROM beichen_call_receipts WHERE row_id=31").Scan(&account); err != nil ||
		account != nil {
		t.Fatalf("receipt-first write guessed an account: account=%v, %v", account, err)
	}

	// The archive for that response arrives later through the real page writer.
	// Its transaction backfills the receipt account.
	svc := New(db, nil)
	lease := uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_usage_checkpoints
 (credential_id,revision,upstream_key_id,upstream_user_id,page,previous_last_id,generation,lease_id,lease_until)
 VALUES($1,$2,41,13,1,0,0,$3,clock_timestamp()+interval '1 minute')`, key, revision, lease)
	zero := int64(0)
	billingType := 0
	archiveRow := receiptRow{ID: 31, UserID: 13, KeyID: 41, RequestID: "client:" + oldResponse.String(),
		Model: "occupied-row", ActualCost: json.RawMessage("0.04"), Currency: "USD",
		BillingType: &billingType, Input: &zero, Output: &zero, CacheRead: &zero, CacheWrite: &zero, CreatedAt: at}
	archivePage := receiptPage{PageRows: []receiptPageRow{{Row: archiveRow, Valid: true}}}
	archivePage.Data.Items = []receiptRow{archiveRow}
	saved, err := svc.saveUsagePage(ctx, usageCheckpoint{credential: key, revision: revision, key: 41, owner: 13,
		page: 1, lease: lease}, provider, websiteSessionVersion{}, archivePage, 1, 0, true)
	if err != nil || !saved {
		t.Fatalf("real archive page did not save: saved=%t, %v", saved, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT upstream_user_id FROM beichen_call_receipts WHERE row_id=31").Scan(&account); err != nil ||
		account == nil || *account != 13 {
		t.Fatalf("late archive did not bind receipt account: account=%v, %v", account, err)
	}

	// The website can later reuse the row number for a different response.
	// The already-bound student receipt must still reserve account 13 row 31.
	execCatalogTestSQL(t, ctx, db, "DELETE FROM beichen_upstream_usage_rows WHERE upstream_user_id=13 AND row_id=31")
	probe := svc.BeginManualProbe(ctx, provider, key, revision, "occupied-row", "anthropic")
	svc.FinishProbeReceipt(ctx, probe, newResponse, 200, "")
	insertLedgerArchive(t, ctx, db, provider, key, 13, 31, "occupied-row", at,
		"client:"+newResponse.String(), ptr("0.04"))
	if err := svc.reconcileProbeExpenses(ctx); err != nil {
		t.Fatal(err)
	}
	var amount *string
	err = db.QueryRowContext(ctx, `SELECT trim_scale(e.confirmed_actual_cost)::text FROM beichen_probe_expenses e
 WHERE e.upstream_user_id=13 AND e.row_id=31`).Scan(&amount)
	if err != sql.ErrNoRows || amount != nil {
		t.Fatalf("同账号同官网行已有学生回执仍登记探活费: amount=%v, %v", amount, err)
	}
	var visible int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM beichen_probe_expenses_current").Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("学校探活费用总数应为零: visible=%d, %v", visible, err)
	}
}

func TestArchivedReceiptKeepsSameNumberOnAnotherChannelPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	gemini, g3 := keys[0], keys[2]
	at := time.Now().UTC().Truncate(time.Microsecond)
	student, callID, response := uuid.New(), uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
 VALUES ($1,'跨渠道学生','cross-channel@example.test','fixture','student',now(),now())`, student)
	execCatalogTestSQL(t, ctx, db, `
INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
 created_at,sent_at,finalized_at,outcome,billing_state,beichen_state,beichen_credit_exact,beichen_dispatch_kind,
 beichen_dispatch_credential_id,beichen_dispatch_model,beichen_receipt_response_id,beichen_receipt_api_key_id,
 student_credits,actual_credits)
VALUES($1::uuid,$1::uuid::text,$2,gen_random_uuid(),gen_random_uuid(),$3,gen_random_uuid(),gen_random_uuid(),$4,
 'School','Project','跨渠道学生','Key','cross-channel','anthropic','/v1/messages',1000,2000,
 $5,$5,$6,'succeeded','charged','charged',2,'beichen',$7,'cross-channel',$8,41,2,2)`,
		callID, usage.Month(at), student, provider, at, at.Add(2*time.Second), g3, response)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id)
 VALUES($1,$2)`, response, callID)
	insertLedgerArchiveChannel(t, ctx, db, provider, g3, "G3", 13, 32, "cross-channel", at,
		"client:"+response.String(), ptr("0.02"))
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,
 api_key_id,model,occurred_at,actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied,
 upstream_user_id)
 VALUES(32,$1,$2,$3,41,'cross-channel',$4,0.02,0,0,0,0,2,false,13)`,
		uuid.New(), gemini, uuid.New(), at)
	page, err := New(db, nil).ArchivedReceipts(ctx, provider, at.In(beijing).Format(dayLayout), "")
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("cross-channel receipt page: %+v, %v", page, err)
	}
	row := page.Items[0]
	if row.Category != archiveLocalCall || row.ChargedCredits == nil || reportDecimal(row.ChargedCredits) != "2" ||
		row.BaseCredits == nil || reportDecimal(row.BaseCredits) != "2" ||
		slices.Contains(row.ReasonCodes, "receipt_row_conflict") {
		t.Fatalf("another channel's same row must not hide the G3 local debit: %+v", row)
	}

	// The same channel rule applies when the current archive row belongs to a
	// probe rather than a student call.
	svc := New(db, nil)
	probeResponse, oldProbeReceipt := uuid.New(), uuid.New()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,checked_at,
 receipt_response_id,receipt_sent_at,receipt_finished_at,receipt_upstream_user_id,receipt_upstream_key_id,manual_diagnostic)
 VALUES($1,$2,$3,'probe-cross-channel','anthropic',$4,$5,$4,$6,13,41,true)`,
		uuid.New(), provider, g3, at, probeResponse, at.Add(2*time.Second))
	insertLedgerArchiveChannel(t, ctx, db, provider, g3, "G3", 13, 33, "probe-cross-channel", at,
		"client:"+probeResponse.String(), ptr("0.04"))
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,
 api_key_id,model,occurred_at,actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied,
 upstream_user_id)
 VALUES(33,$1,$2,$3,41,'probe-cross-channel',$4,0.04,0,0,0,0,4,false,13)`,
		uuid.New(), gemini, oldProbeReceipt, at)
	if err := svc.reconcileProbeExpenses(ctx); err != nil {
		t.Fatal(err)
	}
	confirmedAmount, currentAmount, err := probeExpenseAmounts(ctx, db, provider, 13, 33, uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyProbeExpenseAmounts(confirmedAmount, currentAmount); err != nil {
		t.Fatalf("跨渠道同号回执挡住了 G3 探活费用: %v", err)
	}
}

func TestReceiptAccountAmbiguousStaysUnboundPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	key := keys[0]
	at := time.Now().UTC().Truncate(time.Microsecond)
	response := uuid.New()
	insertLedgerArchive(t, ctx, db, provider, key, 13, 51, "ambiguous-account", at,
		"client:"+response.String(), ptr("0.04"))
	insertLedgerArchive(t, ctx, db, provider, key, 14, 51, "ambiguous-account", at,
		"client:"+response.String(), ptr("0.04"))
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,
 api_key_id,model,occurred_at,actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied)
 VALUES(51,$1,$2,$3,41,'ambiguous-account',$4,0.04,0,0,0,0,4,false)`,
		uuid.New(), key, response, at)
	if err := New(db, nil).reconcileProbeExpenses(ctx); err != nil {
		t.Fatal(err)
	}
	var account *int64
	var ambiguous bool
	if err := db.QueryRowContext(ctx, `SELECT upstream_user_id,upstream_user_ambiguous
 FROM beichen_call_receipts WHERE row_id=51`).Scan(&account, &ambiguous); err != nil ||
		account != nil || !ambiguous {
		t.Fatalf("多候选回执必须保持空账号并标记歧义: account=%v ambiguous=%t, %v", account, ambiguous, err)
	}
	page, err := New(db, nil).ArchivedReceipts(ctx, provider, at.In(beijing).Format(dayLayout), "")
	if err != nil || !slices.ContainsFunc(page.Items, func(row ArchivedReceipt) bool {
		return row.UpstreamUserID == "13" && slices.Contains(row.ReasonCodes, "receipt_account_ambiguous")
	}) {
		t.Fatalf("逐笔页缺少回执账号歧义原因: %+v, %v", page, err)
	}
	var candidates int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM beichen_probe_receipt_candidates").Scan(&candidates); err != nil ||
		candidates != 0 {
		t.Fatalf("回执账号歧义时探活候选应留待核: candidates=%d, %v", candidates, err)
	}
}

func TestReceiptAccountBackfillRetriesOnNextScanPostgres(t *testing.T) {
	ctx, db, provider, _, keys := newActionsPostgres(t)
	key := keys[0]
	at := time.Now().UTC().Truncate(time.Microsecond)
	response := uuid.New()
	insertLedgerArchive(t, ctx, db, provider, key, 13, 61, "retry-backfill", at,
		"client:"+response.String(), ptr("0.04"))
	// The archive transaction ran before the receipt committed, so its first
	// backfill could not see this row.
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,
 api_key_id,model,occurred_at,actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied)
 VALUES(61,$1,$2,$3,41,'retry-backfill',$4,0.04,0,0,0,0,4,false)`,
		uuid.New(), key, response, at)
	var account *int64
	if err := db.QueryRowContext(ctx, "SELECT upstream_user_id FROM beichen_call_receipts WHERE row_id=61").Scan(&account); err != nil ||
		account != nil {
		t.Fatalf("interleaved receipt should start unbound: account=%v, %v", account, err)
	}
	if err := New(db, nil).reconcileProbeExpenses(ctx); err != nil {
		t.Fatal(err)
	}
	var ambiguous bool
	if err := db.QueryRowContext(ctx, `SELECT upstream_user_id,upstream_user_ambiguous
 FROM beichen_call_receipts WHERE row_id=61`).Scan(&account, &ambiguous); err != nil ||
		account == nil || *account != 13 || ambiguous {
		t.Fatalf("next scan did not uniquely backfill the receipt: account=%v ambiguous=%t, %v", account, ambiguous, err)
	}
}

func ptr(value string) *string { return &value }

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func probeExpenseAmounts(ctx context.Context, db rowQuery, provider uuid.UUID, account, row int64,
	probe uuid.UUID) (*string, *string, error) {
	var confirmed, current *string
	var probeFilter any
	if probe != uuid.Nil {
		probeFilter = probe
	}
	err := db.QueryRowContext(ctx, `SELECT trim_scale(e.confirmed_actual_cost)::text,
 trim_scale(expense.actual_cost)::text
 FROM beichen_probe_expenses e
 JOIN beichen_probe_expenses_current expense USING(upstream_user_id,row_id,probe_id)
 JOIN beichen_upstream_usage_rows u USING(upstream_user_id,row_id)
 WHERE e.upstream_user_id=$1 AND e.row_id=$2 AND u.provider_id=$3
   AND ($4::uuid IS NULL OR e.probe_id=$4)`, account, row, provider, probeFilter).
		Scan(&confirmed, &current)
	return confirmed, current, err
}

func verifyProbeExpenseAmounts(confirmed, current *string) error {
	if confirmed == nil || reportDecimal(confirmed) != "0.04" {
		return errors.New("探活费用首次确认金额缺失或不等于 0.04")
	}
	if current == nil || reportDecimal(current) != "0.04" {
		return errors.New("探活费用当前金额缺失或不等于 0.04")
	}
	return nil
}

func insertLedgerArchive(t *testing.T, ctx context.Context, db *sql.DB, provider, key uuid.UUID,
	account, row int64, model string, at time.Time, request any, cost *string) {
	t.Helper()
	insertLedgerArchiveChannel(t, ctx, db, provider, key, "Gemini", account, row, model, at, request, cost)
}

func insertLedgerArchiveChannel(t *testing.T, ctx context.Context, db *sql.DB, provider, key uuid.UUID,
	channel string, account, row int64, model string, at time.Time, request any, cost *string) {
	t.Helper()
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,
 provider_id,credential_id,channel,model,occurred_at,request_id,actual_cost,currency,billing_type,cost_details,input_tokens)
 VALUES($1,$2,41,$3,$4,$5,$6,$7,$8,$9::text::numeric,'USD',0,'{}',0)`,
		account, row, provider, key, channel, model, at, request, cost)
}
