package dataplane

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestBeichenPendingTrialMatchesGatewayAndTeacherPostgres(t *testing.T) {
	f := newPendingGateway(t)
	t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "0")
	for _, name := range []string{"narrow", "wide", "exact", "no-price", "historical", "derived", "conflict"} {
		sendPendingTrialCall(t, f, name)
	}
	f.exec(t, `UPDATE gateway_calls SET total_tokens=100002 WHERE request_id='wide'`)
	f.exec(t, `UPDATE gateway_calls SET cache_hit_tokens=50,cache_write_tokens=50,usage_state='reported',usage_reason=NULL
		WHERE request_id='exact'`)
	f.exec(t, `UPDATE gateway_calls SET beichen_price_at=NULL,unresolved_credit_milli=7 WHERE request_id='no-price'`)
	f.exec(t, `UPDATE gateway_calls SET beichen_dispatch_quote=NULL WHERE request_id='historical'`)
	f.exec(t, `UPDATE gateway_calls SET beichen_dispatch_quote=beichen_dispatch_quote||'{"upstream_source":"derived_from_usage"}'
		WHERE request_id='derived'`)
	f.exec(t, `UPDATE gateway_calls SET usage_reason='conflicting_usage_fields' WHERE request_id='conflict'`)
	t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "1")
	sendPendingTrialCall(t, f, "live")
	assertBeichenGatewayMonth(t, f.ctx, f.db, "live", "0.01562", 1)

	before := pendingTrialLedgerSnapshot(t, f.ctx, f.db)
	teacher, err := usage.PendingAuditBacklog(f.ctx, f.db, f.provider, false, 200, 0, "")
	if err != nil || teacher.BacklogTotal != 7 || teacher.PreviewToken == "" {
		t.Fatalf("teacher preview: %+v, %v", teacher, err)
	}
	teacherByID := map[uuid.UUID]usage.PendingBacklogRow{}
	for _, row := range teacher.Rows {
		teacherByID[row.ID] = row
	}
	for _, item := range []struct {
		name, class, disposition, amount, upper, reference string
	}{
		{"narrow", "narrow", "quote_ready", "0.01562", "0.02882", "dispatch_snapshot"},
		{"wide", "wide", "reserve_only", "", "27.50132", "dispatch_snapshot"},
		{"exact", "exact", "quote_ready", "0.01562", "0.01562", "dispatch_snapshot"},
		{"no-price", "unknown", "await_evidence", "", "", "dispatch_snapshot"},
		{"historical", "narrow", "quote_ready", "0.01562", "0.02882", "historical_dispatch_time"},
		{"derived", "unknown", "await_evidence", "", "", "dispatch_snapshot"},
		{"conflict", "unknown", "evidence_conflict", "", "", "dispatch_snapshot"},
	} {
		t.Run(item.name, func(t *testing.T) {
			id := pendingTrialCallID(t, f, item.name)
			trial, err := usage.ReadBeichenPendingTrial(f.ctx, f.db, id)
			if err != nil || trial.CallID != id || trial.Class != item.class || trial.Disposition != item.disposition ||
				trial.CandidateCredits != item.amount || trial.Quote.Reference != item.reference ||
				trial.Wait != (item.disposition != "quote_ready") {
				t.Fatalf("trial=%+v, %v", trial, err)
			}
			if item.upper == "" {
				if trial.UpperCredits != "" {
					t.Fatalf("unexpected upper bound %s", trial.UpperCredits)
				}
			} else {
				got, ok := new(big.Rat).SetString(trial.UpperCredits)
				want, _ := new(big.Rat).SetString(item.upper)
				if !ok || got.Cmp(want) != 0 {
					t.Fatalf("upper bound %q, want %s", trial.UpperCredits, item.upper)
				}
			}
			if item.name == "no-price" && (trial.Reason != "missing_dispatch_price" || trial.ReservedWholeCredits != 7) {
				t.Fatalf("unpriced evidence=%+v", trial)
			}
			if item.name == "derived" {
				if trial.Reason != "derived_price_requires_review" || teacherByID[id].Auto {
					t.Fatalf("derived quote was treated as booking evidence: %+v; teacher=%+v", trial, teacherByID[id])
				}
			} else {
				row := teacherByID[id]
				if row.ID != id || row.Class != trial.Class || row.Auto != !trial.Wait || row.StudentCredits != trial.CandidateCredits {
					t.Fatalf("teacher=%+v trial=%+v", row, trial)
				}
			}
		})
	}
	if _, err := usage.ReadBeichenPendingTrial(f.ctx, f.db, pendingTrialCallID(t, f, "live")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("charged call should leave the trial: %v", err)
	}
	if after := pendingTrialLedgerSnapshot(t, f.ctx, f.db); !maps.Equal(before, after) {
		t.Fatal("teacher preview or single-call trial changed ledger rows")
	}
}

func TestBeichenPendingTrialSweepsAndRetriesPostgres(t *testing.T) {
	f := newPendingGateway(t)
	t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "0")
	t.Setenv("NEBULA_TERMINAL_PENDING_POLICY", "known_only")
	t.Setenv("NEBULA_TERMINAL_PENDING_GRACE_SECONDS", "60")
	empty, err := usage.ScanBeichenPendingTrials(f.ctx, f.db, 1, nil)
	if err != nil || empty.State != "complete" || empty.Pending != 0 || empty.Scanned != 0 || empty.OldestPendingAt != nil || empty.Failures != 0 {
		t.Fatalf("empty=%+v, %v", empty, err)
	}
	for _, name := range []string{"bad", "queued-pending", "terminal", "healthy"} {
		sendPendingTrialCall(t, f, name)
	}
	now := time.Now().UTC().Truncate(time.Second)
	oldest := now.Add(-3 * time.Minute)
	f.exec(t, `UPDATE gateway_calls SET created_at=$1 WHERE beichen_state='pending_review'`, oldest.Add(time.Second))
	f.exec(t, `UPDATE gateway_calls SET created_at=$1,pricing_detail=COALESCE(pricing_detail,'{}')||'{"cache_write_5m_tokens":"invalid-fixture"}'
		WHERE request_id='bad'`, oldest)
	f.exec(t, `UPDATE gateway_calls SET beichen_review_reason='missing_terminal_usage',finalized_at=$1,
		pricing_detail=COALESCE(pricing_detail,'{}')||jsonb_build_object('terminal_retry_epoch',$2::bigint) WHERE request_id='terminal'`, now, now.Add(time.Minute).Unix())

	var key, model uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT api_key_id,model_id FROM gateway_calls WHERE request_id='terminal'`).Scan(&key, &model); err != nil {
		t.Fatal(err)
	}
	store := usage.NewStore(f.db)
	route := usage.CallRoute{Beichen: true, ProviderID: f.provider, CredentialID: f.credential, UpstreamModelName: upstreamModel}
	reservation, err := store.Reserve(f.ctx, key, model, "queued-reserved", "anthropic", "/v1/messages", "", "", usage.CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareDispatch(f.ctx, reservation.CallID, route); err != nil {
		t.Fatal(err)
	}
	queuedPending := pendingTrialCallID(t, f, "queued-pending")
	for _, id := range []uuid.UUID{queuedPending, reservation.CallID} {
		if err := store.QueueCallFinalization(f.ctx, id, usage.CallFinalization{Success: true, Outcome: "succeeded", Route: route}); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, `UPDATE gateway_call_finalizations SET retry_at=CASE WHEN call_id=$1 THEN $2::timestamptz ELSE $3::timestamptz END`,
		queuedPending, now.Add(time.Minute), now.Add(2*time.Minute))
	t.Setenv("NEBULA_PENDING_AUTO_SETTLE", "1")
	before := pendingTrialLedgerSnapshot(t, f.ctx, f.db)

	for _, id := range []uuid.UUID{queuedPending, reservation.CallID} {
		trial, err := usage.ReadBeichenPendingTrial(f.ctx, f.db, id)
		if err != nil || trial.Disposition != "finalization_queued" || !trial.Wait || trial.CandidateCredits != "" || trial.FinalizationRetryAt == nil {
			t.Fatalf("finalization trial=%+v, %v", trial, err)
		}
	}
	terminal, err := usage.ReadBeichenPendingTrial(f.ctx, f.db, pendingTrialCallID(t, f, "terminal"))
	if err != nil || terminal.Disposition != "terminal_policy" || terminal.TerminalEligibleAt == nil ||
		!terminal.TerminalEligibleAt.Equal(now.Add(time.Minute)) || terminal.TerminalRetryAt == nil ||
		!terminal.TerminalRetryAt.Equal(now.Add(115*time.Second)) {
		t.Fatalf("terminal trial=%+v, %v", terminal, err)
	}

	abandoned, stop := context.WithCancel(f.ctx)
	defer stop()
	first, err := usage.ScanBeichenPendingTrials(abandoned, f.db, 1, func(p usage.PendingTrialProgress) {
		if p.Batches == 1 {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) || first.State != "cancelled" || first.Scanned != 1 || first.Failures != 1 {
		t.Fatalf("interrupted sweep=%+v, %v", first, err)
	}
	var progress []usage.PendingTrialProgress
	restarted, err := usage.ScanBeichenPendingTrials(f.ctx, f.db, 2, func(p usage.PendingTrialProgress) {
		progress = append(progress, p)
	})
	if err != nil || restarted.State != "complete_with_failures" || restarted.SweepID == first.SweepID ||
		restarted.Pending != 4 || restarted.PendingByReason["missing_terminal_usage"] != 1 ||
		restarted.QueuedFinalizations != 2 || restarted.Scanned != 5 || restarted.Skipped != 0 || restarted.Batches != 3 ||
		restarted.Failures != 1 || restarted.FailuresByReason["invalid_pending_evidence"] != 1 ||
		restarted.LastFailedCallID == nil || *restarted.LastFailedCallID != pendingTrialCallID(t, f, "bad") ||
		restarted.OldestPendingAt == nil || !restarted.OldestPendingAt.Equal(oldest) ||
		restarted.EarliestFinalizationRetryAt == nil || !restarted.EarliestFinalizationRetryAt.Equal(now.Add(time.Minute)) ||
		restarted.EarliestTerminalRetryAt == nil || !restarted.EarliestTerminalRetryAt.Equal(now.Add(115*time.Second)) ||
		!maps.Equal(restarted.ByDisposition, map[string]int64{"quote_ready": 1, "terminal_policy": 1, "finalization_queued": 2}) ||
		restarted.ByReason["gateway_finalization_pending"] != 2 || len(progress) != 4 ||
		progress[0].Scanned != 0 || len(progress[0].ByDisposition) != 0 || progress[1].Scanned != 2 || progress[2].Scanned != 4 {
		t.Fatalf("restarted=%+v, progress=%+v, %v", restarted, progress, err)
	}
	if after := pendingTrialLedgerSnapshot(t, f.ctx, f.db); !maps.Equal(before, after) {
		t.Fatal("sweeps changed a call, reserve, receipt, bucket, queue or audit")
	}
	f.exec(t, `UPDATE gateway_calls SET pricing_detail=pricing_detail-'cache_write_5m_tokens' WHERE request_id='bad'`)
	afterRepair := pendingTrialLedgerSnapshot(t, f.ctx, f.db)
	retried, err := usage.ScanBeichenPendingTrials(f.ctx, f.db, 2, nil)
	if err != nil || retried.State != "complete" || retried.Scanned != 5 || retried.Failures != 0 || retried.ByDisposition["quote_ready"] != 2 {
		t.Fatalf("retry after evidence repaired=%+v, %v", retried, err)
	}
	if after := pendingTrialLedgerSnapshot(t, f.ctx, f.db); !maps.Equal(afterRepair, after) {
		t.Fatal("retry changed ledger rows")
	}
}

func sendPendingTrialCall(t *testing.T, f pendingGateway, requestID string) {
	t.Helper()
	f.respond(`,"total_tokens":102`)
	if w := f.request(requestID); w.Code != 200 {
		t.Fatalf("%s: HTTP %d", requestID, w.Code)
	}
}

func pendingTrialCallID(t *testing.T, f pendingGateway, requestID string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM gateway_calls WHERE request_id=$1`, requestID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func pendingTrialLedgerSnapshot(t *testing.T, ctx context.Context, db *sql.DB) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	for _, table := range []string{
		"gateway_calls", "gateway_call_turns", "gateway_call_attempts", "gateway_call_finalizations", "monitored_inputs",
		"project_month_credit_buckets", "project_member_month_credit_buckets", "api_key_month_credit_buckets", "monthly_usage_cube",
		"beichen_call_receipts", "beichen_receipt_response_claims", "beichen_upstream_usage_rows", "beichen_receipt_scan_progress",
		"maintenance_state", "api_key_audits", "prompt_access_audits", "quota_adjustment_audits", "auth_audits",
	} {
		// Compare whole rows and their PostgreSQL update versions, including
		// balances, counts, rounding remainders and dirty writes with no value change.
		var digest string
		err := db.QueryRowContext(ctx, `SELECT md5(COALESCE(string_agg(payload,E'\n' ORDER BY payload),'')) FROM
			(SELECT to_jsonb(t)::text||':'||xmin::text AS payload FROM `+table+` t) s`).Scan(&digest)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		snapshot[table] = digest
	}
	return snapshot
}
