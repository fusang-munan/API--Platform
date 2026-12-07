package httpapi

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const graceModel = "fixture-refresh-grace"

type refreshGraceFixture struct {
	*usageHTTPFixture
	provider, key, model uuid.UUID
	studentID, teacherID uuid.UUID
	revision             time.Time
	teacher, student     string
}

func newRefreshGraceFixture(t *testing.T) refreshGraceFixture {
	t.Helper()
	f := refreshGraceFixture{usageHTTPFixture: newUsageHTTPFixture(t), provider: uuid.New(), key: uuid.New(), model: uuid.New()}
	f.teacherID, f.teacher = f.account(t, "teacher")
	f.studentID, f.student = f.account(t, "student")
	ciphertext, err := f.manager.EncryptCredential("fixture-refresh-grace-key")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at)
VALUES($1,'Grace fixture','https://api.beichenapi.com',now(),now())`, f.provider)
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'Grace fixture',$3,now()-interval '100 hours',now()-interval '100 hours')`, f.key, f.provider, ciphertext)
	if err := f.db.QueryRowContext(f.ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", f.key).Scan(&f.revision); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,is_common,created_at,updated_at)
VALUES($1,$2::text,$2::text,'active',1000,true,now(),now())`, f.model, graceModel)
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,$4,'openai_responses',now(),now())`, f.model, f.provider, f.key, graceModel)
	f.exec(t, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
VALUES($1,$2,$3,'openai_responses',200,1,now(),now())`, f.provider, f.key, graceModel)
	f.scan(t, graceModel, nil)
	return f
}

func (f refreshGraceFixture) reservation(t *testing.T, route usage.CallRoute) usage.Reservation {
	t.Helper()
	org, project, key := uuid.New(), uuid.New(), uuid.New()
	f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Grace fixture',now(),now())`, org)
	f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
VALUES($1,$2,'Grace fixture',1000000,now(),now())`, project, org)
	f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
VALUES(gen_random_uuid(),$1,$2,1000000,now())`, project, f.studentID)
	f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
VALUES($1,$2,$3,'Grace fixture','active','fixture-grace-hash','fixture',now(),now(),now())`, key, project, f.studentID)
	f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
VALUES(gen_random_uuid(),$1,$2,$3,now())`, f.studentID, project, f.model)
	store := usage.NewStore(f.db)
	call, err := store.Reserve(f.ctx, key, f.model, uuid.NewString(), "openai_responses", "/v1/responses", "", "", usage.CallCorrelation{}, route)
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func (f refreshGraceFixture) chargeWithGrace(t *testing.T) {
	t.Helper()
	route := usage.CallRoute{ProviderID: f.provider, CredentialID: f.key, UpstreamModelName: graceModel, Beichen: true}
	call := f.reservation(t, route)
	store := usage.NewStore(f.db)
	if err := store.PrepareDispatch(f.ctx, call.CallID, route); err != nil {
		t.Fatal(err)
	}
	route.SentAt = time.Now().UTC()
	input, output, zero := int64(10_000), int64(2_500), int64(0)
	metrics := usage.CallMetrics{State: usage.UsageReported, PromptTokens: &input, CompletionTokens: &output,
		CacheHitTokens: &zero, CacheWriteTokens: &zero}
	if err := store.Finalize(f.ctx, call, true, "succeeded", "", "", route, metrics); err != nil {
		t.Fatal(err)
	}
	var billed string
	var recordedSuccess time.Time
	if err := f.db.QueryRowContext(f.ctx, `SELECT trim_scale(student_credits)::text,(pricing_detail->>'price_last_success_at')::timestamptz
FROM gateway_calls WHERE id=$1 AND billing_state='charged' AND pricing_detail->'price_grace'='true'::jsonb`,
		call.CallID).Scan(&billed, &recordedSuccess); err != nil || billed != "1.8" || time.Since(recordedSuccess) < 24*time.Hour {
		t.Fatalf("24-hour snapshot should charge exactly 1.8 credits with its audit time, got %s %v (%v)", billed, recordedSuccess, err)
	}
}

func (f refreshGraceFixture) scan(t *testing.T, model string, failure error) {
	f.scanComplete(t, model, failure, true)
}

func (f refreshGraceFixture) scanPartial(t *testing.T, model string) {
	f.scanComplete(t, model, nil, false)
}

func (f refreshGraceFixture) scanComplete(t *testing.T, model string, failure error, complete bool) {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	snapshot := catalog.BeichenModelSnapshot{Entries: []catalog.ProviderEntry{{ID: model, SupportedProtocols: []string{"openai_responses"}}}, Complete: complete}
	observation, err := catalog.SaveBeichenKeyScan(f.ctx, tx, f.provider, f.key, f.revision, time.Now().UTC(), snapshot, failure)
	if err != nil || !errors.Is(observation, failure) {
		t.Fatalf("scan outcome: %v, write error: %v", observation, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f refreshGraceFixture) price(t *testing.T, age, failure string) {
	t.Helper()
	f.exec(t, `DELETE FROM maintenance_state WHERE name IN
('beichen_price_grace/'||$1::text,'beichen_price_invalidation/'||$1::text)`, f.key)
	f.exec(t, `DELETE FROM beichen_panel_snapshots WHERE credential_id=$1`, f.key)
	f.exec(t, `DELETE FROM beichen_price_versions WHERE credential_id=$1`, f.key)
	f.exec(t, `DELETE FROM beichen_multiplier_versions WHERE credential_id=$1`, f.key)
	f.exec(t, `WITH rate AS (
  INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
  VALUES($1,statement_timestamp()-$2::interval,0.6,5,false)
  RETURNING credential_id,id,effective_at
), quote AS (
  INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,credential_ciphertext_sha256)
  SELECT r.credential_id,r.effective_at,c.updated_at,5,r.effective_at+interval '20 minutes',r.id,sha256(c.credential_ciphertext)
  FROM rate r JOIN provider_credentials c ON c.id=r.credential_id
), fixed AS (
  INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,group_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
  SELECT r.credential_id,$3,'upstream','base','panel',r.effective_at,5,2000000,4000000,0,0 FROM rate r
)
INSERT INTO beichen_datasets(credential_id,kind,last_success,last_error)
SELECT credential_id,'billing',effective_at,NULLIF($4,'') FROM rate
ON CONFLICT(credential_id,kind) DO UPDATE SET last_success=excluded.last_success,last_error=excluded.last_error`, f.key, age, graceModel, failure)
	if failure == "" {
		f.exec(t, `DELETE FROM maintenance_state WHERE name IN
('beichen_price_grace/'||$1::uuid::text,'beichen_price_invalidation/'||$1::uuid::text)`, f.key)
		return
	}
	f.exec(t, `INSERT INTO maintenance_state(id,name,last_error,created_at,updated_at)
SELECT gen_random_uuid(),'beichen_price_grace/'||s.credential_id::text,
  jsonb_build_object('credential_revision',s.credential_revision,'snapshot_at',s.effective_at,
    'group_id',s.group_id,'multiplier_version',s.multiplier_version,'failure_at',clock_timestamp(),
    'last_success_at',b.last_success,
    'valid_until',LEAST(s.effective_at+interval '72 hours',b.last_success+interval '72 hours')),
  clock_timestamp(),clock_timestamp()
FROM beichen_panel_snapshots s
JOIN beichen_datasets b ON b.credential_id=s.credential_id AND b.kind='billing'
WHERE s.credential_id=$1 AND s.expires_at IS NOT NULL
ORDER BY s.effective_at DESC LIMIT 1
ON CONFLICT(name) DO UPDATE SET last_error=EXCLUDED.last_error,updated_at=EXCLUDED.updated_at`, f.key)
}

// A complete manual price covers all four rates, so an upstream quote in grace
// must stay out of the reference quote, capability and dispatch audit.
func (f refreshGraceFixture) manualPrice(t *testing.T) {
	t.Helper()
	f.exec(t, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,
input_rate,output_rate,cache_read_rate,cache_write_rate)
VALUES($1,$2,'school','manual','teacher',$3,1000000,2000000,0,0)`, f.key, graceModel, f.teacherID)
}

// quoteRoute reproduces the identity selected by LoadModelRoutes while the
// original upstream snapshot is expired and covered by price grace.
func (f refreshGraceFixture) quoteRoute(t *testing.T) usage.CallRoute {
	t.Helper()
	var multiplier, upstream, school int64
	var snapshotAt time.Time
	if err := f.db.QueryRowContext(f.ctx, `SELECT s.effective_at,saved.multiplier_version,saved.upstream_version,live.school_version
FROM beichen_panel_snapshots s
CROSS JOIN LATERAL beichen_price_at($1,$2,s.effective_at) saved
CROSS JOIN LATERAL beichen_price_at($1,$2,statement_timestamp()) live
WHERE s.credential_id=$1 ORDER BY s.effective_at DESC LIMIT 1`, f.key, graceModel).
		Scan(&snapshotAt, &multiplier, &upstream, &school); err != nil {
		t.Fatal(err)
	}
	group := int64(5)
	return usage.CallRoute{ProviderID: f.provider, CredentialID: f.key, UpstreamModelName: graceModel, Beichen: true,
		CredentialRevision: f.revision, GroupID: &group, PriceSnapshotAt: &snapshotAt,
		PriceUpstreamVersion: &upstream, PriceMultiplierVersion: &multiplier, PriceSchoolVersion: &school}
}

func (f refreshGraceFixture) checkManualPrice(t *testing.T) {
	t.Helper()
	teacher := readUsageHTTPData[[]controlplane.ModelView](t, f.get("/api/v1/teacher/models", f.teacher))
	found := false
	for _, row := range teacher {
		found = found || row.ModelID == graceModel
	}
	student := readUsageHTTPData[controlplane.StudentCatalogPage](t, f.get("/api/v1/student/model-catalog?q="+graceModel, f.student))
	if !found || student.Total != 1 {
		t.Fatalf("manual price should keep the model available: teacher=%t student count=%d", found, student.Total)
	}
	path := "/api/v1/teacher/providers/" + f.provider.String() + "/beichen"
	overview := readUsageHTTPData[beichen.Overview](t, f.get(path, f.teacher))
	caps := readUsageHTTPData[catalog.BeichenCapabilities](t, f.get(path+"/capabilities", f.teacher))
	checkNoGrace := func(label string, flags catalog.RefreshGrace) {
		t.Helper()
		if flags.PriceGrace || flags.PriceLastSuccessAt != nil ||
			flags.CatalogGrace != (flags.CatalogLastSuccessAt != nil) {
			t.Fatalf("%s must not report price grace for a complete manual price: %+v", label, flags)
		}
	}
	for _, row := range caps.Capabilities {
		if row.Model == graceModel {
			checkNoGrace("model capability", row.RefreshGrace)
		}
	}
	for _, row := range overview.ModelCatalog {
		if row.SchoolModelID == nil || *row.SchoolModelID != f.model {
			continue
		}
		if len(row.BoundRoutes) != 1 || len(row.StudentOfferRoutes) != 1 {
			t.Fatalf("missing teacher route diagnostics: %+v", row)
		}
		checkNoGrace("teacher bound route", row.BoundRoutes[0].RefreshGrace)
		checkNoGrace("teacher offer route", row.StudentOfferRoutes[0].RefreshGrace)
		if row.StudentOffers.Status != "stable" || len(row.StudentOffers.Quotes) != 1 {
			t.Fatalf("complete manual price should publish one stable quote: %+v", row.StudentOffers)
		}
		q := row.StudentOffers.Quotes[0]
		if q.Source != "manual" || q.PriceGrace || q.PriceLastSuccessAt != nil || q.ValidUntil != nil ||
			len(q.Bands) != 1 || q.Bands[0].Rates.Input == nil || *q.Bands[0].Rates.Input != "1" ||
			q.Bands[0].Rates.Output == nil || *q.Bands[0].Rates.Output != "2" {
			t.Fatalf("manual quote must use its own complete rates without grace: %+v", q)
		}
		return
	}
	t.Fatal("missing school model in teacher overview")
}

func (f refreshGraceFixture) check(t *testing.T, available, catalogGrace, priceGrace bool) {
	t.Helper()
	teacher := readUsageHTTPData[[]controlplane.ModelView](t, f.get("/api/v1/teacher/models", f.teacher))
	found := false
	for _, row := range teacher {
		found = found || row.ModelID == graceModel
	}
	student := readUsageHTTPData[controlplane.StudentCatalogPage](t, f.get("/api/v1/student/model-catalog?q="+graceModel, f.student))
	if found != available || (student.Total == 1) != available {
		t.Fatalf("want listed=%t, teacher=%t student count=%d", available, found, student.Total)
	}
	path := "/api/v1/teacher/providers/" + f.provider.String() + "/beichen"
	overview := readUsageHTTPData[beichen.Overview](t, f.get(path, f.teacher))
	caps := readUsageHTTPData[catalog.BeichenCapabilities](t, f.get(path+"/capabilities", f.teacher))
	checkGrace := func(label string, flags catalog.RefreshGrace) {
		t.Helper()
		if flags.CatalogGrace != catalogGrace || (flags.CatalogLastSuccessAt != nil) != catalogGrace ||
			flags.PriceGrace != priceGrace || (flags.PriceLastSuccessAt != nil) != priceGrace {
			t.Fatalf("%s: want catalog grace=%t price grace=%t, got %+v", label, catalogGrace, priceGrace, flags)
		}
	}
	modelFound := false
	for _, row := range caps.Capabilities {
		if row.Model == graceModel {
			checkGrace("model capability", row.RefreshGrace)
			modelFound = true
		}
	}
	if !modelFound {
		t.Fatal("missing capability for the bound model")
	}
	for _, row := range overview.ModelCatalog {
		if row.SchoolModelID == nil || *row.SchoolModelID != f.model {
			continue
		}
		if len(row.BoundRoutes) != 1 || len(row.StudentOfferRoutes) != 1 {
			t.Fatalf("missing teacher route diagnostics: %+v", row)
		}
		checkGrace("teacher bound route", row.BoundRoutes[0].RefreshGrace)
		checkGrace("teacher offer route", row.StudentOfferRoutes[0].RefreshGrace)
		if available {
			o := row.StudentOffers
			if o.Status != "stable" || len(o.Quotes) != 1 || o.Quotes[0].PriceStatus != "quoted" {
				t.Fatalf("expected the ordinary stable quote: %+v", o)
			}
			q := o.Quotes[0]
			if q.PriceGrace != priceGrace || len(q.Bands) != 1 || q.Bands[0].Rates.Input == nil ||
				*q.Bands[0].Rates.Input != "120" || q.ValidUntil == nil || !q.ValidUntil.After(time.Now()) {
				t.Fatalf("incorrect price or validity for the selected snapshot: %+v", q)
			}
		}
		return
	}
	t.Fatal("missing school model in teacher overview")
}

func TestBeichenCatalogRefreshGraceHTTPPostgres(t *testing.T) {
	f := newRefreshGraceFixture(t)
	f.price(t, "1 second", "")
	failure := catalog.BeichenHTTPStatus(http.StatusServiceUnavailable)
	f.scan(t, graceModel, failure)
	for _, age := range []struct {
		hours     int
		available bool
	}{{1, true}, {24, true}, {71, true}, {72, false}} {
		f.exec(t, `UPDATE beichen_datasets SET last_success=now()-make_interval(hours=>$2),
catalog_complete_at=now()-make_interval(hours=>$2) WHERE credential_id=$1 AND kind='catalog'`, f.key, age.hours)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-make_interval(hours=>$2)
WHERE credential_id=$1 AND model_id=$3`, f.key, age.hours, graceModel)
		f.check(t, age.available, age.available, false)
	}
	for _, denial := range []error{catalog.BeichenHTTPStatus(http.StatusUnauthorized),
		catalog.BeichenHTTPStatus(http.StatusForbidden), catalog.ErrBeichenKeyGroupNotAllowed} {
		f.scan(t, graceModel, nil)
		f.scan(t, graceModel, denial)
		f.check(t, false, false, false)
		f.scan(t, graceModel, failure)
		f.check(t, false, false, false)
	}
	f.scan(t, graceModel, nil)
	f.check(t, true, false, false)
	f.scan(t, "other-model", nil)
	f.check(t, false, false, false)
	f.scan(t, graceModel, failure)
	f.check(t, false, false, false)
	var status string
	if err := f.db.QueryRowContext(f.ctx, `SELECT status FROM provider_model_catalog WHERE credential_id=$1 AND model_id=$2`,
		f.key, graceModel).Scan(&status); err != nil || status != "active" {
		t.Fatalf("one complete omission should remove current coverage while keeping the row, status=%s: %v", status, err)
	}
}

func TestBeichenCatalogRefreshPartialAndDefinitiveFailuresHTTPPostgres(t *testing.T) {
	t.Run("definitive 404 has no grace", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "1 second", "")
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusNotFound))
		f.check(t, false, false, false)
	})

	t.Run("partial scan does not restore an old model", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "1 second", "")
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusServiceUnavailable))
		f.exec(t, `UPDATE beichen_datasets SET last_success=now()-interval '73 hours',
catalog_complete_at=now()-interval '73 hours' WHERE credential_id=$1 AND kind='catalog'`, f.key)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-interval '73 hours'
WHERE credential_id=$1 AND model_id=$2`, f.key, graceModel)
		f.scanPartial(t, "other-model")
		f.check(t, false, false, false)
	})

	t.Run("partial scan preserves another model's grace", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "1 second", "")
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusServiceUnavailable))
		f.exec(t, `UPDATE beichen_datasets SET last_success=now()-interval '24 hours',
catalog_complete_at=now()-interval '24 hours' WHERE credential_id=$1 AND kind='catalog'`, f.key)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-interval '24 hours'
WHERE credential_id=$1 AND model_id=$2`, f.key, graceModel)
		f.scanPartial(t, "other-model")
		f.check(t, true, true, false)
	})
}

func TestBeichenPriceRefreshGraceHTTPPostgres(t *testing.T) {
	t.Run("matching then refreshed", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.check(t, true, false, true)
		f.chargeWithGrace(t)
		f.price(t, "1 second", "")
		f.check(t, true, false, false)
	})
	t.Run("complete manual price hides upstream grace", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.manualPrice(t)
		f.checkManualPrice(t)
		route := f.quoteRoute(t)
		call := f.reservation(t, route)
		store := usage.NewStore(f.db)
		if _, err := store.StartAttempt(f.ctx, call, route, 0); err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareDispatch(f.ctx, call.CallID, route); err != nil {
			t.Fatal(err)
		}
		var grace, mode, success string
		if err := f.db.QueryRowContext(f.ctx, `SELECT COALESCE(beichen_dispatch_quote->>'price_grace',''),
COALESCE(beichen_dispatch_quote->>'mode',''),COALESCE(beichen_dispatch_quote->>'price_last_success_at','')
FROM gateway_calls WHERE id=$1`, call.CallID).Scan(&grace, &mode, &success); err != nil || grace != "" ||
			mode != "manual" || success != "" {
			t.Fatalf("manual dispatch snapshot reported grace: grace=%q mode=%q success=%q (%v)", grace, mode, success, err)
		}
		route.SentAt = time.Now().UTC()
		input, output, zero := int64(10_000), int64(2_500), int64(0)
		metrics := usage.CallMetrics{State: usage.UsageReported, PromptTokens: &input, CompletionTokens: &output,
			CacheHitTokens: &zero, CacheWriteTokens: &zero}
		if err := store.Finalize(f.ctx, call, true, "succeeded", "", "", route, metrics); err != nil {
			t.Fatal(err)
		}
		var state, source, detailGrace string
		if err := f.db.QueryRowContext(f.ctx, `SELECT beichen_state,COALESCE(beichen_base_source,''),
COALESCE(pricing_detail->>'price_grace','') FROM gateway_calls WHERE id=$1`, call.CallID).
			Scan(&state, &source, &detailGrace); err != nil || state != "charged" || source != "teacher_manual_price" || detailGrace != "" {
			t.Fatalf("manual settlement must stay outside grace: state=%q source=%q grace=%q (%v)", state, source, detailGrace, err)
		}
	})
	t.Run("cutoff", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "72 hours", "HTTP 503")
		f.check(t, false, false, false)
	})
	t.Run("limited quote stays out of default lists", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.exec(t, `DELETE FROM beichen_price_versions WHERE credential_id=$1 AND source='panel'`, f.key)
		f.exec(t, `UPDATE beichen_panel_snapshots SET model_pricing=jsonb_build_object($2::text,
 '{"intervals":[{"min_tokens":100000,"input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"cache_write_price":0}]}'::jsonb)
WHERE credential_id=$1`, f.key, graceModel)
		f.check(t, false, false, true)
	})
	t.Run("changed identity and definitive denials", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.check(t, true, false, true)
		f.price(t, "1 second", "")
		f.check(t, true, false, false)
		f.price(t, "24 hours", "HTTP 503")
		f.exec(t, `DELETE FROM maintenance_state WHERE name='beichen_price_grace/'||$1::text`, f.key)
		f.exec(t, `INSERT INTO maintenance_state(id,name,last_error,created_at,updated_at)
SELECT gen_random_uuid(),'beichen_price_invalidation/'||s.credential_id::text,
  jsonb_build_object('credential_revision',s.credential_revision,'snapshot_at',s.effective_at,
    'invalidated_at',clock_timestamp()),clock_timestamp(),clock_timestamp()
FROM beichen_panel_snapshots s WHERE s.credential_id=$1 AND s.expires_at IS NOT NULL
ORDER BY s.effective_at DESC LIMIT 1`, f.key)
		f.check(t, false, false, false)
		f.exec(t, `UPDATE beichen_datasets SET last_error='HTTP 503' WHERE credential_id=$1 AND kind='billing'`, f.key)
		f.check(t, false, false, false)
		f.exec(t, "UPDATE provider_credentials SET status='inactive' WHERE id=$1", f.key)
		f.check(t, false, false, false)
		f.exec(t, "UPDATE provider_credentials SET status='active' WHERE id=$1", f.key)
		for _, denial := range []error{catalog.BeichenHTTPStatus(http.StatusUnauthorized),
			catalog.BeichenHTTPStatus(http.StatusForbidden), catalog.ErrBeichenKeyGroupNotAllowed} {
			f.scan(t, graceModel, denial)
			f.check(t, false, false, false)
			f.scan(t, graceModel, nil)
		}
		f.exec(t, `UPDATE beichen_datasets SET website_group_observation=jsonb_build_object('group_status','assigned',
 'id',6,'credential_revision',$2::timestamptz,'checked_at',clock_timestamp()) WHERE credential_id=$1 AND kind='billing'`, f.key, f.revision)
		f.check(t, false, false, false)
		f.exec(t, `UPDATE beichen_datasets SET website_group_observation=NULL WHERE credential_id=$1 AND kind='billing'`, f.key)
		f.exec(t, `DELETE FROM maintenance_state WHERE name='beichen_price_invalidation/'||$1::text`, f.key)
		f.price(t, "24 hours", "HTTP 503")
		f.check(t, true, false, true)
		f.exec(t, `INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
VALUES($1,now()-interval '1 hour',0.7,5,false)`, f.key)
		f.check(t, false, false, false)
		f.exec(t, `DELETE FROM beichen_multiplier_versions WHERE credential_id=$1 AND multiplier=0.7`, f.key)
		f.check(t, true, false, true)
		newCiphertext, err := f.manager.EncryptCredential("fixture-replacement-key")
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE provider_credentials SET credential_ciphertext=$2,updated_at=clock_timestamp() WHERE id=$1`, f.key, newCiphertext)
		f.check(t, false, false, false)
	})
	t.Run("stored grace deadline", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t, "24 hours", "HTTP 503")
		f.exec(t, `UPDATE maintenance_state SET last_error=jsonb_set(last_error::jsonb,'{valid_until}',
 to_jsonb(clock_timestamp()-interval '1 second'))::text WHERE name='beichen_price_grace/'||$1::text`, f.key)
		f.check(t, false, false, false)
	})
}
