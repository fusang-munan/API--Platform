package main

import (
	"context"
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/starprince1234/Nebula-api/internal/config"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
	"github.com/starprince1234/Nebula-api/internal/testutil"
)

func TestBackendTestAccountBootstrapRequiresExplicitOptInPostgres(t *testing.T) {
	baseDSN := os.Getenv("NEBULA_TEST_POSTGRES")
	if baseDSN == "" {
		t.Skip("requires an isolated local PostgreSQL")
	}
	cfg, err := pgx.ParseConfig(baseDSN)
	parsed, urlErr := url.Parse(baseDSN)
	if err != nil || urlErr != nil || cfg.Host != "127.0.0.1" ||
		!testutil.IsIsolatedPostgresDatabase(cfg.Database) || cfg.TLSConfig != nil || len(cfg.Fallbacks) != 0 {
		t.Fatal("requires a loopback-only nebula_test PostgreSQL URL with sslmode=disable")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	schema := "bootstrap_optin_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop disposable schema: %v", err)
		}
	})
	query := parsed.Query()
	query.Set("search_path", schema+",public")
	parsed.RawQuery = query.Encode()
	dsn := parsed.String()
	client, database, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal("open disposable database")
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}

	providerKey := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("e", 32)))
	for name, value := range map[string]string{
		"DATABASE_URL":                       dsn,
		"REDIS_URL":                          "redis://localhost:6379/0",
		"JWT_SIGNING_KEY":                    strings.Repeat("j", 32),
		"AUTH_STATE_HASH_PEPPER":             strings.Repeat("a", 32),
		"API_KEY_HASH_PEPPER":                strings.Repeat("k", 32),
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY": providerKey,
		"BOOTSTRAP_TEACHER_NAME":             "",
		"BOOTSTRAP_TEACHER_EMAIL":            "",
		"BOOTSTRAP_TEACHER_PASSWORD":         "",
		"ALLOW_TEST_ACCOUNT_BOOTSTRAP":       "",
		"TEST_STUDENT_1_NAME":                "Local Student",
		"TEST_STUDENT_1_EMAIL":               "local.student@example.test",
		"TEST_STUDENT_1_PASSWORD":            "LocalStudent9",
		"TEST_MENTOR_1_NAME":                 "Local Mentor",
		"TEST_MENTOR_1_EMAIL":                "local.mentor@example.test",
		"TEST_MENTOR_1_PASSWORD":             "LocalMentor9",
		"ENV":                                "",
		"APP_ENV":                            "local",
	} {
		t.Setenv(name, value)
	}

	loadAndBootstrap := func() int {
		t.Helper()
		loaded, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		service := controlplane.NewService(client, database, nil, nil, nil, controlplane.Config{})
		accounts := make([]controlplane.BootstrapAccount, 0, len(loaded.BootstrapTestAccounts))
		for _, account := range loaded.BootstrapTestAccounts {
			accounts = append(accounts, controlplane.BootstrapAccount{
				Role: account.Role, Name: account.Name, Email: account.Email, Password: account.Password,
			})
		}
		if len(accounts) > 0 {
			if err := service.BootstrapTestAccounts(ctx, accounts); err != nil {
				t.Fatal(err)
			}
		}
		var count int
		if err := database.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := loadAndBootstrap(); count != 0 {
		t.Fatalf("APP_ENV=local without the explicit switch created %d accounts", count)
	}
	t.Setenv("ALLOW_TEST_ACCOUNT_BOOTSTRAP", "1")
	if count := loadAndBootstrap(); count != 2 {
		t.Fatalf("explicit switch created %d accounts, want 2", count)
	}
}
