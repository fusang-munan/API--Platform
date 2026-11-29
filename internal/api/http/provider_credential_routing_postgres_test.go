package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func deactivateProviderCredentialHTTP(t *testing.T, f *usageHTTPFixture, token string, provider, credential uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v1/teacher/providers/" + provider.String() + "/credentials/" + credential.String()
	return writeProviderRoutingHTTP(f, token, http.MethodPatch, path, `{"status":"inactive"}`)
}

func writeProviderRoutingHTTP(f *usageHTTPFixture, token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "https://school.example"+path, strings.NewReader(body)).WithContext(f.ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

func TestBeichenProviderDeletesRetainReconciliationEvidenceHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, token := f.account(t, "teacher")
	var providerID uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, "SELECT id FROM providers WHERE base_url='https://api.beichenapi.com'").Scan(&providerID); err != nil {
		t.Fatal(err)
	}
	first, second := uuid.New(), uuid.New()
	beijing := time.FixedZone("UTC+8", 8*60*60)
	day := time.Now().In(beijing).AddDate(0, 0, -1).Format("2006-01-02")
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$3,'historical key','fixture',$4::date::timestamp AT TIME ZONE 'Asia/Shanghai',now()),
      ($2,$3,'replacement key','fixture',now(),now())`, first, second, providerID, day)
	f.exec(t, `INSERT INTO beichen_key_usage_days(credential_id,key_digest,website_key_id,day,fetched_at,unit,daily_usage,raw_website_pages)
VALUES($1,sha256('fixture'::bytea),41,$2::date,now(),'CNY','{"requests":1,"actual_cost":0.25}','fixture')`, first, day)
	f.exec(t, `INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,upstream_user_id,page,confirmed_through)
VALUES($1,now(),41,13,3,now())`, first)
	f.exec(t, `INSERT INTO beichen_receipt_scan_progress(credential_id,checkpoint) VALUES($1,'{"page":3}')`, first)
	f.exec(t, `INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,provider_id,credential_id,channel,
 model,occurred_at,actual_cost,currency,billing_type,cost_details)
VALUES(13,100,41,$1,$2,'CC1','old-website-model',($3::date::timestamp AT TIME ZONE 'Asia/Shanghai')+'1 hour'::interval,
  0.25,'CNY',0,'{}')`, providerID, first, day)
	path := "/api/v1/teacher/providers/" + providerID.String()
	for _, target := range []string{path + "/credentials/" + first.String(), path, path} {
		w := writeProviderRoutingHTTP(f, token, http.MethodDelete, target, "")
		if w.Code < 200 || w.Code >= 300 {
			t.Fatalf("retire %s: %d %s", target, w.Code, w.Body.String())
		}
	}
	var retained bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT
 (SELECT status='inactive' FROM providers WHERE id=$1) AND
 (SELECT count(*)=2 FROM provider_credentials WHERE id IN ($2,$3) AND status='inactive' AND retired_at IS NOT NULL) AND
 EXISTS (SELECT 1 FROM beichen_key_usage_days WHERE credential_id=$2 AND website_key_id=41) AND
 EXISTS (SELECT 1 FROM beichen_usage_checkpoints WHERE credential_id=$2 AND page=3) AND
 EXISTS (SELECT 1 FROM beichen_receipt_scan_progress WHERE credential_id=$2 AND checkpoint->>'page'='3') AND
 EXISTS (SELECT 1 FROM beichen_upstream_usage_rows WHERE provider_id=$1 AND credential_id=$2 AND upstream_key_id=41)`,
		providerID, first, second).Scan(&retained); err != nil || !retained {
		t.Fatalf("soft retirement dropped financial evidence: %t, %v", retained, err)
	}
	w := f.get(path+"/beichen/reconciliation?range=all", token)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "old-website-model") ||
		!strings.Contains(w.Body.String(), `"website_key_ids":[41]`) || !strings.Contains(w.Body.String(), `"actual_cost":"0.25"`) {
		t.Fatalf("retired provider history unreachable: %d %s", w.Code, w.Body.String())
	}
}

func TestProviderCredentialDeactivateProtectsLastUsableRouteHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	teacher, token := f.account(t, "teacher")
	ciphertext, err := f.manager.EncryptCredential("fixture-provider-key")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("ordinary provider key", func(t *testing.T) {
		provider, first, second := uuid.New(), uuid.New(), uuid.New()
		uniqueModel, sharedModel, brokenModel, otherModel := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		otherProvider, otherKey := uuid.New(), uuid.New()
		f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at) VALUES
($1,'Routing guard','https://routing-guard.example.test',now(),now()),
($2,'Unaffected provider','https://unaffected.example.test',now(),now())`, provider, otherProvider)
		f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at) VALUES
($1,$3,'first',$5,now(),now()),($2,$3,'second',$5,now(),now()),($4,$6,'other',$5,now(),now())`,
			first, second, provider, otherKey, ciphertext, otherProvider)
		f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at) VALUES
($1,'routing-unique','Unique','active',1000,now(),now()),
($2,'routing-shared','Shared','active',1000,now(),now()),
($3,'routing-other','Other','active',1000,now(),now()),
($4,'routing-broken','Broken','active',1000,now(),now())`, uniqueModel, sharedModel, otherModel, brokenModel)
		f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,status,priority,created_at,updated_at) VALUES
(gen_random_uuid(),$1,$3,$4,'routing-unique','openai_responses','active',1,now(),now()),
(gen_random_uuid(),$2,$3,$4,'routing-shared','openai_responses','active',1,now(),now()),
(gen_random_uuid(),$2,$3,$5,'routing-shared','openai_compatible','active',2,now(),now()),
(gen_random_uuid(),$6,$7,$8,'routing-other','openai_responses','active',1,now(),now()),
(gen_random_uuid(),$9,$3,$4,'routing-broken','openai_responses','active',1,now(),now())`,
			uniqueModel, sharedModel, provider, first, second, otherModel, otherProvider, otherKey, brokenModel)
		f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at) VALUES
(gen_random_uuid(),$1,$2,'routing-unique',now(),now(),now(),now()),
(gen_random_uuid(),$1,$2,'routing-shared',now(),now(),now(),now()),
(gen_random_uuid(),$1,$3,'routing-shared',now(),now(),now(),now()),
(gen_random_uuid(),$4,$5,'routing-other',now(),now(),now(),now())`,
			provider, first, second, otherProvider, otherKey)

		path := "/api/v1/teacher/providers/" + provider.String()
		keyPath := path + "/credentials/" + first.String()
		for _, w := range []*httptest.ResponseRecorder{
			deactivateProviderCredentialHTTP(t, f, token, provider, first),
			writeProviderRoutingHTTP(f, token, http.MethodDelete, keyPath, ""),
			writeProviderRoutingHTTP(f, token, http.MethodPatch, path, `{"credentials":[{"id":"`+first.String()+`","remove":true}]}`),
		} {
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"MODEL_ROUTING_REQUIRED"`) ||
				!strings.Contains(w.Body.String(), "routing-unique") || strings.Contains(w.Body.String(), "routing-shared") ||
				strings.Contains(w.Body.String(), "routing-other") || strings.Contains(w.Body.String(), "routing-broken") {
				t.Fatalf("last-route conflict is not isolated: %d %s", w.Code, w.Body.String())
			}
		}
		w := writeProviderRoutingHTTP(f, token, http.MethodDelete, path, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "MODEL_ROUTING_REQUIRED") ||
			!strings.Contains(w.Body.String(), "routing-unique") || !strings.Contains(w.Body.String(), "routing-shared") ||
			strings.Contains(w.Body.String(), "routing-other") || strings.Contains(w.Body.String(), "routing-broken") {
			t.Fatalf("provider removal reported wrong models: %d %s", w.Code, w.Body.String())
		}
		var unchanged bool
		if err := f.db.QueryRowContext(f.ctx, `SELECT
  (SELECT status='active' FROM provider_credentials WHERE id=$1) AND
  (SELECT status='active' FROM models WHERE id=$2) AND
  (SELECT status='active' FROM provider_model_catalog WHERE credential_id=$1 AND model_id='routing-unique') AND
  (SELECT count(*)=4 FROM model_bindings WHERE provider_id=$3 AND status='active') AND
  (SELECT status='active' FROM provider_credentials WHERE id=$4)`, first, uniqueModel, provider, otherKey).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("failed key change altered routes: %t (%v)", unchanged, err)
		}
		f.exec(t, `UPDATE models SET status='inactive' WHERE id=$1`, uniqueModel)
		w = deactivateProviderCredentialHTTP(t, f, token, provider, first)
		if w.Code != http.StatusOK {
			t.Fatalf("unrelated broken route blocked a change with a healthy alternative: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("beichen provider key", func(t *testing.T) {
		var provider uuid.UUID
		if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM providers
WHERE lower(btrim(base_url)) IN ('https://api.beichenapi.com','https://api.beichenapi.com/','https://api.beichenapi.com/v1','https://api.beichenapi.com/v1/')`).Scan(&provider); err != nil {
			t.Fatal(err)
		}
		key, model := uuid.New(), uuid.New()
		const upstream = "beichen-routing-unique"
		f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'routing school key',$3,now(),now())`, key, provider, ciphertext)
		f.exec(t, `INSERT INTO beichen_datasets(credential_id,kind,last_success) VALUES($1,'catalog',now())`, key)
		f.exec(t, `INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
VALUES($1,'G3',sha256('routing-school-key'::bytea),false)`, key)
		f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,$2,'School route','active',1000,now(),now())`, model, upstream)
		f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,catalog_source,last_seen_at,synced_at,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,'key',now(),now(),now(),now())`, provider, key, upstream)
		f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,status,priority,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3,$4,'openai_responses','active',1,now(),now())`, model, provider, key, upstream)
		f.exec(t, `INSERT INTO beichen_price_versions(credential_id,model,track,basis,source,actor_id,input_rate,output_rate,cache_read_rate,cache_write_rate)
VALUES($1,$2,'school','manual','teacher',$3,1000000,1000000,1000000,1000000)`, key, upstream, teacher)

		w := deactivateProviderCredentialHTTP(t, f, token, provider, key)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "MODEL_ROUTING_REQUIRED") ||
			!strings.Contains(w.Body.String(), upstream) {
			t.Fatalf("beichen last route was not protected: %d %s", w.Code, w.Body.String())
		}
		var unchanged bool
		if err := f.db.QueryRowContext(f.ctx, `SELECT
  (SELECT status='active' FROM provider_credentials WHERE id=$1) AND
  (SELECT status='active' FROM provider_model_catalog WHERE credential_id=$1 AND model_id=$2) AND
  (SELECT status='active' FROM model_bindings WHERE credential_id=$1 AND model_id=$3)`, key, upstream, model).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("failed beichen key change altered routes: %t (%v)", unchanged, err)
		}
	})

	t.Run("provider and binding revocations share the model lock", func(t *testing.T) {
		primary, backup, primaryKey, backupKey := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		model, backupBinding := uuid.New(), uuid.New()
		f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at) VALUES
($1,'Concurrent primary','https://primary.example.test',now(),now()),
($2,'Concurrent backup','https://backup.example.test',now(),now())`, primary, backup)
		f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at) VALUES
($1,$3,'primary',$5,now(),now()),($2,$4,'backup',$5,now(),now())`, primaryKey, backupKey, primary, backup, ciphertext)
		f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
VALUES($1,'routing-concurrent','Concurrent','active',1000,now(),now())`, model)
		f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,upstream_model_name,adapter,priority,created_at,updated_at) VALUES
(gen_random_uuid(),$1,$2,$4,'routing-concurrent','openai_compatible',1,now(),now()),
($6,$1,$3,$5,'routing-concurrent','openai_responses',1,now(),now())`, model, primary, backup, primaryKey, backupKey, backupBinding)
		f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at) VALUES
(gen_random_uuid(),$1,$3,'routing-concurrent',now(),now(),now(),now()),
(gen_random_uuid(),$2,$4,'routing-concurrent',now(),now(),now(),now())`, primary, backup, primaryKey, backupKey)

		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, path := range []string{"/api/v1/teacher/providers/" + primary.String(), "/api/v1/teacher/model-bindings/" + backupBinding.String()} {
			go func() {
				<-start
				results <- writeProviderRoutingHTTP(f, token, http.MethodPatch, path, `{"status":"inactive"}`)
			}()
		}
		close(start)
		counts := make(map[int]int)
		for range 2 {
			w := <-results
			counts[w.Code]++
			if w.Code == http.StatusConflict && (!strings.Contains(w.Body.String(), "MODEL_ROUTING_REQUIRED") ||
				!strings.Contains(w.Body.String(), "routing-concurrent")) {
				t.Fatalf("concurrent last-route conflict: %s", w.Body.String())
			}
		}
		if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != 1 {
			t.Fatalf("exactly one concurrent revocation must succeed: %v", counts)
		}
	})
}
