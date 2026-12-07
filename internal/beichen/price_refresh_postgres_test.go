package beichen

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
)

const graceTestModel = "fixture-grace-price"

func resetGraceTestPrice(t *testing.T, ctx context.Context, db *sql.DB, key uuid.UUID) {
	t.Helper()
	execCatalogTestSQL(t, ctx, db, `DELETE FROM maintenance_state WHERE name IN
('beichen_price_grace/'||$1::text,'beichen_price_invalidation/'||$1::text)`, key)
	execCatalogTestSQL(t, ctx, db, `DELETE FROM beichen_panel_snapshots WHERE credential_id=$1`, key)
	execCatalogTestSQL(t, ctx, db, `DELETE FROM beichen_price_versions WHERE credential_id=$1`, key)
	execCatalogTestSQL(t, ctx, db, `DELETE FROM beichen_multiplier_versions WHERE credential_id=$1`, key)
}

func seedGraceTestPrice(t *testing.T, ctx context.Context, db *sql.DB, key uuid.UUID, age time.Duration) {
	t.Helper()
	resetGraceTestPrice(t, ctx, db, key)
	execCatalogTestSQL(t, ctx, db, `UPDATE provider_credentials
SET updated_at=clock_timestamp()-make_interval(secs=>$2::double precision+3600) WHERE id=$1`, key, age.Seconds())
	execCatalogTestSQL(t, ctx, db, `WITH rate AS (
  INSERT INTO beichen_multiplier_versions(credential_id,effective_at,multiplier,group_id,peak_enabled)
  VALUES($1,clock_timestamp()-make_interval(secs=>$2::double precision),0.6,5,false)
  RETURNING credential_id,id,effective_at
), quote AS (
  INSERT INTO beichen_panel_snapshots(credential_id,effective_at,credential_revision,group_id,expires_at,
    multiplier_version,model_pricing,credential_ciphertext_sha256)
  SELECT r.credential_id,r.effective_at,c.updated_at,5,r.effective_at+interval '20 minutes',r.id,
    jsonb_build_object($3::text,'{"input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"cache_write_price":0}'::jsonb),
    sha256(c.credential_ciphertext)
	  FROM rate r JOIN provider_credentials c ON c.id=r.credential_id
	)
	SELECT 1 FROM rate`,
		key, age.Seconds(), graceTestModel)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,effective_at,group_id,
  input_rate,output_rate,cache_read_rate,cache_write_rate)
SELECT credential_id,$2,'upstream','base','panel',effective_at,5,2000000,4000000,0,0
FROM beichen_multiplier_versions WHERE credential_id=$1 AND group_id=5`, key, graceTestModel)
	execCatalogTestSQL(t, ctx, db, `INSERT INTO beichen_datasets(credential_id,kind,last_success,last_error)
SELECT credential_id,'billing',effective_at,NULL FROM beichen_multiplier_versions
WHERE credential_id=$1 AND group_id=5
ON CONFLICT(credential_id,kind) DO UPDATE SET last_success=EXCLUDED.last_success,last_error=NULL`, key)
}

func saveGraceFailure(t *testing.T, ctx context.Context, db *sql.DB, key uuid.UUID, failure error) {
	t.Helper()
	var revision time.Time
	if err := db.QueryRowContext(ctx, `SELECT updated_at FROM provider_credentials WHERE id=$1`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveBillingObservation(ctx, tx, key, revision, billingInfo{}, failure, 0, panelQuote{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func graceTestActive(t *testing.T, ctx context.Context, db *sql.DB, key uuid.UUID) bool {
	t.Helper()
	var active bool
	if err := db.QueryRowContext(ctx, `SELECT `+beichensql.PriceGraceSQL+`
FROM (SELECT $1::uuid AS credential_id,$2::text AS model_id) k
LEFT JOIN provider_credentials c ON c.id=k.credential_id
CROSS JOIN LATERAL (`+beichensql.KeyEvidenceSQL+` WHERE c.id=k.credential_id) e
`+beichensql.PanelQuoteJoinsSQL,
		key, graceTestModel).Scan(&active); err != nil {
		t.Fatal(err)
	}
	return active
}

func TestBeichenPriceGraceRejectsDefinitiveAndEarlyFailuresPostgres(t *testing.T) {
	ctx, db, _, _, keys := newActionsPostgres(t)
	key := keys[0]

	t.Run("expired transient", func(t *testing.T) {
		seedGraceTestPrice(t, ctx, db, key, 24*time.Hour)
		saveGraceFailure(t, ctx, db, key, errors.New(`HTTP 503`))
		if !graceTestActive(t, ctx, db, key) {
			t.Fatal("expired quote with a recorded transient failure should be usable")
		}
	})

	t.Run("unexpired transient", func(t *testing.T) {
		seedGraceTestPrice(t, ctx, db, key, time.Minute)
		saveGraceFailure(t, ctx, db, key, errors.New(`HTTP 503`))
		if graceTestActive(t, ctx, db, key) {
			t.Fatal("an unexpired quote must not enter price grace before expiry")
		}
	})

	t.Run("legacy stale multiplier", func(t *testing.T) {
		seedGraceTestPrice(t, ctx, db, key, 24*time.Hour)
		execCatalogTestSQL(t, ctx, db, `UPDATE beichen_multiplier_versions SET stale_at=clock_timestamp()-interval '12 hours'
WHERE credential_id=$1`, key)
		saveGraceFailure(t, ctx, db, key, errors.New(`HTTP 503`))
		if graceTestActive(t, ctx, db, key) {
			t.Fatal("legacy stale multiplier evidence must not be revived by a later 503")
		}
	})

	t.Run("definitive then transient", func(t *testing.T) {
		seedGraceTestPrice(t, ctx, db, key, 24*time.Hour)
		saveGraceFailure(t, ctx, db, key, errPanelRulesConflict)
		saveGraceFailure(t, ctx, db, key, errors.New(`HTTP 503`))
		if graceTestActive(t, ctx, db, key) {
			t.Fatal("a later 503 must not revive a definitively invalidated quote")
		}
		var invalidated bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM maintenance_state
WHERE name='beichen_price_invalidation/'||$1::text)`, key).Scan(&invalidated); err != nil || !invalidated {
			t.Fatalf("definitive refusal must remain recorded: %t (%v)", invalidated, err)
		}
	})

	t.Run("explicit 403", func(t *testing.T) {
		seedGraceTestPrice(t, ctx, db, key, 24*time.Hour)
		saveGraceFailure(t, ctx, db, key, catalog.BeichenHTTPStatus(http.StatusForbidden))
		saveGraceFailure(t, ctx, db, key, errors.New(`HTTP 503`))
		if graceTestActive(t, ctx, db, key) {
			t.Fatal("an explicit refusal must remain blocking through a later 503")
		}
	})
}
