package beichen

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
)

type receiptCheckpoint struct {
	Cursor   receiptCheckpointCursor     `json:"cursor"`
	Scan     *receiptCheckpointScan      `json:"scan,omitempty"`
	Retry    map[uuid.UUID]*receiptRetry `json:"retry,omitempty"`
	Rejected bool                        `json:"rejected,omitempty"`
}

type receiptCheckpointCursor struct {
	Day    time.Time `json:"day"`
	Model  string    `json:"model"`
	CallID uuid.UUID `json:"call_id"`
}

type receiptCheckpointCall struct {
	ID, ResponseID    uuid.UUID
	KeyID             int64
	Revision          time.Time
	Model             string
	SentAt, Finalized time.Time
}

type receiptCheckpointScan struct {
	Next       receiptCheckpointCursor
	KeyID      int64
	Revision   time.Time
	Start, End time.Time
	Targets    map[string]receiptCheckpointCall
	Matches    map[string]receiptRow
	Seen       map[string]bool
	Page       int
	Total      int
	LastID     int64
	Account    int64
	Anchor     [sha256.Size]byte
	Session    string
}

func checkpointReceiptProgress(state *receiptProgress) receiptCheckpoint {
	checkpoint := receiptCheckpoint{
		Cursor:   receiptCheckpointCursor{state.cursor.day, state.cursor.model, state.cursor.callID},
		Retry:    state.retry,
		Rejected: state.rejected,
	}
	if scan := state.scan; scan != nil {
		targets := make(map[string]receiptCheckpointCall, len(scan.targets))
		for id, t := range scan.targets {
			targets[id] = receiptCheckpointCall{t.id, t.responseID, t.keyID, t.revision, t.model, t.sentAt, t.finalized}
		}
		checkpoint.Scan = &receiptCheckpointScan{
			Next:  receiptCheckpointCursor{scan.next.day, scan.next.model, scan.next.callID},
			KeyID: scan.keyID, Revision: scan.revision, Start: scan.start, End: scan.end,
			Targets: targets, Matches: scan.matches, Seen: scan.seen, Page: scan.page, Total: scan.total,
			LastID: scan.lastID, Account: scan.account, Anchor: scan.anchor, Session: scan.session,
		}
	}
	return checkpoint
}

func (checkpoint receiptCheckpoint) restore() *receiptProgress {
	state := &receiptProgress{
		cursor:   receiptCursor{checkpoint.Cursor.Day, checkpoint.Cursor.Model, checkpoint.Cursor.CallID},
		retry:    checkpoint.Retry,
		rejected: checkpoint.Rejected,
	}
	if scan := checkpoint.Scan; scan != nil {
		targets := make(map[string]pendingReceiptCall, len(scan.Targets))
		for id, t := range scan.Targets {
			targets[id] = pendingReceiptCall{t.ID, t.ResponseID, t.KeyID, t.Revision, t.Model, t.SentAt, t.Finalized}
		}
		state.scan = &receiptScan{
			rejected: checkpoint.Rejected,
			next:     receiptCursor{scan.Next.Day, scan.Next.Model, scan.Next.CallID},
			keyID:    scan.KeyID, revision: scan.Revision, start: scan.Start, end: scan.End,
			targets: targets, matches: scan.Matches, seen: scan.Seen, page: scan.Page, total: scan.Total,
			lastID: scan.LastID, account: scan.Account, anchor: scan.Anchor, session: scan.Session,
		}
	}
	return state
}

// The lease is acquired before any website read. A replacement worker resumes
// the last saved page after the lease expires and validates its boundary again.
func (s *Service) runReceiptKey(ctx context.Context, ledger receiptApplier, credential uuid.UUID) error {
	lease := uuid.New()
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
INSERT INTO beichen_receipt_scan_progress AS progress(credential_id,lease_id,lease_until)
VALUES ($1,$2,clock_timestamp()+interval '45 seconds')
ON CONFLICT (credential_id) DO UPDATE SET lease_id=EXCLUDED.lease_id,lease_until=EXCLUDED.lease_until
WHERE (progress.lease_until IS NULL OR progress.lease_until<=clock_timestamp())
  AND (progress.next_attempt IS NULL OR progress.next_attempt<=clock_timestamp())
RETURNING checkpoint`, credential, lease).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var checkpoint receiptCheckpoint
	readErr := json.Unmarshal(raw, &checkpoint)
	if readErr == nil {
		state := checkpoint.restore()
		readErr = s.reconcileReceiptKey(ctx, ledger, credential, state)
		raw, err = json.Marshal(checkpointReceiptProgress(state))
		if err != nil {
			return errors.Join(readErr, err)
		}
	}
	var retryAt *time.Time
	if readErr != nil && !errors.Is(readErr, context.Canceled) {
		at := time.Now().Add(time.Minute)
		if upstream := catalog.BeichenRetryAt(readErr); upstream.After(at) {
			at = upstream
		}
		retryAt = &at
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, saveErr := s.db.ExecContext(save, `
UPDATE beichen_receipt_scan_progress SET checkpoint=$3::jsonb,lease_id=NULL,lease_until=NULL,next_attempt=$4,updated_at=clock_timestamp()
WHERE credential_id=$1 AND lease_id=$2 AND lease_until>clock_timestamp()`, credential, lease, string(raw), retryAt)
	return errors.Join(readErr, saveErr)
}
