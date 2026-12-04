package usage

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

type VideoCreation struct {
	BindingID, CredentialID, ModelID uuid.UUID
}

// VideoCreationRoute requires ownership from the original Key, student and
// project. A queued terminal success is also durable creation evidence.
func (s *Store) VideoCreationRoute(ctx context.Context, keyID, studentID, projectID uuid.UUID, resourceID string, since time.Time) (VideoCreation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.binding_id,c.provider_credential_id,c.model_id
		FROM gateway_calls c LEFT JOIN gateway_call_finalizations q ON q.call_id=c.id
		WHERE c.api_key_id=$1 AND c.user_id=$2 AND c.project_id=$3 AND c.created_at>=$5
		  AND (c.request_path='/v1/videos' OR c.request_path LIKE '/v1/videos/%/remix') AND c.protocol='openai_video'
		  AND c.binding_id IS NOT NULL AND (
		    (c.outcome='succeeded' AND c.upstream_response_id=$4)
		    OR (c.billing_state='pending' AND q.terminal->>'Success'='true'
		        AND q.terminal->'Metrics'->>'UpstreamResponseID'=$4)
		  ) LIMIT 2`, keyID, studentID, projectID, resourceID, since)
	if err != nil {
		return VideoCreation{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return VideoCreation{}, err
		}
		return VideoCreation{}, sql.ErrNoRows
	}
	var result VideoCreation
	var credential uuid.NullUUID
	if err := rows.Scan(&result.BindingID, &credential, &result.ModelID); err != nil {
		return VideoCreation{}, err
	}
	if rows.Next() {
		return VideoCreation{}, sql.ErrNoRows
	}
	result.CredentialID = credential.UUID
	return result, rows.Err()
}
