package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

// Account discovery and the independent upstream ledger have their own time
// budget. A slow website cannot delay serving requests or matching local calls.
func (s *Service) runUpstreamUsage(ctx context.Context) {
	draining := lifecycle.Draining(ctx)
	for ctx.Err() == nil && draining.Err() == nil {
		discovery, cancel := context.WithTimeout(ctx, receiptSweepTimeout)
		err := s.discoverChannels(discovery)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("北辰渠道身份待确认")
		}
		if draining.Err() != nil || ctx.Err() != nil {
			return
		}
		keySync, cancel := context.WithTimeout(ctx, receiptSweepTimeout)
		err = s.syncWebsiteKeyInventories(keySync)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("北辰官网 Key 清单同步未完成")
		}
		if draining.Err() != nil || ctx.Err() != nil {
			return
		}
		sweep, cancel := context.WithTimeout(ctx, receiptSweepTimeout)
		err = s.archiveUsage(sweep)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("北辰独立账单未采集完整，稍后续传")
		}
		if !waitReceiptInterval(ctx, receiptInterval) {
			return
		}
	}
}

type usageCheckpoint struct {
	credential           uuid.UUID
	channel              string
	key, owner, previous int64
	generation           int64
	revision             time.Time
	page                 int
	restart              bool
	lease                uuid.UUID
}

func (s *Service) archiveUsage(ctx context.Context) error {
	// New or rotated mappings start at page one. Refreshing a web session does
	// not rotate a database revision. A daily complete pass also catches repairs
	// or late insertions behind a previously acknowledged page boundary.
	rows, err := s.db.QueryContext(ctx, archiveJobsSQL)
	if err != nil {
		return err
	}
	var jobs []usageCheckpoint
	for rows.Next() {
		var j usageCheckpoint
		if err := rows.Scan(&j.credential, &j.channel, &j.key, &j.owner, &j.revision, &j.page, &j.previous, &j.generation, &j.restart); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, j)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var failed error
	for _, j := range jobs {
		if ctx.Err() != nil {
			break
		}
		jobCtx, cancel := context.WithTimeout(ctx, receiptKeyTimeout)
		err := s.archiveChannelUsage(jobCtx, j)
		cancel()
		if err != nil {
			failed = err
		}
	}
	return failed
}

// Healthy channels come first; a channel that failed within the last two
// minutes waits behind them. Never-scanned channels still start at the front.
const archiveJobsSQL = `SELECT b.credential_id,j.channel,b.upstream_key_id,
 COALESCE(j.upstream_user_id,cp.upstream_user_id,0),b.updated_at,
 COALESCE(cp.page,1),COALESCE(cp.previous_last_id,0),COALESCE(cp.generation,0),
 COALESCE(cp.caught_up AND cp.scan_started_at < clock_timestamp()-interval '1 day',false)
FROM beichen_receipt_active_bindings b JOIN beichen_provision_channels j ON j.credential_id=b.credential_id
LEFT JOIN beichen_usage_checkpoints cp ON cp.credential_id=b.credential_id AND cp.revision=b.updated_at AND cp.upstream_key_id=b.upstream_key_id
WHERE (cp.retry_at IS NULL OR cp.retry_at<=clock_timestamp())
  AND (cp.lease_until IS NULL OR cp.lease_until<=clock_timestamp())
ORDER BY (cp.failed_at IS NOT NULL AND cp.failed_at > clock_timestamp()-interval '2 minutes'),
 cp.last_success NULLS FIRST,b.credential_id`

func (s *Service) archiveChannelUsage(ctx context.Context, j usageCheckpoint) (err error) {
	_, err = s.db.ExecContext(ctx, `INSERT INTO beichen_usage_checkpoints(credential_id,upstream_key_id,revision)
SELECT credential_id,upstream_key_id,updated_at FROM beichen_receipt_active_bindings WHERE credential_id=$1 AND updated_at=$2
ON CONFLICT(credential_id,upstream_key_id,revision) DO NOTHING`, j.credential, j.revision)
	if err != nil {
		return err
	}
	j.lease = uuid.New()
	var claimed uuid.UUID
	err = s.db.QueryRowContext(ctx, `
UPDATE beichen_usage_checkpoints cp
SET lease_id=$7,lease_until=clock_timestamp()+interval '45 seconds'
WHERE cp.credential_id=$1 AND cp.revision=$2 AND cp.upstream_key_id=$3
  AND cp.page=$4 AND cp.previous_last_id=$5 AND cp.generation=$6
  AND (cp.retry_at IS NULL OR cp.retry_at<=clock_timestamp())
  AND (cp.lease_until IS NULL OR cp.lease_until<=clock_timestamp())
  AND EXISTS (SELECT 1 FROM beichen_receipt_active_bindings b
    WHERE b.credential_id=cp.credential_id AND b.upstream_key_id=cp.upstream_key_id AND b.updated_at=cp.revision)
RETURNING cp.credential_id`, j.credential, j.revision, j.key, j.page, j.previous, j.generation, j.lease).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() {
		status, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		failed := err != nil && !errors.Is(err, context.Canceled)
		var retryAt *time.Time
		if at := catalog.BeichenRetryAt(err); !at.IsZero() {
			retryAt = &at
		}
		_, finishErr := s.db.ExecContext(status, `
UPDATE beichen_usage_checkpoints SET lease_id=NULL,lease_until=NULL,
 last_error=CASE WHEN $4 THEN '北辰账单读取未完成' ELSE last_error END,
 failed_at=CASE WHEN $4 THEN clock_timestamp() WHEN $5 THEN NULL ELSE failed_at END,
 retry_at=CASE WHEN $4 THEN GREATEST(clock_timestamp()+interval '1 minute',$6::timestamptz) WHEN $5 THEN NULL ELSE retry_at END
WHERE credential_id=$1 AND revision=$2 AND lease_id=$3 AND upstream_key_id=$7`,
			j.credential, j.revision, j.lease, failed, err == nil, retryAt, j.key)
		err = errors.Join(err, finishErr)
	}()
	var session websiteSessionVersion
	readCtx := context.WithValue(ctx, websiteSessionVersionKey{}, &session)
	binding, err := s.panelUsageAccess(readCtx, j.credential)
	if err != nil {
		return err
	}
	if binding.auth.bearer == "" || binding.key != j.key || !binding.revision.Equal(j.revision) {
		return nil
	}
	query := url.Values{"api_key_id": {strconv.FormatInt(binding.key, 10)}, "start_date": {"1970-01-01"},
		"end_date": {s.now().In(beijing).Format(dayLayout)}, "timezone": {"Asia/Shanghai"},
		"page_size": {strconv.Itoa(receiptPageSize)}, "sort_by": {"id"}, "sort_order": {"asc"}}
	fetchPage := func(page int) (receiptPage, error) {
		return readPanelUsage(readCtx, s, &binding, func(token string) (receiptPage, error) {
			data, err := fetchReceiptPage(readCtx, s.client, token, query, page)
			return data, s.webReadError(token, err)
		})
	}
	if !j.restart && j.page > 1 {
		prior, err := fetchPage(j.page - 1)
		if err != nil && !errors.Is(err, errReceiptPagination) {
			return err
		}
		last := prior.PageRows
		j.restart = err != nil || len(last) != receiptPageSize || last[len(last)-1].Row.ID != j.previous
	}
	if j.restart {
		// CAS also protects a second backend which made progress during the fetch.
		res, err := s.db.ExecContext(ctx, `UPDATE beichen_usage_checkpoints SET page=1,previous_last_id=0,
 caught_up=false,generation=generation+1,scan_started_at=clock_timestamp()
 WHERE credential_id=$1 AND revision=$2 AND generation=$3 AND lease_id=$4 AND lease_until>clock_timestamp() AND upstream_key_id=$5`,
			j.credential, j.revision, j.generation, j.lease, j.key)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		j.page, j.previous = 1, 0
		j.generation++
	}
	for i := 0; i < receiptMaxPages; i++ {
		if i > 0 && !waitReceiptInterval(ctx, receiptPageInterval) {
			return ctx.Err()
		}
		data, err := fetchPage(j.page)
		if err != nil {
			return err
		}
		rows := data.PageRows
		last := j.previous
		for _, pageRow := range rows {
			r := pageRow.Row
			if j.owner == 0 {
				j.owner = r.UserID
			}
			if r.ID <= last || r.KeyID != j.key || r.UserID <= 0 || r.UserID != j.owner || r.CreatedAt.IsZero() || !validModel(r.Model) {
				return errReceiptPagination
			}
			last = r.ID
		}
		tail := j.page == data.Data.Pages
		// Keep re-reading a partial final page so rows appended on the next poll
		// are never skipped. When the final page is full it is also a safe anchor.
		nextPage, nextBoundary := j.page+1, last
		if tail {
			nextPage, nextBoundary = j.page, j.previous
		}
		saved, err := s.saveUsagePage(ctx, j, binding.provider, session, data, nextPage, nextBoundary, tail)
		if err != nil || !saved || tail {
			return err
		}
		j.page, j.previous = nextPage, nextBoundary
		j.generation++
	}
	return nil
}

func (s *Service) saveUsagePage(ctx context.Context, j usageCheckpoint, provider uuid.UUID, session websiteSessionVersion,
	data receiptPage, next int, boundary int64, tail bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The credential lock is shared with all panel writes. Never archive a
	// response fetched under an obsolete account, disabled key, or stale cursor.
	var id uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT c.id FROM beichen_usage_checkpoints cp JOIN provider_credentials c ON c.id=cp.credential_id
 JOIN providers p ON p.id=c.provider_id JOIN beichen_panel_access a ON a.credential_id=c.id
 WHERE c.id=$1 AND cp.revision=$2 AND cp.page=$3 AND cp.previous_last_id=$4 AND cp.upstream_key_id=$5
 AND (cp.upstream_user_id IS NULL OR cp.upstream_user_id=$6) AND a.upstream_key_id=$5 AND a.updated_at=$2 AND c.updated_at=$2
 AND cp.generation=$7 AND cp.lease_id=$8 AND cp.lease_until>clock_timestamp()
 AND c.status='active' AND p.status='active' AND `+beichenProvider+` FOR SHARE OF p,c,a FOR UPDATE OF cp`, j.credential, j.revision, j.page, j.previous, j.key, j.owner, j.generation, j.lease).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	current, unlock, err := s.lockWebsiteSessionVersion(ctx, tx, provider, session)
	if unlock != nil {
		defer unlock()
	}
	if err != nil || !current {
		return false, err
	}
	items := data.Data.Items
	if len(items) > 0 {
		type archivedRow struct {
			receiptRow
			Details receiptCostDetails `json:"cost_details"`
		}
		batch := make([]archivedRow, 0, len(items))
		for _, row := range items {
			if len(row.RequestID) > 1024 || strings.IndexByte(row.RequestID, 0) >= 0 {
				return false, errReceiptPagination
			}
			if len(row.ActualCost) > 0 && string(row.ActualCost) != "null" {
				// Archive the upstream numeric value exactly, including adjustments.
				// School settlement has its own stricter eligibility/precision checks.
				first := row.ActualCost[0]
				if first != '-' && (first < '0' || first > '9') {
					return false, errReceiptPagination
				}
			}
			batch = append(batch, archivedRow{row, row.receiptCostDetails})
		}
		raw, err := json.Marshal(batch)
		if err != nil {
			return false, err
		}
		// A stable source row may be corrected by the website. Identity fields
		// must still agree. Update only the independent financial evidence.
		res, err := tx.ExecContext(ctx, `INSERT INTO beichen_upstream_usage_rows AS u
 (upstream_user_id,row_id,upstream_key_id,provider_id,credential_id,channel,request_id,model,occurred_at,actual_cost,
  currency,billing_type,cost_details,subscription_id,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
SELECT r.user_id,r.id,r.api_key_id,(SELECT provider_id FROM provider_credentials WHERE id=$1),$1,$2,nullif(r.request_id,''),r.model,r.created_at,r.actual_cost,
 nullif(r.currency,''),r.billing_type,r.cost_details,r.subscription_id,r.input_tokens,r.output_tokens,r.cache_read_tokens,r.cache_creation_tokens
FROM jsonb_to_recordset($3::jsonb) AS r(user_id bigint,id bigint,api_key_id bigint,request_id text,model text,
 created_at timestamptz,actual_cost numeric,currency text,billing_type int,cost_details jsonb,subscription_id bigint,
 input_tokens bigint,output_tokens bigint,cache_read_tokens bigint,cache_creation_tokens bigint)
ON CONFLICT(upstream_user_id,row_id) DO UPDATE SET
 actual_cost=excluded.actual_cost,currency=excluded.currency,billing_type=excluded.billing_type,cost_details=excluded.cost_details,subscription_id=excluded.subscription_id,
 input_tokens=excluded.input_tokens,output_tokens=excluded.output_tokens,cache_read_tokens=excluded.cache_read_tokens,cache_write_tokens=excluded.cache_write_tokens
WHERE u.provider_id=excluded.provider_id AND u.upstream_key_id=excluded.upstream_key_id AND u.request_id IS NOT DISTINCT FROM excluded.request_id
 AND u.model=excluded.model AND u.occurred_at=excluded.occurred_at AND u.channel=excluded.channel`, j.credential, j.channel, string(raw))
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		if n != int64(len(items)) {
			return false, errors.New("北辰历史流水归属冲突")
		}
		if err := backfillReceiptAccounts(ctx, tx); err != nil {
			return false, err
		}
	}
	if err := recordPageRows(ctx, tx, j.credential, pageStageArchive, j.page, data); err != nil {
		return false, err
	}
	rejected, rejectionReasons, err := unresolvedPageRejections(ctx, tx, j.credential, pageStageArchive)
	if err != nil {
		return false, err
	}
	rejectionError := ""
	caughtUp := tail
	if rejected > 0 {
		rejectionError = "archive_rejected_rows:" + rejectionReasons
		caughtUp = false
		if tail {
			next, boundary = 1, 0
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE beichen_usage_checkpoints SET page=$2,previous_last_id=$3,upstream_user_id=nullif($4,0),
	 last_success=clock_timestamp(),last_error=NULLIF($8,''),caught_up=$5,generation=generation+1,
	 confirmed_through=CASE WHEN $5 THEN statement_timestamp() ELSE confirmed_through END
WHERE credential_id=$1 AND upstream_key_id=$6 AND revision=$7`,
		j.credential, next, boundary, j.owner, caughtUp, j.key, j.revision, rejectionError)
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

type receiptAccountExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// A receipt sweep may reach the website page before this archive worker. The
// receipt then has no account yet, while the row number alone is not globally
// unique. Only a unique archive identity is persisted. Multiple candidates
// remain unbound and carry an explicit review marker.
func backfillReceiptAccounts(ctx context.Context, db receiptAccountExecer) error {
	_, err := db.ExecContext(ctx, `
WITH candidates AS (
  SELECT receipt.row_id,receipt.credential_id,min(archive.upstream_user_id) AS account,
    count(*) AS matches
  FROM beichen_call_receipts receipt
  JOIN beichen_upstream_usage_rows archive ON archive.row_id=receipt.row_id
    AND archive.credential_id=receipt.credential_id AND archive.upstream_key_id=receipt.api_key_id
    AND archive.occurred_at=receipt.occurred_at AND lower(archive.model)=lower(receipt.model)
    AND archive.request_id='client:'||receipt.response_id::text
  WHERE receipt.upstream_user_id IS NULL
  GROUP BY receipt.row_id,receipt.credential_id
)
UPDATE beichen_call_receipts receipt
SET upstream_user_id=CASE WHEN candidate.matches=1 THEN candidate.account END,
  upstream_user_ambiguous=candidate.matches>1
FROM candidates candidate
WHERE receipt.row_id=candidate.row_id AND receipt.credential_id=candidate.credential_id`)
	return err
}
