package usage

import (
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

// StudentRecentCursor pins the first page's Beijing range while keeping the
// original created_at/id cursor fields understood by older clients.
type StudentRecentCursor struct {
	Cursor
	Range      string     `json:"range,omitempty"`
	RangeStart *time.Time `json:"range_start,omitempty"`
	RangeEnd   *time.Time `json:"range_end,omitempty"`
}

type StudentRecentCallsPage struct {
	Items      []StudentRecentCall `json:"items"`
	NextCursor *string             `json:"next_cursor"`
	Range      string              `json:"range"`
	RangeStart *time.Time          `json:"range_start"`
	RangeEnd   *time.Time          `json:"range_end"`
}

func StudentRecentBounds(value string, now time.Time) (*time.Time, *time.Time, error) {
	start, err := StudentRecentStart(value, now)
	if err != nil || start == nil {
		return start, nil, err
	}
	localStart := start.In(shanghai)
	var localEnd time.Time
	switch value {
	case "today":
		localEnd = localStart.AddDate(0, 0, 1)
	case "month":
		localEnd = localStart.AddDate(0, 1, 0)
	default:
		return nil, nil, domain.NewError(domain.CodeValidation, "range must be today, month or all")
	}
	end := localEnd.UTC()
	return start, &end, nil
}

func EncodeStudentRecentCursor(cursor StudentRecentCursor) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func DecodeStudentRecentCursor(raw string) (*StudentRecentCursor, error) {
	if raw == "" {
		return nil, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
	}
	var cursor StudentRecentCursor
	if json.Unmarshal(data, &cursor) != nil || cursor.ID == uuid.Nil || cursor.CreatedAt.IsZero() {
		return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
	}
	if cursor.Range == "" {
		return &cursor, nil // Cursor created before range anchors were added.
	}
	switch cursor.Range {
	case "all":
		if cursor.RangeStart != nil || cursor.RangeEnd != nil {
			return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
		}
	case "today", "month":
		if cursor.RangeStart == nil || cursor.RangeEnd == nil || !cursor.RangeEnd.After(*cursor.RangeStart) {
			return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
		}
	default:
		return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
	}
	return &cursor, nil
}
