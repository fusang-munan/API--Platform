package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

type turnScope struct {
	keyID, projectID, userID uuid.UUID
}

const turnScopeSQL = `t.api_key_id=$1 AND t.project_id=$2 AND t.user_id=$3`

// The aliases are SQL literals supplied by the callers.
func turnCallMatch(call, turn string) string {
	return fmt.Sprintf(`(%[1]s.turn_id,%[1]s.project_id,%[1]s.user_id,%[1]s.api_key_id)=(%[2]s.id,%[2]s.project_id,%[2]s.user_id,%[2]s.api_key_id)`, call, turn)
}

func resolveTurn(ctx context.Context, tx *sql.Tx, scope turnScope, correlation CallCorrelation, prompt string) (uuid.UUID, int, bool, error) {
	clientRef := clientTurnRefHash(correlation.ClientTurnRef)
	if clientRef != nil || correlation.PinnedTurnID != uuid.Nil {
		var turnID uuid.UUID
		var nextIndex int
		err := tx.QueryRowContext(ctx, `SELECT t.id, COALESCE(MAX(c.call_index),0)+1
FROM gateway_call_turns t LEFT JOIN gateway_calls c ON `+turnCallMatch("c", "t")+`
WHERE `+turnScopeSQL+` AND t.id=COALESCE($4::uuid, (
    SELECT a.turn_id FROM gateway_call_turn_correlations a
    WHERE a.api_key_id=$1 AND a.project_id=$2 AND a.user_id=$3 AND a.client_ref_sha256=$5
))
GROUP BY t.id`, scope.keyID, scope.projectID, scope.userID, nullableUUID(correlation.PinnedTurnID), clientRef).
			Scan(&turnID, &nextIndex)
		if err == nil {
			return turnID, nextIndex, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, 0, false, err
		}
		if clientRef != nil {
			return uuid.Must(uuid.NewV7()), 1, true, nil
		}
	}
	if previous := strings.TrimSpace(correlation.PreviousResponseID); previous != "" && correlation.QuestionState != QuestionNew {
		var turnID uuid.UUID
		var callIndex int
		err := tx.QueryRowContext(ctx, `SELECT c.turn_id,c.call_index
FROM gateway_calls c JOIN gateway_call_turns t ON `+turnCallMatch("c", "t")+`
WHERE `+turnScopeSQL+` AND c.upstream_response_id=$4
ORDER BY c.created_at DESC LIMIT 1`, scope.keyID, scope.projectID, scope.userID, previous).Scan(&turnID, &callIndex)
		if err == nil && turnID != uuid.Nil {
			if same, sameErr := continuesSameUserTurn(ctx, tx, turnID, prompt); sameErr != nil {
				return uuid.Nil, 0, false, sameErr
			} else if same {
				return turnID, callIndex + 1, false, nil
			}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, 0, false, err
		}
		var maxIndex int
		err = tx.QueryRowContext(ctx, `SELECT c.turn_id, MAX(c.call_index)
FROM gateway_calls c JOIN gateway_call_turns t ON `+turnCallMatch("c", "t")+`
WHERE `+turnScopeSQL+` AND c.previous_response_id=$4
  AND c.created_at > now() - interval '30 minutes'
GROUP BY c.turn_id
ORDER BY MAX(c.created_at) DESC
LIMIT 1`, scope.keyID, scope.projectID, scope.userID, previous).Scan(&turnID, &maxIndex)
		if err == nil && turnID != uuid.Nil {
			if same, sameErr := continuesSameUserTurn(ctx, tx, turnID, prompt); sameErr != nil {
				return uuid.Nil, 0, false, sameErr
			} else if same {
				return turnID, maxIndex + 1, false, nil
			}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, 0, false, err
		}
	}
	if taskKey := strings.TrimSpace(correlation.TaskKey); taskKey != "" {
		if turnID, callIndex, ok, err := resolveTurnByTaskKey(ctx, tx, scope, correlation.ModelID, taskKey, prompt, correlation.QuestionState); err != nil {
			return uuid.Nil, 0, false, err
		} else if ok {
			return turnID, callIndex, false, nil
		}
	}
	return uuid.Must(uuid.NewV7()), 1, true, nil
}

func resolveTurnByTaskKey(ctx context.Context, tx *sql.Tx, scope turnScope, modelID uuid.UUID, taskKey, prompt, questionState string) (uuid.UUID, int, bool, error) {
	// A finished reply starts a new row even when the wording matches a recent row.
	if questionState != QuestionNew {
		if turnID, callIndex, ok, err := resolveTurnByExactTaskKey(ctx, tx, scope, modelID, taskKey); err != nil || ok {
			return turnID, callIndex, ok, err
		}
	}
	// Tool replay stays on the latest row. Prompt-only keys (p:) are not threads.
	if session, ok := threadScope(taskKey); ok {
		return resolveClaudeSessionTurn(ctx, tx, scope, modelID, session, prompt, questionState)
	}
	return uuid.Nil, 0, false, nil
}

func threadScope(taskKey string) (string, bool) {
	taskKey = strings.TrimSpace(taskKey)
	if taskKey == "" || strings.HasPrefix(taskKey, "p:") {
		return "", false
	}
	if scope, ok := claudeSessionScope(taskKey); ok {
		return scope, true
	}
	if colon := strings.LastIndex(taskKey, ":"); colon > 0 && isPromptDigest(taskKey[colon+1:]) {
		return taskKey[:colon], true
	}
	if !strings.Contains(taskKey, ":") {
		return taskKey, true
	}
	return "", false
}

func isPromptDigest(value string) bool {
	if len(value) != 16 {
		return false
	}
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}

func claudeSessionScope(taskKey string) (string, bool) {
	taskKey = strings.TrimSpace(taskKey)
	if !strings.HasPrefix(taskKey, "cc:") {
		return "", false
	}
	rest := taskKey[len("cc:"):]
	if colon := strings.Index(rest, ":"); colon >= 0 {
		return taskKey[:len("cc:")+colon], true
	}
	return taskKey, true
}

func resolveClaudeSessionTurn(ctx context.Context, tx *sql.Tx, scope turnScope, modelID uuid.UUID, sessionScope, prompt, questionState string) (uuid.UUID, int, bool, error) {
	// No new human text stays on the user-prompt row. A model switch does not
	// open a blank row. An empty title is filled later.
	if strings.TrimSpace(prompt) == "" || questionState == QuestionContinue {
		return joinLatestThreadTurn(ctx, tx, scope, modelID, sessionScope)
	}
	turnID, maxIndex, root, replyClosed, idle, ok, err := latestQuestionTurn(ctx, tx, scope, sessionScope, &modelID)
	if err != nil {
		return uuid.Nil, 0, false, err
	}
	if ok && !separatesQuestion(questionState, prompt, root, replyClosed, idle) {
		return turnID, maxIndex + 1, true, nil
	}
	if ok {
		return uuid.Nil, 0, false, nil
	}
	// This model has no row yet. Stay on the prompt row unless the text is a new question.
	turnID, maxIndex, root, replyClosed, idle, ok, err = latestQuestionTurn(ctx, tx, scope, sessionScope, nil)
	if err != nil || !ok || separatesQuestion(questionState, prompt, root, replyClosed, idle) {
		return uuid.Nil, 0, false, err
	}
	return turnID, maxIndex + 1, true, nil
}

func joinLatestThreadTurn(ctx context.Context, tx *sql.Tx, scope turnScope, modelID uuid.UUID, sessionScope string) (uuid.UUID, int, bool, error) {
	turnID, maxIndex, ok, err := latestCallTurn(ctx, tx, scope, sessionScope, &modelID)
	if err != nil || ok {
		if !ok {
			return uuid.Nil, 0, false, err
		}
		return turnID, maxIndex + 1, true, nil
	}
	turnID, maxIndex, ok, err = latestCallTurn(ctx, tx, scope, sessionScope, nil)
	if err != nil || !ok {
		return uuid.Nil, 0, false, err
	}
	return turnID, maxIndex + 1, true, nil
}

func latestCallTurn(ctx context.Context, tx *sql.Tx, scope turnScope, sessionScope string, modelID *uuid.UUID) (uuid.UUID, int, bool, error) {
	query := `SELECT t.id, COALESCE(MAX(c.call_index), 0)
FROM gateway_call_turns t
LEFT JOIN gateway_calls c ON ` + turnCallMatch("c", "t") + `
WHERE ` + turnScopeSQL + `
  AND (t.task_key = $4 OR t.task_key LIKE $4 || ':%')`
	args := []any{scope.keyID, scope.projectID, scope.userID, sessionScope}
	if modelID != nil {
		query += `
  AND (t.model_id = $5 OR EXISTS (
    SELECT 1 FROM gateway_calls same_model
    WHERE ` + turnCallMatch("same_model", "t") + ` AND same_model.model_id = $5))`
		args = append(args, *modelID)
	}
	query += `
GROUP BY t.id
ORDER BY GREATEST(t.updated_at, COALESCE(MAX(c.created_at), t.started_at)) DESC
LIMIT 1`
	var turnID uuid.UUID
	var maxIndex int
	err := tx.QueryRowContext(ctx, query, args...).Scan(&turnID, &maxIndex)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, 0, false, nil
	}
	if err != nil {
		return uuid.Nil, 0, false, err
	}
	if turnID == uuid.Nil {
		return uuid.Nil, 0, false, nil
	}
	return turnID, maxIndex, true, nil
}

func latestQuestionTurn(ctx context.Context, tx *sql.Tx, scope turnScope, sessionScope string, modelID *uuid.UUID) (uuid.UUID, int, string, sql.NullBool, bool, bool, error) {
	query := `SELECT t.id, COALESCE(MAX(c.call_index), 0), COALESCE(t.root_prompt, ''),
(SELECT c2.reply_closed FROM gateway_calls c2 WHERE ` + turnCallMatch("c2", "t") + ` ORDER BY c2.created_at DESC LIMIT 1),
(GREATEST(t.updated_at, COALESCE(MAX(c.created_at), t.started_at)) < now() - interval '3 minutes')
FROM gateway_call_turns t
LEFT JOIN gateway_calls c ON ` + turnCallMatch("c", "t") + `
WHERE ` + turnScopeSQL + `
  AND (t.task_key = $4 OR t.task_key LIKE $4 || ':%')`
	args := []any{scope.keyID, scope.projectID, scope.userID, sessionScope}
	if modelID != nil {
		query += `
  AND t.model_id = $5`
		args = append(args, *modelID)
	}
	query += `
GROUP BY t.id
ORDER BY GREATEST(t.updated_at, COALESCE(MAX(c.created_at), t.started_at)) DESC
LIMIT 1`
	var turnID uuid.UUID
	var maxIndex int
	var root string
	var replyClosed sql.NullBool
	var idle bool
	err := tx.QueryRowContext(ctx, query, args...).Scan(&turnID, &maxIndex, &root, &replyClosed, &idle)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, 0, "", sql.NullBool{}, false, false, nil
	}
	if err != nil {
		return uuid.Nil, 0, "", sql.NullBool{}, false, false, err
	}
	if turnID == uuid.Nil {
		return uuid.Nil, 0, "", sql.NullBool{}, false, false, nil
	}
	return turnID, maxIndex, root, replyClosed, idle, true, nil
}

// separatesQuestion reports that this human text starts another review row.
// A finished reply is enough. The three-minute idle gap is only the fallback
// when the body has no assistant reply and the stored finish flag is missing.
// The same wording after a long idle stays put, so a retry does not duplicate.
func separatesQuestion(state, prompt, root string, replyClosed sql.NullBool, idle bool) bool {
	prompt = strings.TrimSpace(prompt)
	root = strings.TrimSpace(root)
	if prompt == "" || state == QuestionContinue || root == "" {
		return false
	}
	if state == QuestionNew {
		return true
	}
	if replyClosed.Valid {
		return replyClosed.Bool
	}
	return idle && root != prompt
}

func resolveTurnByExactTaskKey(ctx context.Context, tx *sql.Tx, scope turnScope, modelID uuid.UUID, taskKey string) (uuid.UUID, int, bool, error) {
	var turnID uuid.UUID
	var maxIndex int
	err := tx.QueryRowContext(ctx, `SELECT t.id, COALESCE(MAX(c.call_index), 0)
FROM gateway_call_turns t
LEFT JOIN gateway_calls c ON `+turnCallMatch("c", "t")+`
WHERE `+turnScopeSQL+` AND t.task_key=$4 AND t.model_id=$5
  AND t.updated_at > now() - interval '30 minutes'
GROUP BY t.id
ORDER BY GREATEST(t.updated_at, COALESCE(MAX(c.created_at), t.started_at)) DESC
LIMIT 1`, scope.keyID, scope.projectID, scope.userID, taskKey, modelID).Scan(&turnID, &maxIndex)
	if err == nil && turnID != uuid.Nil {
		return turnID, maxIndex + 1, true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, 0, false, nil
	}
	if err != nil {
		return uuid.Nil, 0, false, err
	}
	return uuid.Nil, 0, false, nil
}

func continuesSameUserTurn(ctx context.Context, tx *sql.Tx, turnID uuid.UUID, prompt string) (bool, error) {
	current := strings.TrimSpace(prompt)
	if current == "" {
		return true, nil
	}
	var root sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT root_prompt FROM gateway_call_turns WHERE id=$1`, turnID).Scan(&root); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	if !root.Valid || strings.TrimSpace(root.String) == "" {
		return true, nil
	}
	return strings.TrimSpace(root.String) == current, nil
}

func applyTurnBilling(ctx context.Context, tx *sql.Tx, turnID uuid.UUID, callIndex int, success bool, credit int64) error {
	if turnID == uuid.Nil {
		return nil
	}
	chargedCredit := int64(0)
	if success {
		chargedCredit = credit
	}
	outcome, err := resolveTurnOutcome(ctx, tx, turnID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE gateway_call_turns SET
call_count=GREATEST(call_count,$2),
credit_milli=credit_milli+$3,
outcome=$4,
finished_at=GREATEST(finished_at,(SELECT max(finalized_at) FROM gateway_calls WHERE turn_id=$1)),
updated_at=now()
WHERE id=$1`, turnID, callIndex, chargedCredit, outcome)
	return err
}

const (
	// turnFailedCallRatio is the share of finished calls that marks the task
	// failed. Occasional stream drops under this stay on the call only.
	turnFailedCallRatio = 0.20
	// turnOutrageousLatency is one call's create-to-finish time. Past this the
	// task is treated as stuck, even when other calls succeeded.
	turnOutrageousLatency = 10 * time.Minute
)

func turnShowsFailure(succeeded, failed int, maxSeconds float64, stuck bool) bool {
	finished := succeeded + failed
	if finished > 0 && float64(failed)/float64(finished) > turnFailedCallRatio {
		return true
	}
	return stuck || maxSeconds >= turnOutrageousLatency.Seconds()
}

func resolveTurnOutcome(ctx context.Context, tx *sql.Tx, turnID uuid.UUID) (string, error) {
	var succeeded, failed int
	var maxSeconds sql.NullFloat64
	var stuck bool
	err := tx.QueryRowContext(ctx, `SELECT
count(*) FILTER (WHERE outcome = 'succeeded'),
count(*) FILTER (WHERE outcome NOT IN ('succeeded', 'pending')),
max(EXTRACT(EPOCH FROM (finalized_at - created_at))) FILTER (WHERE finalized_at IS NOT NULL),
COALESCE(bool_or(outcome = 'pending' AND created_at < now() - interval '10 minutes'), false)
FROM gateway_calls WHERE turn_id = $1`, turnID).Scan(&succeeded, &failed, &maxSeconds, &stuck)
	if err != nil {
		return "", err
	}
	slowest := 0.0
	if maxSeconds.Valid {
		slowest = maxSeconds.Float64
	}
	if turnShowsFailure(succeeded, failed, slowest, stuck) {
		return latestUnsuccessfulOutcome(ctx, tx, turnID)
	}
	if succeeded > 0 {
		return "succeeded", nil
	}
	if failed > 0 {
		return latestUnsuccessfulOutcome(ctx, tx, turnID)
	}
	return "pending", nil
}

func latestUnsuccessfulOutcome(ctx context.Context, tx *sql.Tx, turnID uuid.UUID) (string, error) {
	var outcome string
	err := tx.QueryRowContext(ctx, `SELECT outcome FROM gateway_calls
WHERE turn_id = $1 AND outcome NOT IN ('succeeded', 'pending')
ORDER BY created_at DESC LIMIT 1`, turnID).Scan(&outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return "upstream_failed", nil
	}
	if err != nil {
		return "", err
	}
	return outcome, nil
}

func applyTurnTokenDelta(ctx context.Context, tx *sql.Tx, turnID uuid.UUID, prompt, completion, total int64) error {
	if turnID == uuid.Nil || (prompt == 0 && completion == 0 && total == 0) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE gateway_call_turns SET
prompt_tokens=prompt_tokens+$2,
completion_tokens=completion_tokens+$3,
total_tokens=total_tokens+$4,
updated_at=now()
WHERE id=$1`, turnID, prompt, completion, total)
	return err
}

// turnModelNamesSQL lists the models actually called for this user prompt,
// in the order they were first used. A model switch stays visible on the same row.
var turnModelNamesSQL = `COALESCE((SELECT string_agg(names.model_name, '、' ORDER BY names.first_at)
	FROM (SELECT c.model_name, MIN(c.created_at) AS first_at FROM gateway_calls c
	WHERE ` + turnCallMatch("c", "t") + ` AND c.model_name<>'' GROUP BY c.model_name) names), t.model_name)`

const turnLegacyViewJoinSQL = ` LEFT JOIN gateway_call_turn_legacy_views history_view ON history_view.turn_id=t.id`

var (
	turnCurrentCallExistsSQL         = `EXISTS (SELECT 1 FROM gateway_calls current_call WHERE ` + turnCallMatch("current_call", "t") + `)`
	turnEffectivePromptSQL           = `COALESCE(NULLIF(history_view.root_prompt,''),t.root_prompt)`
	turnEffectivePromptBytesSQL      = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.root_prompt_bytes ELSE t.root_prompt_bytes END`
	turnEffectiveCallCountSQL        = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.call_count ELSE t.call_count END`
	turnEffectiveCreditsSQL          = `trim_scale((CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.credit_milli ELSE t.credit_milli END + CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.charged_milli_remainder ELSE t.charged_milli_remainder END)*0.001)::text`
	turnEffectivePromptTokensSQL     = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.prompt_tokens ELSE t.prompt_tokens END`
	turnEffectiveCompletionTokensSQL = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.completion_tokens ELSE t.completion_tokens END`
	turnEffectiveTotalTokensSQL      = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.total_tokens ELSE t.total_tokens END`
	turnEffectiveStartedAtSQL        = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.started_at ELSE t.started_at END`
	turnEffectiveFinishedAtSQL       = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.finished_at ELSE t.finished_at END`
	turnLinkedCallCountSQL           = `(SELECT count(*)::int FROM gateway_calls linked_call WHERE ` + turnCallMatch("linked_call", "t") + `)`
	turnHistoryFlagSQL               = `(history_view.turn_id IS NOT NULL)`
)

func previewPrompt(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func scanOptionalInt(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	v := int(value.Int64)
	return &v
}

var turnDisplayOutcomeSQL = `CASE WHEN EXISTS(SELECT 1 FROM gateway_calls review
	WHERE ` + turnCallMatch("review", "t") + ` AND review.beichen_state='pending_review') THEN 'pending_review' ELSE t.outcome END`

var turnEffectiveOutcomeSQL = `CASE WHEN history_view.turn_id IS NOT NULL THEN history_view.outcome ELSE ` + turnDisplayOutcomeSQL + ` END`

func (s *Store) MentorCallTurns(ctx context.Context, mentorID uuid.UUID, f LogFilter) (Page[CallTurn], error) {
	if f.Limit < 1 || f.Limit > 100 {
		f.Limit = 50
	}
	args := []any{mentorID}
	where := []string{
		`` + access.ProjectMentorScope("t.project_id", "$1") + ``,
		`(` + turnCurrentCallExistsSQL + ` OR history_view.turn_id IS NOT NULL)`,
		callReviewPromptSQL(turnEffectivePromptSQL),
	}
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(condition, len(args)))
	}
	if f.ProjectID != nil {
		add("t.project_id=$%d", *f.ProjectID)
	}
	if f.UserID != nil {
		add("t.user_id=$%d", *f.UserID)
	}
	if f.APIKeyID != nil {
		add("t.api_key_id=$%d", *f.APIKeyID)
	}
	if f.ModelID != nil {
		args = append(args, *f.ModelID)
		n := len(args)
		where = append(where, fmt.Sprintf(`(m.model_id=$%d OR EXISTS(SELECT 1 FROM gateway_calls filter_call
	JOIN models filter_model ON filter_model.id=filter_call.model_id
	WHERE `+turnCallMatch("filter_call", "t")+` AND filter_model.model_id=$%d))`, n, n))
	}
	if f.Status != "" {
		add("("+turnEffectiveOutcomeSQL+")=$%d", f.Status)
	}
	// History views expose the retained turn time; rebuilding t.started_at from
	// surviving calls must not change the review filter, order, or cursor.
	if f.Start != nil {
		add("("+turnEffectiveStartedAtSQL+")>=$%d", *f.Start)
	}
	if f.End != nil {
		add("("+turnEffectiveStartedAtSQL+")<$%d", *f.End)
	}
	if f.Cursor != nil {
		args = append(args, f.Cursor.CreatedAt, f.Cursor.ID)
		where = append(where, fmt.Sprintf("("+turnEffectiveStartedAtSQL+",t.id)<($%d,$%d)", len(args)-1, len(args)))
	}
	args = append(args, f.Limit+1)
	query := `SELECT t.id,t.project_id,t.project_name,t.user_id,t.user_name,t.api_key_id,t.api_key_name,m.model_id,` + turnModelNamesSQL + `,COALESCE(t.task_key,''),` + turnEffectivePromptSQL + `,` + turnEffectivePromptBytesSQL + `,` + turnEffectiveCallCountSQL + `,` + turnEffectiveCreditsSQL + `,` + turnEffectivePromptTokensSQL + `,` + turnEffectiveCompletionTokensSQL + `,` + turnEffectiveTotalTokensSQL + `,` + turnEffectiveOutcomeSQL + `,` + turnEffectiveStartedAtSQL + `,` + turnEffectiveFinishedAtSQL + `,` + turnHistoryFlagSQL + `,` + turnLinkedCallCountSQL + ` FROM gateway_call_turns t JOIN models m ON m.id=t.model_id` + turnLegacyViewJoinSQL + ` WHERE ` + strings.Join(where, " AND ") + ` ORDER BY ` + turnEffectiveStartedAtSQL + ` DESC,t.id DESC LIMIT $` + fmt.Sprint(len(args))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Page[CallTurn]{}, err
	}
	defer tx.Rollback()
	if err := requireMentorProject(ctx, tx, mentorID, f.ProjectID); err != nil {
		return Page[CallTurn]{}, err
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return Page[CallTurn]{}, err
	}
	defer rows.Close()
	page := Page[CallTurn]{Items: []CallTurn{}}
	for rows.Next() {
		var ids [4]uuid.UUID
		var credits string
		var taskKey string
		var rootPrompt string
		var finishedAt sql.NullTime
		var historyReadOnly bool
		var linkedCallCount int
		var item CallTurn
		if err := rows.Scan(&ids[0], &ids[1], &item.ProjectName, &ids[2], &item.UserName, &ids[3], &item.APIKeyName, &item.ModelID, &item.ModelName, &taskKey, &rootPrompt, &item.RootPromptBytes, &item.CallCount, &credits, &item.PromptTokens, &item.CompletionTokens, &item.TotalTokens, &item.Outcome, &item.StartedAt, &finishedAt, &historyReadOnly, &linkedCallCount); err != nil {
			return Page[CallTurn]{}, err
		}
		item.ID = ids[0].String()
		item.ProjectID = ids[1].String()
		item.UserID = ids[2].String()
		item.APIKeyID = ids[3].String()
		item.TaskKey = taskKey
		item.RootPrompt = rootPrompt
		item.RootPromptPreview = previewPrompt(rootPrompt, 200)
		item.Credits = displayCredits(credits)
		item.HistoryReadOnly = historyReadOnly
		item.HistoryScopeUnknown = historyReadOnly
		item.LinkedCallCount = linkedCallCount
		if finishedAt.Valid {
			item.FinishedAt = &finishedAt.Time
		}
		page.Items = append(page.Items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Page[CallTurn]{}, err
	}
	if len(page.Items) > f.Limit {
		last := page.Items[f.Limit-1]
		id, _ := uuid.Parse(last.ID)
		cursor := EncodeCursor(Cursor{CreatedAt: last.StartedAt, ID: id})
		page.NextCursor = &cursor
		page.Items = page.Items[:f.Limit]
	}
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	if err := writePromptAccessAudit(ctx, tx, mentorID, "turn_list", f.ProjectID, nil, promptListAuditScope(f), ids); err != nil {
		return Page[CallTurn]{}, err
	}
	if err := tx.Commit(); err != nil {
		return Page[CallTurn]{}, err
	}
	return page, nil
}

func (s *Store) MentorCallTurn(ctx context.Context, mentorID, turnID uuid.UUID) (CallTurn, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CallTurn{}, err
	}
	defer tx.Rollback()
	var ids [4]uuid.UUID
	var credits string
	var taskKey, rootPrompt string
	var finishedAt sql.NullTime
	var historyReadOnly bool
	var linkedCallCount int
	var item CallTurn
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.project_id,t.project_name,t.user_id,t.user_name,t.api_key_id,t.api_key_name,m.model_id,`+turnModelNamesSQL+`,COALESCE(t.task_key,''),`+turnEffectivePromptSQL+`,`+turnEffectivePromptBytesSQL+`,`+turnEffectiveCallCountSQL+`,`+turnEffectiveCreditsSQL+`,`+turnEffectivePromptTokensSQL+`,`+turnEffectiveCompletionTokensSQL+`,`+turnEffectiveTotalTokensSQL+`,`+turnEffectiveOutcomeSQL+`,`+turnEffectiveStartedAtSQL+`,`+turnEffectiveFinishedAtSQL+`,`+turnHistoryFlagSQL+`,`+turnLinkedCallCountSQL+` FROM gateway_call_turns t JOIN models m ON m.id=t.model_id`+turnLegacyViewJoinSQL+` WHERE t.id=$1 AND `+access.ProjectMentorScope("t.project_id", "$2")+` AND (`+turnCurrentCallExistsSQL+` OR history_view.turn_id IS NOT NULL)`, turnID, mentorID).Scan(&ids[0], &ids[1], &item.ProjectName, &ids[2], &item.UserName, &ids[3], &item.APIKeyName, &item.ModelID, &item.ModelName, &taskKey, &rootPrompt, &item.RootPromptBytes, &item.CallCount, &credits, &item.PromptTokens, &item.CompletionTokens, &item.TotalTokens, &item.Outcome, &item.StartedAt, &finishedAt, &historyReadOnly, &linkedCallCount)
	if errors.Is(err, sql.ErrNoRows) {
		return CallTurn{}, domain.NewError(domain.CodeNotFound, "call turn not found")
	}
	if err != nil {
		return CallTurn{}, err
	}
	item.ID = ids[0].String()
	item.ProjectID = ids[1].String()
	item.UserID = ids[2].String()
	item.APIKeyID = ids[3].String()
	item.TaskKey = taskKey
	item.RootPrompt = rootPrompt
	item.RootPromptPreview = previewPrompt(rootPrompt, 200)
	item.Credits = displayCredits(credits)
	item.HistoryReadOnly = historyReadOnly
	item.HistoryScopeUnknown = historyReadOnly
	item.LinkedCallCount = linkedCallCount
	if finishedAt.Valid {
		item.FinishedAt = &finishedAt.Time
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.request_id,c.turn_id,c.call_index,c.project_id,c.project_name,c.user_id,c.user_name,c.api_key_id,c.api_key_name,m.model_id,c.model_name,COALESCE(c.provider_name,''),c.protocol,c.request_path,c.multiplier_milli,`+callDisplayCreditsSQL+`,c.prompt_tokens,c.completion_tokens,c.total_tokens,`+callDisplayBillingSQL+`,`+callDisplayOutcomeSQL+`,COALESCE(c.error_category,''),COALESCE(c.error_message,''),c.created_at FROM gateway_calls c JOIN models m ON m.id=c.model_id
	WHERE c.turn_id=$1 AND (c.project_id,c.user_id,c.api_key_id)=($2,$3,$4)
	ORDER BY c.call_index,c.created_at,c.id`, turnID, ids[1], ids[2], ids[3])
	if err != nil {
		return CallTurn{}, err
	}
	defer rows.Close()
	for rows.Next() {
		call, err := scanCallLogRow(rows)
		if err != nil {
			return CallTurn{}, err
		}
		item.Calls = append(item.Calls, call)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CallTurn{}, err
	}
	auditScope := map[string]any{"turn_id": turnID, "project_id": ids[1], "user_id": ids[2], "api_key_id": ids[3]}
	if err := writePromptAccessAudit(ctx, tx, mentorID, "turn_detail", &ids[1], nil, auditScope, []string{item.ID}); err != nil {
		return CallTurn{}, err
	}
	if err := tx.Commit(); err != nil {
		return CallTurn{}, err
	}
	return item, nil
}

func scanCallLogRow(rows *sql.Rows) (CallLog, error) {
	var ids [4]uuid.UUID
	var turnID uuid.NullUUID
	var multiplier int64
	var credits string
	var promptTokens, completionTokens, totalTokens sql.NullInt64
	var item CallLog
	if err := rows.Scan(&ids[0], &item.RequestID, &turnID, &item.CallIndex, &ids[1], &item.ProjectName, &ids[2], &item.UserName, &ids[3], &item.APIKeyName, &item.ModelID, &item.ModelName, &item.ProviderName, &item.Protocol, &item.Path, &multiplier, &credits, &promptTokens, &completionTokens, &totalTokens, &item.BillingState, &item.Outcome, &item.ErrorCategory, &item.ErrorMessage, &item.CreatedAt); err != nil {
		return CallLog{}, err
	}
	item.ID = ids[0].String()
	item.ProjectID = ids[1].String()
	item.UserID = ids[2].String()
	item.APIKeyID = ids[3].String()
	if turnID.Valid {
		item.TurnID = turnID.UUID.String()
	}
	item.Multiplier = domain.FormatCredits(multiplier)
	item.Credits = displayCredits(credits)
	item.PromptTokens = scanOptionalInt(promptTokens)
	item.CompletionTokens = scanOptionalInt(completionTokens)
	item.TotalTokens = scanOptionalInt(totalTokens)
	return item, nil
}
