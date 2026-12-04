package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type CallFinalization struct {
	Success  bool
	Outcome  string
	Category string
	Message  string
	Route    CallRoute
	Metrics  CallMetrics
}

type queuedCallFinalization struct {
	CallFinalization
	CacheWrites map[string]int64
}

// QueueCallFinalization keeps the observed terminal decision independently of
// the quota transaction. Its payload contains route IDs and usage, not input.
func (s *Store) QueueCallFinalization(ctx context.Context, callID uuid.UUID, final CallFinalization) error {
	data, err := json.Marshal(queuedCallFinalization{final, final.Metrics.CacheWriteEvidence()})
	if err != nil {
		return err
	}
	// Serialize acceptance of terminal evidence with zero-close's locked recheck.
	_, err = s.db.ExecContext(ctx, `INSERT INTO gateway_call_finalizations(call_id,terminal)
		SELECT id,$2::jsonb FROM gateway_calls WHERE id=$1 FOR UPDATE
		ON CONFLICT (call_id) DO NOTHING`, callID, string(data))
	return err
}

func (s *Store) retryCallFinalizations(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.request_id,c.month,c.organization_id,c.project_id,c.user_id,c.api_key_id,c.model_id,
		c.organization_name,c.project_name,c.user_name,c.api_key_name,c.model_name,c.multiplier_milli,
		COALESCE(c.turn_id,'00000000-0000-0000-0000-000000000000'::uuid),COALESCE(c.call_index,0),q.terminal
		FROM gateway_call_finalizations q JOIN gateway_calls c ON c.id=q.call_id
		WHERE q.retry_at<=now() ORDER BY q.retry_at,q.call_id LIMIT 100`)
	if err != nil {
		return err
	}
	type item struct {
		reservation Reservation
		data        []byte
	}
	var queue []item
	for rows.Next() {
		var row item
		r := &row.reservation
		if err := rows.Scan(&r.CallID, &r.RequestID, &r.Month, &r.OrganizationID, &r.ProjectID, &r.UserID, &r.APIKeyID, &r.ModelID,
			&r.OrganizationName, &r.ProjectName, &r.UserName, &r.APIKeyName, &r.ModelName, &r.MultiplierMilli, &r.TurnID, &r.CallIndex,
			&row.data); err != nil {
			rows.Close()
			return err
		}
		queue = append(queue, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var failed error
	for _, row := range queue {
		if ctx.Err() != nil {
			break
		}
		r := row.reservation
		attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := s.replayCallFinalization(attempt, r, row.data)
		cancel()
		if err != nil {
			_, updateErr := s.db.ExecContext(ctx, `UPDATE gateway_call_finalizations SET retry_at=now()+interval '1 minute' WHERE call_id=$1`, r.CallID)
			failed = errors.Join(failed, fmt.Errorf("retry gateway finalization for call %s: %w", r.CallID, err), updateErr)
		}
	}
	return failed
}

func (s *Store) replayCallFinalization(ctx context.Context, r Reservation, data []byte) error {
	var saved queuedCallFinalization
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	for name, value := range saved.CacheWrites {
		switch name {
		case "cache_write_5m_tokens":
			saved.Metrics.cacheWrite5m = &value
		case "cache_write_1h_tokens":
			saved.Metrics.cacheWrite1h = &value
		case "cache_write_reported_tokens":
			saved.Metrics.cacheWriteReported = &value
		}
	}
	if err := s.Finalize(ctx, r, saved.Success, saved.Outcome, saved.Category, saved.Message, saved.Route, saved.Metrics); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM gateway_call_finalizations WHERE call_id=$1`, r.CallID)
	return err
}
