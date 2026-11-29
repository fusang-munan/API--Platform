package controlplane

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func providerFixture(t *testing.T) (context.Context, *Service) {
	t.Helper()
	ctx, service := newCatalogMaterializationService(t)
	key := []byte(strings.Repeat("a", 32))
	manager, err := security.NewManager(key, key, key, key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service.security, service.now = manager, time.Now
	return ctx, service
}

func TestProviderHostAndCredentialBatchRollsBackPostgres(t *testing.T) {
	ctx, service := providerFixture(t)
	var mu sync.Mutex
	var newHostKeys []string
	oldHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer old-") {
			t.Error("old host saw a credential for another origin")
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"old-model"}]}`))
	}))
	defer oldHost.Close()
	newHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		newHostKeys = append(newHostKeys, key)
		mu.Unlock()
		if strings.HasPrefix(key, "old-") {
			t.Error("old credential reached the new host")
		}
		if key == "bad-new" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"new-model"}]}`))
	}))
	defer newHost.Close()
	oldA, oldB, newA, newC, bad := "old-a", "old-b", "new-a", "new-c", "bad-new"
	created, err := service.CreateProvider(ctx, ProviderInput{Name: "Ordinary fixture", BaseURL: oldHost.URL,
		Credentials: []ProviderCredentialChange{{Label: "A", Credential: &oldA}, {Label: "B", Credential: &oldB}}})
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.MustParse(created.ID)
	first, second := uuid.MustParse(created.Credentials[0].ID), uuid.MustParse(created.Credentials[1].ID)
	if _, err := service.UpdateProvider(ctx, owner, ProviderInput{BaseURL: newHost.URL, Credentials: []ProviderCredentialChange{
		{ID: &first, Credential: &newA},
	}}); domain.ErrorCode(err) != domain.CodeValidation {
		t.Fatalf("URL change retained an old credential: %v", err)
	}
	changes := []ProviderCredentialChange{{ID: &second, Remove: true}, {ID: &first, Credential: &oldB}, {Label: "C", Credential: &bad}}
	if _, err := service.UpdateProvider(ctx, owner, ProviderInput{BaseURL: newHost.URL, Credentials: changes}); domain.ErrorCode(err) != domain.CodeValidation {
		t.Fatalf("URL change allowed reuse of an original secret: %v", err)
	}
	oldOwner, err := service.db.Provider.Get(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	oldCredential, err := service.db.ProviderCredential.Get(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	changes[1].Credential = &newA
	if _, err := service.UpdateProvider(ctx, owner, ProviderInput{BaseURL: newHost.URL, Credentials: changes}); domain.ErrorCode(err) != domain.CodeDependencyUnavailable {
		t.Fatalf("bad new key should reject the whole change: %v", err)
	}
	after, err := service.TeacherProvider(ctx, owner)
	if err != nil || after.BaseURL != oldHost.URL || len(after.Credentials) != 2 || after.Credentials[1].ID != second.String() {
		t.Fatalf("URL and removed key were not rolled back: %+v %v", after, err)
	}
	keyAfter, err := service.db.ProviderCredential.Get(ctx, first)
	if err != nil || !slices.Equal(keyAfter.CredentialCiphertext, oldCredential.CredentialCiphertext) {
		t.Fatalf("rotated credential was not rolled back: %v", err)
	}
	activeModels := func() []string {
		t.Helper()
		entries, err := catalog.LoadActiveCatalogEntries(ctx, service.sqlDB, first)
		if err != nil {
			t.Fatal(err)
		}
		models := make([]string, 0, len(entries))
		for _, entry := range entries {
			models = append(models, entry.ID)
		}
		return models
	}
	if got := activeModels(); !slices.Equal(got, []string{"old-model"}) {
		t.Fatalf("old catalog lost during rollback: %v", got)
	}
	changes[2].Credential = &newC
	if _, err := service.UpdateProvider(ctx, owner, ProviderInput{BaseURL: newHost.URL, Credentials: changes}); err != nil {
		t.Fatal(err)
	}
	store := catalog.ProviderCatalogSyncer{DB: service.sqlDB}
	_, err = store.SaveOrdinaryCatalog(ctx, owner, first, ordinaryCatalogVersion(oldOwner, oldCredential),
		[]catalog.ProviderEntry{{ID: "stale-snapshot"}}, time.Now().UTC(), nil)
	if !errors.Is(err, catalog.ErrProviderCatalogChanged) || !slices.Equal(activeModels(), []string{"new-model"}) {
		t.Fatalf("a late old snapshot replaced the new catalog: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(newHostKeys, []string{"new-a", "bad-new", "new-a", "new-c"}) {
		t.Fatalf("new host saw %d requests with unexpected credential order", len(newHostKeys))
	}
}

func TestProviderCredentialDeleteProtectsLastKeyAndHistoryPostgres(t *testing.T) {
	ctx, service := providerFixture(t)
	status := "inactive"
	first, second := "fixture-one", "fixture-two"
	created, err := service.CreateProvider(ctx, ProviderInput{Name: "Deletion fixture", BaseURL: "https://fixture.example.test",
		Status: &status, Credentials: []ProviderCredentialChange{{Label: "A", Credential: &first}, {Label: "B", Credential: &second}}})
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.MustParse(created.ID)
	results := make(chan error, 2)
	for _, key := range created.Credentials {
		go func() { results <- service.DeleteProviderCredential(ctx, owner, uuid.MustParse(key.ID)) }()
	}
	deleted, blocked := 0, 0
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			deleted++
		case domain.ErrorCode(err) == domain.CodeValidation:
			blocked++
		default:
			t.Fatalf("unexpected delete outcome: %v", err)
		}
	}
	if deleted != 1 || blocked != 1 {
		t.Fatalf("deleted=%d blocked=%d, want one of each", deleted, blocked)
	}
	saved, err := service.TeacherProvider(ctx, owner)
	if err != nil || len(saved.Credentials) != 1 {
		t.Fatalf("expected exactly one surviving credential: %v", err)
	}
	historyKey := uuid.MustParse(saved.Credentials[0].ID)
	if _, err := service.UpdateProvider(ctx, owner, ProviderInput{Credentials: []ProviderCredentialChange{{Label: "C", Credential: &second}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.sqlDB.ExecContext(ctx, `INSERT INTO beichen_probe_usage(id,provider_id,credential_id,model,protocol,checked_at)
VALUES(gen_random_uuid(),$1,$2,'fixture','openai_compatible',clock_timestamp())`, owner, historyKey); err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteProviderCredential(ctx, owner, historyKey); domain.ErrorCode(err) != domain.CodeInvalidTransition {
		t.Fatalf("probe history should block credential deletion with a business error: %v", err)
	}
	if err := service.DeleteProvider(ctx, owner); domain.ErrorCode(err) != domain.CodeInvalidTransition {
		t.Fatalf("probe history should block provider deletion with a business error: %v", err)
	}
}

func TestProviderCatalogWorkerRetriesFailedKeyPostgres(t *testing.T) {
	ctx, service := providerFixture(t)
	var limited atomic.Bool
	var healthyReads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") == "Bearer healthy-fixture" {
			healthyReads.Add(1)
			_, _ = w.Write([]byte(`{"data":[{"id":"healthy-model"}]}`))
			return
		}
		if limited.Load() {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"recoverable-model"}]}`))
	}))
	defer upstream.Close()
	first, second := "recoverable-fixture", "healthy-fixture"
	view, err := service.CreateProvider(ctx, ProviderInput{Name: "Worker fixture", BaseURL: upstream.URL,
		Credentials: []ProviderCredentialChange{{Label: "A", Credential: &first}, {Label: "B", Credential: &second}}})
	if err != nil {
		t.Fatal(err)
	}
	failed := uuid.MustParse(view.Credentials[0].ID)
	lastSuccess := func() time.Time {
		t.Helper()
		var at time.Time
		if err := service.sqlDB.QueryRowContext(ctx, `SELECT synced_at FROM provider_model_catalog
WHERE credential_id=$1 AND model_id='recoverable-model' AND status='active'`, failed).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	initial := lastSuccess()
	runner := &catalog.ProviderSyncRunner{DB: service.sqlDB, Ent: service.db, Decrypt: service.security.DecryptCredential}
	limited.Store(true)
	if synced, err := runner.SyncActiveProviders(ctx); synced != 1 || err == nil || healthyReads.Load() != 2 {
		t.Fatalf("failed Key hid the successful later Key: synced=%d healthy=%d error=%v", synced, healthyReads.Load(), err)
	}
	var next time.Time
	if err := service.sqlDB.QueryRowContext(ctx, "SELECT next_attempt FROM provider_catalog_retries WHERE credential_id=$1", failed).Scan(&next); err != nil ||
		time.Until(next) < 9*time.Minute || !lastSuccess().Equal(initial) {
		t.Fatalf("failure changed the previous catalog or lost Retry-After: next=%v err=%v", next, err)
	}
	if synced, err := runner.RetryFailedProviders(ctx); synced != 0 || err != nil {
		t.Fatalf("unexpected retry before upstream deadline: synced=%d error=%v", synced, err)
	}
	if _, err := service.sqlDB.ExecContext(ctx, "UPDATE provider_catalog_retries SET next_attempt=clock_timestamp()-interval '1 second' WHERE credential_id=$1", failed); err != nil {
		t.Fatal(err)
	}
	limited.Store(false)
	if synced, err := runner.RetryFailedProviders(ctx); synced != 1 || err != nil || healthyReads.Load() != 2 || !lastSuccess().After(initial) {
		t.Fatalf("the due Key did not recover independently: synced=%d healthy=%d error=%v", synced, healthyReads.Load(), err)
	}
}
