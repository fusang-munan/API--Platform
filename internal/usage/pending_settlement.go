package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage/pendingaudit"
)

const pendingSettlementPolicy = "beichen-evidence-close-v1"
const pendingSettlementJob = "beichen-pending-settlement"
const insufficientEvidence = "insufficient_evidence_closed"

func pendingSettlementWindow() (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv("NEBULA_BEICHEN_PENDING_CLOSE_AFTER"))
	if value == "" || value == "off" {
		return 0, nil
	}
	window, err := time.ParseDuration(value)
	if err != nil || window < time.Microsecond {
		return 0, errors.New("NEBULA_BEICHEN_PENDING_CLOSE_AFTER must be a positive duration or off")
	}
	return window, nil
}

func pendingSettlementProtected(ctx context.Context, tx *sql.Tx, callID uuid.UUID) (bool, error) {
	if window, _ := pendingSettlementWindow(); window > 0 {
		return true, nil
	}
	var enrolled bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM beichen_pending_settlements WHERE call_id=$1)`, callID).Scan(&enrolled)
	return enrolled, err
}

const registerPendingSettlements = `
	INSERT INTO beichen_pending_settlements(call_id,policy_version,pending_since,deadline_at,review_reason)
	SELECT c.id,$1,COALESCE(c.beichen_pending_since,statement_timestamp()),
		COALESCE(c.beichen_pending_since,statement_timestamp())+$2::bigint*interval '1 microsecond',c.beichen_review_reason
	FROM gateway_calls c WHERE c.beichen_state='pending_review' AND `

func enrollPendingSettlement(ctx context.Context, tx *sql.Tx, callID uuid.UUID, window time.Duration) error {
	_, err := tx.ExecContext(ctx, registerPendingSettlements+`c.id=$3 ON CONFLICT (call_id) DO NOTHING`,
		pendingSettlementPolicy, window.Microseconds(), callID)
	return err
}

type pendingSettlementResult struct {
	Settled, Closed, Failed int
}

func resolvePendingSettlements(ctx context.Context, db *sql.DB, window time.Duration, limit int) (pendingSettlementResult, error) {
	var result pendingSettlementResult
	limit = max(1, min(limit, 500))
	if _, err := db.ExecContext(ctx, registerPendingSettlements+`NOT EXISTS (
		SELECT 1 FROM beichen_pending_settlements t WHERE t.call_id=c.id
	) ORDER BY c.created_at,c.id LIMIT $3 FOR KEY SHARE OF c SKIP LOCKED ON CONFLICT (call_id) DO NOTHING`,
		pendingSettlementPolicy, window.Microseconds(), limit); err != nil {
		return result, err
	}
	rows, err := db.QueryContext(ctx, `SELECT t.call_id FROM beichen_pending_settlements t
		WHERE t.next_attempt_at<=statement_timestamp()
		ORDER BY t.next_attempt_at,t.deadline_at,t.call_id LIMIT $1`, limit)
	if err != nil {
		return result, err
	}
	ids, err := readUUIDRows(rows)
	if err != nil {
		return result, err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
		state, err := resolvePendingSettlement(attempt, db, id, false)
		cancel()
		switch {
		case err != nil:
			result.Failed++
			code := pendingTrialErrorCode(err)
			slog.ErrorContext(ctx, "北辰待核自动处理失败", "call_id", id, "error_code", code)
			record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_, saveErr := db.ExecContext(record, `UPDATE beichen_pending_settlements SET state='retry',
				consecutive_failures=consecutive_failures+1,error_code=$2,reviewed_at=clock_timestamp(),
				next_attempt_at=statement_timestamp()+LEAST(consecutive_failures+1,15)*interval '1 minute'
				WHERE call_id=$1 AND next_attempt_at<=statement_timestamp()`, id, code)
			cancel()
			if saveErr != nil {
				// Keep processing the rest of the batch, even when a task's
				// error record cannot be written.
				slog.ErrorContext(ctx, "北辰待核重试记录失败", "call_id", id, "error_code", pendingTrialErrorCode(saveErr))
			}
		case state == "settled":
			result.Settled++
		case state == "insufficient_evidence":
			result.Closed++
		}
	}
	return result, nil
}

type pendingSettlementTask struct {
	state           string
	due             bool
	expired         bool
	receiptEvidence []byte
}

func resolvePendingSettlement(ctx context.Context, db *sql.DB, id uuid.UUID, lateReceipt bool) (string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// A response claim always locks the response before touching the call.
	// Price/ledger writers take the student lock before touching the call.
	var response, credential uuid.NullUUID
	err = tx.QueryRowContext(ctx, `SELECT beichen_receipt_response_id,beichen_dispatch_credential_id
		FROM gateway_calls WHERE id=$1`, id).Scan(&response, &credential)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if response.Valid {
		if err := lockBeichenResponse(ctx, tx, response.UUID); err != nil {
			return "", err
		}
		if credential.Valid {
			if err := lockBeichenReceiptBinding(ctx, tx, credential.UUID); err != nil {
				return "", err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `SELECT id FROM users WHERE id=(SELECT user_id FROM gateway_calls WHERE id=$1) FOR NO KEY UPDATE`, id); err != nil {
		return "", err
	}
	var state string
	var currentResponse, currentCredential uuid.NullUUID
	err = tx.QueryRowContext(ctx, `SELECT beichen_state,beichen_receipt_response_id,beichen_dispatch_credential_id
		FROM gateway_calls WHERE id=$1 FOR UPDATE`, id).
		Scan(&state, &currentResponse, &currentCredential)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (response != currentResponse || credential != currentCredential)) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var task pendingSettlementTask
	err = tx.QueryRowContext(ctx, `SELECT state,COALESCE((CASE WHEN $2 THEN late_recheck_at ELSE next_attempt_at END)<=statement_timestamp(),false),
		deadline_at<=statement_timestamp(),receipt_evidence FROM beichen_pending_settlements WHERE call_id=$1 FOR UPDATE`, id, lateReceipt).
		Scan(&task.state, &task.due, &task.expired, &task.receiptEvidence)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !task.due) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if lateReceipt {
		return "", reconcileClosedPendingReceipt(ctx, tx, id, credential.UUID)
	}
	return finishPendingSettlement(ctx, tx, id, state, task, credential.UUID)
}

// Late archive checks have their own batch and schedule, so historical rows
// looking for receipts cannot consume active review capacity.
func reconcileClosedPendingReceipts(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT call_id FROM beichen_pending_settlements
		WHERE late_recheck_at<=statement_timestamp() ORDER BY late_recheck_at,call_id LIMIT 20`)
	if err != nil {
		return err
	}
	ids, err := readUUIDRows(rows)
	if err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		if ctx.Err() != nil {
			return errors.Join(failures, ctx.Err())
		}
		attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := resolvePendingSettlement(attempt, db, id, true)
		cancel()
		if err == nil {
			continue
		}
		slog.ErrorContext(ctx, "北辰关闭后回执核对失败", "call_id", id, "error_code", pendingTrialErrorCode(err))
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_, saveErr := db.ExecContext(record, `UPDATE beichen_pending_settlements SET late_recheck_at=statement_timestamp()+interval '15 minutes'
			WHERE call_id=$1 AND late_recheck_at<=statement_timestamp()`, id)
		cancel()
		failures = errors.Join(failures, err, saveErr)
	}
	return failures
}

func reconcileClosedPendingReceipt(ctx context.Context, tx *sql.Tx, id, credential uuid.UUID) error {
	evidence, err := readPendingTrialReceipt(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := settlePendingReceipt(ctx, tx, id, "charged", "insufficient_evidence", credential, nil, evidence); err != nil {
		return err
	}
	// A successful match clears late_recheck_at in the same transaction.
	if _, err := tx.ExecContext(ctx, `UPDATE beichen_pending_settlements SET late_recheck_at=statement_timestamp()+interval '1 day'
		WHERE call_id=$1 AND late_recheck_at IS NOT NULL`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func finishPendingSettlement(ctx context.Context, tx *sql.Tx, id uuid.UUID, state string, task pendingSettlementTask, credential uuid.UUID) (string, error) {
	if state != "pending_review" {
		// A gateway finalization or receipt may have settled while the task
		// was parked. Preserve any staged receipt as reconciliation evidence.
		if state == "charged" && len(task.receiptEvidence) > 0 {
			if _, err := settlePendingReceipt(ctx, tx, id, state, task.state, credential, task.receiptEvidence, PendingTrialReceipt{}); err != nil {
				return "", err
			}
		}
		return completePendingSettlement(ctx, tx, id, "resolved_elsewhere", "ledger_"+state, nil, nil)
	}
	call := pendingCallEvidence{id: id}
	trial, err := readBeichenPendingTrial(ctx, tx, &call)
	if errors.Is(err, errPendingEvidence) {
		trial.Disposition, trial.Reason = pendingTrialConflict, "invalid_stored_usage_evidence"
	} else if err != nil {
		return "", err
	}
	if trial.FinalizationRetryAt != nil {
		return "", deferPendingSettlement(ctx, tx, id, trial.Reason, nil, trial.FinalizationRetryAt)
	}
	applied, err := settlePendingReceipt(ctx, tx, id, state, task.state, credential, task.receiptEvidence, trial.Receipt)
	if err != nil {
		return "", err
	}
	evidence, err := json.Marshal(struct {
		Quote         PendingTrialQuote
		Receipt       PendingTrialReceipt
		ObservedUsage CallMetrics
		CacheWrite5m  sql.NullString
		CacheWrite1h  sql.NullString
		Disposition   string
		Class         string
		Candidate     string
		Upper         string
	}{trial.Quote, trial.Receipt, call.metrics, call.cacheWrite5m, call.cacheWrite1h,
		trial.Disposition, trial.Class, trial.CandidateCredits, trial.UpperCredits})
	if err != nil {
		return "", err
	}
	if applied {
		return completePendingSettlement(ctx, tx, id, "settled", "verified_receipt", evidence, trial.ReservedWholeCredits)
	}
	if call.review == "missing_terminal_usage" && trial.Disposition == pendingTrialTerminal {
		if !terminalPendingEnabled() || trial.TerminalEligibleAt == nil || time.Now().Before(*trial.TerminalEligibleAt) {
			return "", deferPendingSettlement(ctx, tx, id, trial.Reason, evidence, trial.TerminalEligibleAt)
		}
	}
	if call.review == "missing_terminal_usage" && !terminalPendingEnabled() {
		return "", deferPendingSettlement(ctx, tx, id, "terminal_policy_disabled", evidence, nil)
	}
	charge, reason, err := provePendingCharge(ctx, tx, call, trial)
	if err != nil {
		return "", err
	}
	if charge.base != "" {
		charge.annotation = json.RawMessage(`{"settlement_policy":"` + pendingSettlementPolicy + `"}`)
		if err := bookBeichenCharge(ctx, tx, id, charge); err != nil {
			return "", err
		}
		return completePendingSettlement(ctx, tx, id, "settled", "dispatch_quote", evidence, trial.ReservedWholeCredits)
	}
	if reason == "" {
		reason = trial.Reason
	}
	if !task.expired {
		return "", deferPendingSettlement(ctx, tx, id, reason, evidence, nil)
	}
	if err := closePendingWithoutEvidence(ctx, tx, id, reason); err != nil {
		return "", err
	}
	return completePendingSettlement(ctx, tx, id, "insufficient_evidence", reason, evidence, trial.ReservedWholeCredits)
}

func deferPendingSettlement(ctx context.Context, tx *sql.Tx, id uuid.UUID, reason string, evidence []byte, notBefore *time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE beichen_pending_settlements SET state='waiting',reason=$2,evidence=$3,
		reviewed_at=clock_timestamp(),consecutive_failures=0,error_code=NULL,
		next_attempt_at=GREATEST($4,LEAST(deadline_at,statement_timestamp()+interval '1 minute'),statement_timestamp()+interval '1 second')
		WHERE call_id=$1`, id, reason, evidence, notBefore)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func completePendingSettlement(ctx context.Context, tx *sql.Tx, id uuid.UUID, state, reason string, evidence []byte, reserve any) (string, error) {
	_, err := tx.ExecContext(ctx, `UPDATE beichen_pending_settlements SET state=$2,reason=$3,next_attempt_at=NULL,
		completed_at=clock_timestamp(),reviewed_at=clock_timestamp(),evidence=COALESCE($4,evidence),
		released_whole_credits=$5,consecutive_failures=0,error_code=NULL,
		late_recheck_at=CASE WHEN $2='insufficient_evidence' AND EXISTS (
			SELECT 1 FROM gateway_calls WHERE id=$1 AND beichen_receipt_response_id IS NOT NULL
		) THEN statement_timestamp()+interval '1 minute' END WHERE call_id=$1`, id, state, reason, evidence, reserve)
	if err != nil {
		return "", err
	}
	return state, tx.Commit()
}

func provePendingCharge(ctx context.Context, tx *sql.Tx, call pendingCallEvidence, trial BeichenPendingTrial) (beichenCharge, string, error) {
	if trial.Disposition == pendingTrialConflict || call.priceAt == nil || (!call.successful && call.review != "missing_terminal_usage") {
		return beichenCharge{}, "", nil
	}
	metrics, err := call.readMetrics()
	if err != nil {
		return beichenCharge{}, "", err
	}
	if call.review == "missing_terminal_usage" && metrics.State == UsageInterrupted {
		// An interrupted response can contain a consistent interim snapshot.
		// It does not establish the final price, including the applicable tier.
		return beichenCharge{}, "terminal_usage_unconfirmed", nil
	}
	metrics.CacheTTL = observedCacheTTL(metrics)
	if metrics.CacheTTL == "min" {
		return beichenCharge{}, "unknown_cache_ttl", nil
	}
	charge, reason, missingRate, err := quoteBeichenReport(ctx, tx, call.id, metrics)
	if err != nil {
		return beichenCharge{}, "", err
	}
	if provisionalBeichenCharge(charge) {
		return beichenCharge{}, "unconfirmed_billable_usage", nil
	}
	if charge.base == "" {
		switch {
		case trial.Class == pendingaudit.ClassWide:
			reason = "wide_amount_range"
		case trial.Class == pendingaudit.ClassNarrow:
			reason = "nonunique_amount"
		case reason == "":
			reason = missingRate
		}
	}
	return charge, reason, nil
}

func provisionalBeichenCharge(charge beichenCharge) bool {
	var evidence struct {
		AmountSource string `json:"amount_source"`
	}
	return len(charge.detail) > 0 && json.Unmarshal(charge.detail, &evidence) == nil && evidence.AmountSource == "confirmed_tokens_only"
}

func closePendingWithoutEvidence(ctx context.Context, tx *sql.Tx, id uuid.UUID, reason string) error {
	result, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET
		beichen_state='charged',billing_state='charged',beichen_review_reason=NULL,unresolved_credit_milli=0,
		credit_milli=0,beichen_credit_exact=0,student_credits=0,actual_credits=NULL,school_absorbed_credits=NULL,
		beichen_base_credits=NULL,beichen_base_source=NULL,
		pricing_detail=(COALESCE(pricing_detail,'{}'::jsonb)-'terminal_retry_epoch'-'terminal_blocked'-'base_credits'-'base_source') ||
			jsonb_build_object('settlement_policy',$2::text,'amount_source',$3::text,'closure_reason',$4::text,
				'cost_bearer','school','late_evidence_policy','reconciliation_only','priced',false)
		WHERE id=$1 AND beichen_state='pending_review'`, id, pendingSettlementPolicy, insufficientEvidence, reason)
	if err := requireLedgerRow(result, err); err != nil {
		return err
	}
	if err := postLedgerCharge(ctx, tx, id, "0"); err != nil {
		return err
	}
	return refreshLedgerTurn(ctx, tx, id, "0", true)
}
