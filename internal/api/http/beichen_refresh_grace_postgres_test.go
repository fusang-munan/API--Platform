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

// price creates a currently valid panel quote. Price failures are diagnostics;
// they no longer create an alternate billing window.
func (f refreshGraceFixture) price(t *testing.T) {
	t.Helper()
	f.exec(t, `DELETE FROM beichen_panel_snapshots WHERE credential_id=$1`, f.key)
	f.exec(t, `DELETE FROM beichen_price_versions WHERE credential_id=$1`, f.key)
	f.exec(t, `DELETE FROM beichen_multiplier_versions WHERE credential_id=$1`, f.key)
	f.exec(t, `WITH rate AS (
  INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
  VALUES($1,statement_timestamp()-interval '1 minute',0.6,5,false)
  RETURNING credential_id,id,effective_at
), quote AS (
  INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,multiplier_version,model_pricing,credential_ciphertext_sha256)
  SELECT r.credential_id,r.effective_at,c.updated_at,5,r.effective_at+interval '20 minutes',r.id,
    jsonb_build_object($2::text,'{"input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"cache_write_price":0}'::jsonb),
    sha256(c.credential_ciphertext)
  FROM rate r JOIN provider_credentials c ON c.id=r.credential_id
), fixed AS (
  INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,group_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
  SELECT r.credential_id,$2,'upstream','base','panel',r.effective_at,5,2000000,4000000,0,0 FROM rate r
)
INSERT INTO beichen_datasets(credential_id,kind,last_success,last_error)
SELECT $1,'billing',statement_timestamp(),NULL
ON CONFLICT(credential_id,kind) DO UPDATE SET last_success=EXCLUDED.last_success,last_error=NULL`, f.key, graceModel)
}

func (f refreshGraceFixture) check(t *testing.T, available, catalogGrace bool) {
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
		if flags.CatalogGrace != catalogGrace || (flags.CatalogLastSuccessAt != nil) != catalogGrace {
			t.Fatalf("%s: want catalog grace=%t, got %+v", label, catalogGrace, flags)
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
			if len(q.Bands) != 1 || q.Bands[0].Rates.Input == nil || *q.Bands[0].Rates.Input != "120" ||
				q.ValidUntil == nil || !q.ValidUntil.After(time.Now()) {
				t.Fatalf("incorrect price or validity for the selected snapshot: %+v", q)
			}
		}
		return
	}
	t.Fatal("missing school model in teacher overview")
}

func TestBeichenCatalogRefreshGraceHTTPPostgres(t *testing.T) {
	f := newRefreshGraceFixture(t)
	f.price(t)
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
		f.check(t, age.available, age.available)
	}
	for _, denial := range []error{catalog.BeichenHTTPStatus(http.StatusUnauthorized),
		catalog.BeichenHTTPStatus(http.StatusForbidden), catalog.ErrBeichenKeyGroupNotAllowed} {
		f.scan(t, graceModel, nil)
		f.scan(t, graceModel, denial)
		f.check(t, false, false)
		f.scan(t, graceModel, failure)
		f.check(t, false, false)
	}
	f.scan(t, graceModel, nil)
	f.check(t, true, false)
	f.scan(t, "other-model", nil)
	f.check(t, false, false)
	f.scan(t, graceModel, failure)
	f.check(t, false, false)
	var status string
	if err := f.db.QueryRowContext(f.ctx, `SELECT status FROM provider_model_catalog WHERE credential_id=$1 AND model_id=$2`,
		f.key, graceModel).Scan(&status); err != nil || status != "active" {
		t.Fatalf("one complete omission should remove current coverage while keeping the row, status=%s: %v", status, err)
	}
}

func TestBeichenCatalogRefreshPartialAndDefinitiveFailuresHTTPPostgres(t *testing.T) {
	t.Run("partial scan restores only the observed model", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t)
		f.scan(t, "other-model", nil)
		f.check(t, false, false)
		var completeAt time.Time
		if err := f.db.QueryRowContext(f.ctx, `SELECT catalog_complete_at FROM beichen_datasets
WHERE credential_id=$1 AND kind='catalog'`, f.key).Scan(&completeAt); err != nil {
			t.Fatal(err)
		}
		f.scanPartial(t, graceModel)
		f.check(t, true, false)
		var preserved bool
		if err := f.db.QueryRowContext(f.ctx, `SELECT catalog_complete_at=$2 AND catalog_complete_at<>last_success
FROM beichen_datasets WHERE credential_id=$1 AND kind='catalog'`, f.key, completeAt).
			Scan(&preserved); err != nil || !preserved {
			t.Fatalf("partial scan changed the completed scan timestamp: preserved=%t err=%v", preserved, err)
		}
	})

	t.Run("definitive 404 has no grace", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t)
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusNotFound))
		f.check(t, false, false)
	})

	t.Run("partial scan does not restore an old model", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t)
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusServiceUnavailable))
		f.exec(t, `UPDATE beichen_datasets SET last_success=now()-interval '73 hours',
catalog_complete_at=now()-interval '73 hours' WHERE credential_id=$1 AND kind='catalog'`, f.key)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-interval '73 hours'
WHERE credential_id=$1 AND model_id=$2`, f.key, graceModel)
		f.scanPartial(t, "other-model")
		f.check(t, false, false)
	})

	t.Run("partial scan cannot create grace retroactively", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t)
		f.exec(t, `DELETE FROM beichen_datasets WHERE credential_id=$1 AND kind='catalog'`, f.key)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-interval '1 hour'
WHERE credential_id=$1 AND model_id=$2`, f.key, graceModel)
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusServiceUnavailable))
		f.scanPartial(t, "other-model")
		f.check(t, false, false)
	})

	t.Run("partial scan preserves another model's grace", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t)
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusServiceUnavailable))
		f.exec(t, `UPDATE beichen_datasets SET last_success=now()-interval '24 hours',
catalog_complete_at=now()-interval '24 hours' WHERE credential_id=$1 AND kind='catalog'`, f.key)
		f.exec(t, `UPDATE provider_model_catalog SET last_seen_at=now()-interval '24 hours'
WHERE credential_id=$1 AND model_id=$2`, f.key, graceModel)
		f.scanPartial(t, "other-model")
		f.check(t, true, true)
	})

	t.Run("partial scan after a definitive denial does not restore the old model", func(t *testing.T) {
		f := newRefreshGraceFixture(t)
		f.price(t)
		f.scan(t, graceModel, nil)
		f.scan(t, graceModel, catalog.BeichenHTTPStatus(http.StatusForbidden))
		f.check(t, false, false)
		f.scanPartial(t, "other-model")
		f.check(t, false, false)
		f.scan(t, graceModel, nil)
		f.check(t, true, false)
	})
}
