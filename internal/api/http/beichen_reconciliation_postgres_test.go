package httpapi

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestBeichenReconciliationReadContractHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, teacher := f.account(t, "teacher")
	studentID, student := f.account(t, "student")
	var provider uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, "SELECT id FROM providers WHERE base_url='https://api.beichenapi.com'").Scan(&provider); err != nil {
		t.Fatal(err)
	}
	beijing := time.FixedZone("UTC+8", 8*60*60)
	now := time.Now().In(beijing)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
	yesterday := today.AddDate(0, 0, -1)
	day := yesterday.Format("2006-01-02")
	callTime := yesterday.Add(12 * time.Hour)
	archiveKey, snapshotKey, call, response := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `
INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES ($1,$3,'Archive','fixture',$4,$4), ($2,$3,'Snapshot','fixture',$4,$4)`, archiveKey, snapshotKey, provider, yesterday)
	f.exec(t, `
INSERT INTO beichen_key_usage_days(credential_id,key_digest,website_key_id,day,fetched_at,unit,daily_usage,model_stats,raw_website_pages)
VALUES ($1,sha256('fixture'::bytea),42,$2::text::date,$3,'CNY',
  '{"requests":2,"total_tokens":0,"actual_cost":0}',
  '[{"model":"reported-zero","requests":1,"total_tokens":0,"actual_cost":0},
    {"model":"unknown-tokens","requests":1,"actual_cost":0}]','fixture')`, snapshotKey, day, today)
	f.exec(t, `
INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,upstream_user_id,confirmed_through)
VALUES ($1,$2,41,13,$3)`, archiveKey, yesterday, today)
	f.exec(t, `
INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,provider_id,
 organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,credit_milli,
 created_at,sent_at,finalized_at,outcome,billing_state,usage_state,prompt_tokens,completion_tokens,cache_hit_tokens,cache_write_tokens,
 total_tokens,beichen_state,beichen_credit_exact,beichen_dispatch_kind,beichen_dispatch_credential_id,beichen_dispatch_model,beichen_dispatch_at)
VALUES ($1,'fixture-reconciliation',$2,gen_random_uuid(),gen_random_uuid(),$3,gen_random_uuid(),gen_random_uuid(),$4,
 'School','Project','Student','Key','Model','anthropic','/v1/messages',1000,7000,$5,$5,$5,'succeeded','charged',
 'reported',5,2,0,0,7,'charged',7,'beichen',$6,'matched-model',$5)`,
		call, usage.Month(callTime), studentID, provider, callTime, archiveKey)
	f.exec(t, `
INSERT INTO gateway_call_attempts(id,call_id,provider_id,binding_id,provider_name,status,created_at)
VALUES (gen_random_uuid(),$1,$2,gen_random_uuid(),'fixture','failed',$3),
       (gen_random_uuid(),$1,$2,gen_random_uuid(),'fixture','succeeded',$3)`, call, provider, callTime)
	f.exec(t, "UPDATE gateway_calls SET beichen_receipt_response_id=$1,beichen_receipt_api_key_id=41 WHERE id=$2", response, call)
	f.exec(t, "INSERT INTO beichen_receipt_response_claims(response_id,first_call_id) VALUES ($1,$2)", response, call)
	f.exec(t, `
INSERT INTO beichen_call_receipts(row_id,call_id,credential_id,response_id,api_key_id,model,occurred_at,
 actual_cost,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied)
VALUES (1,$1,$2,$3,41,'matched-model',$4,0.08,6,2,0,0,7,false)`, call, archiveKey, response, callTime)
	f.exec(t, `
INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,provider_id,credential_id,channel,model,
 occurred_at,request_id,actual_cost,currency,billing_type,cost_details,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
VALUES (13,1,41,$1,$2,'CC1','matched-model',$3,'client:'||$5::uuid::text,0.08,'CNY',0,'{}',6,2,0,0),
       (13,2,41,$1,$2,'CC1','archive-only',$4,NULL,NULL,'CNY',0,'{}',NULL,NULL,NULL,NULL)`,
		provider, archiveKey, callTime, today, response)

	path := "/api/v1/teacher/providers/" + provider.String() + "/beichen/reconciliation"
	f.trace.take()
	observedResponse := f.get(path+"?range=all", teacher)
	observed := readUsageHTTPData[beichen.ReconciliationReport](t, observedResponse)
	strictPage := readUsageHTTPData[beichen.ReconciliationReport](t, f.get(path+"?range=all&unmatched_scope=comparable", teacher))
	if observedResponse.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("对账响应必须禁止缓存")
	}
	strict := observed.ComparableOnly
	if observed.Timezone != "Asia/Shanghai" || observed.Start != nil || observed.UnmatchedScope != "observed" ||
		strict == nil || !reflect.DeepEqual(observed.Coverage.CoveredDates, []string{day}) ||
		!reflect.DeepEqual(observed.Coverage.EligibleDates, []string{day}) || !strict.Coverage.Comparable ||
		observed.Coverage.Comparable || observed.Totals.Money.MarginYuan != nil {
		t.Fatalf("金额条件和账日范围错误: %+v", observed)
	}
	upstream := strict.Totals.Upstream
	if strict.Totals.Local.Requests != 1 || strict.Totals.Local.Tokens != 7 || strict.Totals.Local.Completeness != "complete" ||
		upstream.Requests != 3 || upstream.Tokens != 8 || upstream.Completeness != "partial" ||
		upstream.Source == nil || *upstream.Source != "key_usage,website_receipts" ||
		strict.Coverage.VerifiedMatchedCalls != 1 || strict.Coverage.VerifiedMatchedCompleteTokenCalls != 1 {
		t.Fatalf("两侧调用、Token 和已验证回执应各有证据: %+v", strict)
	}
	upstreamByModel := make(map[string]beichen.ReconciliationUpstream)
	for _, model := range strict.Models {
		upstreamByModel[model.Model] = model.Upstream
	}
	for model, want := range map[string]string{"reported-zero": "partial", "unknown-tokens": "missing", "matched-model": "complete"} {
		side := upstreamByModel[model]
		if side.Requests != 1 || side.Completeness != want || (model != "matched-model" && side.Tokens != 0) {
			t.Errorf("模型 %s 的零值或缺项标识错误: %+v", model, side)
		}
	}
	if observed.UnmatchedTotal != 1 || len(observed.UnmatchedUpstream) != 1 ||
		observed.UnmatchedUpstream[0].Model != "archive-only" || observed.UnmatchedUpstream[0].Input != nil ||
		observed.UnmatchedCounts["missing_evidence"] != 1 ||
		strictPage.UnmatchedScope != "comparable" || strictPage.UnmatchedTotal != 0 ||
		len(strictPage.UnmatchedUpstream) != 0 || strictPage.UnmatchedNextCursor != nil {
		t.Fatalf("归档列表应按流水发生日分页，快照笔数独立统计: observed=%+v strict=%+v", observed.UnmatchedUpstream, strictPage.UnmatchedUpstream)
	}

	callsPath := path + "/calls?day=" + day
	callPage := readUsageHTTPData[usage.Page[beichen.CallReconciliation]](t, f.get(callsPath, teacher))
	if len(callPage.Items) != 1 || callPage.Items[0].ID != call || callPage.Items[0].ReceiptStatus != "matched" ||
		callPage.Items[0].KnownTotalTokens == nil || *callPage.Items[0].KnownTotalTokens != 7 ||
		callPage.Items[0].ReceiptTokens == nil || callPage.Items[0].ReceiptTokens.Input == nil || *callPage.Items[0].ReceiptTokens.Input != 6 {
		t.Fatalf("逐笔证据应保留各自分项: %+v", callPage)
	}
	readTransactions := 0
	for _, statement := range f.trace.take() {
		if strings.EqualFold(statement, "begin isolation level repeatable read read only") {
			readTransactions++
		}
	}
	if readTransactions != 3 {
		t.Fatalf("两次区间查询和一次调用明细读取均须使用只读快照，实际 %d 次", readTransactions)
	}

	emptyPath := path + "?range=day&unmatched_scope=comparable"
	empty := readUsageHTTPData[beichen.ReconciliationReport](t, f.get(emptyPath, teacher))
	if empty.ComparableOnly != nil || empty.Coverage.CoveredDates == nil || len(empty.Coverage.CoveredDates) != 0 ||
		empty.Coverage.EligibleDates == nil || len(empty.Coverage.EligibleDates) != 0 ||
		empty.UnmatchedUpstream == nil || len(empty.UnmatchedUpstream) != 0 || empty.UnmatchedTotal != 0 {
		t.Fatalf("无严格账日时要区分空范围和日期数组: %+v", empty)
	}
	invalid := f.get(emptyPath+"&unmatched_cursor=invalid", teacher)
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), "重新查询当前账日口径") {
		t.Fatalf("即使严格视图为空也应拒绝已失效游标: %d %s", invalid.Code, invalid.Body.String())
	}
	filtered := readUsageHTTPData[beichen.ReconciliationReport](t, f.get(path+"?unmatched_category=conflict", teacher))
	if filtered.UnmatchedCategory != "conflict" || filtered.UnmatchedTotal != 1 || filtered.UnmatchedFiltered != 0 ||
		len(filtered.UnmatchedUpstream) != 0 || filtered.UnmatchedCounts["missing_evidence"] != 1 {
		t.Fatalf("类别筛选误改总数: %+v", filtered)
	}
	if invalid := f.get(path+"?unmatched_category=unknown", teacher); invalid.Code != http.StatusUnprocessableEntity {
		t.Fatalf("未拒绝无效类别: %d", invalid.Code)
	}
	for _, endpoint := range []string{path, callsPath} {
		denied := f.get(endpoint, student)
		if denied.Code != http.StatusForbidden || strings.Contains(denied.Body.String(), "matched-model") {
			t.Fatalf("学生不能读取教师对账数据: %d %s", denied.Code, denied.Body.String())
		}
	}
	f.exec(t, "ALTER TABLE maintenance_state RENAME TO unavailable_maintenance_state")
	degraded := readUsageHTTPData[beichen.ReconciliationReport](t, f.get(path, teacher))
	if degraded.PendingSettlement.State != "unavailable" || degraded.Totals.Local.Credits != "7" ||
		degraded.UnmatchedTotal != 1 || len(degraded.UnmatchedUpstream) != 1 {
		t.Fatalf("状态卡片读取失败应保留账务与逐笔: %+v", degraded)
	}
}
