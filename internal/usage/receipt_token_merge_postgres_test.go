package usage

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

// A receipt may explain only part of a call's token split. Each missing
// field is filled from the applied receipt, fields known to the gateway stay
// authoritative, and the derived total stays the sum of the four parts.
func TestReceiptTokensMergePerFieldPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	const model = "gemini-token-merge"
	f.price(t, model, int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), int64Ptr(2_500_000))

	apply := func(gatewayPrompt, gatewayOutput, gatewayRead int64, gatewayWrite *int64, usageState, usageReason string,
		actual string, receipt BeichenReceipt) Reservation {
		t.Helper()
		reservation, route := f.dispatch(t, model, "google_gemini_v1beta")
		response := uuid.New()
		if err := f.store.RecordBeichenReceiptID(f.ctx, reservation.CallID, f.credential, response); err != nil {
			t.Fatal(err)
		}
		if err := f.store.Finalize(f.ctx, reservation, true, "succeeded", "", "", route, CallMetrics{State: UsageInterrupted}); err != nil {
			t.Fatal(err)
		}
		ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET prompt_tokens=$2,completion_tokens=$3,
			cache_hit_tokens=$4,cache_write_tokens=$5,usage_state=$6,usage_reason=NULLIF($7,'') WHERE id=$1`,
			reservation.CallID, gatewayPrompt, gatewayOutput, gatewayRead, gatewayWrite, usageState, usageReason)
		receipt.ResponseID, receipt.APIKeyID = response, 91
		receipt.Model, receipt.OccurredAt = route.UpstreamModelName, route.SentAt
		receipt.ActualCost = actual
		if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || !applied {
			t.Fatalf("receipt applied=%t: %v", applied, err)
		}
		return reservation
	}
	requestID := func(call Reservation) string {
		t.Helper()
		var id string
		if err := f.db.QueryRowContext(f.ctx, `SELECT request_id FROM gateway_calls WHERE id=$1`, call.CallID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Only the cache-write count is missing on the gateway side.
	partial := apply(18, 0, 2, nil, "partial", "cache_write_not_in_usage_metadata", "0.3",
		BeichenReceipt{RowID: 9201, InputTokens: 16, OutputTokens: 0, CacheReadTokens: 2, CacheWriteTokens: 3})
	view, err := f.store.StudentCallReceipt(f.ctx, f.student, requestID(partial))
	if err != nil {
		t.Fatal(err)
	}
	if view.InputTokens == nil || *view.InputTokens != "16" || view.OutputTokens == nil || *view.OutputTokens != "0" ||
		view.CacheReadTokens == nil || *view.CacheReadTokens != "2" || view.CacheWriteTokens == nil || *view.CacheWriteTokens != "3" ||
		view.TotalTokens == nil || *view.TotalTokens != "21" {
		t.Fatalf("partial receipt merge = %+v", view)
	}
	if view.ChargedCredits == nil || *view.ChargedCredits != "33" {
		t.Fatalf("amount changed by token merge: %+v", view)
	}

	// Both sides know every field: the settled ledger wins.
	both := apply(7, 2, 0, int64Ptr(0), "reported", "", "0.2",
		BeichenReceipt{RowID: 9202, InputTokens: 9, OutputTokens: 3, CacheReadTokens: 2, CacheWriteTokens: 5})
	view, err = f.store.StudentCallReceipt(f.ctx, f.student, requestID(both))
	if err != nil {
		t.Fatal(err)
	}
	if view.InputTokens == nil || *view.InputTokens != "7" || view.OutputTokens == nil || *view.OutputTokens != "2" ||
		view.CacheReadTokens == nil || *view.CacheReadTokens != "0" || view.CacheWriteTokens == nil || *view.CacheWriteTokens != "0" ||
		view.TotalTokens == nil || *view.TotalTokens != "9" {
		t.Fatalf("ledger token precedence = %+v", view)
	}

	// Nothing is reported by the gateway: every field comes from the receipt.
	empty := apply(0, 0, 0, nil, "interrupted", "response_interrupted", "0.51",
		BeichenReceipt{RowID: 9203, InputTokens: 9, OutputTokens: 2, CacheReadTokens: 1, CacheWriteTokens: 0})
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET prompt_tokens=NULL,completion_tokens=NULL,
		cache_hit_tokens=NULL,cache_write_tokens=NULL,total_tokens=NULL WHERE id=$1`, empty.CallID)
	view, err = f.store.StudentCallReceipt(f.ctx, f.student, requestID(empty))
	if err != nil {
		t.Fatal(err)
	}
	if view.InputTokens == nil || *view.InputTokens != "9" || view.OutputTokens == nil || *view.OutputTokens != "2" ||
		view.CacheReadTokens == nil || *view.CacheReadTokens != "1" || view.CacheWriteTokens == nil || *view.CacheWriteTokens != "0" ||
		view.TotalTokens == nil || *view.TotalTokens != "12" {
		t.Fatalf("full receipt merge = %+v", view)
	}

	studentUsage, err := f.store.StudentUsage(f.ctx, f.student, partial.Month)
	if err != nil {
		t.Fatal(err)
	}
	if studentUsage.Totals.Tokens.Input == nil || *studentUsage.Totals.Tokens.Input != "32" ||
		studentUsage.Totals.Tokens.Output == nil || *studentUsage.Totals.Tokens.Output != "4" ||
		studentUsage.Totals.Tokens.CacheRead == nil || *studentUsage.Totals.Tokens.CacheRead != "3" ||
		studentUsage.Totals.Tokens.CacheWrite == nil || *studentUsage.Totals.Tokens.CacheWrite != "3" ||
		studentUsage.Totals.Tokens.Total == nil || *studentUsage.Totals.Tokens.Total != "42" {
		t.Fatalf("merged totals = %+v", studentUsage.Totals.Tokens)
	}
	teacherUsage, err := f.store.TeacherStudentUsage(f.ctx, f.student, TeacherStudentUsageScope{
		Month: partial.Month, ProjectID: uuid.NullUUID{UUID: f.project, Valid: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(studentUsage.Totals.Tokens, teacherUsage.Totals.Tokens) {
		t.Fatalf("student/teacher tokens disagree: %+v / %+v", studentUsage.Totals.Tokens, teacherUsage.Totals.Tokens)
	}
	if studentUsage.Totals.Credits != "111.100" {
		t.Fatalf("token merge changed settled credits: %s", studentUsage.Totals.Credits)
	}

	page, err := f.store.TeacherStudentUsageCalls(f.ctx, f.student, TeacherStudentUsageCallsQuery{
		TeacherStudentUsageScope: TeacherStudentUsageScope{Month: partial.Month, ProjectID: uuid.NullUUID{UUID: f.project, Valid: true}},
		APIKeyID:                 f.key, ModelID: "accounting-test", Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range page.Items {
		if call.RequestID == requestID(partial) && (call.Tokens.CacheWrite == nil || *call.Tokens.CacheWrite != "3" ||
			call.Tokens.Total == nil || *call.Tokens.Total != "21") {
			t.Fatalf("teacher partial merge = %+v", call.Tokens)
		}
	}
}
