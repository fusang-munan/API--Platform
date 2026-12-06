package usage

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

type PendingSettlementStatus struct {
	State                string     `json:"state"`
	WindowSeconds        float64    `json:"window_seconds,omitempty"`
	TerminalPolicyPaused bool       `json:"terminal_policy_paused"`
	PendingCalls         int64      `json:"pending_calls"`
	OverdueCalls         int64      `json:"overdue_calls"`
	RetryingCalls        int64      `json:"retrying_calls"`
	AwaitingEnrollment   int64      `json:"awaiting_enrollment_calls"`
	NextRetryAt          *time.Time `json:"next_retry_at"`
	LastScanAt           *time.Time `json:"last_scan_at"`
}

// ReadPendingSettlementStatus describes the supplier's current queue alongside
// the shared worker heartbeat.
func ReadPendingSettlementStatus(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, providerID uuid.UUID) (PendingSettlementStatus, error) {
	window, configErr := pendingSettlementWindow()
	status := PendingSettlementStatus{WindowSeconds: window.Seconds(), TerminalPolicyPaused: !terminalPendingEnabled()}
	var fresh bool
	var heartbeatError string
	err := db.QueryRowContext(ctx, `
WITH queue AS (
	SELECT count(*) AS pending_calls,
		count(*) FILTER (WHERE t.deadline_at<=statement_timestamp()) AS overdue_calls,
		count(*) FILTER (WHERE t.state='retry' AND t.next_attempt_at IS NOT NULL) AS retrying_calls,
		min(t.next_attempt_at) FILTER (WHERE t.state='retry') AS next_retry_at,
		count(*) FILTER (WHERE t.call_id IS NULL) AS awaiting_enrollment
	FROM gateway_calls c
	LEFT JOIN beichen_pending_settlements t ON t.call_id=c.id AND t.completed_at IS NULL
	LEFT JOIN provider_credentials pc ON pc.id=c.beichen_dispatch_credential_id
	WHERE c.beichen_state='pending_review' AND COALESCE(pc.provider_id,c.provider_id)=$1
)
SELECT queue.pending_calls,queue.overdue_calls,queue.retrying_calls,queue.next_retry_at,queue.awaiting_enrollment,m.updated_at,
	COALESCE(m.updated_at>statement_timestamp()-interval '3 minutes',false),COALESCE(m.last_error,'')
FROM queue LEFT JOIN maintenance_state m ON m.name=$2`, providerID, pendingSettlementJob).
		Scan(&status.PendingCalls, &status.OverdueCalls, &status.RetryingCalls, &status.NextRetryAt, &status.AwaitingEnrollment, &status.LastScanAt,
			&fresh, &heartbeatError)
	if err != nil {
		return PendingSettlementStatus{}, err
	}
	switch {
	case configErr != nil || fresh && heartbeatError == "invalid_window_configuration":
		status.State = "configuration_error"
	case window == 0 || fresh && heartbeatError == "disabled":
		status.State = "paused"
	case !fresh:
		status.State = "stale"
	case heartbeatError != "" && heartbeatError != "item_retry":
		status.State = "failed"
	case status.RetryingCalls > 0 || heartbeatError == "item_retry":
		status.State = "retrying"
	default:
		status.State = "running"
	}
	return status, nil
}
