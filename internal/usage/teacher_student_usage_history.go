package usage

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Historical turns are a read-only archive beside the selected billing month.
// Their original ledger month may no longer be provable once every call was
// pruned, so the detail lists the student's retained turns with their own
// timestamps instead of hiding them behind the month selector.
const teacherStudentHistoricalTurnsSQL = `
SELECT t.id,t.project_id,t.project_name,t.user_id,t.user_name,t.api_key_id,t.api_key_name,
       COALESCE(m.model_id,t.model_id::text,''),COALESCE(m.display_name,t.model_name),
       COALESCE(t.task_key,''),v.root_prompt,v.root_prompt_bytes,v.call_count,
       (SELECT count(*)::int FROM gateway_calls c
        WHERE (c.turn_id,c.project_id,c.user_id,c.api_key_id)=
              (t.id,t.project_id,t.user_id,t.api_key_id)),
       trim_scale((v.credit_milli+v.charged_milli_remainder)*0.001)::text,
       v.prompt_tokens,v.completion_tokens,v.total_tokens,v.outcome,v.started_at,v.finished_at
FROM gateway_call_turn_legacy_views v
JOIN gateway_call_turns t ON t.id=v.turn_id
LEFT JOIN models m ON m.id=t.model_id
WHERE t.user_id=$1
  AND ($2::uuid IS NULL OR t.project_id=$2)
ORDER BY v.started_at DESC,t.id DESC
LIMIT 500`

func (s *Store) teacherStudentHistoricalTurns(ctx context.Context, actorID, userID uuid.UUID, month time.Time, projectID uuid.NullUUID) ([]CallTurn, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, teacherStudentHistoricalTurnsSQL, userID, nullableUUID(projectID.UUID))
	if err != nil {
		return nil, err
	}
	items := []CallTurn{}
	ids := []string{}
	for rows.Next() {
		var item CallTurn
		var id, project, user, key uuid.UUID
		var rootPrompt string
		var finishedAt sql.NullTime
		if err := rows.Scan(&id, &project, &item.ProjectName, &user, &item.UserName, &key, &item.APIKeyName,
			&item.ModelID, &item.ModelName, &item.TaskKey, &rootPrompt, &item.RootPromptBytes,
			&item.CallCount, &item.LinkedCallCount, &item.Credits, &item.PromptTokens,
			&item.CompletionTokens, &item.TotalTokens, &item.Outcome, &item.StartedAt, &finishedAt); err != nil {
			rows.Close()
			return nil, err
		}
		item.ID, item.ProjectID, item.UserID, item.APIKeyID = id.String(), project.String(), user.String(), key.String()
		item.RootPrompt = rootPrompt
		item.RootPromptPreview = previewPrompt(rootPrompt, 200)
		item.Credits = displayCredits(item.Credits)
		item.HistoryReadOnly = true
		item.HistoryScopeUnknown = true
		if finishedAt.Valid {
			item.FinishedAt = &finishedAt.Time
		}
		items = append(items, item)
		ids = append(ids, id.String())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if actorID != uuid.Nil && len(ids) > 0 {
		scope := map[string]any{
			"user_id": userID,
			"month":   month.In(shanghai).Format("2006-01"),
		}
		var auditProject *uuid.UUID
		if projectID.Valid {
			scope["project_id"] = projectID.UUID
			auditProject = &projectID.UUID
		}
		if err := writePromptAccessAudit(ctx, tx, actorID, "teacher_history", auditProject, nil, scope, ids); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}
