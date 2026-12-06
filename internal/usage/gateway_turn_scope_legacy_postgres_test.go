package usage

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMentorCallTurnsFiltersAndPagesByDisplayedHistoryTimePostgres(t *testing.T) {
	f := newAccountingFixture(t)
	start := time.Now().Add(-6 * time.Hour)
	oldHistory, newestCurrent, olderCurrent := uuid.New(), uuid.New(), uuid.New()
	for _, row := range []struct {
		id                          uuid.UUID
		prompt                      string
		turnStarted, displayStarted string
	}{
		{oldHistory, "old history rebuilt today", "now()", "now()-interval '400 days'"},
		{newestCurrent, "current history one hour ago", "now()-interval '1 day'", "now()-interval '1 hour'"},
		{olderCurrent, "current history two hours ago", "now()-interval '2 days'", "now()-interval '2 hours'"},
	} {
		ledgerTestExec(t, f.ctx, f.db, `INSERT INTO gateway_call_turns
			(id,project_id,user_id,api_key_id,model_id,project_name,user_name,api_key_name,model_name,
			 root_prompt,root_prompt_bytes,call_count,credit_milli,total_tokens,outcome,started_at,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,'Accounting Project','Accounting Student','Accounting Key','Accounting test',
			 $6,octet_length($6),1,1000,10,'succeeded',`+row.turnStarted+`,now(),now())`,
			row.id, f.project, f.student, f.key, f.model, row.prompt)
		ledgerTestExec(t, f.ctx, f.db, `INSERT INTO gateway_call_turn_legacy_views
			(turn_id,root_prompt,root_prompt_bytes,call_count,credit_milli,prompt_tokens,completion_tokens,total_tokens,outcome,started_at)
			VALUES($1,$2,octet_length($2),1,1000,3,7,10,'succeeded',`+row.displayStarted+`)`, row.id, row.prompt)
	}

	page, err := f.store.MentorCallTurns(f.ctx, f.mentor, LogFilter{ProjectID: &f.project, Start: &start, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != newestCurrent.String() || page.Items[0].StartedAt.Before(start) || page.NextCursor == nil {
		t.Fatalf("today filter must exclude the rebuilt old row and show the newest displayed history first: %+v", page)
	}
	cursor, err := DecodeCursor(*page.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.store.MentorCallTurns(f.ctx, f.mentor, LogFilter{ProjectID: &f.project, Start: &start, Limit: 1, Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Items) != 1 || next.Items[0].ID != olderCurrent.String() {
		t.Fatalf("cursor must continue by displayed history time without omitting the next row: %+v", next)
	}
	end := time.Now().Add(-90 * time.Minute)
	byEnd, err := f.store.MentorCallTurns(f.ctx, f.mentor, LogFilter{ProjectID: &f.project, Start: &start, End: &end, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(byEnd.Items) != 1 || byEnd.Items[0].ID != olderCurrent.String() {
		t.Fatalf("end boundary must use the displayed history time: %+v", byEnd)
	}
}

func TestGatewayTurnScopeLegacyCompatibilityPostgres(t *testing.T) {
	f := newAccountingFixture(t)
	requestID := uuid.NewString()
	r, err := f.store.Reserve(f.ctx, f.key, f.model, requestID, "openai_responses",
		"/v1/responses", "Legacy scope question", "input", CallCorrelation{})
	if err != nil {
		t.Fatal(err)
	}
	originalTurn := r.TurnID
	otherUser, otherProject, otherKey := uuid.New(), uuid.New(), uuid.New()

	// A receipt repair can correct a historical call owner while its old
	// turn remains present. The call must survive with an unlinked turn.
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls
		SET user_id=$2,project_id=$3,api_key_id=$4,credit_milli=73
		WHERE id=$1`, r.CallID, otherUser, otherProject, otherKey)
	assertLegacyTurnState(t, f, r.CallID, requestID, 73, uuid.NullUUID{})

	// Reattaching the call to its valid scope restores the live association.
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls
		SET user_id=$2,project_id=$3,api_key_id=$4,turn_id=$5
		WHERE id=$1`, r.CallID, f.student, f.project, f.key, originalTurn)
	assertLegacyTurnState(t, f, r.CallID, requestID, 73,
		uuid.NullUUID{UUID: originalTurn, Valid: true})

	const copyColumns = `SELECT $1,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
		credit_milli,billing_state,outcome,$2,created_at
		FROM gateway_calls WHERE id=$3`
	const copyTargets = `(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
		credit_milli,billing_state,outcome,turn_id,created_at)`

	noTurn, invalidTurn, validTurn := uuid.New(), uuid.New(), uuid.New()
	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO gateway_calls `+copyTargets+` `+copyColumns,
		noTurn, nil, r.CallID)
	assertLegacyTurnState(t, f, noTurn, requestID, 73, uuid.NullUUID{})

	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO gateway_calls `+copyTargets+` `+copyColumns,
		invalidTurn, originalTurn, r.CallID)
	ledgerTestExec(t, f.ctx, f.db, `UPDATE gateway_calls SET project_id=$2 WHERE id=$1`, invalidTurn, otherProject)
	assertLegacyTurnState(t, f, invalidTurn, requestID, 73, uuid.NullUUID{})

	ledgerTestExec(t, f.ctx, f.db, `INSERT INTO gateway_calls `+copyTargets+` `+copyColumns,
		validTurn, originalTurn, r.CallID)
	assertLegacyTurnState(t, f, validTurn, requestID, 73,
		uuid.NullUUID{UUID: originalTurn, Valid: true})
}

func assertLegacyTurnState(t *testing.T, f *accountingFixture, callID uuid.UUID, requestID string,
	credits int64, wantTurn uuid.NullUUID) {
	t.Helper()
	var gotRequest string
	var gotCredits int64
	var gotTurn uuid.NullUUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT request_id,credit_milli,turn_id
		FROM gateway_calls WHERE id=$1`, callID).Scan(&gotRequest, &gotCredits, &gotTurn); err != nil {
		t.Fatal(err)
	}
	if gotRequest != requestID || gotCredits != credits || gotTurn != wantTurn {
		t.Fatalf("call %s request=%q credits=%d turn=%v, want %q/%d/%v",
			callID, gotRequest, gotCredits, gotTurn, requestID, credits, wantTurn)
	}
}
