package usage

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"
)

func promptListAuditScope(f LogFilter) map[string]any {
	return map[string]any{
		"project_id": f.ProjectID, "user_id": f.UserID, "api_key_id": f.APIKeyID,
		"has_model_filter": f.ModelID != nil, "has_status_filter": f.Status != "",
		"start": f.Start, "end": f.End, "limit": f.Limit,
	}
}

// The caller commits this row before returning any prompt data.
func writePromptAccessAudit(ctx context.Context, tx *sql.Tx, actor uuid.UUID, accessType string, project, input *uuid.UUID, scope map[string]any, ids []string) error {
	scopeJSON, err := json.Marshal(scope)
	if err != nil {
		return err
	}
	resultJSON, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO prompt_access_audits
	(id,actor_user_id,project_id,monitored_input_id,access_type,query_scope,result_ids,result_count,created_at)
	VALUES($1,$2,$3,$4,$5,$6,$7,$8,now())`, uuid.Must(uuid.NewV7()), actor, project, input, accessType, scopeJSON, resultJSON, len(ids))
	return err
}
