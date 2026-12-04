package dataplane_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func (f lifecycleFixture) addGatewayModel(t *testing.T, baseURL, adapter string) (model, binding, provider, credential uuid.UUID) {
	t.Helper()
	model, binding, provider, credential = uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ciphertext, err := f.manager.EncryptCredential("fixture-upstream-credential")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
		VALUES($1,'connection-model','Connection model','active',1250,now(),now())`, model)
	f.exec(t, `INSERT INTO providers(id,name,base_url,created_at,updated_at)
		VALUES($1,'Lifecycle upstream',$2,now(),now())`, provider, baseURL)
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
		VALUES($1,$2,'Fixture',$3,now(),now())`, credential, provider, ciphertext)
	f.exec(t, `INSERT INTO provider_model_catalog(id,provider_id,credential_id,model_id,last_seen_at,synced_at,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,'upstream-connection-model',now(),now(),now(),now())`, provider, credential)
	f.exec(t, `INSERT INTO model_bindings(id,model_id,provider_id,credential_id,adapter,upstream_model_name,created_at,updated_at)
		VALUES($1,$2,$3,$4,$5,'upstream-connection-model',now(),now())`, binding, model, provider, credential, adapter)
	return model, binding, provider, credential
}

func (f lifecycleFixture) addGrant(t *testing.T, key, model uuid.UUID) {
	t.Helper()
	f.exec(t, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`, key, model)
}

func TestKeyGatewayAccessPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, adapter, path, frame string
		revoke                     func(*testing.T, lifecycleFixture, uuid.UUID, uuid.UUID)
		idle                       bool
	}{
		{"inactive Responses", "openai_responses", "/v1/responses", `{"type":"response.create","model":"connection-model","input":"fixture"}`,
			func(t *testing.T, f lifecycleFixture, key, _ uuid.UUID) {
				if err := f.service.DeactivateKeyAsMentor(f.ctx, f.mentor, key, ""); err != nil {
					t.Fatal(err)
				}
			}, false},
		{"rotated Realtime", "openai_realtime", "/v1/realtime?model=connection-model", `{"type":"session.update","session":{}}`,
			func(t *testing.T, f lifecycleFixture, key, _ uuid.UUID) {
				if _, err := f.service.RegenerateAPIKey(f.ctx, f.student, key); err != nil {
					t.Fatal(err)
				}
			}, false},
		{"removed and re-added Responses grant", "openai_responses", "/v1/responses", `{"type":"response.create","model":"connection-model","input":"fixture"}`,
			func(t *testing.T, f lifecycleFixture, _ uuid.UUID, model uuid.UUID) {
				if err := f.service.SetProjectModelGrant(f.ctx, f.mentor, f.student, f.project, model, false, false, "fixture revocation"); err != nil {
					t.Fatal(err)
				}
				if err := f.service.SetProjectModelGrant(f.ctx, f.mentor, f.student, f.project, model, false, true, "fixture regrant"); err != nil {
					t.Fatal(err)
				}
			}, false},
		{"disabled student identity on idle Realtime", "openai_realtime", "/v1/realtime?model=connection-model", `{"type":"session.update","session":{}}`,
			func(t *testing.T, f lifecycleFixture, _, _ uuid.UUID) {
				f.exec(t, `UPDATE student_profiles SET status='disabled' WHERE user_id=$1`, f.student)
			}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLifecycleFixture(t)
			key := f.addKey(t, f.project, f.student, "Socket", domain.KeyActive, lifecycleLegacyKey)
			var frames atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upgrader := websocket.Upgrader{}
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					frames.Add(1)
					if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"fixture.ack"}`)); err != nil {
						return
					}
				}
			}))
			defer upstream.Close()
			model, _, _, _ := f.addGatewayModel(t, upstream.URL, tc.adapter)
			f.addGrant(t, key, model)
			dataplane.UseGatewayWebSocketFixture(f.gateway, upstream)
			finished := make(chan struct{})
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(finished)
				f.gateway.ServeHTTP(w, r)
			}))
			defer gateway.Close()
			header := http.Header{"Authorization": {"Bearer " + lifecycleLegacyKey}}
			conn, _, err := websocket.DefaultDialer.DialContext(f.ctx, "ws"+strings.TrimPrefix(gateway.URL, "http")+tc.path, header)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := conn.WriteMessage(websocket.TextMessage, []byte(tc.frame)); err != nil {
				t.Fatal(err)
			}
			if _, body, err := conn.ReadMessage(); err != nil || string(body) != `{"type":"fixture.ack"}` {
				t.Fatalf("valid connection did not reach the fixture upstream: %q (%v)", body, err)
			}
			tc.revoke(t, f, key, model)
			if !tc.idle && tc.adapter == "openai_responses" {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(tc.frame))
			}
			for {
				_, body, err := conn.ReadMessage()
				if err == nil && strings.Contains(string(body), `"type":"error"`) && tc.adapter == "openai_responses" {
					continue // Generation checks the current grant before the next periodic check.
				}
				if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
					t.Fatalf("revoked socket was not closed with policy violation: %q (%v)", body, err)
				}
				break
			}
			if got := frames.Load(); got != 1 {
				t.Fatalf("revoked socket forwarded %d frames, want only the first", got)
			}
			select {
			case <-finished:
			case <-f.ctx.Done():
				t.Fatal("gateway did not finish closing the revoked socket")
			}
		})
	}

	t.Run("closed identity or project denies catalog entry; unrelated Key still works", func(t *testing.T) {
		f := newLifecycleFixture(t)
		key := f.addKey(t, f.project, f.student, "Catalog", domain.KeyActive, lifecycleLegacyKey)
		otherProject := f.addProject(t, "Other project", f.student)
		const otherSecret = "fixture-other-key"
		otherKey := f.addKey(t, otherProject, f.student, "Other", domain.KeyActive, otherSecret)
		model, _, _, _ := f.addGatewayModel(t, "http://fixture.invalid", "openai_responses")
		f.addGrant(t, key, model)
		f.addGrant(t, otherKey, model)
		ciphertext, err := f.manager.EncryptAPIKey(lifecycleLegacyKey)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE api_keys SET key_ciphertext=$2 WHERE id=$1`, key, ciphertext)
		f.exec(t, `UPDATE project_members SET monthly_credit_quota_milli=0 WHERE project_id=$1 AND user_id=$2`, f.project, f.student)
		f.exec(t, `INSERT INTO project_member_month_credit_buckets(id,project_id,user_id,month,quota_milli,charged_milli,
			charged_milli_remainder,pending_milli,created_at,updated_at)
			VALUES(gen_random_uuid(),$1,$2,$3,10000,1234,0.5,1000,now(),now())`, otherProject, f.student, usage.Month(time.Now()))
		for _, path := range []string{"/v1/models", "/v1/models?include_unavailable=1", "/v1/codex/model_catalog"} {
			got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, path, lifecycleLegacyKey, "")
			if got.Code != 200 || (strings.HasPrefix(path, "/v1/models") && !strings.Contains(got.Body.String(), "connection-model")) {
				t.Fatalf("authorized catalog status %d", got.Code)
			}
		}
		for _, check := range []struct {
			disable, restore string
			id               uuid.UUID
		}{
			{"UPDATE student_profiles SET status='disabled' WHERE user_id=$1", "UPDATE student_profiles SET status='active' WHERE user_id=$1", f.student},
			{"UPDATE users SET status='disabled' WHERE id=$1", "UPDATE users SET status='active' WHERE id=$1", f.student},
			{"UPDATE organizations SET status='inactive' WHERE id=$1", "UPDATE organizations SET status='active' WHERE id=$1", f.org},
			{"UPDATE projects SET status='inactive' WHERE id=$1", "UPDATE projects SET status='active' WHERE id=$1", f.project},
		} {
			f.exec(t, check.disable, check.id)
			want := 200
			if check.id == f.student {
				want = 401
			}
			for _, path := range []string{"/v1/models?include_unavailable=1", "/v1/codex/model_catalog"} {
				got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, path, lifecycleLegacyKey, "")
				if got.Code != want {
					t.Fatalf("revoked scope exposed %s: status=%d", path, got.Code)
				}
				if want == 200 && strings.HasPrefix(path, "/v1/models") && !strings.Contains(got.Body.String(), `"data":[]`) {
					t.Fatal("inactive project still exposed a model list")
				}
			}
			if check.id == f.project {
				if got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, "/v1/models", otherSecret, ""); got.Code != 200 || !strings.Contains(got.Body.String(), "connection-model") {
					t.Fatalf("unrelated project lost access: %d", got.Code)
				}
				detail, err := f.service.StudentAPIKey(f.ctx, f.student, key)
				if err != nil || detail.AccessActive == nil || *detail.AccessActive || detail.APIKey != nil {
					t.Fatalf("inactive project returned live material or lost history: %v", err)
				}
				rows, err := f.service.StudentAPIKeys(f.ctx, f.student)
				if err != nil || len(rows) != 2 {
					t.Fatalf("one inactive project broke the Key list: count=%d err=%v", len(rows), err)
				}
				for _, row := range rows {
					ownerView, err := f.service.StudentAPIKey(f.ctx, f.student, uuid.MustParse(row.ID))
					if err != nil || row.APIKey != nil || row.AvailableEffective == nil || row.MemberUsedCredits == nil ||
						ownerView.AvailableEffective == nil || *row.AvailableEffective != *ownerView.AvailableEffective {
						t.Fatalf("Key list and detail balances disagree: %v", err)
					}
					if row.ID == key.String() && (*row.AvailableEffective != "0.000" || *row.MemberUsedCredits != "0.000") {
						t.Fatal("member's real zero quota was omitted")
					}
					if row.ID == otherKey.String() && (*row.AvailableEffective != "7.7655" || *row.MemberUsedCredits != "1.2345" ||
						row.AccessActive == nil || !*row.AccessActive) {
						t.Fatal("independent project lost access or fractional balances")
					}
				}
			}
			f.exec(t, check.restore, check.id)
		}
		if _, err := f.service.StudentAPIKey(f.ctx, f.student, uuid.New()); domain.ErrorCode(err) != domain.CodeNotFound {
			t.Fatalf("missing detail returned the wrong error: %v", err)
		}
		rows, err := f.service.StudentAPIKeys(f.ctx, f.student)
		if err != nil || len(rows) != 2 {
			t.Fatalf("missing detail affected the normal list: count=%d err=%v", len(rows), err)
		}
	})
}

func TestKeyResponsesBeforeFirstFramePostgres(t *testing.T) {
	for _, action := range []string{"deactivate", "reset", "disable-student"} {
		t.Run(action, func(t *testing.T) {
			f := newLifecycleFixture(t)
			key := f.addKey(t, f.project, f.student, "Pre-frame", domain.KeyActive, lifecycleLegacyKey)
			server := httptest.NewServer(f.gateway)
			defer server.Close()
			conn, _, err := websocket.DefaultDialer.DialContext(f.ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses",
				http.Header{"Authorization": {"Bearer " + lifecycleLegacyKey}})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			switch action {
			case "deactivate":
				if err := f.service.DeactivateKeyAsMentor(f.ctx, f.mentor, key, ""); err != nil {
					t.Fatal(err)
				}
			case "reset":
				if _, err := f.service.RegenerateAPIKey(f.ctx, f.student, key); err != nil {
					t.Fatal(err)
				}
			case "disable-student":
				f.exec(t, `UPDATE student_profiles SET status='disabled' WHERE user_id=$1`, f.student)
			}
			started := time.Now()
			if got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, "/v1/models", lifecycleLegacyKey, ""); got.Code != http.StatusUnauthorized {
				t.Fatalf("new request with revoked access returned %d", got.Code)
			}
			if err := conn.SetReadDeadline(started.Add(2500 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			_, _, err = conn.ReadMessage()
			elapsed := time.Since(started)
			if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
				t.Fatalf("pre-frame Responses stayed open for %s after %s: %v", elapsed.Round(time.Millisecond), action, err)
			}
			t.Logf("policy close after %s", elapsed.Round(time.Millisecond))
		})
	}
}

func TestKeyVideoResourceOwnershipPostgres(t *testing.T) {
	f := newLifecycleFixture(t)
	key := f.addKey(t, f.project, f.student, "Owner", domain.KeyActive, lifecycleLegacyKey)
	otherUser := uuid.New()
	f.exec(t, `INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at)
		VALUES($1,'Other student','other-video@example.test','fixture','student',now(),now())`, otherUser)
	f.exec(t, `INSERT INTO student_profiles(id,user_id,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,now(),now())`, otherUser)
	otherProject := f.addProject(t, "Other course", otherUser)
	sameStudentProject := f.addProject(t, "Second course", f.student)
	const otherSecret, sameStudentOtherKey = "fixture-other-student", "fixture-same-student"
	otherKey := f.addKey(t, otherProject, otherUser, "Other", domain.KeyActive, otherSecret)
	secondKey := f.addKey(t, sameStudentProject, f.student, "Second", domain.KeyActive, sameStudentOtherKey)
	const siblingSecret = "fixture-same-project-other-key"
	f.exec(t, `DROP INDEX api_keys_owner_project_live, api_key_owner_user_id_project_id`)
	f.addKey(t, f.project, f.student, "Sibling in the same project", domain.KeyActive, siblingSecret)
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/remix") {
			_, _ = w.Write([]byte(`{"id":"fixture-derived-video"}`))
			return
		}
		_, _ = w.Write([]byte(`{"task_id":"fixture-video"}`))
	}))
	defer upstream.Close()
	model, _, _, _ := f.addGatewayModel(t, upstream.URL, "openai_video")
	for _, id := range []uuid.UUID{key, otherKey, secondKey} {
		f.addGrant(t, id, model)
	}
	gateway := f.gateway
	dataplane.SetGatewayFixtureHTTP(gateway, upstream)
	assertStatus := func(method, path, secret, body string, want int) {
		t.Helper()
		got := serveLifecycleRequest(f.ctx, gateway, method, path, secret, body)
		if got.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, got.Code, want, got.Body.String())
		}
	}
	assertStatus(http.MethodPost, "/v1/videos", lifecycleLegacyKey, `{"model":"connection-model","prompt":"fixture"}`, 200)
	for _, item := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/videos/fixture-video", ""},
		{http.MethodGet, "/v1/videos/fixture-video/content", ""},
	} {
		assertStatus(item.method, item.path, lifecycleLegacyKey, item.body, 200)
		assertStatus(item.method, item.path, otherSecret, item.body, 404)
		assertStatus(item.method, item.path, sameStudentOtherKey, item.body, 404)
		assertStatus(item.method, item.path, siblingSecret, item.body, 404)
	}
	assertStatus(http.MethodPost, "/v1/videos/fixture-video/remix", siblingSecret, `{"prompt":"not the owner"}`, 404)
	remix := serveLifecycleRequest(f.ctx, gateway, http.MethodPost, "/v1/videos/fixture-video/remix", lifecycleLegacyKey,
		`{"prompt":"fixture variant"}`)
	if remix.Code != http.StatusOK || !strings.Contains(remix.Body.String(), "fixture-derived-video") {
		t.Fatalf("remix did not return its child ID: %d %s", remix.Code, remix.Body.String())
	}
	var creations, remixes, charged int
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FILTER (WHERE request_path='/v1/videos'),
		count(*) FILTER (WHERE request_path='/v1/videos/fixture-video/remix' AND upstream_response_id='fixture-derived-video'),
		count(*) FILTER (WHERE billing_state='charged') FROM gateway_calls WHERE api_key_id=$1`, key).
		Scan(&creations, &remixes, &charged); err != nil || creations != 1 || remixes != 1 || charged != 2 {
		t.Fatalf("video ledger create/remix/charged = %d/%d/%d: %v", creations, remixes, charged, err)
	}
	assertStatus(http.MethodGet, "/v1/videos/fixture-derived-video", lifecycleLegacyKey, "", 200)
	assertStatus(http.MethodGet, "/v1/videos/fixture-derived-video", otherSecret, "", 404)
	assertStatus(http.MethodGet, "/v1/videos/fixture-derived-video", sameStudentOtherKey, "", 404)
	f.exec(t, `UPDATE project_members SET monthly_credit_quota_milli=$3 WHERE project_id=$1 AND user_id=$2`, f.project, f.student, 2500)
	assertStatus(http.MethodPost, "/v1/videos/fixture-video/remix", lifecycleLegacyKey, `{"prompt":"fixture quota exhausted"}`, 429)
	if err := f.service.SetProjectModelGrant(f.ctx, f.mentor, f.student, f.project, model, false, false, "fixture revocation"); err != nil {
		t.Fatal(err)
	}
	assertStatus(http.MethodGet, "/v1/videos/fixture-video", lifecycleLegacyKey, "", 404)
	assertStatus(http.MethodGet, "/v1/videos/fixture-derived-video", lifecycleLegacyKey, "", 404)
	if got := hits.Load(); got != 5 {
		t.Fatalf("unexpected calls reached the upstream: %d", got)
	}
	f.exec(t, "ALTER TABLE gateway_calls RENAME TO fixture_video_ledger_unavailable")
	if got := serveLifecycleRequest(f.ctx, gateway, http.MethodGet, "/v1/videos/fixture-video", lifecycleLegacyKey, ""); got.Code != http.StatusServiceUnavailable ||
		!strings.Contains(got.Body.String(), "dependency_unavailable") {
		t.Fatalf("video ledger failure was not a dependency error: %d %s", got.Code, got.Body.String())
	}
}

func TestKeyVideoQueuedFinalizationOwnershipPostgres(t *testing.T) {
	f := newLifecycleFixture(t)
	key := f.addKey(t, f.project, f.student, "Queued video owner", domain.KeyActive, lifecycleLegacyKey)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"fixture-queued-video"}`))
	}))
	defer upstream.Close()
	model, _, _, _ := f.addGatewayModel(t, upstream.URL, "openai_video")
	f.addGrant(t, key, model)
	dataplane.SetGatewayFixtureHTTP(f.gateway, upstream)
	f.exec(t, `CREATE FUNCTION fixture_hold_video_finalization() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.request_path='/v1/videos' AND NEW.outcome='succeeded'
			THEN RAISE EXCEPTION 'fixture cannot finalize yet'; END IF; RETURN NEW; END $$`)
	f.exec(t, `CREATE TRIGGER fixture_hold_video_finalization BEFORE UPDATE ON gateway_calls
		FOR EACH ROW EXECUTE FUNCTION fixture_hold_video_finalization()`)
	creation := serveLifecycleRequest(f.ctx, f.gateway, http.MethodPost, "/v1/videos", lifecycleLegacyKey,
		`{"model":"connection-model","prompt":"fixture"}`)
	if creation.Code != 200 {
		t.Fatalf("durable queueing did not preserve the successful result: %d %s", creation.Code, creation.Body.String())
	}
	f.assertBool(t, `SELECT EXISTS(SELECT 1 FROM gateway_calls c JOIN gateway_call_finalizations q ON q.call_id=c.id
		WHERE c.api_key_id=$1 AND c.billing_state='pending' AND q.terminal->'Metrics'->>'UpstreamResponseID'='fixture-queued-video')`, key)
	const video = "/v1/videos/fixture-queued-video"
	if got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, video, lifecycleLegacyKey, ""); got.Code != 200 {
		t.Fatalf("successful creation in the durable queue did not establish ownership: %d %s", got.Code, got.Body.String())
	}
	if err := f.service.SetProjectModelGrant(f.ctx, f.mentor, f.student, f.project, model, false, false, "fixture revocation"); err != nil {
		t.Fatal(err)
	}
	if got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, video, lifecycleLegacyKey, ""); got.Code != 404 {
		t.Fatalf("queued video survived model revocation: %d %s", got.Code, got.Body.String())
	}
}

func TestKeyDeactivationReleasesUnsentPostgres(t *testing.T) {
	f := newLifecycleFixture(t)
	store := usage.NewStore(f.db)
	key := f.addKey(t, f.project, f.student, "Quota", domain.KeyActive, lifecycleLegacyKey)
	model, binding, provider, credential := f.addGatewayModel(t, "http://fixture.invalid", "openai_responses")
	f.addGrant(t, key, model)
	reserve := func(routes ...usage.CallRoute) usage.Reservation {
		t.Helper()
		r, err := store.Reserve(f.ctx, key, model, uuid.NewString(), "openai_responses", "/v1/responses",
			"fixture prompt", "request", usage.CallCorrelation{}, routes...)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	unsent := reserve()
	legacyRoute := usage.CallRoute{ProviderID: provider, BindingID: binding, CredentialID: credential, UpstreamModelName: "upstream-connection-model"}
	beichenRoute := legacyRoute
	beichenRoute.Beichen = true
	routed := reserve(beichenRoute)
	sent := reserve()
	if _, err := store.StartAttempt(f.ctx, sent, legacyRoute, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSent(f.ctx, sent.CallID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.DeactivateKeyAsMentor(f.ctx, f.mentor, key, ""); err != nil {
		t.Fatal(err)
	}
	f.assertBool(t, `SELECT billing_state='failed' AND credit_milli=0 AND error_category='deactivated_before_dispatch'
		FROM gateway_calls WHERE id=$1`, unsent.CallID)
	f.assertBool(t, `SELECT beichen_state='released' AND credit_milli=0 FROM gateway_calls WHERE id=$1`, routed.CallID)
	f.assertBool(t, `SELECT billing_state='pending' AND sent_at IS NOT NULL FROM gateway_calls WHERE id=$1`, sent.CallID)
	f.assertBool(t, `SELECT NOT EXISTS(SELECT 1 FROM monthly_usage_cube WHERE api_key_id=$1)`, key)
	f.assertBool(t, `SELECT charged_milli=0 AND pending_milli=1250 AND NOT allocation_active
		FROM api_key_month_credit_buckets WHERE api_key_id=$1 AND month=$2`, key, sent.Month)
	f.assertBool(t, `SELECT charged_milli=0 AND pending_milli=1250
		FROM project_member_month_credit_buckets WHERE project_id=$1 AND user_id=$2 AND month=$3`, f.project, f.student, sent.Month)
	if err := store.Finalize(f.ctx, sent, true, "succeeded", "", "", legacyRoute, usage.CallMetrics{}); err != nil {
		t.Fatal(err)
	}
	f.assertBool(t, `SELECT charged_milli=1250 AND charged_count=1 FROM monthly_usage_cube WHERE api_key_id=$1`, key)
	if err := f.service.ActivateKeyAsMentor(f.ctx, f.mentor, key); err != nil {
		t.Fatal(err)
	}
	if got := serveLifecycleRequest(f.ctx, f.gateway, http.MethodGet, "/v1/models", lifecycleLegacyKey, ""); got.Code != 200 {
		t.Fatalf("reactivation did not retain the old Key: %d", got.Code)
	}
}
