package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/starprince1234/Nebula-api/internal/requestbody"
)

type Config struct {
	AppEnv       string
	HTTPAddress  string
	PublicAppURL string
	DatabaseURL  string
	RedisURL     string

	JWTSigningKey []byte
	AccessTTL     time.Duration
	RefreshTTL    time.Duration
	AuthPepper    []byte

	APIKeyPepper          []byte
	NextAPIKeyPepper      []byte
	WriteNextAPIKeyPepper bool
	ProviderEncryptionConfig
	SecurityWarnings       []error
	TrustedHTTPSProxies    []netip.Prefix
	ControlMaxRequestBytes int64
	ControlBodyTimeout     time.Duration
	GatewayBodyTimeout     time.Duration

	BootstrapTeacherName     string
	BootstrapTeacherEmail    string
	BootstrapTeacherPassword string
	BootstrapTestAccounts    []BootstrapAccount

	SMTPMode                         string
	SMTPUnavailable                  bool
	ExposeVerificationCodeInResponse bool
	LogAuthMailSecrets               bool
	SMTPHost                         string
	SMTPPort                         int
	SMTPUser                         string
	SMTPPass                         string
	SMTPFrom                         string
	SMTPFromName                     string
	SMTPTLSMode                      string
	SMTPTimeout                      time.Duration
	VerificationTTL                  time.Duration
	SendCooldown                     time.Duration
	MaxAttempts                      int
	Lockout                          time.Duration
	InvitationTTL                    time.Duration

	SSEStreamMaxLength int64
	SSEHeartbeat       time.Duration

	UpstreamConnectTimeout        time.Duration
	UpstreamResponseHeaderTimeout time.Duration
	GatewayMaxRequestBytes        int64
	GatewayResourceRouteTTL       time.Duration
	BeichenProbesEnabled          bool
	BeichenProbeDailyLimit        int
}

type BootstrapAccount struct {
	Role     string
	Name     string
	Email    string
	Password string
}

func LoadDatabaseURL() (string, error) {
	return required("DATABASE_URL")
}

type ProviderCatalogWorkerConfig struct {
	DatabaseURL string
	ProviderEncryptionConfig
	SecurityWarnings []error
}

type ProviderEncryptionConfig struct {
	ProviderEncryptionKey          []byte
	NextProviderEncryptionKey      []byte
	WriteNextProviderEncryptionKey bool
}

func LoadProviderCatalogWorker() (ProviderCatalogWorkerConfig, error) {
	databaseURL, err := required("DATABASE_URL")
	if err != nil {
		return ProviderCatalogWorkerConfig{}, err
	}
	var scoped Config
	scoped.loadProviderEncryption()
	if len(scoped.ProviderEncryptionKey) == 0 && len(scoped.NextProviderEncryptionKey) == 0 {
		return ProviderCatalogWorkerConfig{}, fmt.Errorf("no usable provider credential encryption key")
	}
	return ProviderCatalogWorkerConfig{databaseURL, scoped.ProviderEncryptionConfig, scoped.SecurityWarnings}, nil
}

func Load() (Config, error) {
	var cfg Config
	legacyEnv := strings.ToLower(value("ENV", ""))
	cfg.AppEnv = strings.ToLower(value("APP_ENV", legacyEnv))
	switch {
	case productionEnv(cfg.AppEnv) || productionEnv(legacyEnv):
		cfg.AppEnv = "production"
	case cfg.AppEnv == "":
		cfg.AppEnv = "development"
	}
	cfg.HTTPAddress = value("HTTP_ADDRESS", ":8080")
	cfg.PublicAppURL = value("PUBLIC_APP_URL", "http://localhost:5173")

	var err error
	if cfg.DatabaseURL, err = required("DATABASE_URL"); err != nil {
		return Config{}, err
	}
	if cfg.RedisURL, err = required("REDIS_URL"); err != nil {
		return Config{}, err
	}
	cfg.JWTSigningKey, err = secret("JWT_SIGNING_KEY", 32)
	cfg.warnSecurity(err)
	cfg.AuthPepper, err = secret("AUTH_STATE_HASH_PEPPER", 32)
	cfg.warnSecurity(err)
	cfg.APIKeyPepper, err = secret("API_KEY_HASH_PEPPER", 32)
	cfg.warnSecurity(err)
	if strings.TrimSpace(os.Getenv("API_KEY_HASH_PEPPER_NEXT")) != "" {
		cfg.NextAPIKeyPepper, err = secret("API_KEY_HASH_PEPPER_NEXT", 32)
		cfg.warnSecurity(err)
	}
	cfg.WriteNextAPIKeyPepper = cfg.writeNext("API_KEY_HASH_PEPPER_WRITE_NEXT", cfg.APIKeyPepper, cfg.NextAPIKeyPepper)
	cfg.loadProviderEncryption()
	cfg.TrustedHTTPSProxies, err = parseHTTPSProxies(os.Getenv("HTTP_TRUSTED_PROXY_CIDRS"))
	cfg.warnSecurity(err)

	if cfg.AccessTTL, err = durationFromInt("ACCESS_TOKEN_TTL_MINUTES", 5, time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.RefreshTTL, err = durationFromInt("REFRESH_TOKEN_TTL_HOURS", 168, time.Hour); err != nil {
		return Config{}, err
	}

	cfg.BootstrapTeacherName = strings.TrimSpace(os.Getenv("BOOTSTRAP_TEACHER_NAME"))
	cfg.BootstrapTeacherEmail = normalizeEmail(os.Getenv("BOOTSTRAP_TEACHER_EMAIL"))
	cfg.BootstrapTeacherPassword = os.Getenv("BOOTSTRAP_TEACHER_PASSWORD")
	if anyNonEmpty(cfg.BootstrapTeacherName, cfg.BootstrapTeacherEmail, cfg.BootstrapTeacherPassword) &&
		!allNonEmpty(cfg.BootstrapTeacherName, cfg.BootstrapTeacherEmail, cfg.BootstrapTeacherPassword) {
		return Config{}, fmt.Errorf("bootstrap teacher name, email and password must be configured together")
	}
	if strings.HasPrefix(cfg.BootstrapTeacherPassword, "replace_with") {
		return Config{}, fmt.Errorf("BOOTSTRAP_TEACHER_PASSWORD must be replaced")
	}
	if err := cfg.loadBootstrapTestAccounts(); err != nil {
		return Config{}, err
	}

	cfg.SMTPMode = strings.ToLower(value("SMTP_MODE", "smtp"))
	if cfg.SMTPMode == "log" && (cfg.AppEnv == "local" || cfg.AppEnv == "test") {
		cfg.ExposeVerificationCodeInResponse, err = boolValue("EXPOSE_VERIFICATION_CODE_IN_RESPONSE", false)
		cfg.warnSecurity(err)
		cfg.LogAuthMailSecrets, err = boolValue("LOG_AUTH_MAIL_SECRETS", false)
		cfg.warnSecurity(err)
	} else if cfg.SMTPMode != "smtp" {
		cfg.warnSecurity(fmt.Errorf("SMTP_MODE log is available only in local or test, using SMTP"))
		cfg.SMTPMode = "smtp"
	}
	cfg.SMTPHost = strings.TrimSpace(os.Getenv("SMTP_HOST"))
	cfg.SMTPPort, err = intValue("SMTP_PORT", 587)
	smtpError := err
	if cfg.SMTPPort > 65535 {
		smtpError = fmt.Errorf("SMTP_PORT is out of range")
	}
	cfg.SMTPUser = os.Getenv("SMTP_USER")
	cfg.SMTPPass = os.Getenv("SMTP_PASS")
	cfg.SMTPFrom = normalizeEmail(os.Getenv("SMTP_FROM"))
	cfg.SMTPFromName = value("SMTP_FROM_NAME", "Nebula API")
	cfg.SMTPTLSMode = strings.ToLower(value("SMTP_TLS_MODE", "starttls"))
	if cfg.SMTPTLSMode != "starttls" && cfg.SMTPTLSMode != "tls" && cfg.SMTPTLSMode != "none" {
		smtpError = errors.Join(smtpError, fmt.Errorf("SMTP_TLS_MODE must be starttls, tls or none"))
	}
	cfg.SMTPTimeout, err = durationFromInt("SMTP_TIMEOUT_SECONDS", 30, time.Second)
	smtpError = errors.Join(smtpError, err)
	if cfg.SMTPMode == "smtp" && smtpError != nil {
		cfg.SMTPUnavailable = true
		cfg.warnSecurity(smtpError)
	}
	if cfg.VerificationTTL, err = durationFromInt("EMAIL_VERIFICATION_CODE_TTL_MINUTES", 10, time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.SendCooldown, err = durationFromInt("EMAIL_VERIFICATION_SEND_COOLDOWN_SECONDS", 60, time.Second); err != nil {
		return Config{}, err
	}
	if cfg.MaxAttempts, err = intValue("EMAIL_VERIFICATION_MAX_ATTEMPTS", 5); err != nil {
		return Config{}, err
	}
	if cfg.Lockout, err = durationFromInt("EMAIL_VERIFICATION_LOCKOUT_MINUTES", 15, time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.InvitationTTL, err = durationFromInt("TEACHER_INVITATION_TTL_HOURS", 24, time.Hour); err != nil {
		return Config{}, err
	}

	if cfg.SSEStreamMaxLength, err = int64Value("SSE_STREAM_MAX_LENGTH", 1000); err != nil {
		return Config{}, err
	}
	if cfg.SSEHeartbeat, err = durationFromInt("SSE_HEARTBEAT_SECONDS", 12, time.Second); err != nil {
		return Config{}, err
	}
	if cfg.UpstreamConnectTimeout, err = durationFromInt("UPSTREAM_CONNECT_TIMEOUT_SECONDS", 10, time.Second); err != nil {
		return Config{}, err
	}
	if cfg.UpstreamResponseHeaderTimeout, err = durationFromInt("UPSTREAM_RESPONSE_HEADER_TIMEOUT_SECONDS", 60, time.Second); err != nil {
		return Config{}, err
	}
	cfg.ControlMaxRequestBytes = cfg.securitySize("CONTROL_MAX_REQUEST_BYTES", requestbody.ControlBytes)
	cfg.GatewayMaxRequestBytes = cfg.securitySize("GATEWAY_MAX_REQUEST_BYTES", requestbody.GatewayBytes)
	cfg.ControlBodyTimeout = cfg.securityTimeout("CONTROL_REQUEST_BODY_TIMEOUT_SECONDS", requestbody.ControlTimeout)
	cfg.GatewayBodyTimeout = cfg.securityTimeout("GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS", requestbody.GatewayTimeout)
	if cfg.GatewayResourceRouteTTL, err = durationFromInt("GATEWAY_RESOURCE_ROUTE_TTL_HOURS", 24, time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.BeichenProbesEnabled, err = boolValue("BEICHEN_PROBES_ENABLED", true); err != nil {
		return Config{}, err
	}
	if cfg.BeichenProbeDailyLimit, err = intValue("BEICHEN_PROBE_DAILY_LIMIT", 500); err != nil {
		return Config{}, err
	}

	if _, err := url.ParseRequestURI(cfg.PublicAppURL); err != nil {
		return Config{}, fmt.Errorf("PUBLIC_APP_URL: %w", err)
	}
	if cfg.MaxAttempts < 1 || cfg.SSEStreamMaxLength < 1 || cfg.GatewayMaxRequestBytes < 1 {
		return Config{}, fmt.Errorf("numeric limits must be positive")
	}
	return cfg, nil
}

func productionEnv(env string) bool {
	return env == "production" || env == "prd"
}

func (c *Config) loadBootstrapTestAccounts() error {
	optIn := value("ALLOW_TEST_ACCOUNT_BOOTSTRAP", "") == "1"
	allowed := c.AppEnv != "production" && (c.AppEnv == "local" || c.AppEnv == "test" || optIn)
	ignored := optIn && !allowed
	emails := make(map[string]string, 6)
	for _, role := range []string{"STUDENT", "MENTOR"} {
		for index := 1; index <= 3; index++ {
			prefix := fmt.Sprintf("TEST_%s_%d", role, index)
			name := strings.TrimSpace(os.Getenv(prefix + "_NAME"))
			email := normalizeEmail(os.Getenv(prefix + "_EMAIL"))
			password := os.Getenv(prefix + "_PASSWORD")
			if !anyNonEmpty(name, email, password) {
				continue
			}
			if !allowed {
				ignored = true
				continue
			}
			if !allNonEmpty(name, email, password) {
				return fmt.Errorf("%s name, email and password must be configured together", prefix)
			}
			if strings.HasPrefix(password, "replace_with") {
				return fmt.Errorf("%s_PASSWORD must be replaced", prefix)
			}
			if existingPrefix, exists := emails[email]; exists {
				return fmt.Errorf("%s_EMAIL duplicates %s_EMAIL", prefix, existingPrefix)
			}
			emails[email] = prefix
			c.BootstrapTestAccounts = append(c.BootstrapTestAccounts, BootstrapAccount{
				Role: strings.ToLower(role), Name: name, Email: email, Password: password,
			})
		}
	}
	if ignored {
		c.warnSecurity(errors.New("test account bootstrap configuration ignored in this environment"))
	}
	return nil
}

func (c Config) CookieSecure() bool {
	return !c.AllowLoopbackHTTP()
}

func (c Config) AllowLoopbackHTTP() bool {
	return c.AppEnv == "development" || c.AppEnv == "local" || c.AppEnv == "test"
}

func (c *Config) warnSecurity(err error) {
	if err != nil {
		c.SecurityWarnings = append(c.SecurityWarnings, err)
	}
}

func (c *Config) writeNext(env string, current, next []byte) bool {
	enabled, err := boolValue(env, false)
	if enabled && (len(current) == 0 || len(next) == 0) {
		c.warnSecurity(fmt.Errorf("%s requires both the current and next key", env))
		return false
	}
	c.warnSecurity(err)
	return enabled
}

func (c *Config) loadProviderEncryption() {
	const env = "PROVIDER_CREDENTIAL_ENCRYPTION_KEY"
	var err error
	c.ProviderEncryptionKey, err = credentialKey(env)
	c.warnSecurity(err)
	if strings.TrimSpace(os.Getenv(env+"_NEXT")) != "" {
		c.NextProviderEncryptionKey, err = credentialKey(env + "_NEXT")
		c.warnSecurity(err)
	}
	c.WriteNextProviderEncryptionKey = c.writeNext(env+"_WRITE_NEXT", c.ProviderEncryptionKey, c.NextProviderEncryptionKey)
}

func credentialKey(env string) ([]byte, error) {
	raw, err := required(env)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s must be base64 for exactly 32 bytes", env)
	}
	return key, nil
}

func parseHTTPSProxies(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var proxies []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		proxy, err := netip.ParsePrefix(strings.TrimSpace(item))
		if err != nil || proxy.Bits() == 0 || proxy.Addr().Is4In6() {
			return nil, fmt.Errorf("HTTP_TRUSTED_PROXY_CIDRS requires a comma-separated list of restricted CIDRs")
		}
		proxies = append(proxies, proxy.Masked())
	}
	return proxies, nil
}

func (c *Config) securitySize(env string, fallback int64) int64 {
	size, err := int64Value(env, fallback)
	if err != nil {
		c.warnSecurity(err)
		return fallback
	}
	return size
}

func (c *Config) securityTimeout(env string, fallback time.Duration) time.Duration {
	timeout, err := durationFromInt(env, int(fallback/time.Second), time.Second)
	if err != nil {
		c.warnSecurity(err)
		return fallback
	}
	return timeout
}

func required(name string) (string, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return v, nil
}

func secret(name string, minLength int) ([]byte, error) {
	v, err := required(name)
	if err != nil {
		return nil, err
	}
	if len(v) < minLength {
		return nil, fmt.Errorf("%s must contain at least %d bytes", name, minLength)
	}
	if strings.HasPrefix(v, "replace_with") {
		return nil, fmt.Errorf("%s must be replaced", name)
	}
	return []byte(v), nil
}

func value(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func boolValue(name string, fallback bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback, nil
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be a boolean (true/false)", name)
	}
}

func intValue(name string, fallback int) (int, error) {
	v := value(name, strconv.Itoa(fallback))
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}

func int64Value(name string, fallback int64) (int64, error) {
	v := value(name, strconv.FormatInt(fallback, 10))
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}

func durationFromInt(name string, fallback int, unit time.Duration) (time.Duration, error) {
	n, err := intValue(name, fallback)
	if err != nil {
		return 0, err
	}
	if int64(n) > math.MaxInt64/int64(unit) {
		return 0, fmt.Errorf("%s is out of range", name)
	}
	return time.Duration(n) * unit, nil
}

func normalizeEmail(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

func anyNonEmpty(values ...string) bool {
	for _, value := range values {
		if value != "" {
			return true
		}
	}
	return false
}

func allNonEmpty(values ...string) bool {
	for _, value := range values {
		if value == "" {
			return false
		}
	}
	return true
}
