package usage

import (
	"testing"
	"time"
)

func TestMaintenanceHealthRequiresIndependentFreshCyclesPostgres(t *testing.T) {
	ctx, db := newBeichenLedgerTestDB(t)
	store := NewStore(db)
	var startedAt time.Time
	if err := db.QueryRowContext(ctx, "SELECT statement_timestamp()-interval '1 minute'").Scan(&startedAt); err != nil {
		t.Fatal(err)
	}
	record := func(name, message string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, recordMaintenanceCycle, name, message); err != nil {
			t.Fatal(err)
		}
	}
	record(recoveryMaintenanceName, "")
	record(hourlyMaintenanceName, "fixture hourly failure")
	record(recoveryMaintenanceName, "")
	if err := store.CheckMaintenance(ctx, startedAt); err == nil {
		t.Fatal("minute recovery hid the failed hourly cycle")
	}
	record(hourlyMaintenanceName, "")
	if err := store.CheckMaintenance(ctx, startedAt); err != nil {
		t.Fatalf("both current cycles succeeded but health was unavailable: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE maintenance_state SET last_success_at=clock_timestamp()-interval '71 minutes'
WHERE name=$1`, hourlyMaintenanceName); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckMaintenance(ctx, startedAt); err == nil {
		t.Fatal("stale hourly cycle still passed health")
	}
}
