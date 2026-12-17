package beichen

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

const (
	sweepInterval        = time.Minute
	sweepTimeout         = time.Minute
	jobTimeout           = catalog.BeichenScanTimeout
	leaseSeconds         = catalog.BeichenScanLeaseSeconds
	billingAlertFailures = 3
)

type syncJob struct {
	provider       uuid.UUID
	credential     uuid.UUID
	kind           string
	target         KeyUsageTarget
	websiteCatalog bool
}

func (j syncJob) leaseKind() string {
	if j.kind == "catalog" {
		return "billing"
	}
	return j.kind
}

type credentialRecord struct {
	ciphertext []byte
	updatedAt  time.Time
}

type fetchResult struct {
	save                 func(context.Context, *sql.Tx) error
	billing              *billingCatalogWrite
	err                  error
	partialErr           error
	accountRate          *billingAccountRateObservation
	catalog              *keyCatalogScan
	usagePages           keyUsageScanTrace
	billingMissingFields []string
	session              websiteSessionVersion
}

type keyCatalogScan struct {
	snapshot catalog.BeichenModelSnapshot
	at       time.Time
	err      error
}

var errBillingKeyBindingChanged = errors.New("同步期间北辰官网 Key 或分组已变化")

func (s *Service) Run(ctx context.Context) {
	if s.db == nil || s.crypto == nil {
		return
	}
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	draining := lifecycle.Draining(ctx)
	for ctx.Err() == nil && draining.Err() == nil {
		sweep, cancel := context.WithTimeout(ctx, sweepTimeout)
		if err := s.syncWithWebsite(sweep, nil); err != nil && ctx.Err() == nil {
			slog.Warn("北辰后台同步未完成", "code", domain.ErrorCode(err))
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-draining.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sync executes a single bounded pass; running jobs are never started twice.
func (s *Service) Sync(ctx context.Context, providerID uuid.UUID) error {
	if providerID == uuid.Nil {
		return invalid("需要供应商 ID")
	}
	if s.db == nil || s.crypto == nil {
		return unavailable("北辰同步未配置", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	if err := checkProvider(ctx, s.db, providerID); err != nil {
		return err
	}
	return s.syncWithWebsite(ctx, &providerID)
}

func (s *Service) syncWithWebsite(ctx context.Context, provider *uuid.UUID) error {
	website := make(chan error, 1)
	go func() { website <- s.syncWebsiteDirectories(ctx, provider) }()
	// Inventory can invalidate a stale group, multiplier and billing lease.
	// Finish it before collecting fresh per-Key evidence, even on recovery.
	var inventoryErr error
	if provider != nil {
		inventoryErr = s.syncKeyInventory(ctx, *provider)
	}
	return errors.Join(s.syncJobs(ctx, provider), inventoryErr, <-website)
}

func (s *Service) syncKeyInventory(ctx context.Context, provider uuid.UUID) error {
	// Leave both per-Key batches their own timeout within the manual sweep.
	inventory, cancel := context.WithTimeout(ctx, sweepTimeout-2*jobTimeout)
	defer cancel()
	report, err := s.RefreshWebsiteKeys(inventory, provider)
	if err != nil || report.Status != "current" {
		return unavailable("北辰官网 Key 清单未完整刷新，请查看清单状态", err)
	}
	return nil
}

// SyncCredential pulls this Key's catalog, pricing, multiplier and recent
// usage using the same leases as the scheduled jobs.
func (s *Service) SyncCredential(ctx context.Context, providerID, credentialID uuid.UUID) error {
	if providerID == uuid.Nil || credentialID == uuid.Nil {
		return invalid("需要有效的供应商和渠道 ID")
	}
	if s.db == nil || s.crypto == nil {
		return unavailable("北辰同步未配置", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	if err := checkActiveSyncCredential(ctx, s.db, providerID, credentialID); err != nil {
		return err
	}
	discovery, finish := context.WithTimeout(ctx, receiptKeyTimeout)
	discoveryErr := s.discoverChannelKeys(discovery, &credentialID)
	finish()
	inventoryErr := s.syncKeyInventory(ctx, providerID)
	if err := s.executeSyncJobs(ctx, []syncJob{
		{provider: providerID, credential: credentialID, kind: "key_usage"},
		{provider: providerID, credential: credentialID, kind: "billing"},
	}, true); err != nil {
		return err
	}
	if err := errors.Join(discoveryErr, inventoryErr); err != nil {
		return unavailable("渠道已同步，但北辰官网的 Key 身份或清单待确认", err)
	}
	return nil
}

func (s *Service) syncJobs(ctx context.Context, providerID *uuid.UUID) error {
	jobs, err := s.listJobs(ctx, providerID)
	if err != nil {
		return unavailable("读取北辰同步任务失败", err)
	}
	if providerID != nil && len(jobs) == 0 {
		return invalid("北辰供应商和凭据须为已启用状态")
	}
	return s.executeSyncJobs(ctx, jobs, providerID != nil)
}

func (s *Service) executeSyncJobs(ctx context.Context, jobs []syncJob, manual bool) error {
	failed, busy := 0, 0
	for len(jobs) > 0 {
		if ctx.Err() != nil {
			return unavailable("北辰同步达到时限，已保存完成的任务", ctx.Err())
		}
		batchSize := min(4, len(jobs))
		batch := make([]syncJob, 0, batchSize)
		remaining := make([]syncJob, 0, len(jobs))
		credentials := make(map[uuid.UUID]struct{}, batchSize)
		for _, job := range jobs {
			if len(batch) < batchSize {
				if _, exists := credentials[job.credential]; !exists {
					batch = append(batch, job)
					credentials[job.credential] = struct{}{}
					continue
				}
			}
			remaining = append(remaining, job)
		}
		type outcome struct {
			running bool
			err     error
		}
		results := make(chan outcome, len(batch))
		for _, job := range batch {
			go func() {
				running, err := s.runJob(ctx, job, manual)
				results <- outcome{running, err}
			}()
		}
		for range batch {
			result := <-results
			if result.err != nil {
				failed++
			} else if result.running {
				busy++
			}
		}
		jobs = remaining
	}
	if failed > 0 {
		return unavailable(fmt.Sprintf("有 %d 项北辰同步未完成，请查看数据状态", failed), nil)
	}
	if manual && busy > 0 {
		return domain.NewError(domain.CodeInvalidTransition, "已有北辰同步任务运行中")
	}
	return nil
}

func (s *Service) listJobs(ctx context.Context, providerID *uuid.UUID) ([]syncJob, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.id, c.id, job.kind
FROM providers p JOIN provider_credentials c ON c.provider_id = p.id
CROSS JOIN (VALUES ('key_usage', 1), ('billing', 2)) AS job(kind, priority)
LEFT JOIN beichen_datasets d ON d.credential_id = c.id AND d.kind = job.kind
WHERE `+beichenProvider+` AND p.status = 'active' AND c.status = 'active'
  AND ($1::uuid IS NULL OR p.id = $1)
  AND ($1 IS NOT NULL OR (
    COALESCE(d.next_attempt, '-infinity'::timestamptz) <= clock_timestamp()
    AND (d.lease_until IS NULL OR d.lease_until <= clock_timestamp())
  ))
ORDER BY job.priority, COALESCE(d.next_attempt, '-infinity'::timestamptz), c.id
LIMIT CASE WHEN $1 IS NULL THEN 24 ELSE NULL END`, providerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []syncJob
	for rows.Next() {
		var job syncJob
		if err := rows.Scan(&job.provider, &job.credential, &job.kind); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Service) runJob(ctx context.Context, job syncJob, manual bool) (bool, error) {
	lease, err := catalog.AcquireBeichenDatasetLease(ctx, s.db, job.credential, job.leaseKind(), manual)
	if err != nil {
		return false, err
	}
	if lease == uuid.Nil {
		return true, nil
	}
	var credential credentialRecord
	err = s.db.QueryRowContext(ctx, `
SELECT c.credential_ciphertext, c.updated_at
FROM provider_credentials c JOIN providers p ON p.id = c.provider_id
WHERE c.id = $1 AND p.id = $2 AND p.status = 'active' AND c.status = 'active' AND `+beichenProvider,
		job.credential, job.provider).Scan(&credential.ciphertext, &credential.updatedAt)
	if err != nil {
		result := fetchResult{err: errors.New("读取已启用的北辰凭据失败")}
		return false, s.finishJob(ctx, job, lease, credential, result, manual)
	}
	key, err := s.crypto.DecryptCredential(credential.ciphertext)
	if err != nil {
		result := fetchResult{err: errBillingCredentialUnreadable}
		if job.kind == "billing" || job.kind == "catalog" {
			result.catalog = &keyCatalogScan{err: result.err}
			result.save = func(ctx context.Context, tx *sql.Tx) error {
				if job.kind == "billing" {
					return saveBillingObservation(ctx, tx, job.credential, credential.updatedAt, billingInfo{}, result.err, 0, panelQuote{})
				}
				return nil
			}
		}
		if job.kind == "key_usage" {
			result.save = func(ctx context.Context, tx *sql.Tx) error {
				digest := sha256.Sum256(credential.ciphertext)
				_, err := tx.ExecContext(ctx, `
UPDATE beichen_key_observations SET models_error=$3,usage_error=$3 WHERE credential_id=$1 AND key_digest=$2`,
					job.credential, digest[:], result.err.Error())
				return err
			}
		}
		return false, s.finishJob(ctx, job, lease, credential, result, manual)
	}
	deadline, cancel := context.WithTimeout(ctx, jobTimeout)
	var session websiteSessionVersion
	result := s.fetchJob(context.WithValue(deadline, websiteSessionVersionKey{}, &session), job, credential, key, manual)
	result.session = session
	cancel()
	return false, s.finishJob(ctx, job, lease, credential, result, manual)
}

func (s *Service) fetchJob(ctx context.Context, job syncJob, credential credentialRecord, key string, manual bool) fetchResult {
	switch job.kind {
	case "catalog":
		result := fetchResult{catalog: s.fetchKeyCatalogJob(ctx, key)}
		if !job.websiteCatalog {
			return result
		}
		directory, websiteErr := s.readCredentialWebsiteCatalog(ctx, job.credential, key)
		result.err = websiteErr
		if websiteErr == nil {
			result.save = func(ctx context.Context, tx *sql.Tx) error {
				return saveWebsiteCatalog(ctx, tx, job.credential, credential.updatedAt, directory.catalogQuote())
			}
		}
		return result
	case "billing":
		return s.fetchBillingJob(ctx, job, credential.updatedAt, key)
	case "key_usage":
		pages := keyUsageScanTrace{}
		result := s.fetchWebsiteKeyUsage(context.WithValue(ctx, keyUsageScanTraceKey{}, pages), job, credential, key)
		result.usagePages = pages
		return result
	default:
		return fetchResult{err: errors.New("北辰同步任务类型无效")}
	}
}

func (s *Service) fetchBillingJob(ctx context.Context, job syncJob, revision time.Time, key string) fetchResult {
	startedAt := s.now().UTC()
	keyResults := make(chan *keyCatalogScan, 1)
	go func() { keyResults <- s.fetchKeyCatalogJob(ctx, key) }()
	keyScan := sync.OnceValue(func() *keyCatalogScan { return <-keyResults })
	directory, websiteErr := s.readBillingCatalog(ctx, job, key, keyScan)
	var info billingInfo
	var quote panelQuote
	billingErr := websiteErr
	if websiteErr == nil {
		info, quote, billingErr = directory.billing()
	}
	keyResult := keyScan()
	if billingErr == nil && errors.Is(keyResult.err, errKeyGroupNotAllowed) {
		billingErr = deniedKeyGroup(quote.groupID)
	}
	partialErr := quote.err
	if directory.keyBilling != nil && billingErr == nil {
		// A successful Key read establishes the billing rule. The official
		// website quote remains unavailable and is reported separately.
		partialErr = nil
	}
	var evidence *billingAccountRateObservation
	if group := directory.group; billingErr == nil && group.AccountRate != nil {
		evidence = &billingAccountRateObservation{
			GroupID: group.ID, KeyID: group.AccountRateKeyID, Rate: *group.AccountRate,
			Source: group.AccountRateSource, KeyChecked: directory.keyGroupAt, Revision: revision,
		}
	}
	var missing []string
	if directory.keyBilling != nil {
		missing = directory.keyBilling.missingKeyBillingFields()
	}
	return fetchResult{err: billingErr, partialErr: partialErr, catalog: keyResult, accountRate: evidence,
		billingMissingFields: missing, billing: &billingCatalogWrite{
			startedAt: startedAt, directory: directory, info: info, quote: quote, websiteRead: websiteErr == nil,
		}}
}

func (s *Service) fetchKeyCatalogJob(ctx context.Context, key string) *keyCatalogScan {
	snapshot, err := catalog.FetchBeichenModelSnapshot(ctx, key, s.client)
	return &keyCatalogScan{snapshot: snapshot, at: s.now().UTC(), err: err}
}

func (s *Service) fetchKeyCatalog(ctx context.Context, key string) ([]catalog.ProviderEntry, error) {
	return catalog.FetchProviderModels(ctx, origin, key, s.client)
}

func billingPanelGroup(info billingInfo) int64 {
	if info.GroupID != nil && *info.GroupID > 0 && *info.GroupID <= 9007199254740991 {
		return *info.GroupID
	}
	return 0
}

func (s *Service) fetchUsage(ctx context.Context, job syncJob, key string, manual bool) fetchResult {
	today := s.now().In(beijing)
	type snapshot struct {
		day  string
		rows []usageRow
	}
	var complete []snapshot
	var failures []error
	offsets := []int{-1, -2, -3}
	if manual {
		offsets = []int{0, -1}
	}
	for _, offset := range offsets {
		day := today.AddDate(0, 0, offset).Format(dayLayout)
		query := url.Values{"start_date": {day}, "end_date": {day}, "days": {"4"}, "timezone": {"Asia/Shanghai"}}
		body, err := s.fetch(ctx, key, usagePath, query)
		if err == nil {
			var rows []usageRow
			rows, err = parseUsage(body, day)
			if err == nil {
				complete = append(complete, snapshot{day: day, rows: rows})
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s：%w", day, err))
		}
	}
	result := fetchResult{err: errors.Join(failures...)}
	if len(complete) > 0 {
		result.save = func(ctx context.Context, tx *sql.Tx) error {
			for _, day := range complete {
				if err := replaceUsageDay(ctx, tx, job, day.day, day.rows); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return result
}

func replaceUsageDay(ctx context.Context, tx *sql.Tx, job syncJob, day string, rows []usageRow) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM beichen_daily_usage
WHERE provider_id = $1 AND credential_id = $2 AND day = $3::text::date AND source IN ('usage', 'export')
`, job.provider, job.credential, day)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := saveUsage(ctx, tx, job.provider, job.credential, row, "usage", nil); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO beichen_usage_days (provider_id, credential_id, day, empty)
VALUES ($1, $2, $3::text::date, $4)
ON CONFLICT (provider_id, day, credential_id) DO UPDATE
SET empty = EXCLUDED.empty, synced_at = clock_timestamp()
`, job.provider, job.credential, day, len(rows) == 0)
	return err
}

func saveBilling(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID, info billingInfo) error {
	effectiveAt, err := priceTimestamp(ctx, tx)
	if err != nil {
		return err
	}
	if err := saveMultiplier(ctx, tx, credentialID, info, effectiveAt); err != nil {
		return err
	}
	basis, prices, err := parsePricing(info.Pricing)
	if err != nil {
		return recordDatasetError(ctx, tx, credentialID, "prices", err.Error())
	}
	for _, row := range prices {
		if _, err := savePrice(ctx, tx, credentialID, row.Model, "upstream", basis, "billing", nil, row.Rates, effectiveAt); err != nil {
			return err
		}
	}
	return recordSuccess(ctx, tx, credentialID, "prices")
}

func saveMultiplier(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID, info billingInfo, effectiveAt time.Time) error {
	var observedAt *time.Time
	if !info.ObservedAt.IsZero() {
		observedAt = &info.ObservedAt
	}
	_, err := tx.ExecContext(ctx, `
WITH observation AS (
  SELECT $1::uuid AS credential_id, $2::text::numeric AS multiplier, NULLIF($3::text, '') AS timezone,
    $4::timestamptz AS effective_at, NULLIF($5::bigint, 0) AS group_id,
    NULLIF($6::text, '')::numeric AS group_rate, $7::boolean AS peak_enabled,
    NULLIF($8::text, '')::numeric AS peak_rate, NULLIF($9::text, '') AS peak_start,
    NULLIF($10::text, '') AS peak_end, $11::timestamptz AS observed_at,
    NULLIF($12::text, '') AS account_rate_source
), reused AS (
  UPDATE beichen_multiplier_versions previous
  SET observed_at = GREATEST(previous.observed_at, observation.observed_at)
  FROM observation
  WHERE previous.id = (
    SELECT id FROM beichen_multiplier_versions WHERE credential_id = observation.credential_id
    ORDER BY effective_at DESC, id DESC LIMIT 1
  ) AND previous.stale_at IS NULL AND
    ROW(previous.multiplier, previous.timezone, previous.group_id, previous.group_rate, previous.peak_enabled,
        previous.peak_rate, previous.peak_start, previous.peak_end, previous.account_rate_source)
    IS NOT DISTINCT FROM
    ROW(observation.multiplier, observation.timezone, observation.group_id, observation.group_rate, observation.peak_enabled,
        observation.peak_rate, observation.peak_start, observation.peak_end, observation.account_rate_source)
  RETURNING previous.id
)
INSERT INTO beichen_multiplier_versions
  (credential_id, multiplier, timezone, effective_at, group_id, group_rate, peak_enabled, peak_rate, peak_start, peak_end, observed_at,
   account_rate_source)
SELECT observation.* FROM observation
WHERE NOT EXISTS (SELECT 1 FROM reused)`, credentialID, info.Multiplier.String(), info.Timezone, effectiveAt, billingPanelGroup(info),
		info.GroupRate.String(), info.PeakEnabled, info.PeakRate.String(), info.PeakStart, info.PeakEnd, observedAt, info.accountRateSource)
	return err
}

func markMultiplierStale(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID, effectiveAt time.Time) error {
	_, err := tx.ExecContext(ctx, `
UPDATE beichen_multiplier_versions SET stale_at = $2
WHERE id = (SELECT id FROM beichen_multiplier_versions WHERE credential_id = $1 AND effective_at <= $2
  ORDER BY effective_at DESC, id DESC LIMIT 1) AND stale_at IS NULL`, credentialID, effectiveAt)
	return err
}

func recordDatasetError(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID, kind, message string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO beichen_datasets (credential_id, kind, last_error) VALUES ($1, $2, $3)
ON CONFLICT (credential_id, kind) DO UPDATE SET last_error = EXCLUDED.last_error`, credentialID, kind, message)
	return err
}

func (s *Service) finishJob(ctx context.Context, job syncJob, lease uuid.UUID, credential credentialRecord, result fetchResult, manual bool) error {
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := catalog.LockBeichenScan(ctx, tx, job.provider, job.credential, job.leaseKind(), lease, credential.updatedAt)
	if err != nil {
		return err
	}
	if !current {
		err := catalog.ReleaseBeichenDatasetLease(ctx, tx, job.credential, job.leaseKind())
		if err == nil {
			err = tx.Commit()
		}
		return errors.Join(err, errors.New("同步期间北辰凭据或供应商已变化"))
	}
	if result.session.fenced || len(result.session.token) != 0 {
		current, unlock, err := s.lockWebsiteSessionVersion(ctx, tx, job.provider, result.session)
		if err != nil {
			return err
		}
		if unlock != nil {
			defer unlock()
		}
		if !current {
			_, err := tx.ExecContext(ctx, `UPDATE beichen_datasets SET lease_id=NULL, lease_until=NULL, next_attempt=clock_timestamp()
WHERE credential_id=$1 AND kind=$2 AND lease_id=$3`, job.credential, job.leaseKind(), lease)
			if err == nil {
				err = tx.Commit()
			}
			return errors.Join(err, errWebsiteKeySessionChanged)
		}
	}
	if result.billing != nil {
		err = result.billing.save(ctx, tx, job, credential.updatedAt, &result)
	} else if result.save != nil {
		err = result.save(ctx, tx)
	}
	if err != nil {
		if !errors.Is(err, errBillingKeyBindingChanged) {
			return err
		}
		releaseErr := catalog.ReleaseBeichenDatasetLease(ctx, tx, job.credential, job.leaseKind())
		if releaseErr == nil {
			releaseErr = tx.Commit()
		}
		return errors.Join(err, releaseErr)
	}
	if result.catalog != nil {
		scan := result.catalog
		observationErr, err := catalog.SaveBeichenKeyScan(ctx, tx, job.provider, job.credential, credential.updatedAt,
			scan.at, scan.snapshot, scan.err)
		if err != nil {
			return err
		}
		result.partialErr = errors.Join(result.partialErr, observationErr)
	}
	if result.err != nil && len(result.usagePages) != 0 {
		pages, err := recordKeyUsagePageFailures(ctx, tx, job.credential, credential, result.usagePages)
		if err != nil {
			return err
		}
		result.err = errors.Join(result.err, pages)
	}
	if job.kind == "catalog" {
		// The Key catalog shares the regular billing job's lease. A targeted
		// scan leaves billing and price results and their schedules intact.
		err := catalog.ReleaseBeichenDatasetLease(ctx, tx, job.credential, job.leaseKind())
		if err == nil {
			err = tx.Commit()
		}
		return errors.Join(err, result.err, result.partialErr)
	}
	var message *string
	if result.err != nil {
		value := result.err.Error()
		message = &value
	}
	var accountRate *string
	if result.err == nil && result.accountRate != nil {
		raw, err := json.Marshal(result.accountRate)
		if err != nil {
			return err
		}
		value := string(raw)
		accountRate = &value
	}
	var missingFields *string
	if len(result.billingMissingFields) != 0 {
		raw, err := json.Marshal(result.billingMissingFields)
		if err != nil {
			return err
		}
		value := string(raw)
		missingFields = &value
	}
	var failures int
	var retryAt *time.Time
	if at := catalog.BeichenRetryAt(errors.Join(result.err, result.partialErr)); !at.IsZero() {
		retryAt = &at
	}
	err = tx.QueryRowContext(ctx, `
WITH completed AS (SELECT clock_timestamp() AS at)
UPDATE beichen_datasets SET
  last_success = CASE WHEN $3 THEN completed.at ELSE last_success END,
  website_group_observation = CASE
    WHEN kind <> 'billing' THEN website_group_observation
    WHEN $7::jsonb IS NULL AND $8::jsonb IS NULL THEN website_group_observation - 'billing_account_rate' - 'key_billing_missing_fields'
    ELSE (COALESCE(website_group_observation,'{}') - 'billing_account_rate' - 'key_billing_missing_fields')
      || jsonb_strip_nulls(jsonb_build_object('billing_account_rate', $7::jsonb || jsonb_build_object('last_success',completed.at),
        'key_billing_missing_fields', $8::jsonb)) END,
  last_error = $4, failure_count = CASE WHEN $6 THEN failure_count WHEN $4::text IS NULL THEN 0 ELSE LEAST(failure_count + 1, 6) END,
  next_attempt = GREATEST($9::timestamptz, CASE
    WHEN $6 THEN next_attempt
    WHEN $4 IS NULL AND kind = 'billing' THEN LEAST(
      clock_timestamp() + CASE WHEN EXISTS (
        SELECT 1 FROM beichen_datasets WHERE credential_id = $1 AND kind = 'prices' AND last_error IS NOT NULL
      ) THEN interval '2 minutes' ELSE $5::int * interval '1 minute' END,
      (SELECT CASE WHEN expires_at > clock_timestamp() THEN expires_at END
        FROM beichen_panel_snapshots WHERE credential_id = $1 ORDER BY effective_at DESC LIMIT 1))
    WHEN $4 IS NULL OR kind = 'usage' THEN clock_timestamp() + $5::int * interval '1 minute'
    ELSE clock_timestamp() + power(2, LEAST(failure_count, 6)) * interval '1 minute' END),
  lease_id = NULL, lease_until = NULL
FROM completed
WHERE credential_id = $1 AND kind = $2
RETURNING failure_count`, job.credential, job.kind,
		(result.save != nil && job.kind == "usage") || result.err == nil, message, refreshMinutes(job.kind), manual && job.kind == "usage",
		accountRate, missingFields, retryAt).Scan(&failures)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if job.kind == "billing" && failures == billingAlertFailures {
		slog.Warn("北辰渠道倍率连续读取失败", "provider_id", job.provider, "credential_id", job.credential, "failures", failures)
	}
	return errors.Join(result.err, result.partialErr)
}

func recordKeyUsagePageFailures(ctx context.Context, tx *sql.Tx, id uuid.UUID, credential credentialRecord,
	pages keyUsageScanTrace) (error, error) {
	digest := sha256.Sum256(credential.ciphertext)
	var message sql.NullString
	var keyID sql.NullInt64
	err := tx.QueryRowContext(ctx, `
SELECT usage_error,website_key_id FROM beichen_key_observations WHERE credential_id=$1 AND key_digest=$2`,
		id, digest[:]).Scan(&message, &keyID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !message.Valid) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var details []string
	for _, day := range slices.Sorted(maps.Keys(pages)) {
		// The existing daily fetch errors identify the affected day. A
		// successful day in the same job needs no diagnostic.
		if !strings.Contains(message.String, day+"：") {
			continue
		}
		var previous time.Time
		err := tx.QueryRowContext(ctx, `
SELECT fetched_at FROM beichen_key_usage_days
WHERE credential_id=$1 AND key_digest=$2 AND day=$3::date AND website_key_id=$4`,
			id, digest[:], day, keyID).Scan(&previous)
		old := "该日无已核验快照"
		if err == nil {
			old = "沿用 " + previous.UTC().Format(time.RFC3339Nano) + " 采集的快照"
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		details = append(details, fmt.Sprintf("%s 第 %d 页不完整，%s", day, pages[day], old))
	}
	if len(details) == 0 {
		return nil, nil
	}
	summary := strings.Join(details, "\n")
	_, err = tx.ExecContext(ctx, `
UPDATE beichen_key_observations SET usage_error=usage_error||E'\n'||$3
WHERE credential_id=$1 AND key_digest=$2`, id, digest[:], summary)
	return errors.New(summary), err
}

func refreshMinutes(kind string) int {
	if kind == "billing" {
		return 10
	}
	if kind == "key_usage" {
		return 15
	}
	return 1440
}
