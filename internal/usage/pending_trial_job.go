package usage

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Keep the pending-review and durable-finalization scans separate so each can
// use its own index. An item in both sources is counted only once.
const pendingTrialCandidates = `
	SELECT c.id,c.created_at,COALESCE(NULLIF(c.beichen_review_reason,''),'unspecified') AS reason,true AS pending,q.retry_at
	FROM gateway_calls c LEFT JOIN gateway_call_finalizations q ON q.call_id=c.id
	WHERE c.beichen_state='pending_review'
	UNION ALL
	SELECT c.id,c.created_at,'',false,q.retry_at
	FROM gateway_call_finalizations q JOIN gateway_calls c ON c.id=q.call_id WHERE ` + pendingTrialQueued

type PendingTrialProgress struct {
	SweepID                     uuid.UUID        `json:"sweep_id"`
	StartedAt                   time.Time        `json:"started_at"`
	FinishedAt                  *time.Time       `json:"finished_at,omitempty"`
	State                       string           `json:"state"`
	Pending                     int64            `json:"pending"`
	PendingByReason             map[string]int64 `json:"pending_by_reason"`
	QueuedFinalizations         int64            `json:"queued_finalizations"`
	OldestPendingAt             *time.Time       `json:"oldest_pending_at,omitempty"`
	EarliestFinalizationRetryAt *time.Time       `json:"earliest_finalization_retry_at,omitempty"`
	EarliestTerminalRetryAt     *time.Time       `json:"earliest_terminal_retry_at,omitempty"`
	Scanned                     int64            `json:"scanned"`
	Skipped                     int64            `json:"skipped"`
	Batches                     int              `json:"batches"`
	ByDisposition               map[string]int64 `json:"by_disposition"`
	ByReason                    map[string]int64 `json:"by_reason"`
	Failures                    int64            `json:"failures"`
	FailuresByReason            map[string]int64 `json:"failures_by_reason"`
	LastFailedCallID            *uuid.UUID       `json:"last_failed_call_id,omitempty"`
	ErrorCode                   string           `json:"error_code,omitempty"`
}

type pendingTrialCursor struct {
	createdAt time.Time
	id        uuid.UUID
}

// ScanBeichenPendingTrials runs a sweep without holding a long-lived
// transaction or writing a checkpoint. Use the per-call API for the full
// evidence. Each progress update includes its own copy of the count maps.
func ScanBeichenPendingTrials(ctx context.Context, db *sql.DB, batchSize int, observe func(PendingTrialProgress)) (p PendingTrialProgress, scanErr error) {
	if batchSize <= 0 {
		batchSize = 100
	}
	batchSize = min(batchSize, 500)
	p = PendingTrialProgress{
		SweepID: uuid.New(), StartedAt: time.Now().UTC(), State: "running", PendingByReason: map[string]int64{},
		ByDisposition: map[string]int64{}, ByReason: map[string]int64{}, FailuresByReason: map[string]int64{},
	}
	defer func() {
		now := time.Now().UTC()
		p.FinishedAt = &now
		switch {
		case ctx.Err() != nil:
			p.State = "cancelled"
		case scanErr != nil:
			p.State, p.ErrorCode = "failed", pendingTrialErrorCode(scanErr)
		case p.Failures > 0:
			p.State = "complete_with_failures"
		default:
			p.State = "complete"
		}
	}()
	if err := p.readInventory(ctx, db); err != nil {
		return p, err
	}
	p.publish(observe)
	var cursor pendingTrialCursor
	for ctx.Err() == nil {
		page, err := readPendingTrialPage(ctx, db, p.StartedAt, cursor, batchSize)
		if err != nil {
			return p, err
		}
		if len(page) == 0 {
			return p, ctx.Err()
		}
		for _, item := range page {
			attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
			result, err := ReadBeichenPendingTrial(attempt, db, item.id)
			cancel()
			if ctx.Err() != nil {
				return p, ctx.Err()
			}
			p.Scanned++
			switch {
			case errors.Is(err, sql.ErrNoRows):
				p.Skipped++
			case err != nil:
				p.Failures++
				p.FailuresByReason[pendingTrialErrorCode(err)]++
				p.LastFailedCallID = &item.id
			default:
				p.ByDisposition[result.Disposition]++
				p.ByReason[result.Reason]++
				earliest(&p.EarliestTerminalRetryAt, terminalRetryEligibleAt(result.TerminalRetryAt, result.TerminalEligibleAt))
			}
		}
		p.Batches++
		p.publish(observe)
		if len(page) < batchSize {
			return p, ctx.Err()
		}
		cursor = page[len(page)-1]
	}
	return p, ctx.Err()
}

func (p *PendingTrialProgress) publish(observe func(PendingTrialProgress)) {
	if observe != nil {
		snapshot := *p
		snapshot.PendingByReason = maps.Clone(p.PendingByReason)
		snapshot.ByDisposition = maps.Clone(p.ByDisposition)
		snapshot.ByReason = maps.Clone(p.ByReason)
		snapshot.FailuresByReason = maps.Clone(p.FailuresByReason)
		observe(snapshot)
	}
}

func (p *PendingTrialProgress) readInventory(ctx context.Context, db *sql.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT transaction_timestamp()`).Scan(&p.StartedAt); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT pending,reason,count(*),min(created_at),count(retry_at),min(retry_at)
		FROM (`+pendingTrialCandidates+`) candidates WHERE created_at<=$1 GROUP BY pending,reason`, p.StartedAt)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var pending bool
		var reason string
		var count, queued int64
		var oldest, next *time.Time
		if err := rows.Scan(&pending, &reason, &count, &oldest, &queued, &next); err != nil {
			return err
		}
		if pending {
			p.PendingByReason[reason] = count
			p.Pending += count
			earliest(&p.OldestPendingAt, oldest)
		}
		p.QueuedFinalizations += queued
		earliest(&p.EarliestFinalizationRetryAt, next)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return tx.Commit()
}

func readPendingTrialPage(ctx context.Context, db *sql.DB, cutoff time.Time, after pendingTrialCursor, limit int) ([]pendingTrialCursor, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var afterTime *time.Time
	if !after.createdAt.IsZero() {
		afterTime = &after.createdAt
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,created_at FROM (`+pendingTrialCandidates+`) candidates
		WHERE created_at<=$1 AND ($2::timestamptz IS NULL OR (created_at,id)>($2,$3))
		ORDER BY created_at,id LIMIT $4`, cutoff, afterTime, after.id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := make([]pendingTrialCursor, 0, limit)
	for rows.Next() {
		var cursor pendingTrialCursor
		if err := rows.Scan(&cursor.id, &cursor.createdAt); err != nil {
			return nil, err
		}
		page = append(page, cursor)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return page, tx.Commit()
}

func earliest(target **time.Time, candidate *time.Time) {
	if candidate != nil && (*target == nil || candidate.Before(**target)) {
		*target = candidate
	}
}

func terminalRetryEligibleAt(retryAt, eligibleAt *time.Time) *time.Time {
	if retryAt == nil || eligibleAt == nil {
		return nil
	}
	if eligibleAt.After(*retryAt) {
		return eligibleAt
	}
	return retryAt
}

func pendingTrialErrorCode(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "read_timeout"
	case errors.Is(err, errPendingEvidence):
		return "invalid_pending_evidence"
	}
	var postgres *pgconn.PgError
	if errors.As(err, &postgres) {
		return "postgres_" + postgres.Code
	}
	return "read_failed"
}
