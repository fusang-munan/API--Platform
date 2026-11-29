package usage

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
)

type RepairTurnStats struct {
	TaskKeysBackfilled int
	PromptsFixed       int
	TurnsMerged        int
	TurnsRemoved       int
}

const repairTurnGap = 30 * time.Minute

func (s *Store) RepairCallTurnHistory(ctx context.Context, dryRun bool) (RepairTurnStats, error) {
	var stats RepairTurnStats
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer func() { _ = tx.Rollback() }()

	backfilled, err := backfillTurnTaskKeys(ctx, tx)
	if err != nil {
		return stats, err
	}
	stats.TaskKeysBackfilled = backfilled

	fixed, err := repairTurnPrompts(ctx, tx)
	if err != nil {
		return stats, err
	}
	stats.PromptsFixed = fixed

	merged, removed, err := mergeTurnsByTaskKey(ctx, tx)
	if err != nil {
		return stats, err
	}
	stats.TurnsMerged = merged
	stats.TurnsRemoved = removed

	fixedAfterMerge, err := repairTurnPrompts(ctx, tx)
	if err != nil {
		return stats, err
	}
	stats.PromptsFixed += fixedAfterMerge

	if dryRun {
		return stats, tx.Rollback()
	}
	return stats, tx.Commit()
}

func backfillTurnTaskKeys(ctx context.Context, tx *sql.Tx) (int, error) {
	result, err := tx.ExecContext(ctx, `
UPDATE gateway_call_turns t
SET task_key = c.task_key, updated_at = now()
FROM (
  SELECT DISTINCT ON (turn_id) turn_id, task_key
  FROM gateway_calls
  WHERE turn_id IS NOT NULL AND COALESCE(task_key, '') <> ''
  ORDER BY turn_id, call_index, created_at
) c
WHERE t.id = c.turn_id AND COALESCE(t.task_key, '') = ''`)
	if err != nil {
		return 0, err
	}
	n, _ := result.RowsAffected()
	return int(n), nil
}

func repairTurnPrompts(ctx context.Context, tx *sql.Tx) (int, error) {
	const pageSize = 500
	fixed := 0
	var after *uuid.UUID
	for {
		rows, err := tx.QueryContext(ctx, `
SELECT id FROM gateway_call_turns WHERE ($1::uuid IS NULL OR id > $1)
ORDER BY id LIMIT $2`, after, pageSize)
		if err != nil {
			return fixed, err
		}
		ids, err := readUUIDRows(rows)
		if err != nil {
			return fixed, err
		}
		for _, turnID := range ids {
			best, err := bestPromptForTurn(ctx, tx, turnID)
			if err != nil {
				return fixed, err
			}
			if best == "" {
				continue
			}
			result, err := tx.ExecContext(ctx, `
UPDATE gateway_call_turns
SET root_prompt = $1, root_prompt_bytes = $2, updated_at = now()
WHERE id = $3 AND (root_prompt = '' OR root_prompt LIKE 'You are Codex%' OR root_prompt LIKE 'You are a coding agent%' OR root_prompt_bytes > 1024)`,
				best, len(best), turnID)
			if err != nil {
				return fixed, err
			}
			if n, err := result.RowsAffected(); err != nil {
				return fixed, err
			} else if n > 0 {
				fixed++
			}
		}
		if len(ids) < pageSize {
			return fixed, nil
		}
		after = &ids[len(ids)-1]
	}
}

func readUUIDRows(rows *sql.Rows) ([]uuid.UUID, error) {
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func bestPromptForTurn(ctx context.Context, tx *sql.Tx, turnID uuid.UUID) (string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT mi.content, mi.source
FROM monitored_inputs mi
JOIN gateway_calls c ON (mi.call_id,mi.project_id,mi.user_id)=(c.id,c.project_id,c.user_id)
JOIN gateway_call_turns t ON `+turnCallMatch("c", "t")+`
WHERE t.id = $1
ORDER BY c.call_index, c.created_at`, turnID)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	bestText := ""
	bestScore := -1
	for rows.Next() {
		var content, source string
		if err := rows.Scan(&content, &source); err != nil {
			return "", err
		}
		score := scoreStoredPrompt(content, source)
		if score > bestScore {
			bestScore = score
			bestText = normalizeStoredUserPrompt(content)
		}
	}
	return bestText, rows.Err()
}

type turnRow struct {
	ID        uuid.UUID
	Scope     turnScope
	TaskKey   string
	StartedAt time.Time
}

func mergeTurnsByTaskKey(ctx context.Context, tx *sql.Tx) (mergedGroups, removedTurns int, err error) {
	rows, err := tx.QueryContext(ctx, `
SELECT t.id, t.api_key_id, t.project_id, t.user_id, t.task_key, t.started_at
FROM gateway_call_turns t
WHERE COALESCE(t.task_key, '') <> ''
  AND t.call_count = (SELECT count(*) FROM gateway_calls c WHERE c.turn_id = t.id)
  AND NOT EXISTS (SELECT 1 FROM gateway_calls c WHERE c.turn_id = t.id AND c.billing_state='pending')
ORDER BY t.api_key_id, t.project_id, t.user_id, t.task_key, t.started_at, t.id`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()

	var batch []turnRow
	var groups [][]turnRow
	collect := func() {
		for _, group := range clusterTurnRows(batch) {
			if len(group) > 1 {
				groups = append(groups, group)
			}
		}
		batch = batch[:0]
	}
	for rows.Next() {
		var row turnRow
		if err := rows.Scan(&row.ID, &row.Scope.keyID, &row.Scope.projectID, &row.Scope.userID, &row.TaskKey, &row.StartedAt); err != nil {
			return mergedGroups, removedTurns, err
		}
		if len(batch) > 0 && (batch[0].Scope != row.Scope || batch[0].TaskKey != row.TaskKey) {
			collect()
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return mergedGroups, removedTurns, err
	}
	if err := rows.Close(); err != nil {
		return mergedGroups, removedTurns, err
	}
	collect()
	for _, group := range groups {
		if err := mergeTurnGroup(ctx, tx, group); err != nil {
			return mergedGroups, removedTurns, err
		}
		mergedGroups++
		removedTurns += len(group) - 1
	}
	return mergedGroups, removedTurns, nil
}

func clusterTurnRows(rows []turnRow) [][]turnRow {
	if len(rows) == 0 {
		return nil
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].StartedAt.Equal(rows[j].StartedAt) {
			return rows[i].ID.String() < rows[j].ID.String()
		}
		return rows[i].StartedAt.Before(rows[j].StartedAt)
	})
	var groups [][]turnRow
	current := []turnRow{rows[0]}
	for i := 1; i < len(rows); i++ {
		gap := rows[i].StartedAt.Sub(current[len(current)-1].StartedAt)
		if gap > repairTurnGap {
			groups = append(groups, current)
			current = []turnRow{rows[i]}
			continue
		}
		current = append(current, rows[i])
	}
	groups = append(groups, current)
	return groups
}

func mergeTurnGroup(ctx context.Context, tx *sql.Tx, group []turnRow) error {
	sort.Slice(group, func(i, j int) bool {
		if group[i].StartedAt.Equal(group[j].StartedAt) {
			return group[i].ID.String() < group[j].ID.String()
		}
		return group[i].StartedAt.Before(group[j].StartedAt)
	})
	canonical := group[0].ID
	for _, duplicate := range group[1:] {
		if err := reassignCalls(ctx, tx, duplicate.ID, canonical); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE gateway_call_turn_correlations SET turn_id=$2 WHERE turn_id=$1`, duplicate.ID, canonical); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE gateway_call_turn_scope_history SET current_turn_id=$2 WHERE current_turn_id=$1`, duplicate.ID, canonical); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO gateway_call_turn_legacy_views
			(turn_id,root_prompt,root_prompt_bytes,call_count,credit_milli,charged_milli_remainder,
			 prompt_tokens,completion_tokens,total_tokens,outcome,started_at,finished_at,reason,created_at)
			SELECT $2,root_prompt,root_prompt_bytes,call_count,credit_milli,charged_milli_remainder,
			       prompt_tokens,completion_tokens,total_tokens,outcome,started_at,finished_at,reason,created_at
			FROM gateway_call_turn_legacy_views WHERE turn_id=$1
			ON CONFLICT (turn_id) DO NOTHING`, duplicate.ID, canonical); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM gateway_call_turns WHERE id = $1`, duplicate.ID); err != nil {
			return err
		}
	}
	return recomputeTurn(ctx, tx, canonical)
}

func reassignCalls(ctx context.Context, tx *sql.Tx, fromTurn, toTurn uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `
WITH destination AS (
  SELECT COALESCE(MAX(call_index), 0) AS last_index FROM gateway_calls WHERE turn_id = $2
), moving AS (
  SELECT id, row_number() OVER (ORDER BY created_at, call_index, id) AS position
  FROM gateway_calls WHERE turn_id = $1
)
UPDATE gateway_calls c SET turn_id = $2, call_index = destination.last_index + moving.position
FROM destination, moving WHERE c.id = moving.id`, fromTurn, toTurn)
	return err
}

func recomputeTurn(ctx context.Context, tx *sql.Tx, turnID uuid.UUID) error {
	var (
		callCount       int
		creditMilli     int64
		creditRemainder string
		promptTokens    int64
		completionTok   int64
		totalTokens     int64
		startedAt       sql.NullTime
		finishedAt      sql.NullTime
		outcome         string
	)
	err := tx.QueryRowContext(ctx, `
WITH totals AS (
  SELECT COALESCE(MAX(call_index), 0) AS call_count,
         COALESCE(SUM(COALESCE(beichen_credit_exact * 1000, credit_milli)), 0) AS credits,
         COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens,
         COALESCE(SUM(completion_tokens), 0) AS completion_tokens,
         COALESCE(SUM(total_tokens), 0) AS total_tokens,
         MIN(created_at) AS started_at, MAX(finalized_at) AS finished_at
  FROM gateway_calls WHERE turn_id = $1
)
SELECT call_count, trunc(credits)::bigint, mod(credits,1)::text,
       prompt_tokens, completion_tokens, total_tokens, started_at, finished_at FROM totals`, turnID).Scan(
		&callCount, &creditMilli, &creditRemainder, &promptTokens, &completionTok, &totalTokens, &startedAt, &finishedAt,
	)
	if err != nil {
		return err
	}
	if callCount == 0 {
		return fmt.Errorf("turn %s has no calls after merge", turnID)
	}
	outcome, err = resolveTurnOutcome(ctx, tx, turnID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE gateway_call_turns SET
  call_count = $2,
  credit_milli = $3,
  prompt_tokens = $4,
  completion_tokens = $5,
  total_tokens = $6,
  started_at = $7,
  finished_at = $8,
  outcome = $9,
  charged_milli_remainder = $10::text::numeric,
  updated_at = now()
WHERE id = $1`,
		turnID, callCount, creditMilli, promptTokens, completionTok, totalTokens, startedAt, finishedAt, outcome, creditRemainder,
	)
	return err
}
