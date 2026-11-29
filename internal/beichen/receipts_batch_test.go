package beichen

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type flakyReceiptLedger struct {
	failFor   uuid.UUID
	permanent bool
	failures  int
	applied   []uuid.UUID
}

func (l *flakyReceiptLedger) ApplyBeichenReceipt(_ context.Context, _ uuid.UUID, receipt usage.BeichenReceipt) (bool, error) {
	if receipt.ResponseID == l.failFor && (l.permanent || l.failures < 1) {
		l.failures++
		return false, errors.New("temporary ledger failure")
	}
	l.applied = append(l.applied, receipt.ResponseID)
	return true, nil
}

// JOB-02: the first failing receipt must not hold back the rest of the batch,
// and the retry queue posts it on the next sweep without a new crawl.
func TestReceiptBatchContinuesAfterFailure(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	first, second := uuid.New(), uuid.New()
	targets := map[string]pendingReceiptCall{
		"client:" + first.String():  {id: uuid.New(), responseID: first, keyID: 42, model: "model", sentAt: now, finalized: now},
		"client:" + second.String(): {id: uuid.New(), responseID: second, keyID: 42, model: "model", sentAt: now, finalized: now},
	}
	scan := &receiptScan{
		targets: targets,
		matches: map[string]receiptRow{
			"client:" + first.String():  receiptFixture(now, 901, "client:"+first.String()),
			"client:" + second.String(): receiptFixture(now, 902, "client:"+second.String()),
		},
	}
	ledger := &flakyReceiptLedger{failFor: first}
	state := &receiptProgress{}
	applyReceiptBatch(context.Background(), ledger, uuid.New(), scan, state)
	if len(ledger.applied) != 1 || ledger.applied[0] != second {
		t.Fatalf("other receipts were not applied: %v", ledger.applied)
	}
	if len(state.retry) != 1 || state.retry[first] == nil {
		t.Fatalf("failed receipt was not queued: %v", state.retry)
	}
	retryReceipts(context.Background(), ledger, uuid.New(), state)
	if len(state.retry) != 0 || len(ledger.applied) != 2 {
		t.Fatalf("retry did not settle: retry=%d applied=%v", len(state.retry), ledger.applied)
	}
}

// A receipt that keeps failing leaves the in-memory queue after a bounded
// number of sweeps; the call row stays eligible for the full cursor pass.
func TestReceiptRetryStopsAfterLimit(t *testing.T) {
	response := uuid.New()
	state := &receiptProgress{retry: map[uuid.UUID]*receiptRetry{
		response: {Receipt: usage.BeichenReceipt{ResponseID: response}},
	}}
	ledger := &flakyReceiptLedger{failFor: response, permanent: true}
	for range receiptRetryLimit {
		retryReceipts(context.Background(), ledger, uuid.New(), state)
	}
	if len(state.retry) != 0 {
		t.Fatalf("retry queue kept a permanently failing receipt: %v", state.retry)
	}
}
