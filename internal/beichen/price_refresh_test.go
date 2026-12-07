package beichen

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
)

func TestPeakGraceDeadline(t *testing.T) {
	enabled := sql.NullBool{Bool: true, Valid: true}
	base := time.Date(2026, 11, 1, 4, 30, 0, 0, time.UTC) // 00:30 EDT in New York.
	limit := base.Add(72 * time.Hour)
	for _, tc := range []struct {
		name     string
		sampled  time.Time
		zone     string
		peak     sql.NullBool
		start    string
		end      string
		want     time.Time
		wantOpen bool
	}{
		{"disabled", base, "Asia/Shanghai", sql.NullBool{}, "09:00", "18:00", limit, false},
		{"before morning peak", time.Date(2026, 11, 1, 0, 30, 0, 0, time.FixedZone("CST", 8*3600)), "Asia/Shanghai", enabled, "09:00", "18:00",
			time.Date(2026, 11, 1, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)).UTC(), true},
		{"inside evening peak", time.Date(2026, 11, 1, 18, 0, 0, 0, time.FixedZone("CST", 8*3600)).Add(30 * time.Minute), "Asia/Shanghai",
			enabled, "09:00", "18:00", time.Date(2026, 11, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)).UTC(), true},
		{"fall back first peak", base, "America/New_York", enabled, "01:30", "02:30",
			time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), true},
		// At 06:00 UTC the local clock repeats 01:00 EST, before the second
		// 01:30 peak, so the rate switches at the real fall-back boundary.
		{"fall back repeated hour", time.Date(2026, 11, 1, 5, 45, 0, 0, time.UTC), "America/New_York", enabled, "01:30", "02:30",
			time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC), true},
		// The 02:00-03:00 wall clock interval does not exist on spring forward.
		{"spring forward gap", time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC), "America/New_York", enabled, "02:00", "03:00",
			time.Date(2026, 3, 9, 6, 0, 0, 0, time.UTC), true},
		{"unknown zone", base, "", enabled, "09:00", "18:00", time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := peakGraceDeadline(tc.sampled, limit, tc.zone, tc.peak, tc.start, tc.end)
			if ok != tc.wantOpen || !got.Equal(tc.want) {
				t.Fatalf("deadline=%s open=%t, want %s/%t", got, ok, tc.want, tc.wantOpen)
			}
		})
	}
}

// P2-4: the grace quote must read one saved deadline per Key instead of
// expanding a 48-hour minute series once per displayed binding.
func TestBeichenGraceSQLDoesNotExpandMinuteSeries(t *testing.T) {
	for name, query := range map[string]string{
		"panel quote": beichensql.PanelQuoteJoinsSQL,
		"dispatch":    beichensql.GraceDispatchSnapshotSQL,
	} {
		if strings.Contains(strings.ToLower(query), "generate_series") {
			t.Fatalf("%s still expands a minute series: %s", name, query)
		}
	}
}
