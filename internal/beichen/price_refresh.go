package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
)

type priceGraceMarker struct {
	Revision          time.Time `json:"credential_revision"`
	SnapshotAt        time.Time `json:"snapshot_at"`
	GroupID           int64     `json:"group_id"`
	MultiplierVersion int64     `json:"multiplier_version"`
	FailureAt         time.Time `json:"failure_at"`
	LastSuccessAt     time.Time `json:"last_success_at"`
	ValidUntil        time.Time `json:"valid_until"`
}

type priceInvalidationMarker struct {
	Revision      time.Time  `json:"credential_revision"`
	SnapshotAt    *time.Time `json:"snapshot_at,omitempty"`
	InvalidatedAt time.Time  `json:"invalidated_at"`
}

type priceSnapshotState struct {
	EffectiveAt       time.Time
	ExpiresAt         sql.NullTime
	GroupID           sql.NullInt64
	MultiplierVersion sql.NullInt64
	Timezone          string
	PeakEnabled       sql.NullBool
	PeakStart         string
	PeakEnd           string
	MultiplierStale   sql.NullTime
	LastSuccess       sql.NullTime
}

func stateJSON(ctx context.Context, tx *sql.Tx, name string, dst any) (bool, error) {
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, "SELECT last_error FROM maintenance_state WHERE name=$1", name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return json.Unmarshal([]byte(raw.String), dst) == nil, nil
}

func writePriceState(ctx context.Context, tx *sql.Tx, name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO maintenance_state (id,name,last_error,created_at,updated_at)
VALUES ($1,$2,$3,clock_timestamp(),clock_timestamp())
ON CONFLICT (name) DO UPDATE SET last_error=EXCLUDED.last_error,updated_at=EXCLUDED.updated_at`,
		uuid.Must(uuid.NewV7()), name, string(raw))
	return err
}

func clearPriceRefreshMarkers(ctx context.Context, tx *sql.Tx, credential uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM maintenance_state WHERE name=ANY($1::text[])`,
		[]string{beichensql.PriceGraceKey + credential.String(), beichensql.PriceInvalidKey + credential.String()})
	return err
}

func notePriceRefreshFailure(ctx context.Context, tx *sql.Tx, credential uuid.UUID, revision, failureAt time.Time, hard bool) error {
	graceName := beichensql.PriceGraceKey + credential.String()
	invalidName := beichensql.PriceInvalidKey + credential.String()
	var state priceSnapshotState
	err := tx.QueryRowContext(ctx, `
SELECT s.effective_at,s.expires_at,s.group_id,s.multiplier_version,
  COALESCE(m.timezone,''),m.peak_enabled,COALESCE(m.peak_start,''),COALESCE(m.peak_end,''),
  m.stale_at,b.last_success
FROM beichen_panel_snapshots s
LEFT JOIN beichen_multiplier_versions m ON m.id=s.multiplier_version AND m.credential_id=s.credential_id
LEFT JOIN beichen_datasets b ON b.credential_id=s.credential_id AND b.kind='billing'
WHERE s.credential_id=$1 AND s.effective_at<=$2
ORDER BY s.effective_at DESC LIMIT 1`, credential, failureAt).Scan(
		&state.EffectiveAt, &state.ExpiresAt, &state.GroupID, &state.MultiplierVersion,
		&state.Timezone, &state.PeakEnabled, &state.PeakStart, &state.PeakEnd,
		&state.MultiplierStale, &state.LastSuccess)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, "DELETE FROM maintenance_state WHERE name=$1", graceName)
		return err
	}
	if err != nil {
		return err
	}

	var snapshotAt *time.Time
	if !state.EffectiveAt.IsZero() {
		value := state.EffectiveAt
		snapshotAt = &value
	}
	invalid := priceInvalidationMarker{}
	_, err = stateJSON(ctx, tx, invalidName, &invalid)
	if err != nil {
		return err
	}
	if hard || state.ExpiresAt.Valid == false || state.GroupID.Valid == false || state.MultiplierVersion.Valid == false {
		if err := writePriceState(ctx, tx, invalidName, priceInvalidationMarker{
			Revision: revision, SnapshotAt: snapshotAt, InvalidatedAt: failureAt,
		}); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM maintenance_state WHERE name=$1", graceName)
		return err
	}
	if !invalid.InvalidatedAt.IsZero() && !invalid.InvalidatedAt.Before(state.EffectiveAt) {
		_, err = tx.ExecContext(ctx, "DELETE FROM maintenance_state WHERE name=$1", graceName)
		return err
	}

	existing := priceGraceMarker{}
	hasExisting, err := stateJSON(ctx, tx, graceName, &existing)
	if err != nil {
		return err
	}
	matches := hasExisting && existing.Revision.Equal(revision) &&
		existing.SnapshotAt.Equal(state.EffectiveAt) &&
		existing.GroupID == state.GroupID.Int64 &&
		existing.MultiplierVersion == state.MultiplierVersion.Int64
	// Legacy stale evidence without a marker cannot be converted into grace by
	// a later transient error. A marker created for an earlier transient failure
	// may continue to be refreshed while the same snapshot remains current.
	if !matches && state.MultiplierStale.Valid {
		_, err = tx.ExecContext(ctx, "DELETE FROM maintenance_state WHERE name=$1", graceName)
		return err
	}
	if !state.LastSuccess.Valid {
		_, err = tx.ExecContext(ctx, "DELETE FROM maintenance_state WHERE name=$1", graceName)
		return err
	}
	until := state.EffectiveAt.Add(72 * time.Hour)
	if last := state.LastSuccess.Time.Add(72 * time.Hour); last.Before(until) {
		until = last
	}
	if deadline, ok := peakGraceDeadline(state.EffectiveAt, until, state.Timezone, state.PeakEnabled, state.PeakStart, state.PeakEnd); ok && deadline.Before(until) {
		until = deadline
	} else if !ok && state.ExpiresAt.Valid && state.ExpiresAt.Time.Before(until) {
		until = state.ExpiresAt.Time
	}
	if !until.After(failureAt) {
		_, err = tx.ExecContext(ctx, "DELETE FROM maintenance_state WHERE name=$1", graceName)
		return err
	}
	return writePriceState(ctx, tx, graceName, priceGraceMarker{
		Revision: revision, SnapshotAt: state.EffectiveAt, GroupID: state.GroupID.Int64,
		MultiplierVersion: state.MultiplierVersion.Int64, FailureAt: failureAt,
		LastSuccessAt: state.LastSuccess.Time, ValidUntil: until,
	})
}

// peakGraceDeadline returns the first real-time minute when the verified peak
// state differs from the state at the saved snapshot. It runs once per billing
// failure, never once per displayed binding.
func peakGraceDeadline(sampledAt, limit time.Time, zone string, enabled sql.NullBool,
	startText, endText string) (time.Time, bool) {
	if !enabled.Valid || !enabled.Bool {
		return limit, enabled.Valid
	}
	if zone == "" || zone == "Local" {
		return time.Time{}, false
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, false
	}
	start, startErr := time.Parse("15:04", startText)
	end, endErr := time.Parse("15:04", endText)
	if startErr != nil || endErr != nil || !start.Before(end) {
		return time.Time{}, false
	}
	inPeak := func(at time.Time) bool {
		return inPanelPeak(at.In(loc), start, end)
	}
	original := inPeak(sampledAt)
	for at := sampledAt.Truncate(time.Minute).Add(time.Minute); at.Before(limit); at = at.Add(time.Minute) {
		if inPeak(at) != original {
			return at, true
		}
	}
	return limit, true
}
