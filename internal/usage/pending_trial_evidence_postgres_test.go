package usage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBeichenPendingTrialPricedZeroUnderWriterLockPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	const model = "zero-quote-trial"
	t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "1")
	t.Setenv("NEBULA_UNRESOLVED_EXPOSURE", "1")
	f.price(t, model, int64Ptr(0), int64Ptr(0), int64Ptr(0), int64Ptr(0))
	r, route := f.dispatch(t, model, "openai_responses")
	f.finalize(t, r, route, CallMetrics{State: UsageMissing})
	// Reconstruct a retained pending row with complete counters, as can
	// exist after historical evidence has been recovered.
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET usage_state='reported',usage_reason=NULL,
		beichen_review_reason='missing_upstream_price',prompt_tokens=10,completion_tokens=1,total_tokens=11,
		cache_hit_tokens=0,cache_miss_tokens=10,cache_write_tokens=0 WHERE id=$1`, r.CallID)
	lock, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(f.ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, f.student); err != nil {
		t.Fatal(err)
	}
	if _, err := lock.ExecContext(f.ctx, `SELECT id FROM gateway_calls WHERE id=$1 FOR UPDATE`, r.CallID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	result, err := ReadBeichenPendingTrial(ctx, f.db, r.CallID)
	if err != nil || result.Disposition != pendingTrialReady || result.Class != "exact" || result.Wait ||
		result.UpperCredits != "0" || result.CandidateCredits != "0" || result.Quote.UpstreamVersion == nil {
		t.Fatalf("priced zero behind existing lock=%+v, %v", result, err)
	}
	if err := lock.Commit(); err != nil {
		t.Fatal(err)
	}
	if state, booked, _, _ := f.charge(t, r.CallID); state != "pending_review" || booked != "" {
		t.Fatalf("trial booked the zero or released the call: %s %s", state, booked)
	}
}

func TestBeichenPendingTrialArchiveEvidencePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	r, route := f.dispatch(t, "unpriced-receipt-trial", "openai_responses")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, f.credential, response); err != nil {
		t.Fatal(err)
	}
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: int64Ptr(10), CompletionTokens: int64Ptr(1), CacheHitTokens: int64Ptr(0)})
	check := func(evidence string, rowID int64) {
		t.Helper()
		result, err := ReadBeichenPendingTrial(f.ctx, f.db, r.CallID)
		if err != nil || result.Receipt.State != evidence ||
			result.Receipt.ResponseID != (uuid.NullUUID{UUID: response, Valid: true}) ||
			(rowID == 0 && result.Receipt.RowID != nil) ||
			(rowID > 0 && (result.Receipt.RowID == nil || *result.Receipt.RowID != rowID)) ||
			result.Disposition != pendingTrialWaiting || result.CandidateCredits != "" {
			t.Fatalf("receipt evidence=%+v, %v, want %s/%d", result, err, evidence, rowID)
		}
	}
	archive := func(userID, rowID int64) {
		t.Helper()
		ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_upstream_usage_rows
			(upstream_user_id,row_id,upstream_key_id,provider_id,credential_id,channel,request_id,model,occurred_at,
			actual_cost,currency,billing_type,cost_details,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
			VALUES ($1,$2,91,$3,$4,'GM1',$5,'UNPRICED-RECEIPT-TRIAL',$6,0.0001,'USD',0,'{}',10,1,0,0)`,
			userID, rowID, f.provider, f.credential, "client:"+response.String(), route.SentAt)
	}
	check("no_archive_candidate", 0)
	archive(1, 101)
	var archiveBefore string
	if err := f.db.QueryRowContext(f.ctx, `SELECT to_jsonb(u)::text||':'||xmin::text FROM beichen_upstream_usage_rows u WHERE row_id=101`).
		Scan(&archiveBefore); err != nil {
		t.Fatal(err)
	}
	check("archive_candidate", 101)
	progress, err := ScanBeichenPendingTrials(f.ctx, f.db, 1, nil)
	if err != nil || progress.Scanned != 1 || progress.Failures != 0 || progress.ByDisposition[pendingTrialWaiting] != 1 {
		t.Fatalf("sweep=%+v, %v", progress, err)
	}
	var archiveAfter string
	var receipts int
	if err := f.db.QueryRowContext(f.ctx, `SELECT to_jsonb(u)::text||':'||xmin::text,(SELECT count(*) FROM beichen_call_receipts)
		FROM beichen_upstream_usage_rows u WHERE row_id=101`).Scan(&archiveAfter, &receipts); err != nil ||
		archiveAfter != archiveBefore || receipts != 0 {
		t.Fatalf("archive changed or trial posted a receipt, count=%d: %v", receipts, err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE beichen_upstream_usage_rows SET cache_write_tokens=NULL WHERE row_id=101`)
	check("archive_unverified", 0)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE beichen_upstream_usage_rows SET cache_write_tokens=0 WHERE row_id=101`)
	archive(2, 102)
	check("archive_conflict", 0)
	ledgerTestExec(t, f.ctx, f.db, `DELETE FROM beichen_upstream_usage_rows WHERE row_id=102`)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_receipt_conflict=true WHERE id=$1`, r.CallID)
	check("response_conflict", 0)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_receipt_conflict=false WHERE id=$1`, r.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE beichen_panel_access SET updated_at=updated_at+interval '1 second' WHERE credential_id=$1`, f.credential)
	check("binding_unverified", 0)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE beichen_panel_access SET updated_at=updated_at-interval '1 second' WHERE credential_id=$1`, f.credential)
	check("archive_candidate", 101)

	if state, exact, _, _ := f.charge(t, r.CallID); state != "pending_review" || exact != "" {
		t.Fatalf("trial changed state or debit: %s %s", state, exact)
	}
	// The receipt writer remains the authority. The same observed receipt can
	// still be applied once under its original locks after the trials.
	receipt := BeichenReceipt{ResponseID: response, RowID: 101, APIKeyID: 91, Model: route.UpstreamModelName,
		ActualCost: "0.0001", OccurredAt: route.SentAt, InputTokens: 10, OutputTokens: 1}
	for _, want := range []bool{true, false} {
		applied, err := f.store.ApplyBeichenReceipt(f.ctx, f.credential, receipt)
		if err != nil || applied != want {
			t.Fatalf("receipt applied=%t, want %t: %v", applied, want, err)
		}
	}
	if state, exact, _, source := f.charge(t, r.CallID); state != "charged" || exact != "0.011" || source != "receipt_actual_cost" {
		t.Fatalf("receipt booking state=%s credits=%s source=%s", state, exact, source)
	}
	if _, err := ReadBeichenPendingTrial(f.ctx, f.db, r.CallID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("charged call remains a pending candidate: %v", err)
	}
}
