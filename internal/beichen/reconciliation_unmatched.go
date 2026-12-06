package beichen

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A row without a verified local debit can still have a pending gateway call.
type UnmatchedUpstreamRow struct {
	OccurredAt     time.Time `json:"occurred_at"`
	UpstreamUserID string    `json:"upstream_user_id"`
	RowID          string    `json:"row_id"`
	Model          string    `json:"model"`
	CredentialID   uuid.UUID `json:"credential_id"`
	WebsiteKeyID   int64     `json:"website_key_id"`
	Label          string    `json:"label"`
	RequestID      *string   `json:"request_id"`
	ReceiptID      *string   `json:"receipt_id"`
	LocalStatus    *string   `json:"local_status"`
	LocalSource    *string   `json:"local_source"`
	Category       string    `json:"category,omitempty"`
	ReasonCodes    []string  `json:"reason_codes,omitempty"`
	ActualCost     *string   `json:"actual_cost"`
	TimeOffset     *string   `json:"time_offset_seconds,omitempty"`
	CallTokenParts
	ownerID int64
	rowID   int64
}

type UnmatchedUpstreamPage struct {
	Rows          []UnmatchedUpstreamRow
	Total         int64
	FilteredTotal int64
	NextCursor    *string
	Category      string
	Counts        map[string]int64
	ReasonCounts  map[string]int64
	Breakdown     []UnmatchedUpstreamBreakdown
}

// A breakdown is limited to the explicitly selected category. Its first reason
// partitions the category. The separate reason counts can overlap.
type UnmatchedUpstreamBreakdown struct {
	Day             string    `json:"day"`
	CredentialID    uuid.UUID `json:"credential_id"`
	WebsiteKeyID    int64     `json:"website_key_id"`
	Reason          string    `json:"reason"`
	Rows            int64     `json:"rows"`
	KnownTokens     *string   `json:"known_tokens"`
	KnownActualCost *string   `json:"known_actual_cost"`
	UnknownCostRows int64     `json:"unknown_cost_rows"`
	EarliestOffset  *string   `json:"earliest_offset_seconds,omitempty"`
	LatestOffset    *string   `json:"latest_offset_seconds,omitempty"`
}

const unmatchedUpstreamPageSize = 50

// The tuple is unique per upstream account and remains stable when two rows
// share a timestamp. The cursor is bound to the provider, report boundary and
// date scope so it cannot silently page a different query.
type unmatchedUpstreamCursor struct {
	Provider uuid.UUID  `json:"provider"`
	Scope    string     `json:"scope"`
	Filter   string     `json:"filter"`
	Category string     `json:"category,omitempty"`
	Start    *time.Time `json:"start"`
	End      time.Time  `json:"end"`
	Time     time.Time  `json:"at"`
	Row      int64      `json:"row"`
	Owner    int64      `json:"owner"`
}

func unmatchedUpstreamPosition(raw string, provider uuid.UUID, scope string, start *time.Time, end time.Time,
	filter, category string) (unmatchedUpstreamCursor, error) {
	pos := unmatchedUpstreamCursor{
		Provider: provider, Scope: scope, Filter: filter, Category: category, Start: start, End: end,
		Time: end, Row: math.MaxInt64, Owner: math.MaxInt64,
	}
	if raw == "" {
		return pos, nil
	}
	var decoded unmatchedUpstreamCursor
	if len(raw) <= 512 {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err == nil && json.Unmarshal(data, &decoded) == nil && decoded.Provider == provider &&
			decoded.Scope == scope && decoded.Filter == filter && decoded.Category == category &&
			sameReportStart(decoded.Start, start) && decoded.End.Equal(end) &&
			decoded.Row > 0 && decoded.Owner > 0 && !decoded.Time.After(end) &&
			(start == nil || !decoded.Time.Before(*start)) {
			return decoded, nil
		}
	}
	return unmatchedUpstreamCursor{}, invalid("未关联流水分页位置无效，请重新查询当前账日口径")
}

func sameReportStart(first, second *time.Time) bool {
	return first == nil && second == nil || first != nil && second != nil && first.Equal(*second)
}

func unmatchedDateFilterKey(dates []string) string {
	sum := sha256.Sum256([]byte(strings.Join(dates, "\n")))
	return hex.EncodeToString(sum[:])
}

func encodeUnmatchedUpstreamPosition(pos unmatchedUpstreamCursor) (string, error) {
	data, err := json.Marshal(pos)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func readUnmatchedUpstream(ctx context.Context, tx *sql.Tx, provider uuid.UUID, start *time.Time, end time.Time,
	dates []string, scope, cursor string, categories ...string) (UnmatchedUpstreamPage, error) {
	category := ""
	if len(categories) != 0 {
		category = categories[0]
	}
	pos, err := unmatchedUpstreamPosition(cursor, provider, scope, start, end, unmatchedDateFilterKey(dates), category)
	if err != nil {
		return UnmatchedUpstreamPage{}, err
	}
	page := UnmatchedUpstreamPage{Rows: []UnmatchedUpstreamRow{}, Category: category,
		Counts: map[string]int64{}, ReasonCounts: map[string]int64{}}
	if scope == unmatchedScopeComparable && len(dates) == 0 {
		return page, nil
	}
	var dateFilter any
	if scope == unmatchedScopeComparable {
		dateFilter = dates
	}
	available, err := optionalLedgerRead(ctx, tx, func() error {
		return readClassifiedUnmatched(ctx, tx, &page, pos, dateFilter)
	})
	if err != nil {
		return UnmatchedUpstreamPage{}, err
	}
	if available {
		return finishUnmatchedPage(page, pos)
	}
	if category != "" {
		pos, err = unmatchedUpstreamPosition("", provider, scope, start, end, unmatchedDateFilterKey(dates), "")
		if err != nil {
			return UnmatchedUpstreamPage{}, err
		}
	}
	return readLegacyUnmatchedUpstream(ctx, tx, pos, dateFilter)
}

const classifiedUnmatchedSQL = `
WITH classified AS MATERIALIZED (
 SELECT u.occurred_at,u.upstream_user_id,u.row_id,u.model,u.credential_id,u.upstream_key_id AS website_key_id,
   COALESCE(NULLIF(pc.label,''),u.channel) AS label,u.request_id,r.response_id::text AS receipt_id,
   CASE WHEN verdict.category<>'conflict' THEN claimed_call.beichen_state END AS local_status,
   CASE WHEN verdict.category<>'conflict' AND claimed_call.id IS NOT NULL THEN 'unique_claim'
        WHEN r.response_id IS NOT NULL THEN 'receipt_without_unique_claim' END AS local_source,
   u.input_tokens,u.output_tokens,u.cache_read_tokens,u.cache_write_tokens,
   verdict.category,diagnostic.reasons AS reason_codes,debit.actual,
   CASE WHEN verdict.category='identity_incomplete' AND identity.outside_window AND NOT identity.missing_snapshot THEN
     extract(epoch FROM u.occurred_at-CASE WHEN u.occurred_at<times.earliest THEN times.earliest ELSE times.latest END)
   END AS time_offset
 FROM beichen_upstream_usage_rows u ` + archiveEvidenceSQL + `
 LEFT JOIN provider_credentials pc ON pc.id=u.credential_id AND pc.provider_id=u.provider_id
 WHERE u.provider_id=$1 AND ($2::timestamptz IS NULL OR u.occurred_at >= $2) AND u.occurred_at < $3
   AND (c.id IS NULL OR verdict.category='conflict') AND verdict.category<>'school_probe'
   AND ($4::text[] IS NULL OR (u.occurred_at AT TIME ZONE 'Asia/Shanghai')::date=ANY($4::text[]::date[]))
), page AS (
 SELECT occurred_at, upstream_user_id::text, row_id::text, model, credential_id, website_key_id, label,
   request_id,receipt_id,local_status,local_source,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,
   category,reason_codes,trim_scale(actual)::text AS actual_cost,trim_scale(time_offset)::text AS time_offset_seconds,
   upstream_user_id AS owner_sort, row_id AS row_sort
 FROM classified
 WHERE ($8='' OR category=$8) AND (occurred_at,row_id,upstream_user_id)<($5,$6,$7)
 ORDER BY occurred_at DESC,row_sort DESC,owner_sort DESC LIMIT $9
), category_counts AS (
 SELECT category,count(*) AS n FROM classified GROUP BY category
), reason_counts AS (
 SELECT reason,count(*) AS n FROM classified CROSS JOIN LATERAL unnest(reason_codes) reason GROUP BY reason
), breakdown AS (
 SELECT (occurred_at AT TIME ZONE 'Asia/Shanghai')::date AS day,credential_id,website_key_id,
   COALESCE(reason_codes[1],'unspecified') AS reason,count(*) AS rows,
   sum(CASE WHEN num_nonnulls(input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)>0 THEN
     COALESCE(input_tokens,0)::numeric+COALESCE(output_tokens,0)+COALESCE(cache_read_tokens,0)+COALESCE(cache_write_tokens,0)
     END)::text AS known_tokens,
   trim_scale(sum(actual))::text AS known_actual_cost,count(*)-count(actual) AS unknown_cost_rows,
   trim_scale(min(time_offset))::text AS earliest_offset_seconds,trim_scale(max(time_offset))::text AS latest_offset_seconds
 FROM classified WHERE category=$8
 GROUP BY day,credential_id,website_key_id,reason
)
SELECT COALESCE(sum(n),0)::bigint,COALESCE(sum(n) FILTER (WHERE $8='' OR category=$8),0)::bigint,
 COALESCE(jsonb_object_agg(category,n),'{}'::jsonb),
 (SELECT COALESCE(jsonb_object_agg(reason,n),'{}'::jsonb) FROM reason_counts),
 (SELECT COALESCE(jsonb_agg(to_jsonb(breakdown) ORDER BY day DESC,credential_id,website_key_id,reason),'[]'::jsonb) FROM breakdown),
 (SELECT COALESCE(jsonb_agg(to_jsonb(page)-'owner_sort'-'row_sort' ORDER BY occurred_at DESC,row_sort DESC,owner_sort DESC),'[]'::jsonb) FROM page)
FROM category_counts`

func readClassifiedUnmatched(ctx context.Context, tx *sql.Tx, page *UnmatchedUpstreamPage, pos unmatchedUpstreamCursor, dateFilter any) error {
	var counts, reasons, breakdown, rows []byte
	err := tx.QueryRowContext(ctx, classifiedUnmatchedSQL, pos.Provider, pos.Start, pos.End,
		dateFilter, pos.Time, pos.Row, pos.Owner, pos.Category, unmatchedUpstreamPageSize+1).
		Scan(&page.Total, &page.FilteredTotal, &counts, &reasons, &breakdown, &rows)
	if err != nil {
		return err
	}
	for _, field := range []struct {
		raw    []byte
		target any
	}{{counts, &page.Counts}, {reasons, &page.ReasonCounts}, {breakdown, &page.Breakdown}, {rows, &page.Rows}} {
		if err := json.Unmarshal(field.raw, field.target); err != nil {
			return err
		}
	}
	for i := range page.Rows {
		row := &page.Rows[i]
		row.OccurredAt = row.OccurredAt.In(beijing)
		row.rowID, err = strconv.ParseInt(row.RowID, 10, 64)
		if err != nil {
			return err
		}
		row.ownerID, err = strconv.ParseInt(row.UpstreamUserID, 10, 64)
		if err != nil {
			return err
		}
	}
	return nil
}

func readLegacyUnmatchedUpstream(ctx context.Context, tx *sql.Tx, pos unmatchedUpstreamCursor, dateFilter any) (UnmatchedUpstreamPage, error) {
	page := UnmatchedUpstreamPage{Rows: []UnmatchedUpstreamRow{}}
	if err := tx.QueryRowContext(ctx, `
SELECT count(*)`+archivedMatchesSQL+`
 WHERE u.provider_id=$1 AND ($2::timestamptz IS NULL OR u.occurred_at >= $2)
   AND u.occurred_at < $3 AND c.id IS NULL
   AND ($4::text[] IS NULL OR (u.occurred_at AT TIME ZONE 'Asia/Shanghai')::date = ANY($4::text[]::date[]))`,
		pos.Provider, pos.Start, pos.End, dateFilter).Scan(&page.Total); err != nil {
		return UnmatchedUpstreamPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT u.occurred_at,u.upstream_user_id,u.row_id,u.model,u.credential_id,u.upstream_key_id,
       COALESCE(NULLIF(pc.label,''),u.channel),u.request_id,r.response_id::text,
       claimed_call.beichen_state,
       CASE WHEN claimed_call.id IS NOT NULL THEN 'unique_claim'
            WHEN r.response_id IS NOT NULL THEN 'receipt_without_unique_claim' END,
       u.input_tokens,u.output_tokens,u.cache_read_tokens,u.cache_write_tokens,
       trim_scale(`+archivedDebitSQL+`)::text`+archivedMatchesSQL+`
 LEFT JOIN provider_credentials pc ON pc.id=u.credential_id AND pc.provider_id=u.provider_id
 WHERE u.provider_id=$1 AND ($2::timestamptz IS NULL OR u.occurred_at >= $2)
   AND u.occurred_at < $3 AND c.id IS NULL
   AND ($4::text[] IS NULL OR (u.occurred_at AT TIME ZONE 'Asia/Shanghai')::date = ANY($4::text[]::date[]))
   AND (u.occurred_at,u.row_id,u.upstream_user_id) < ($5,$6,$7)
 ORDER BY u.occurred_at DESC,u.row_id DESC,u.upstream_user_id DESC LIMIT $8`,
		pos.Provider, pos.Start, pos.End, dateFilter, pos.Time, pos.Row, pos.Owner, unmatchedUpstreamPageSize+1)
	if err != nil {
		return UnmatchedUpstreamPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var row UnmatchedUpstreamRow
		if err := rows.Scan(&row.OccurredAt, &row.ownerID, &row.rowID, &row.Model, &row.CredentialID, &row.WebsiteKeyID,
			&row.Label, &row.RequestID, &row.ReceiptID, &row.LocalStatus, &row.LocalSource, &row.Input, &row.Output, &row.CacheRead, &row.CacheWrite,
			&row.ActualCost); err != nil {
			return UnmatchedUpstreamPage{}, err
		}
		row.OccurredAt = row.OccurredAt.In(beijing)
		row.UpstreamUserID = strconv.FormatInt(row.ownerID, 10)
		row.RowID = strconv.FormatInt(row.rowID, 10)
		page.Rows = append(page.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return UnmatchedUpstreamPage{}, err
	}
	page.FilteredTotal = page.Total
	return finishUnmatchedPage(page, pos)
}

func finishUnmatchedPage(page UnmatchedUpstreamPage, pos unmatchedUpstreamCursor) (UnmatchedUpstreamPage, error) {
	if len(page.Rows) > unmatchedUpstreamPageSize {
		last := page.Rows[unmatchedUpstreamPageSize-1]
		pos.Time, pos.Row, pos.Owner = last.OccurredAt.UTC(), last.rowID, last.ownerID
		next, err := encodeUnmatchedUpstreamPosition(pos)
		if err != nil {
			return UnmatchedUpstreamPage{}, err
		}
		page.NextCursor = &next
		page.Rows = page.Rows[:unmatchedUpstreamPageSize]
	}
	return page, nil
}
