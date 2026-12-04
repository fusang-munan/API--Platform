package usage

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/starprince1234/Nebula-api/internal/testutil"
)

func enablePendingSettlement(t *testing.T) {
	t.Helper()
	t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", "1h")
	t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "1")
	t.Setenv("NEBULA_UNRESOLVED_EXPOSURE", "1")
	t.Setenv("NEBULA_TERMINAL_PENDING_POLICY", "known_only")
	t.Setenv("NEBULA_TERMINAL_PENDING_GRACE_SECONDS", "60")
	t.Setenv("NEBULA_TERMINAL_PENDING_BATCH", "100")
}

func onlyPendingEvidence(t *testing.T, f *accountingFixture, reason string) (Reservation, CallRoute) {
	t.Helper()
	r, route := f.dispatch(t, "settlement-"+reason, "openai_responses")
	f.finalize(t, r, route, CallMetrics{State: UsageMissing})
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_review_reason=$2,unresolved_credit_milli=10 WHERE id=$1`, r.CallID, reason)
	return r, route
}

func pricedPendingEvidence(t *testing.T, f *accountingFixture, model string, zero bool) Reservation {
	t.Helper()
	input, output := int64(10_000_000), int64(30_000_000)
	if zero {
		input, output = 0, 0
	}
	f.price(t, model, &input, &output, int64Ptr(0), int64Ptr(0))
	r, route := f.dispatch(t, model, "openai_responses")
	f.finalize(t, r, route, CallMetrics{State: UsageMissing})
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_review_reason='missing_upstream_price',
		usage_state='reported',usage_reason=NULL,prompt_tokens=10,completion_tokens=1,total_tokens=11,
		cache_hit_tokens=0,cache_miss_tokens=10,cache_write_tokens=0,unresolved_credit_milli=10 WHERE id=$1`, r.CallID)
	return r
}

func expirePendingSettlement(t *testing.T, f *accountingFixture, id uuid.UUID) {
	t.Helper()
	ledgerTestExec(t, f.ctx, f.db, `UPDATE beichen_pending_settlements SET
		pending_since=now()-interval '2 hours',deadline_at=now()-interval '1 hour',next_attempt_at=now()-interval '1 second'
		WHERE call_id=$1`, id)
}

func checkPendingSettlement(t *testing.T, f *accountingFixture, id uuid.UUID, taskState, debit string, reserve int64) {
	t.Helper()
	var state, student string
	var remaining int64
	err := f.db.QueryRowContext(f.ctx, `SELECT t.state,COALESCE(trim_scale(c.student_credits)::text,''),c.unresolved_credit_milli
		FROM beichen_pending_settlements t JOIN gateway_calls c ON c.id=t.call_id WHERE c.id=$1`, id).Scan(&state, &student, &remaining)
	if err != nil || state != taskState || student != debit || remaining != reserve {
		t.Fatalf("task %s state=%q debit=%q reserve=%d, want %q/%q/%d: %v", id, state, student, remaining, taskState, debit, reserve, err)
	}
}

func currentPendingSettlementStatus(t *testing.T, f *accountingFixture) PendingSettlementStatus {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	status, err := ReadPendingSettlementStatus(f.ctx, tx, f.provider)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestBeichenPendingSettlementLifecyclePostgres(t *testing.T) {
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	paid := pricedPendingEvidence(t, f, "dispatch-fixed", false)
	free := pricedPendingEvidence(t, f, "dispatch-free", true)
	missing, _ := onlyPendingEvidence(t, f, "missing_dispatch_price")
	unconfirmed, _ := onlyPendingEvidence(t, f, "unconfirmed_dispatch")
	conflict, _ := onlyPendingEvidence(t, f, "missing_terminal_usage")
	terminal := pricedPendingEvidence(t, f, "terminal-only", false)
	interrupted := pricedPendingEvidence(t, f, "interrupted-counters", false)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_review_reason='missing_terminal_usage',
		finalized_at=now()-interval '5 minutes' WHERE id=$1`, terminal.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_review_reason='missing_terminal_usage',
		usage_state='interrupted',usage_reason='response_interrupted',finalized_at=now()-interval '5 minutes' WHERE id=$1`, interrupted.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET beichen_pending_since=NULL,created_at=now()-interval '9 days' WHERE id=$1`, missing.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET usage_state='partial',usage_reason='conflicting_usage_fields' WHERE id=$1`, conflict.CallID)
	const wideModel = "settlement-wide"
	f.price(t, wideModel, int64Ptr(1_000_000), int64Ptr(1_000_000), int64Ptr(100_000), int64Ptr(50_000_000))
	wide, route := f.dispatch(t, wideModel, "anthropic")
	f.finalize(t, wide, route, CallMetrics{State: UsageReported, PromptTokens: int64Ptr(100),
		CompletionTokens: int64Ptr(1), TotalTokens: int64Ptr(100_101)})
	var wideReserve int64
	if err := f.db.QueryRowContext(f.ctx, `SELECT unresolved_credit_milli FROM gateway_calls WHERE id=$1`, wide.CallID).Scan(&wideReserve); err != nil {
		t.Fatal(err)
	}
	// Later published rates never reach the committed dispatch snapshot.
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,input_rate,output_rate,cache_read_rate,cache_write_rate)
		VALUES($1,'dispatch-fixed','upstream','effective','billing',clock_timestamp(),999999999,999999999,0,0)`, f.credential)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, paid.CallID, "settled", "0.0143", 0)
	checkPendingSettlement(t, f, free.CallID, "settled", "0", 0)
	checkPendingSettlement(t, f, terminal.CallID, "settled", "0.0143", 0)
	checkPendingSettlement(t, f, wide.CallID, "waiting", "", wideReserve)
	for _, r := range []Reservation{missing, unconfirmed, conflict, interrupted} {
		checkPendingSettlement(t, f, r.CallID, "waiting", "", 10)
	}
	var oldWindow, newWindow, healthy bool
	err := f.db.QueryRowContext(f.ctx, `SELECT
		(SELECT t.pending_since=t.enrolled_at AND t.deadline_at-t.pending_since=interval '1 hour'
		 FROM beichen_pending_settlements t WHERE call_id=$1),
		(SELECT t.pending_since=c.beichen_pending_since AND t.deadline_at-t.pending_since=interval '1 hour'
		 FROM beichen_pending_settlements t JOIN gateway_calls c ON c.id=t.call_id WHERE t.call_id=$2),
		EXISTS (SELECT 1 FROM maintenance_state WHERE name='beichen-pending-settlement' AND last_success_at IS NOT NULL AND last_error IS NULL)`,
		missing.CallID, unconfirmed.CallID).Scan(&oldWindow, &newWindow, &healthy)
	if err != nil || !oldWindow || !newWindow || !healthy {
		t.Fatalf("stock window=%t new window=%t heartbeat=%t: %v", oldWindow, newWindow, healthy, err)
	}
	for _, r := range []Reservation{missing, unconfirmed, conflict, wide, interrupted} {
		expirePendingSettlement(t, f, r.CallID)
	}
	t.Setenv("NEBULA_TERMINAL_PENDING_POLICY", "hold")
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, conflict.CallID, "waiting", "", 10)
	if status := currentPendingSettlementStatus(t, f); !status.TerminalPolicyPaused || status.OverdueCalls == 0 {
		t.Fatalf("overdue reviews behind an explicit hold should be visible: %+v", status)
	}
	t.Setenv("NEBULA_TERMINAL_PENDING_POLICY", "known_only")
	expirePendingSettlement(t, f, conflict.CallID)
	expirePendingSettlement(t, f, interrupted.CallID)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Reservation{missing, unconfirmed, conflict, wide, interrupted} {
		checkPendingSettlement(t, f, r.CallID, "insufficient_evidence", "0", 0)
		receipt, err := f.store.StudentCallReceipt(f.ctx, f.student, r.RequestID)
		if err != nil || receipt.SettlementSource == nil || *receipt.SettlementSource != insufficientEvidence ||
			receipt.BaseCredits != nil || receipt.ActualCost != nil || receipt.PendingCredits != nil {
			t.Fatalf("unknown cost was shown as priced/free: %+v, %v", receipt, err)
		}
	}
	var paidCount, zeroCount int
	var reason string
	err = f.db.QueryRowContext(f.ctx, `SELECT charged_count,zero_cost_count,
		(SELECT reason FROM beichen_pending_settlements WHERE call_id=$1) FROM monthly_usage_cube WHERE project_id=$2`,
		wide.CallID, f.project).Scan(&paidCount, &zeroCount, &reason)
	if err != nil || paidCount != 2 || zeroCount != 6 || reason != "wide_amount_range" {
		t.Fatalf("usage counts/retained reason = %d/%d/%s: %v", paidCount, zeroCount, reason, err)
	}
	checkPendingSettlementBuckets(t, f, "28.6")
}

func checkPendingSettlementBuckets(t *testing.T, f *accountingFixture, milli string) {
	t.Helper()
	for _, table := range []string{"project_month_credit_buckets", "project_member_month_credit_buckets", "api_key_month_credit_buckets"} {
		var ready bool
		err := f.db.QueryRowContext(f.ctx, `SELECT COALESCE(sum(charged_milli+charged_milli_remainder),0)=$1::numeric
			AND COALESCE(sum(pending_milli),0)=0 FROM `+table, milli).Scan(&ready)
		if err != nil || !ready {
			t.Fatalf("%s does not contain exact debit %s or has pending milli: %v", table, milli, err)
		}
	}
}

func TestBeichenPendingSettlementRetriesAndLateEvidencePostgres(t *testing.T) {
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	paid := pricedPendingEvidence(t, f, "retry-fixed", false)
	late, route := onlyPendingEvidence(t, f, "missing_upstream_price")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, late.CallID, route.CredentialID, response); err == nil {
		t.Fatal("unexpected association before enrollment")
	}
	// Enroll without settling the priced row, then make the final audit write
	// fail after the attempted bucket and summary updates.
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, id := range []uuid.UUID{paid.CallID, late.CallID} {
		if err := enrollPendingSettlement(f.ctx, tx, id, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	expirePendingSettlement(t, f, paid.CallID)
	expirePendingSettlement(t, f, late.CallID)
	ledgerTestExec(t, f.ctx, f.db, `CREATE FUNCTION b3b_fail_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'isolated audit failure' USING ERRCODE='23514'; END $$;
		CREATE TRIGGER b3b_fail_audit BEFORE UPDATE ON beichen_pending_settlements
		FOR EACH ROW WHEN (NEW.state='settled') EXECUTE FUNCTION b3b_fail_audit()`)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, paid.CallID, "retry", "", 10)
	checkPendingSettlement(t, f, late.CallID, "insufficient_evidence", "0", 0)
	checkPendingSettlementBuckets(t, f, "0")
	var retryLogged bool
	err = f.db.QueryRowContext(f.ctx, `SELECT t.error_code='postgres_23514' AND t.consecutive_failures=1 AND t.next_attempt_at>now()
		AND s.last_error='item_retry' FROM beichen_pending_settlements t,maintenance_state s
		WHERE t.call_id=$1 AND s.name='beichen-pending-settlement'`, paid.CallID).Scan(&retryLogged)
	if err != nil || !retryLogged {
		t.Fatalf("missing durable retry/heartbeat: %t, %v", retryLogged, err)
	}
	// An intervening successful scan during the backoff clears item_retry
	// from the heartbeat. The persisted task must still raise the status.
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	if status := currentPendingSettlementStatus(t, f); status.State != "retrying" || status.PendingCalls != 1 ||
		status.OverdueCalls != 1 || status.RetryingCalls != 1 || status.NextRetryAt == nil || status.LastScanAt == nil {
		t.Fatalf("retry is missing from the read side: %+v", status)
	}
	ledgerTestExec(t, f.ctx, f.db, `DROP TRIGGER b3b_fail_audit ON beichen_pending_settlements`)
	expirePendingSettlement(t, f, paid.CallID)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordBeichenReceiptID(f.ctx, late.CallID, route.CredentialID, response); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Finalize(f.ctx, late, true, "succeeded", "", "", route, CallMetrics{State: UsageReported,
		PromptTokens: int64Ptr(10), CompletionTokens: int64Ptr(1), CacheHitTokens: int64Ptr(0)}); err != nil {
		t.Fatal(err)
	}
	archivePendingSettlementReceipt(t, f, route, response, 31, "0.0012345")
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, paid.CallID, "settled", "0.0143", 0)
	checkPendingSettlement(t, f, late.CallID, "insufficient_evidence", "0", 0)
	if status := currentPendingSettlementStatus(t, f); status.State != "running" || status.PendingCalls != 0 ||
		status.RetryingCalls != 0 || status.OverdueCalls != 0 || status.NextRetryAt != nil {
		t.Fatalf("retry should clear after recovery: %+v", status)
	}
	checkPendingSettlementBuckets(t, f, "14.3")
	var accounted bool
	err = f.db.QueryRowContext(f.ctx, `SELECT c.actual_credits=0.12345 AND c.school_absorbed_credits=0.12345
		AND c.completion_tokens=1 AND t.late_terminal_at IS NOT NULL AND t.late_recheck_at IS NULL AND NOT r.applied AND r.credits_booked=0
		FROM gateway_calls c JOIN beichen_pending_settlements t ON t.call_id=c.id
		JOIN beichen_call_receipts r ON r.row_id=t.late_receipt_row_id WHERE c.id=$1`, late.CallID).Scan(&accounted)
	if err != nil || !accounted {
		t.Fatalf("late evidence was not carried by the school alone: %t, %v", accounted, err)
	}
	lateReceipt := BeichenReceipt{ResponseID: response, RowID: 31, APIKeyID: 91, Model: route.UpstreamModelName,
		ActualCost: "0.0012345", OccurredAt: route.SentAt, InputTokens: 10, OutputTokens: 1}
	if applied, err := f.store.ApplyBeichenReceipt(f.ctx, route.CredentialID, lateReceipt); err != nil || applied {
		t.Fatalf("late receipt replay=%t, %v", applied, err)
	}
	checkPendingSettlementBuckets(t, f, "14.3")
}

func archivePendingSettlementReceipt(t *testing.T, f *accountingFixture, route CallRoute, response uuid.UUID, rowID int64, cost string) {
	t.Helper()
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO beichen_upstream_usage_rows
		(upstream_user_id,row_id,upstream_key_id,provider_id,credential_id,channel,request_id,model,occurred_at,
		 actual_cost,currency,billing_type,cost_details,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
		VALUES(1,$1,91,$2,$3,'GM1',$4,$5,$6,$7::numeric,'USD',0,'{}',10,1,0,0)`,
		rowID, f.provider, f.credential, "client:"+response.String(), route.UpstreamModelName, route.SentAt, cost)
}

func TestBeichenPendingSettlementPrioritizesDurableEvidencePostgres(t *testing.T) {
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	const model = "staged-evidence"
	f.price(t, model, int64Ptr(10_000_000), int64Ptr(30_000_000), int64Ptr(0), int64Ptr(0))
	r, route := f.dispatch(t, model, "openai_responses")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, route.CredentialID, response); err != nil {
		t.Fatal(err)
	}
	f.finalize(t, r, route, CallMetrics{State: UsageMissing})
	receipt := BeichenReceipt{ResponseID: response, RowID: 40, APIKeyID: 91, Model: model, ActualCost: "0.02",
		OccurredAt: route.SentAt, InputTokens: 10, OutputTokens: 1}
	if applied, err := f.store.ApplyBeichenReceipt(f.ctx, route.CredentialID, receipt); err != nil || applied {
		t.Fatalf("verified receipt should be staged, applied=%t, %v", applied, err)
	}
	expirePendingSettlement(t, f, r.CallID)
	queued := CallFinalization{Success: true, Outcome: "succeeded", Route: route, Metrics: CallMetrics{State: UsageMissing}}
	if err := f.store.QueueCallFinalization(f.ctx, r.CallID, queued); err != nil {
		t.Fatal(err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_call_finalizations SET retry_at=now()+interval '1 hour' WHERE call_id=$1`, r.CallID)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	var waiting bool
	err := f.db.QueryRowContext(f.ctx, `SELECT t.state='waiting' AND t.reason='gateway_finalization_pending'
		AND t.next_attempt_at>=q.retry_at AND t.receipt_evidence IS NOT NULL AND c.student_credits IS NULL
		FROM beichen_pending_settlements t JOIN gateway_call_finalizations q USING(call_id) JOIN gateway_calls c ON c.id=t.call_id
		WHERE t.call_id=$1`, r.CallID).Scan(&waiting)
	if err != nil || !waiting {
		t.Fatalf("queued terminal observation was passed over: %t, %v", waiting, err)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_call_finalizations SET retry_at=now()-interval '1 second' WHERE call_id=$1`, r.CallID)
	if err := f.store.retryCallFinalizations(f.ctx); err != nil {
		t.Fatal(err)
	}
	expirePendingSettlement(t, f, r.CallID)
	ledgerTestExec(t, f.ctx, f.db, `CREATE FUNCTION b3b_fail_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'isolated receipt write failure' USING ERRCODE='23514'; END $$;
		CREATE TRIGGER b3b_fail_receipt BEFORE INSERT ON beichen_call_receipts FOR EACH ROW EXECUTE FUNCTION b3b_fail_receipt()`)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	err = f.db.QueryRowContext(f.ctx, `SELECT state='retry' AND error_code='postgres_23514' AND (receipt_evidence->>'RowID')::bigint=40
		FROM beichen_pending_settlements t WHERE call_id=$1`, r.CallID).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("expiry discarded receipt after transient write fault: %t, %v", preserved, err)
	}
	checkPendingSettlementBuckets(t, f, "0")
	ledgerTestExec(t, f.ctx, f.db, `DROP TRIGGER b3b_fail_receipt ON beichen_call_receipts`)
	expirePendingSettlement(t, f, r.CallID)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, r.CallID, "settled", "0.0143", 0)
	var linked bool
	err = f.db.QueryRowContext(f.ctx, `SELECT r.applied AND r.credits_booked=0.0143 AND r.actual_cost=0.02
		AND t.reason='verified_receipt' FROM beichen_call_receipts r JOIN beichen_pending_settlements t USING(call_id) WHERE r.row_id=40`).Scan(&linked)
	if err != nil || !linked {
		t.Fatalf("verified receipt or pinned quote was lost: %t, %v", linked, err)
	}
}

func TestBeichenPendingSettlementArchiveOwnershipPostgres(t *testing.T) {
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	unique, uniqueRoute := f.dispatch(t, "archive-unique", "openai_responses")
	ambiguous, ambiguousRoute := f.dispatch(t, "archive-ambiguous", "openai_responses")
	for _, item := range []struct {
		r     Reservation
		route CallRoute
		rows  []int64
	}{
		{unique, uniqueRoute, []int64{51}}, {ambiguous, ambiguousRoute, []int64{52, 53}},
	} {
		response := uuid.New()
		if err := f.store.RecordBeichenReceiptID(f.ctx, item.r.CallID, item.route.CredentialID, response); err != nil {
			t.Fatal(err)
		}
		f.finalize(t, item.r, item.route, CallMetrics{State: UsageMissing})
		for _, row := range item.rows {
			archivePendingSettlementReceipt(t, f, item.route, response, row, "0.0001")
		}
	}
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, unique.CallID, "settled", "0.011", 0)
	expirePendingSettlement(t, f, ambiguous.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET finalized_at=now()-interval '1 minute 1 second'
		WHERE id=$1`, ambiguous.CallID)
	// Snapshot the ambiguous evidence before expiry, while the original
	// billable time window still contains the archive rows.
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, ambiguous.CallID, "insufficient_evidence", "0", 0)
	var ownershipSafe bool
	err := f.db.QueryRowContext(f.ctx, `SELECT t.evidence->'Receipt'->>'State'='archive_conflict'
		AND NOT EXISTS (SELECT 1 FROM beichen_call_receipts WHERE call_id=t.call_id)
		FROM beichen_pending_settlements t WHERE t.call_id=$1`, ambiguous.CallID).Scan(&ownershipSafe)
	if err != nil || !ownershipSafe {
		t.Fatalf("ambiguous receipt was considered verified: %t, %v", ownershipSafe, err)
	}
	staged, route := f.dispatch(t, "website-ambiguous", "openai_responses")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, staged.CallID, route.CredentialID, response); err != nil {
		t.Fatal(err)
	}
	f.finalize(t, staged, route, CallMetrics{State: UsageMissing})
	for _, row := range []int64{54, 55} {
		receipt := BeichenReceipt{ResponseID: response, RowID: row, APIKeyID: 91, Model: route.UpstreamModelName,
			ActualCost: "0.0001", OccurredAt: route.SentAt, InputTokens: 10, OutputTokens: 1}
		if applied, err := f.store.ApplyBeichenReceipt(f.ctx, route.CredentialID, receipt); err != nil || applied {
			t.Fatalf("duplicate website receipt applied: %t, %v", applied, err)
		}
	}
	expirePendingSettlement(t, f, staged.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET finalized_at=now()-interval '1 minute 1 second'
		WHERE id=$1`, staged.CallID)
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	checkPendingSettlement(t, f, staged.CallID, "insufficient_evidence", "0", 0)
	err = f.db.QueryRowContext(f.ctx, `SELECT t.evidence->'Receipt'->>'State'='response_conflict'
		AND (t.receipt_evidence->>'RowID')::bigint=54 AND NOT EXISTS (SELECT 1 FROM beichen_call_receipts WHERE call_id=t.call_id)
		FROM beichen_pending_settlements t WHERE t.call_id=$1`, staged.CallID).Scan(&ownershipSafe)
	if err != nil || !ownershipSafe {
		t.Fatalf("conflicting website row replaced the staged proof: %t, %v", ownershipSafe, err)
	}
	checkPendingSettlementBuckets(t, f, "11")
}

func TestBeichenPendingSettlementWindowGuardPostgres(t *testing.T) {
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	if status := currentPendingSettlementStatus(t, f); status.State != "stale" || status.LastScanAt != nil {
		t.Fatalf("worker without a heartbeat should have unknown freshness: %+v", status)
	}
	r, _ := onlyPendingEvidence(t, f, "missing_terminal_usage")
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET finalized_at=now()-interval '5 minutes' WHERE id=$1`, r.CallID)
	t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", "unapproved")
	if err := runPendingSettlementCycle(f.ctx, f.db); err == nil {
		t.Fatal("invalid configuration enabled a settlement worker")
	}
	if state, paid, _, _ := f.charge(t, r.CallID); state != "pending_review" || paid != "" {
		t.Fatalf("invalid configuration triggered legacy booking: %s %s", state, paid)
	}
	if status := currentPendingSettlementStatus(t, f); status.State != "configuration_error" || status.WindowSeconds != 0 {
		t.Fatalf("invalid window should be visible: %+v", status)
	}
	t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", "1h")
	if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	expirePendingSettlement(t, f, r.CallID)
	for _, pause := range []string{"", "off"} {
		t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", pause)
		if err := runPendingSettlementCycle(f.ctx, f.db); err != nil {
			t.Fatal(err)
		}
		checkPendingSettlement(t, f, r.CallID, "waiting", "", 10)
		if status := currentPendingSettlementStatus(t, f); status.State != "paused" || status.OverdueCalls != 1 {
			t.Fatalf("pause %q should keep overdue tasks and reserves visible: %+v", pause, status)
		}
	}
	t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", "1h")
	if result, err := ResolveStaleTerminalPending(f.ctx, f.db, 1); err != nil || result.Resolved != 1 || result.Errors != 0 {
		t.Fatalf("combined terminal worker did not resume the persisted task: %+v, %v", result, err)
	}
	checkPendingSettlement(t, f, r.CallID, "insufficient_evidence", "0", 0)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE maintenance_state SET last_error='postgres_23514',updated_at=now()
		WHERE name='beichen-pending-settlement'`)
	if status := currentPendingSettlementStatus(t, f); status.State != "failed" || status.LastScanAt == nil {
		t.Fatalf("latest scan failure should be visible: %+v", status)
	}
	ledgerTestExec(t, f.ctx, f.db, `UPDATE maintenance_state SET updated_at=now()-interval '4 minutes'
		WHERE name='beichen-pending-settlement'`)
	if status := currentPendingSettlementStatus(t, f); status.State != "stale" || status.LastScanAt == nil {
		t.Fatalf("outdated heartbeat should be visible: %+v", status)
	}
}

func TestBeichenPendingSettlementLateReceiptAfterExactGatewayBookingPostgres(t *testing.T) {
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	const model = "exact-before-enrollment"
	f.price(t, model, int64Ptr(10_000_000), int64Ptr(30_000_000), int64Ptr(10_000_000), int64Ptr(10_000_000))
	r, route := f.dispatch(t, model, "openai_responses")
	response := uuid.New()
	if err := f.store.RecordBeichenReceiptID(f.ctx, r.CallID, route.CredentialID, response); err != nil {
		t.Fatal(err)
	}
	f.finalize(t, r, route, CallMetrics{State: UsageReported, PromptTokens: int64Ptr(10), CompletionTokens: int64Ptr(1)})
	// The tighter quote is already unique even with the input split missing.
	// A later receipt reporting extra output used to qualify for a supplement.
	var protected bool
	err := f.db.QueryRowContext(f.ctx, `SELECT pricing_detail->>'settlement_policy'=$2
		AND pricing_detail->>'amount_source'='estimated_unique_amount' AND student_credits=0.0143
		AND NOT EXISTS (SELECT 1 FROM beichen_pending_settlements WHERE call_id=$1)
		FROM gateway_calls WHERE id=$1`, r.CallID, pendingSettlementPolicy).Scan(&protected)
	if err != nil || !protected {
		t.Fatalf("exact gateway charge lost the policy marker: %t, %v", protected, err)
	}
	t.Setenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER", "")
	receipt := BeichenReceipt{ResponseID: response, RowID: 61, APIKeyID: 91, Model: model, ActualCost: "0.00016",
		OccurredAt: route.SentAt, InputTokens: 10, OutputTokens: 2}
	if applied, err := f.store.ApplyBeichenReceipt(f.ctx, route.CredentialID, receipt); err != nil || applied {
		t.Fatalf("late receipt supplemented a charge under the settlement policy: %t, %v", applied, err)
	}
	var recorded bool
	err = f.db.QueryRowContext(f.ctx, `SELECT NOT applied AND credits_booked=0.0143 AND actual_cost=0.00016
		FROM beichen_call_receipts WHERE call_id=$1`, r.CallID).Scan(&recorded)
	if err != nil || !recorded {
		t.Fatalf("late receipt was not retained for reconciliation: %t, %v", recorded, err)
	}
	checkPendingSettlementBuckets(t, f, "14.3")
}

func TestBeichenPendingSettlementTwoProcessesPostgres(t *testing.T) {
	const workerSchema = "NEBULA_B3B_TEST_WORKER_SCHEMA"
	if schema := os.Getenv(workerSchema); schema != "" {
		config, err := pgx.ParseConfig(os.Getenv("NEBULA_TEST_POSTGRES"))
		_, schemaErr := uuid.Parse(strings.TrimPrefix(schema, "beichen_ledger_"))
		if err != nil || !strings.HasPrefix(schema, "beichen_ledger_") || schemaErr != nil ||
			config.Host != "127.0.0.1" || !testutil.IsIsolatedPostgresDatabase(config.Database) || config.TLSConfig != nil || len(config.Fallbacks) != 0 {
			t.Fatal("requires an isolated loopback ledger test schema")
		}
		config.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize() + ",public"
		config.RuntimeParams["application_name"] = "b3b_test_" + schema
		db := stdlib.OpenDB(*config)
		defer db.Close()
		if err := runPendingSettlementCycle(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		return
	}
	enablePendingSettlement(t)
	f := newAccountingFixture(t)
	r := pricedPendingEvidence(t, f, "cross-process", false)
	var schema string
	if err := f.db.QueryRowContext(f.ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	lock, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(f.ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, f.student); err != nil {
		t.Fatal(err)
	}
	// Both workers use the actual background cycle from separate processes.
	var workers [2]*exec.Cmd
	var outputs [2]bytes.Buffer
	for i := range workers {
		workers[i] = exec.CommandContext(f.ctx, os.Args[0], "-test.run=^TestBeichenPendingSettlementTwoProcessesPostgres$", "-test.v")
		workers[i].Env = append(os.Environ(), workerSchema+"="+schema)
		workers[i].Stdout, workers[i].Stderr = &outputs[i], &outputs[i]
		if err := workers[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	var blocked int
	for time.Now().Before(deadline) {
		if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE application_name=$1 AND wait_event_type='Lock'`, "b3b_test_"+schema).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked == 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := lock.Commit(); err != nil {
		t.Fatal(err)
	}
	for i, worker := range workers {
		if err := worker.Wait(); err != nil {
			t.Fatalf("worker %d: %v\n%s", i, err, &outputs[i])
		}
	}
	if blocked != 2 {
		t.Fatalf("expected both workers to compete for the same student/call, saw %d", blocked)
	}
	checkPendingSettlement(t, f, r.CallID, "settled", "0.0143", 0)
	checkPendingSettlementBuckets(t, f, "14.3")
	var once bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT charged_count=1 AND zero_cost_count=0 FROM monthly_usage_cube WHERE project_id=$1`, f.project).
		Scan(&once); err != nil || !once {
		t.Fatalf("the usage cube recorded more than one first charge: %v", err)
	}
}
