package beichen

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func probeReviewFixture(t *testing.T) (context.Context, *sql.DB, *Service, uuid.UUID, []uuid.UUID) {
	t.Helper()
	ctx, db, provider, _, keys := newActionsPostgres(t)
	secret := []byte(strings.Repeat("a", 32))
	manager, err := security.NewManager(secret, secret, secret, secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for i, label := range []string{"fixture-first", "fixture-second"} {
		ciphertext, err := manager.EncryptCredential(label)
		if err != nil {
			t.Fatal(err)
		}
		execTestSQL(t, ctx, db, `UPDATE provider_credentials SET credential_ciphertext=$2,updated_at=clock_timestamp()-interval '2 hours'
WHERE id=$1`, keys[i], ciphertext)
		execTestSQL(t, ctx, db, `INSERT INTO provider_model_catalog
(id,provider_id,credential_id,model_id,supported_protocols,last_seen_at,synced_at,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,'fixture-model',ARRAY['openai_compatible'],clock_timestamp(),now(),now(),now())`, provider, keys[i])
	}
	return ctx, db, New(db, manager), provider, keys[:2]
}

func TestReviewProbeBackoffContinuesHealthyKeyPostgres(t *testing.T) {
	ctx, _, service, provider, keys := probeReviewFixture(t)
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "30")
	var requestsMu sync.Mutex
	requests := make(map[string]int)
	service.probeClient.Transport = panelTransport(func(req *http.Request) (*http.Response, error) {
		key := req.Header.Get("Authorization")
		requestsMu.Lock()
		requests[key]++
		requestsMu.Unlock()
		if key == "Bearer fixture-first" {
			response := scanResponse(http.StatusPaymentRequired, `{"error":{"message":"fixture limit"}}`)
			response.Header = http.Header{"Retry-After": []string{"600"}}
			return response, nil
		}
		return scanResponse(http.StatusOK, `{"choices":[{}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil
	})
	if _, err := service.RequestProbes(ctx, provider); err != nil {
		t.Fatal(err)
	}
	job, err := service.claimProbeJob(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	service.runProbeJob(ctx, job)
	view, err := service.LatestProbes(ctx, provider)
	if err != nil || view.Run.State != "failed" || view.Run.ErrorCode == nil || *view.Run.ErrorCode != "retry_after" ||
		view.Run.NextAttempt == nil || time.Until(*view.Run.NextAttempt) < 9*time.Minute {
		t.Fatalf("upstream delay did not defer the rest of the sweep: %+v %v", view.Run, err)
	}
	if len(view.Results) != 2 || !slices.ContainsFunc(view.Results, func(result ProbeResult) bool {
		return result.CredentialID == keys[1] && result.StatusCode == http.StatusOK
	}) {
		t.Fatalf("healthy Key did not finish: %+v", view.Results)
	}
	if !slices.ContainsFunc(view.Results, func(result ProbeResult) bool {
		return result.CredentialID == keys[0] && result.StatusCode == http.StatusPaymentRequired
	}) {
		t.Fatalf("the deferred Key's real response was not retained: %+v", view.Results)
	}
	if _, err := service.claimProbeJob(ctx, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a worker reclaimed a deferred job early: %v", err)
	}
	requestsMu.Lock()
	defer requestsMu.Unlock()
	if len(requests) != 2 || requests["Bearer fixture-first"] != 1 || requests["Bearer fixture-second"] != 1 {
		t.Fatalf("a deferred credential was retried early or a healthy one was skipped: %v", requests)
	}
}

func TestReviewProbeDropsOldGroupResultAndSchedulesFreshProbePostgres(t *testing.T) {
	ctx, db, service, provider, keys := probeReviewFixture(t)
	key := keys[0]
	execTestSQL(t, ctx, db, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier,effective_at,group_id)
VALUES($1,1,clock_timestamp()-interval '1 hour',11)`, key)
	job, err := service.claimProbeJob(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	targets, _, err := service.listProbeTargets(ctx, job)
	if err != nil || len(targets) != 2 {
		t.Fatalf("expected both initial probe targets: %d %v", len(targets), err)
	}
	target := targets[0]
	if target.credential != key {
		target = targets[1]
	}
	var dispatched time.Time
	if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&dispatched); err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, ctx, db, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,duration_ms,checked_at,last_passed_at)
VALUES($1,$2,$3,$4,200,0,$5,$5)`, provider, key, target.model, target.protocol, dispatched)
	execTestSQL(t, ctx, db, `INSERT INTO beichen_multiplier_versions(credential_id,multiplier,effective_at,group_id)
VALUES($1,1,clock_timestamp(),12)`, key)
	execTestSQL(t, ctx, db, "UPDATE provider_model_catalog SET last_seen_at=clock_timestamp() WHERE credential_id=$1", key)
	if err := service.saveProbeBatch(ctx, job, []probeObservation{
		{target: target, checkedAt: dispatched, statusCode: http.StatusForbidden, errorCode: "GROUP_NOT_ALLOWED"},
	}); err != nil {
		t.Fatal(err)
	}
	var group int64
	var state string
	err = db.QueryRowContext(ctx, `SELECT e.group_id,e.group_status FROM (`+catalog.BeichenKeyEvidenceSQL+` WHERE c.id=$1) e`,
		key).Scan(&group, &state)
	if err != nil || group != 12 || state != "assigned" {
		t.Fatalf("late group A probe blocked group B: group=%d state=%s err=%v", group, state, err)
	}
	targets, _, err = service.listProbeTargets(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range targets {
		if current.credential == key && current.evidenceAt.After(target.evidenceAt) {
			return
		}
	}
	t.Fatal("a recent success from the old group prevented a new probe")
}

func TestReviewGroupGapInvalidatesEarlierEvidencePostgres(t *testing.T) {
	ctx, db, _, _, keys := probeReviewFixture(t)
	key := keys[0]
	var revision time.Time
	if err := db.QueryRowContext(ctx, "SELECT updated_at FROM provider_credentials WHERE id=$1", key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	observe := func(group int64, at time.Time) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if accepted, err := saveConfirmedKeyBinding(ctx, tx, key, websiteKeyBindingObservation{
			KeyID: 41, GroupID: &group, CheckedAt: at, Revision: revision,
		}, false); !accepted || err != nil {
			t.Fatalf("group %d observation rejected: %v", group, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	first := revision.Add(time.Minute)
	cleared, restored := first.Add(time.Minute), first.Add(2*time.Minute)
	observe(11, first)
	observe(0, cleared)
	observe(11, restored)
	observe(11, restored.Add(time.Minute))
	var evidence time.Time
	var group int64
	if err := db.QueryRowContext(ctx, `SELECT e.group_id,e.evidence_since
FROM (`+catalog.BeichenKeyEvidenceSQL+` WHERE c.id=$1) e`, key).Scan(&group, &evidence); err != nil ||
		group != 11 || !evidence.Equal(restored) {
		t.Fatalf("a temporary removal did not advance the group's evidence boundary: %d %v %v", group, evidence, err)
	}
}

func TestReviewSwitchIgnoresDeniedBackupPostgres(t *testing.T) {
	ctx, db, service, provider, keys := probeReviewFixture(t)
	model := uuid.New()
	execTestSQL(t, ctx, db, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,'fixture-school','Fixture school','active',1000,now(),now())`, model)
	execTestSQL(t, ctx, db, `INSERT INTO model_bindings
(id,model_id,provider_id,credential_id,upstream_model_name,adapter,status,priority,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,'fixture-model','openai_compatible','active',10,now(),now()),
      (gen_random_uuid(),$1,$2,$4,'fixture-model','openai_responses','active',10,now(),now())`, model, provider, keys[0], keys[1])
	execTestSQL(t, ctx, db, `INSERT INTO maintenance_state(id,name,last_error,created_at,updated_at)
SELECT gen_random_uuid(),'beichen_group_denial/'||id::text,
  jsonb_build_object('code','GROUP_NOT_ALLOWED','credential_revision',updated_at)::text,now(),now()
FROM provider_credentials WHERE id=$1`, keys[1])
	view, err := service.ChannelSwitch(ctx, provider, CredentialSwitch{From: keys[0]})
	if err != nil || len(view.Models) != 1 || !view.Models[0].LosesLastRoute || view.Models[0].ReadyCount != 1 {
		t.Fatalf("denied backup hid loss of the final ready route: %+v %v", view.Models, err)
	}
}

func TestReviewCredentialHealthTracksCurrentCatalogEvidencePostgres(t *testing.T) {
	ctx, db, service, provider, keys := probeReviewFixture(t)
	key := keys[0]
	execTestSQL(t, ctx, db, `INSERT INTO beichen_datasets(credential_id,kind,last_success)
VALUES($1,'catalog',clock_timestamp()-interval '31 minutes')`, key)
	health := func() CredentialHealth {
		t.Helper()
		view, err := service.Overview(ctx, provider, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, credential := range view.Credentials {
			if credential.CredentialID == key {
				return credential.Health
			}
		}
		t.Fatal("missing fixture credential")
		return CredentialHealth{}
	}
	if got := health(); got.Catalog.State != "pending" {
		t.Fatalf("stale scan was presented as read: %+v", got)
	}
	service.client.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return scanResponse(http.StatusUnauthorized, `{"error":{"message":"fixture rejection"}}`), nil
	})
	if _, err := service.runJob(ctx, syncJob{provider: provider, credential: key, kind: "catalog"}, true); err == nil {
		t.Fatal("401 scan unexpectedly succeeded")
	}
	if got := health(); got.Credential.State != "unavailable" {
		t.Fatalf("a page-specific authentication rejection did not affect health: %+v", got)
	}
	execTestSQL(t, ctx, db, "UPDATE provider_credentials SET updated_at=clock_timestamp() WHERE id=$1", key)
	if got := health(); got.Credential.State != "available" {
		t.Fatalf("the old authentication rejection affected a replacement credential: %+v", got)
	}
}
