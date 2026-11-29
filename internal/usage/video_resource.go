package usage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

// VideoCreationRoute retrieves only the invoking Key's recorded creation
// result. A video ID can be duplicated by different upstream bindings.
func (s *Store) VideoCreationRoute(ctx context.Context, keyID uuid.UUID, resourceID string, since time.Time) (uuid.UUID, uuid.UUID, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT binding_id,provider_credential_id
		FROM gateway_calls WHERE api_key_id=$1 AND upstream_response_id=$2 AND created_at>=$3
			AND (request_path='/v1/videos' OR request_path LIKE '/v1/videos/%/remix') AND protocol='openai_video'
			AND outcome='succeeded' AND binding_id IS NOT NULL LIMIT 2`, keyID, resourceID, since)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return uuid.Nil, uuid.Nil, err
		}
		return uuid.Nil, uuid.Nil, sql.ErrNoRows
	}
	var binding uuid.UUID
	var credential uuid.NullUUID
	if err := rows.Scan(&binding, &credential); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if rows.Next() {
		return uuid.Nil, uuid.Nil, errors.New("video resource matches multiple creation routes")
	}
	return binding, credential.UUID, rows.Err()
}
