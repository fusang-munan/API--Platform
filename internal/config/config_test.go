package config

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestLoadValidatesSecurityConfiguration(t *testing.T) {
	setValidEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ProviderEncryptionKey) != 32 {
		t.Fatalf("expected 32-byte provider key, got %d", len(cfg.ProviderEncryptionKey))
	}
	if cfg.CookieSecure() {
		t.Fatal("development cookies should not require HTTPS")
	}
}

func TestLoadIsolatesShortJWTKey(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("JWT_SIGNING_KEY", "short")
	cfg, err := Load()
	if err != nil || len(cfg.JWTSigningKey) != 0 || len(cfg.APIKeyPepper) == 0 || len(cfg.SecurityWarnings) != 1 ||
		!strings.Contains(cfg.SecurityWarnings[0].Error(), "JWT_SIGNING_KEY") {
		t.Fatalf("JWT configuration was not isolated: %v", err)
	}
}

func TestAuthMailDebugConfiguration(t *testing.T) {
	setValidEnvironment(t)
	for _, tc := range []struct {
		name, env, mode, echo, log string
		wantEcho, wantLog          bool
	}{
		{"local echo only", "local", "log", "true", "", true, false},
		{"test logging only", "test", "log", "", "true", false, true},
		{"local sink", "local", "log", "", "", false, false},
		{"real SMTP", "local", "smtp", "true", "true", false, false},
		{"production switches ignored", "production", "log", "true", "true", false, false},
		{"invalid production switches ignored", "prod", "smtp", "invalid", "invalid", false, false},
		{"development is loopback only", "development", "log", "true", "true", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", tc.env)
			t.Setenv("SMTP_MODE", tc.mode)
			t.Setenv("EXPOSE_VERIFICATION_CODE_IN_RESPONSE", tc.echo)
			t.Setenv("LOG_AUTH_MAIL_SECRETS", tc.log)
			cfg, err := Load()
			if err != nil || cfg.ExposeVerificationCodeInResponse != tc.wantEcho || cfg.LogAuthMailSecrets != tc.wantLog {
				t.Fatalf("unexpected auth mail settings: %v", err)
			}
			if tc.env != "local" && tc.env != "test" && cfg.SMTPMode != "smtp" {
				t.Fatal("production or development selected the local mail sink")
			}
		})
	}
}

func TestIngressAndRotationConfiguration(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("HTTP_TRUSTED_PROXY_CIDRS", "172.30.10.4/32,fd00::4/128")
	t.Setenv("CONTROL_MAX_REQUEST_BYTES", "2048")
	t.Setenv("GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS", "75")
	t.Setenv("CONTROL_REQUEST_BODY_TIMEOUT_SECONDS", "invalid")
	t.Setenv("API_KEY_HASH_PEPPER_WRITE_NEXT", "true")
	t.Setenv("PROVIDER_CREDENTIAL_ENCRYPTION_KEY_WRITE_NEXT", "true")
	t.Setenv("PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT", "not-base64")
	cfg, err := Load()
	if err != nil || len(cfg.TrustedHTTPSProxies) != 2 || cfg.ControlMaxRequestBytes != 2048 ||
		cfg.ControlBodyTimeout != 15*time.Second || cfg.GatewayBodyTimeout != 75*time.Second ||
		cfg.WriteNextAPIKeyPepper || cfg.WriteNextProviderEncryptionKey ||
		len(cfg.APIKeyPepper) == 0 || len(cfg.ProviderEncryptionKey) == 0 || len(cfg.SecurityWarnings) != 4 {
		t.Fatalf("unexpected scoped security configuration: %v", err)
	}

	t.Setenv("HTTP_TRUSTED_PROXY_CIDRS", "172.30.10.4/32,0.0.0.0/0")
	t.Setenv("PROVIDER_CREDENTIAL_ENCRYPTION_KEY", "broken")
	t.Setenv("PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("n", 32))))
	cfg, err = Load()
	worker, workerErr := LoadProviderCatalogWorker()
	if err != nil || workerErr != nil || len(cfg.TrustedHTTPSProxies) != 0 || len(cfg.ProviderEncryptionKey) != 0 ||
		cfg.WriteNextProviderEncryptionKey || len(worker.NextProviderEncryptionKey) != 32 || len(cfg.JWTSigningKey) == 0 {
		t.Fatalf("an invalid proxy or current encryption key disturbed another entry point: %v %v", err, workerErr)
	}
}

func TestInvalidSMTPSettingsOnlyDisableMail(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("APP_ENV", "prod")
	t.Setenv("SMTP_TLS_MODE", "bad")
	t.Setenv("SMTP_PORT", "bad")
	cfg, err := Load()
	if err != nil || !cfg.SMTPUnavailable || len(cfg.SecurityWarnings) != 1 || len(cfg.JWTSigningKey) == 0 || len(cfg.APIKeyPepper) == 0 {
		t.Fatalf("invalid SMTP configuration disturbed an unrelated feature: %v", err)
	}
}

func TestLoadBeichenProbeSchedule(t *testing.T) {
	setValidEnvironment(t)
	for _, tc := range []struct {
		value   string
		enabled bool
	}{{"", true}, {"false", false}, {"true", true}} {
		t.Setenv("BEICHEN_PROBES_ENABLED", tc.value)
		cfg, err := Load()
		if err != nil || cfg.BeichenProbesEnabled != tc.enabled {
			t.Fatalf("probe schedule = %t, want %t, %v", cfg.BeichenProbesEnabled, tc.enabled, err)
		}
	}
}

func TestLoadBeichenProbeDailyLimit(t *testing.T) {
	setValidEnvironment(t)
	for _, tc := range []struct {
		value string
		want  int
	}{{"", 500}, {"25", 25}} {
		t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", tc.value)
		cfg, err := Load()
		if err != nil || cfg.BeichenProbeDailyLimit != tc.want {
			t.Fatalf("probe daily limit = %d, want %d, %v", cfg.BeichenProbeDailyLimit, tc.want, err)
		}
	}
	t.Setenv("BEICHEN_PROBE_DAILY_LIMIT", "0")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "BEICHEN_PROBE_DAILY_LIMIT") {
		t.Fatalf("expected daily limit validation error, got %v", err)
	}
}

func TestLoadParsesBootstrapTestAccounts(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("ALLOW_TEST_ACCOUNT_BOOTSTRAP", "1")
	t.Setenv("TEST_STUDENT_1_NAME", " Student One ")
	t.Setenv("TEST_STUDENT_1_EMAIL", " STUDENT.ONE@EXAMPLE.COM ")
	t.Setenv("TEST_STUDENT_1_PASSWORD", "student-password-one")
	t.Setenv("TEST_MENTOR_1_NAME", " Mentor One ")
	t.Setenv("TEST_MENTOR_1_EMAIL", " MENTOR.ONE@EXAMPLE.COM ")
	t.Setenv("TEST_MENTOR_1_PASSWORD", "mentor-password-one")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.BootstrapTestAccounts) != 2 {
		t.Fatalf("expected two bootstrap test accounts, got %d", len(cfg.BootstrapTestAccounts))
	}
	student := cfg.BootstrapTestAccounts[0]
	if student.Role != "student" || student.Name != "Student One" || student.Email != "student.one@example.com" {
		t.Fatalf("unexpected student bootstrap account: %#v", student)
	}
	mentor := cfg.BootstrapTestAccounts[1]
	if mentor.Role != "mentor" || mentor.Name != "Mentor One" || mentor.Email != "mentor.one@example.com" {
		t.Fatalf("unexpected mentor bootstrap account: %#v", mentor)
	}
}

func TestLoadRejectsPartialBootstrapTestAccount(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("ALLOW_TEST_ACCOUNT_BOOTSTRAP", "1")
	t.Setenv("TEST_STUDENT_1_EMAIL", "student.one@example.com")

	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "TEST_STUDENT_1") {
		t.Fatalf("expected partial bootstrap account validation error, got %v", err)
	}
}

func TestLoadRejectsDuplicateBootstrapTestAccountEmail(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("APP_ENV", "local")
	t.Setenv("ALLOW_TEST_ACCOUNT_BOOTSTRAP", "1")
	t.Setenv("TEST_STUDENT_1_NAME", "Student One")
	t.Setenv("TEST_STUDENT_1_EMAIL", "shared@example.com")
	t.Setenv("TEST_STUDENT_1_PASSWORD", "student-password-one")
	t.Setenv("TEST_MENTOR_1_NAME", "Mentor One")
	t.Setenv("TEST_MENTOR_1_EMAIL", "SHARED@EXAMPLE.COM")
	t.Setenv("TEST_MENTOR_1_PASSWORD", "mentor-password-one")

	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("expected duplicate bootstrap account email error, got %v", err)
	}
}

func TestLoadGatesBootstrapTestAccounts(t *testing.T) {
	for _, tc := range []struct {
		name, appEnv, legacyEnv, optIn string
		allowed, production            bool
	}{
		{name: "production", appEnv: "production", production: true},
		{name: "production with opt-in", appEnv: " PrD ", optIn: "1", production: true},
		{name: "legacy production overrides local", appEnv: "local", legacyEnv: "PRODUCTION", optIn: "1", production: true},
		{name: "legacy prd", legacyEnv: "prd", production: true},
		{name: "default environment"},
		{name: "development alone", appEnv: "development"},
		{name: "local alone", appEnv: "local"},
		{name: "legacy test alone", legacyEnv: "test"},
		{name: "local with opt-in", appEnv: "local", optIn: "1", allowed: true},
		{name: "legacy test with opt-in", legacyEnv: "test", optIn: "1", allowed: true},
		{name: "explicit opt-in", appEnv: "development", optIn: "1", allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnvironment(t)
			t.Setenv("APP_ENV", tc.appEnv)
			t.Setenv("ENV", tc.legacyEnv)
			t.Setenv("ALLOW_TEST_ACCOUNT_BOOTSTRAP", tc.optIn)
			t.Setenv("TEST_STUDENT_1_NAME", "Local Fixture")
			t.Setenv("TEST_STUDENT_1_EMAIL", "local-fixture@example.test")
			t.Setenv("TEST_STUDENT_1_PASSWORD", "fixture-password")
			if !tc.allowed {
				// Even inconsistent legacy configuration must not prevent startup.
				t.Setenv("TEST_MENTOR_3_PASSWORD", "replace_with_fixture")
			}
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if (cfg.AppEnv == "production") != tc.production || (len(cfg.BootstrapTestAccounts) == 1) != tc.allowed {
				t.Fatalf("environment %q, account count %d", cfg.AppEnv, len(cfg.BootstrapTestAccounts))
			}
			warnings := 0
			for _, warning := range cfg.SecurityWarnings {
				message := warning.Error()
				if strings.Contains(message, "test account bootstrap configuration ignored") {
					warnings++
				}
				if strings.Contains(message, "fixture-password") || strings.Contains(message, "local-fixture@example.test") {
					t.Fatal("warning includes test credentials")
				}
			}
			if (tc.allowed && warnings != 0) || (!tc.allowed && warnings != 1) {
				t.Fatalf("unexpected number of bootstrap warnings: %d", warnings)
			}
		})
	}
}

func setValidEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	t.Setenv("ENV", "")
	t.Setenv("ALLOW_TEST_ACCOUNT_BOOTSTRAP", "")
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test?sslmode=disable")
	t.Setenv("REDIS_URL", "redis://localhost:6379/0")
	t.Setenv("JWT_SIGNING_KEY", strings.Repeat("j", 32))
	t.Setenv("AUTH_STATE_HASH_PEPPER", strings.Repeat("a", 32))
	t.Setenv("API_KEY_HASH_PEPPER", strings.Repeat("k", 32))
	t.Setenv("PROVIDER_CREDENTIAL_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("e", 32))))
	for _, name := range []string{
		"API_KEY_HASH_PEPPER_NEXT", "API_KEY_HASH_PEPPER_WRITE_NEXT", "PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT",
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY_WRITE_NEXT", "HTTP_TRUSTED_PROXY_CIDRS", "CONTROL_MAX_REQUEST_BYTES",
		"CONTROL_REQUEST_BODY_TIMEOUT_SECONDS", "GATEWAY_MAX_REQUEST_BYTES", "GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS",
		"SMTP_MODE", "EXPOSE_VERIFICATION_CODE_IN_RESPONSE", "LOG_AUTH_MAIL_SECRETS",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("BOOTSTRAP_TEACHER_NAME", "")
	t.Setenv("BOOTSTRAP_TEACHER_EMAIL", "")
	t.Setenv("BOOTSTRAP_TEACHER_PASSWORD", "")
	for _, role := range []string{"STUDENT", "MENTOR"} {
		for index := 1; index <= 3; index++ {
			prefix := "TEST_" + role + "_" + string(rune('0'+index))
			t.Setenv(prefix+"_NAME", "")
			t.Setenv(prefix+"_EMAIL", "")
			t.Setenv(prefix+"_PASSWORD", "")
		}
	}
	t.Setenv("SMTP_HOST", "smtp.example.com")
	t.Setenv("SMTP_FROM", "noreply@example.com")
	t.Setenv("SMTP_TLS_MODE", "")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_TIMEOUT_SECONDS", "")
}
