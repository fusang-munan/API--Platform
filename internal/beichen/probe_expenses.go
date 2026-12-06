package beichen

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

// BeginManualProbe records teacher-initiated probes that use a stored school Key.
// A bookkeeping outage must not turn a diagnostic probe into an availability failure.
func (s *Service) BeginManualProbe(ctx context.Context, provider, credential uuid.UUID, revision time.Time, model, protocol string) uuid.UUID {
	if s == nil || s.db == nil || provider == uuid.Nil || credential == uuid.Nil {
		return uuid.Nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil
	}
	save, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err = s.db.ExecContext(save, `INSERT INTO beichen_probe_usage
 (id,provider_id,credential_id,credential_revision,model,protocol,checked_at,error_code,manual_diagnostic)
 VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp(),'outcome_unknown',true)`, id, provider, credential, revision, model, protocol)
	if err != nil {
		slog.WarnContext(ctx, "北辰手动探活尝试未记账")
		return uuid.Nil
	}
	s.beginProbeReceipt(ctx, id)
	return id
}

func (s *Service) beginProbeReceipt(ctx context.Context, id uuid.UUID) {
	save, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err := s.db.ExecContext(save, `
WITH pinned AS (
 SELECT p.id, a.upstream_key_id,
  COALESCE(cp.upstream_user_id,
    CASE WHEN ch.discovery_error IS NULL AND ch.checked_at>=a.updated_at THEN ch.upstream_user_id END) AS owner
 FROM beichen_probe_usage p
 JOIN beichen_receipt_active_bindings a ON a.credential_id=p.credential_id AND a.updated_at=p.credential_revision
 JOIN provider_credentials c ON c.id=p.credential_id AND c.provider_id=p.provider_id
 JOIN beichen_provision_channels ch ON ch.credential_id=p.credential_id
 LEFT JOIN beichen_usage_checkpoints cp ON cp.credential_id=p.credential_id AND cp.revision=a.updated_at
    AND cp.upstream_key_id=a.upstream_key_id
 WHERE p.id=$1 AND (cp.upstream_user_id IS NULL OR ch.upstream_user_id IS NULL
    OR cp.upstream_user_id=ch.upstream_user_id)
)
UPDATE beichen_probe_usage p SET receipt_sent_at=clock_timestamp(),
 receipt_upstream_user_id=(SELECT owner FROM pinned),
 receipt_upstream_key_id=(SELECT upstream_key_id FROM pinned WHERE owner IS NOT NULL)
WHERE p.id=$1 AND p.receipt_sent_at IS NULL`, id)
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "北辰探活派发账务凭证未保存", "probe_id", id)
	}
}

// FinishProbeReceipt saves identity independently of probe health and counters.
// An HTTP failure can still have a valid upstream response ID and debit.
func (s *Service) FinishProbeReceipt(ctx context.Context, id, response uuid.UUID, status int, reason string) {
	if id == uuid.Nil {
		return
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := s.finishProbeReceipt(save, id, response, status, reason); err != nil {
		slog.WarnContext(ctx, "北辰探活响应账务凭证未保存", "probe_id", id)
	}
}

func (s *Service) finishProbeReceipt(ctx context.Context, id, response uuid.UUID, status int, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var responseID any
	if response != uuid.Nil {
		responseID = response
		if _, err := tx.ExecContext(ctx, usage.BeichenResponseLockSQL, response.String()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE beichen_probe_usage SET
 receipt_response_id=$2,receipt_finished_at=GREATEST(receipt_sent_at,clock_timestamp()),
 status_code=CASE WHEN manual_diagnostic THEN NULLIF($3::int,0) ELSE status_code END,
 error_code=CASE WHEN manual_diagnostic THEN NULLIF($4,'') ELSE error_code END
WHERE id=$1 AND receipt_sent_at IS NOT NULL AND receipt_finished_at IS NULL`, id, responseID, status, reason); err != nil {
		return err
	}
	return tx.Commit()
}

// The archive and probe jobs can finish in either order. A bounded scan picks
// up new evidence from either side without reopening any student ledger.
func (s *Service) reconcileProbeExpenses(ctx context.Context) error {
	// A receipt transaction can commit after the archive page already tried to
	// bind accounts. Retry before selecting candidates; evidence missed by one
	// commit order waits at most until this next scan.
	if err := backfillReceiptAccounts(ctx, s.db); err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT p.response_id FROM beichen_probe_receipt_candidates p
WHERE NOT EXISTS (SELECT 1 FROM beichen_probe_expenses e WHERE e.probe_id=p.probe_id)
  AND NOT EXISTS (SELECT 1 FROM beichen_probe_expenses e WHERE (e.upstream_user_id,e.row_id)=(p.upstream_user_id,p.row_id))
ORDER BY p.occurred_at,p.probe_id LIMIT 100`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var responses []uuid.UUID
	for rows.Next() {
		var response uuid.UUID
		if err := rows.Scan(&response); err != nil {
			return err
		}
		responses = append(responses, response)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	var failed error
	for _, response := range responses {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		item, cancel := context.WithTimeout(ctx, time.Second)
		err := s.confirmProbeExpense(item, response)
		cancel()
		failed = errors.Join(failed, err)
	}
	return failed
}

func (s *Service) confirmProbeExpense(ctx context.Context, response uuid.UUID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, usage.BeichenResponseLockSQL, response.String()); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO beichen_probe_expenses(upstream_user_id,row_id,probe_id,confirmed_actual_cost)
SELECT upstream_user_id,row_id,probe_id,actual_cost FROM beichen_probe_receipt_candidates WHERE response_id=$1
ON CONFLICT DO NOTHING`, response)
	if err != nil {
		return err
	}
	return tx.Commit()
}

type SchoolProbeExpenses struct {
	Rows         int64   `json:"rows"`
	KnownAmount  *string `json:"known_actual_cost"`
	UnknownCosts int64   `json:"unknown_cost_rows"`
}

func readSchoolProbeExpenses(ctx context.Context, tx *sql.Tx, provider uuid.UUID, start *time.Time, end time.Time,
	dates []string) (*SchoolProbeExpenses, error) {
	var out SchoolProbeExpenses
	err := tx.QueryRowContext(ctx, `
SELECT count(*),trim_scale(sum(actual_cost))::text,count(*)-count(actual_cost)
FROM beichen_probe_expenses_current
WHERE provider_id=$1 AND ($2::timestamptz IS NULL OR occurred_at >= $2) AND occurred_at < $3
 AND ($4::text[] IS NULL OR (occurred_at AT TIME ZONE 'Asia/Shanghai')::date=ANY($4::text[]::date[]))`,
		provider, start, end, dates).Scan(&out.Rows, &out.KnownAmount, &out.UnknownCosts)
	return &out, err
}
