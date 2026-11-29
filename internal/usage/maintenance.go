package usage

import (
	"context"
	"database/sql/driver"
	"errors"
	"time"
)

const (
	recoveryMaintenanceName = "credit-maintenance-recovery"
	hourlyMaintenanceName   = "credit-maintenance-hourly"
	recoveryMaintenanceLock = int64(7_823_409_118)
	hourlyMaintenanceLock   = int64(7_823_409_119)
)

const recordMaintenanceCycle = `
INSERT INTO maintenance_state (id,name,last_success_at,last_error,created_at,updated_at)
VALUES (gen_random_uuid(),$1,CASE WHEN $2::text='' THEN statement_timestamp() END,
        NULLIF($2::text,''),statement_timestamp(),statement_timestamp())
ON CONFLICT(name) DO UPDATE
SET last_success_at=COALESCE(EXCLUDED.last_success_at,maintenance_state.last_success_at),
    last_error=EXCLUDED.last_error,updated_at=EXCLUDED.updated_at`

func (s *Store) RunMaintenance(ctx context.Context, hourly bool) (cycleErr error) {
	name, lockID := recoveryMaintenanceName, recoveryMaintenanceLock
	if hourly {
		name, lockID = hourlyMaintenanceName, hourlyMaintenanceLock
	}
	connection, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	var locked bool
	if err := connection.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, lockID).Scan(&locked); err != nil {
		_ = connection.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	if !locked {
		return nil
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var released bool
		if err := connection.QueryRowContext(unlock, `SELECT pg_advisory_unlock($1)`, lockID).Scan(&released); err != nil || !released {
			_ = connection.Raw(func(any) error { return driver.ErrBadConn })
			cycleErr = errors.Join(cycleErr, errors.New("could not confirm maintenance lock release"), err)
		}
	}()

	if hourly {
		cleanupErr := s.cleanCallHistory(ctx)
		err = errors.Join(cleanupErr, s.refreshBeichenBillingChecks(ctx, time.Now()))
	} else if err = s.EnsureCurrentBuckets(ctx); err == nil {
		err = errors.Join(s.retryCallFinalizations(ctx), s.RecoverExpired(ctx))
	}
	message := ""
	if err != nil {
		message = sanitize(err.Error())
	}
	// A cycle deadline must still be recorded even though its work context expired.
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, heartbeatErr := connection.ExecContext(record, recordMaintenanceCycle, name, message)
	return errors.Join(err, heartbeatErr)
}

func (s *Store) CheckMaintenance(ctx context.Context, startedAt time.Time) error {
	var healthy bool
	err := s.db.QueryRowContext(ctx, `
SELECT count(*)=2 FROM maintenance_state
WHERE last_error IS NULL AND last_success_at >= $3
  AND ((name=$1 AND last_success_at > statement_timestamp()-interval '3 minutes')
    OR (name=$2 AND last_success_at > statement_timestamp()-interval '70 minutes'))`,
		recoveryMaintenanceName, hourlyMaintenanceName, startedAt).Scan(&healthy)
	if err != nil {
		return err
	}
	if !healthy {
		return errors.New("minute recovery or hourly maintenance is incomplete, failed or stale")
	}
	return nil
}

func (s *Store) cleanCallHistory(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
DELETE FROM monitored_inputs WHERE id IN (
    SELECT id FROM monitored_inputs WHERE created_at < now()-interval '90 days'
    ORDER BY created_at,id LIMIT 1000
)`); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Lock the same terminal parent calls for both deletes. A foreign-key insert
	// holds a key-share lock on the parent and is skipped while it is in flight.
	rows, err := tx.QueryContext(ctx, `
SELECT c.id FROM gateway_calls c
WHERE c.created_at < now()-interval '365 days' AND c.billing_state <> 'pending'
  AND (c.beichen_state IS NULL OR c.beichen_state='released')
  AND NOT EXISTS (SELECT 1 FROM monitored_inputs i WHERE i.call_id=c.id)
ORDER BY c.created_at,c.id LIMIT 1000 FOR UPDATE OF c SKIP LOCKED`)
	if err != nil {
		return err
	}
	ids, err := readUUIDRows(rows)
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM gateway_call_attempts a WHERE a.call_id=ANY($1::uuid[])
  AND NOT EXISTS (SELECT 1 FROM monitored_inputs i WHERE i.call_id=a.call_id)`, ids); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM gateway_calls c WHERE c.id=ANY($1::uuid[])
  AND NOT EXISTS (SELECT 1 FROM monitored_inputs i WHERE i.call_id=c.id)
  AND NOT EXISTS (SELECT 1 FROM gateway_call_attempts a WHERE a.call_id=c.id)`, ids); err != nil {
			return err
		}
	}
	return tx.Commit()
}
