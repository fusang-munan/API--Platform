package usage

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

func releaseUndispatchedKeyCalls(ctx context.Context, tx *sql.Tx, keyID uuid.UUID) error {
	// Any attempt, including a finished one, may carry evidence of dispatch.
	// Its normal finalizer or recovery path still owns that reservation.
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.beichen_state IS NOT NULL,c.credit_milli
		FROM gateway_calls c
		WHERE c.api_key_id=$1 AND c.billing_state='pending' AND c.sent_at IS NULL
			AND c.beichen_dispatch_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM gateway_call_attempts a WHERE a.call_id=c.id)
		ORDER BY c.month,c.id FOR UPDATE`, keyID)
	if err != nil {
		return err
	}
	type undispatched struct {
		id     uuid.UUID
		routed bool
		hold   int64
	}
	var calls []undispatched
	for rows.Next() {
		var call undispatched
		if err := rows.Scan(&call.id, &call.routed, &call.hold); err != nil {
			rows.Close()
			return err
		}
		calls = append(calls, call)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	const category = "deactivated_before_dispatch"
	const message = "API key was deactivated before upstream dispatch."
	for _, call := range calls {
		if call.routed {
			if err := finishRoutedCall(ctx, tx, call.id, false, "upstream_failed", category, message,
				CallRoute{DefinitelyNotSent: true}, CallMetrics{}); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET billing_state='failed',credit_milli=0,
			outcome='upstream_failed',error_category=$2,error_message=$3,finalized_at=now(),lease_expires_at=NULL
			WHERE id=$1`, call.id, category, message); err != nil {
			return err
		}
		if call.hold > 0 {
			if err := postLedgerBuckets(ctx, tx, call.id, call.hold, "0"); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitored_inputs WHERE call_id=$1`, call.id); err != nil {
			return err
		}
		if err := refreshLedgerTurn(ctx, tx, call.id, "0", false); err != nil {
			return err
		}
	}
	return nil
}
