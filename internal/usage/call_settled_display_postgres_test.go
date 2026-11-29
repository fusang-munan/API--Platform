package usage

import (
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A verified receipt can settle a call whose gateway outcome failed. Every
// view must show that ledger debit, never "unreported", and the aggregates
// must equal the per-call sums. A second delivery of the same receipt is a
// replay and cannot double the amount.
func TestSettledDisplayUsesLedgerAfterReceiptPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	const model = "gemini-ledger-display"
	f.price(t, model, int64Ptr(1_000_000), int64Ptr(0), int64Ptr(0), int64Ptr(2_500_000))

	settled, route := f.dispatch(t, model, "google_gemini_v1beta")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, settled.CallID, f.credential, response); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Finalize(f.ctx, settled, true, "succeeded", "", "", route, CallMetrics{State: UsageInterrupted}); err != nil {
		t.Fatal(err)
	}
	receipt := BeichenReceipt{ResponseID: response, RowID: 9101, APIKeyID: 91, Model: route.UpstreamModelName,
		OccurredAt: route.SentAt, ActualCost: "0.51", InputTokens: 9, OutputTokens: 2, CacheReadTokens: 1, CacheWriteTokens: 0}
	for _, want := range []bool{true, false} {
		if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || applied != want {
			t.Fatalf("receipt applied=%t want %t: %v", applied, want, err)
		}
	}
	var settledRequest string
	if err := f.db.QueryRowContext(f.ctx, `SELECT request_id FROM gateway_calls WHERE id=$1`, settled.CallID).Scan(&settledRequest); err != nil {
		t.Fatal(err)
	}

	pending, pendingRoute := f.dispatch(t, model, "google_gemini_v1beta")
	if err := f.store.Finalize(f.ctx, pending, true, "succeeded", "", "", pendingRoute, CallMetrics{State: UsageInterrupted}); err != nil {
		t.Fatal(err)
	}
	var pendingRequest string
	if err := f.db.QueryRowContext(f.ctx, `SELECT request_id FROM gateway_calls WHERE id=$1`, pending.CallID).Scan(&pendingRequest); err != nil {
		t.Fatal(err)
	}

	view, err := f.store.StudentCallReceipt(f.ctx, f.student, settledRequest)
	if err != nil {
		t.Fatal(err)
	}
	if view.ChargedCredits == nil || *view.ChargedCredits != "56.1" || view.SettlementState != "charged" ||
		view.SettlementSource == nil || *view.SettlementSource != "receipt_actual_cost" ||
		view.ReceiptApplied == nil || !*view.ReceiptApplied || view.RecheckState != "completed" {
		t.Fatalf("settled display = %+v", view)
	}
	if view.InputTokens == nil || *view.InputTokens != "9" || view.OutputTokens == nil || *view.OutputTokens != "2" ||
		view.CacheReadTokens == nil || *view.CacheReadTokens != "1" || view.CacheWriteTokens == nil || *view.CacheWriteTokens != "0" {
		t.Fatalf("receipt token evidence missing: %+v", view)
	}
	pendingView, err := f.store.StudentCallReceipt(f.ctx, f.student, pendingRequest)
	if err != nil {
		t.Fatal(err)
	}
	if pendingView.ChargedCredits != nil || pendingView.PendingCredits == nil || *pendingView.PendingCredits != "10" ||
		pendingView.SettlementState != "pending_review" || pendingView.ReasonCode == nil ||
		*pendingView.ReasonCode != "missing_terminal_usage" || pendingView.RecheckState != "automatic" {
		t.Fatalf("pending display = %+v", pendingView)
	}

	page, err := f.store.TeacherStudentUsageCalls(f.ctx, f.student, TeacherStudentUsageCallsQuery{
		TeacherStudentUsageScope: TeacherStudentUsageScope{Month: settled.Month, ProjectID: uuid.NullUUID{UUID: f.project, Valid: true}},
		APIKeyID:                 f.key, ModelID: "accounting-test", Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("teacher call page = %+v", page.Items)
	}
	var teacherSettled *TeacherStudentUsageCall
	for i := range page.Items {
		if page.Items[i].RequestID == settledRequest {
			teacherSettled = &page.Items[i]
		}
	}
	if teacherSettled == nil || teacherSettled.ChargedCredits == nil || *teacherSettled.ChargedCredits != "56.1" ||
		teacherSettled.SettlementState != "charged" || teacherSettled.RecheckState != "completed" {
		t.Fatalf("teacher settled call = %+v", teacherSettled)
	}

	studentUsage, err := f.store.StudentUsage(f.ctx, f.student, settled.Month)
	if err != nil {
		t.Fatal(err)
	}
	teacherUsage, err := f.store.TeacherStudentUsage(f.ctx, f.student, TeacherStudentUsageScope{
		Month: settled.Month, ProjectID: uuid.NullUUID{UUID: f.project, Valid: true}})
	if err != nil {
		t.Fatal(err)
	}
	if studentUsage.Totals.Credits != "56.100" || teacherUsage.Totals.Credits != studentUsage.Totals.Credits {
		t.Fatalf("student/teacher credits = %s/%s", studentUsage.Totals.Credits, teacherUsage.Totals.Credits)
	}
	if !reflect.DeepEqual(studentUsage.Totals.Tokens, teacherUsage.Totals.Tokens) {
		t.Fatalf("student/teacher tokens disagree: %+v / %+v", studentUsage.Totals.Tokens, teacherUsage.Totals.Tokens)
	}
	if studentUsage.Totals.Tokens.Input == nil || *studentUsage.Totals.Tokens.Input != "9" ||
		studentUsage.Totals.Tokens.Output == nil || *studentUsage.Totals.Tokens.Output != "2" ||
		studentUsage.Totals.Tokens.CacheRead == nil || *studentUsage.Totals.Tokens.CacheRead != "1" ||
		studentUsage.Totals.Tokens.CacheWrite == nil || *studentUsage.Totals.Tokens.CacheWrite != "0" {
		t.Fatalf("receipt tokens missing from totals: %+v", studentUsage.Totals.Tokens)
	}
	var ledgerSum string
	if err := f.db.QueryRowContext(f.ctx, `SELECT trim_scale(sum(beichen_credit_exact))::text FROM gateway_calls
		WHERE user_id=$1 AND month=$2 AND beichen_state='charged'`, f.student, settled.Month).Scan(&ledgerSum); err != nil || ledgerSum != "56.1" {
		t.Fatalf("ledger sum = %s, want 56.1: %v", ledgerSum, err)
	}

	// A duplicate delivery must not create a second booking.
	if applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt); err != nil || applied {
		t.Fatalf("duplicate receipt applied=%t: %v", applied, err)
	}
	after, err := f.store.StudentUsage(f.ctx, f.student, settled.Month)
	if err != nil || after.Totals.Credits != studentUsage.Totals.Credits || after.Totals.Calls != studentUsage.Totals.Calls {
		t.Fatalf("duplicate receipt changed totals: %+v / %+v: %v", after.Totals, studentUsage.Totals, err)
	}

	var finished sql.NullTime
	if err := f.db.QueryRowContext(f.ctx, `SELECT finalized_at FROM gateway_calls WHERE id=$1`, settled.CallID).Scan(&finished); err != nil {
		t.Fatal(err)
	}
	if !finished.Valid || finished.Time.After(time.Now().Add(time.Minute)) {
		t.Fatalf("settled call finalized_at = %v", finished)
	}
}
