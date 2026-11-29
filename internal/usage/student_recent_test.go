package usage

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
)

func TestStudentRecentCallsOnlyReadsOwnCallsAndPaginates(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	student := uuid.New()
	start := time.Date(2026, 11, 21, 0, 0, 0, 0, shanghai).UTC()
	now := start.Add(3 * time.Hour)
	rows := sqlmock.NewRows([]string{
		"id", "request_id", "model_id", "model_name", "project_name",
		"prompt_tokens", "completion_tokens", "cache_hit_tokens", "cache_write_tokens",
		"credits", "billing_state", "status", "created_at",
		"net_input", "output", "cache_read", "cache_write", "known_total",
	}).
		AddRow(uuid.New(), "req-3", "gpt-5", "GPT-5", "项目一", 120, 30, int64(80), int64(10), "1.250", "charged", "succeeded", now,
			"30", "30", "80", "10", "150").
		AddRow(uuid.New(), "req-2", "claude", "Claude", "项目一", nil, nil, nil, nil, nil, "pending_review", "pending_review", now.Add(-time.Minute),
			nil, nil, nil, nil, "140").
		AddRow(uuid.New(), "req-1", "gpt-5", "GPT-5", "项目一", 10, 2, int64(0), int64(0), nil, "charged", "upstream_failed", now.Add(-2*time.Minute),
			nil, "2", "0", "0", "2").
		AddRow(uuid.New(), "req-0", "gpt-5", "GPT-5", "项目一", nil, nil, nil, nil, nil, "failed", "upstream_failed", now.Add(-3*time.Minute),
			nil, nil, nil, nil, nil)

	mock.ExpectQuery(regexp.QuoteMeta(studentUsageCallCreditsSQL)+`,`+regexp.QuoteMeta(callDisplayBillingSQL)+`,`+regexp.QuoteMeta(callDisplayOutcomeSQL)).
		WithArgs(student, start, 4).
		WillReturnRows(rows)

	page, err := NewStore(database).StudentRecentCalls(context.Background(), student, &start, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 || page.NextCursor == nil || page.Items[0].RequestID != "req-3" || page.Items[1].Status != "pending_review" {
		t.Fatalf("unexpected page: %#v", page)
	}
	if page.Items[0].InputTokens == nil || *page.Items[0].InputTokens != 120 || page.Items[0].CacheWriteTokens == nil || *page.Items[0].CacheWriteTokens != 10 {
		t.Fatalf("token fields were not preserved: %#v", page.Items[0])
	}
	if page.Items[0].Tokens.Input == nil || *page.Items[0].Tokens.Input != "30" || page.Items[0].Tokens.CacheRead == nil ||
		*page.Items[0].Tokens.CacheRead != "80" || page.Items[0].Tokens.Total == nil || *page.Items[0].Tokens.Total != "150" {
		t.Fatalf("net token evidence was not exposed separately from raw prompt tokens: %#v", page.Items[0].Tokens)
	}
	if page.Items[1].InputTokens != nil {
		t.Fatalf("null tokens should stay null: %#v", page.Items[1])
	}
	if page.Items[1].Credits != nil || page.Items[1].Tokens.Total == nil || *page.Items[1].Tokens.Total != "140" {
		t.Fatalf("pending call must not show a debit and known total should remain visible: %#v", page.Items[1])
	}
	if page.Items[2].Status != "upstream_failed" || page.Items[2].Credits != nil || page.Items[2].Tokens.Total == nil || *page.Items[2].Tokens.Total != "2" {
		t.Fatalf("failed call must not show consumed credits: %#v", page.Items[2])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStudentRecentStartUsesShanghaiBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 21, 16, 30, 0, 0, time.UTC)
	today, err := StudentRecentStart("today", now)
	if err != nil || today == nil || today.Format(time.RFC3339) != "2026-11-21T16:00:00Z" {
		t.Fatalf("today start = %v, %v", today, err)
	}
	month, err := StudentRecentStart("month", now)
	if err != nil || month == nil || month.Format(time.RFC3339) != "2026-10-31T16:00:00Z" {
		t.Fatalf("month start = %v, %v", month, err)
	}
	all, err := StudentRecentStart("all", now)
	if err != nil || all != nil {
		t.Fatalf("all start = %v, %v", all, err)
	}
	if _, err := StudentRecentStart("week", now); err == nil {
		t.Fatal("invalid range must fail")
	}
	todayStart, todayEnd, err := StudentRecentBounds("today", now)
	if err != nil || todayStart == nil || todayEnd == nil ||
		todayStart.Format(time.RFC3339) != "2026-11-21T16:00:00Z" || todayEnd.Format(time.RFC3339) != "2026-11-22T16:00:00Z" {
		t.Fatalf("today bounds = %v, %v, %v", todayStart, todayEnd, err)
	}
	monthStart, monthEnd, err := StudentRecentBounds("month", now)
	if err != nil || monthStart == nil || monthEnd == nil ||
		monthStart.Format(time.RFC3339) != "2026-10-31T16:00:00Z" || monthEnd.Format(time.RFC3339) != "2026-11-30T16:00:00Z" {
		t.Fatalf("month bounds = %v, %v, %v", monthStart, monthEnd, err)
	}
}

func TestStudentRecentPagesKeepTheOriginalWindowInTheCursor(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	student := uuid.New()
	start := time.Date(2026, 11, 20, 16, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 21, 16, 0, 0, 0, time.UTC)
	newer := end.Add(-time.Hour)
	older := start.Add(time.Hour)
	rows := func(callID uuid.UUID, requestID string, created time.Time) *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"id", "request_id", "model_id", "model_name", "project_name", "prompt_tokens", "completion_tokens",
			"cache_hit_tokens", "cache_write_tokens", "credits", "billing_state", "status", "created_at",
			"net_input", "evidence_output", "cache_read", "evidence_write", "known_total",
		}).AddRow(callID, requestID, "gpt-5", "GPT-5", "项目一", 100, 20, int64(30), int64(5), "0", "charged", "succeeded", created,
			"65", "20", "30", "5", "120")
	}
	firstID, olderID := uuid.New(), uuid.New()
	mock.ExpectQuery(regexp.QuoteMeta(studentUsageCallCreditsSQL)+`,`+regexp.QuoteMeta(callDisplayBillingSQL)+`,`+regexp.QuoteMeta(callDisplayOutcomeSQL)).
		WithArgs(student, start, end, 2).
		WillReturnRows(rows(firstID, "newer", newer).AddRow(olderID, "older", "gpt-5", "GPT-5", "项目一", 100, 20,
			int64(30), int64(5), "0", "charged", "succeeded", older, "65", "20", "30", "5", "120"))
	store := NewStore(database)
	first, err := store.StudentRecentCallsWindow(context.Background(), student, "today", &start, &end, nil, 1)
	if err != nil || len(first.Items) != 1 || first.NextCursor == nil {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	cursor, err := DecodeStudentRecentCursor(*first.NextCursor)
	if err != nil || cursor == nil || cursor.Range != "today" || cursor.RangeStart == nil || cursor.RangeEnd == nil ||
		!cursor.RangeStart.Equal(start) || !cursor.RangeEnd.Equal(end) {
		t.Fatalf("next cursor lost first-page bounds: %+v, %v", cursor, err)
	}
	mock.ExpectQuery(regexp.QuoteMeta(studentUsageCallCreditsSQL)+`,`+regexp.QuoteMeta(callDisplayBillingSQL)+`,`+regexp.QuoteMeta(callDisplayOutcomeSQL)).
		WithArgs(student, start, end, cursor.CreatedAt, cursor.ID, 2).
		WillReturnRows(rows(olderID, "older", older))
	second, err := store.StudentRecentCallsWindow(context.Background(), student, cursor.Range,
		cursor.RangeStart, cursor.RangeEnd, cursor, 1)
	if err != nil || len(second.Items) != 1 || second.Items[0].RequestID != "older" ||
		second.RangeStart == nil || !second.RangeStart.Equal(start) || second.RangeEnd == nil || !second.RangeEnd.Equal(end) {
		t.Fatalf("second page moved to a new window: %+v, %v", second, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
