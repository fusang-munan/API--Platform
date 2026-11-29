package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	httpapi "github.com/starprince1234/Nebula-api/internal/api/http"
	"github.com/starprince1234/Nebula-api/internal/config"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/cache"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/labtls"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/mail"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
	"github.com/starprince1234/Nebula-api/internal/requestbody"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "maintenance-healthcheck" {
		if err := checkMaintenanceEndpoint(); err != nil {
			slog.Error("maintenance HTTPS healthcheck failed", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	for _, warning := range cfg.SecurityWarnings {
		slog.Warn("security configuration", "reason", warning)
	}
	signalContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startupContext, startupCancel := context.WithTimeout(signalContext, 30*time.Second)
	defer startupCancel()

	dbClient, sqlDB, err := db.Open(startupContext, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	runtimeStarted := false
	defer func() {
		if !runtimeStarted {
			_ = dbClient.Close()
		}
	}()
	sqlDB.SetMaxOpenConns(50)
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	verifySchema := func(ctx context.Context) error { return db.VerifyMigrations(ctx, sqlDB) }
	if err := verifySchema(startupContext); err != nil {
		return fmt.Errorf("verify required migrations: %w", err)
	}

	cacheStore, err := cache.New(cfg.RedisURL, cfg.SSEStreamMaxLength)
	if err != nil {
		return err
	}
	defer func() {
		if !runtimeStarted {
			_ = cacheStore.Close()
		}
	}()
	if err := cacheStore.Ping(startupContext); err != nil {
		return err
	}

	securityManager, err := security.NewRuntimeManager(
		cfg.JWTSigningKey,
		cfg.AuthPepper,
		cfg.APIKeyPepper,
		cfg.ProviderEncryptionKey,
		cfg.AccessTTL,
		security.KeyRotation{
			NextAPIKeyPepper: cfg.NextAPIKeyPepper, WriteNextAPIKey: cfg.WriteNextAPIKeyPepper,
			NextEncryptionKey: cfg.NextProviderEncryptionKey, WriteNextEncrypted: cfg.WriteNextProviderEncryptionKey,
		},
	)
	if err != nil {
		return err
	}
	var mailer mail.Sender = mail.UnavailableSender{}
	smtpConfigured := false
	switch {
	case cfg.SMTPMode == "log":
		mailer = mail.NewLogSender(cfg.LogAuthMailSecrets)
		slog.Warn("using local mail sink", "log_auth_mail_secrets", cfg.LogAuthMailSecrets)
		if cfg.ExposeVerificationCodeInResponse {
			slog.Warn("EXPOSE_VERIFICATION_CODE_IN_RESPONSE=true: registration codes are returned in API responses (demo only)")
		}
	case !cfg.SMTPUnavailable:
		smtpMailer, err := mail.NewSMTP(
			cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass,
			cfg.SMTPFrom, cfg.SMTPFromName, cfg.SMTPTLSMode, cfg.SMTPTimeout,
		)
		if err != nil {
			slog.Warn("SMTP configuration unavailable")
		} else {
			mailer = smtpMailer
			smtpConfigured = true
		}
	}
	controlService := controlplane.NewService(
		dbClient, sqlDB, cacheStore, securityManager, mailer,
		controlplane.Config{
			AccessTTL: cfg.AccessTTL, RefreshTTL: cfg.RefreshTTL,
			VerificationTTL: cfg.VerificationTTL, SendCooldown: cfg.SendCooldown,
			MaxAttempts: cfg.MaxAttempts, Lockout: cfg.Lockout,
			InvitationTTL: cfg.InvitationTTL, PublicAppURL: cfg.PublicAppURL,
			ExposeVerificationCodeInResponse: cfg.ExposeVerificationCodeInResponse,
		},
	)
	if err := controlService.BootstrapTeacher(
		startupContext,
		cfg.BootstrapTeacherName,
		cfg.BootstrapTeacherEmail,
		cfg.BootstrapTeacherPassword,
	); err != nil {
		return err
	}
	bootstrapTestAccounts := make([]controlplane.BootstrapAccount, 0, len(cfg.BootstrapTestAccounts))
	for _, account := range cfg.BootstrapTestAccounts {
		bootstrapTestAccounts = append(bootstrapTestAccounts, controlplane.BootstrapAccount{
			Role: account.Role, Name: account.Name, Email: account.Email, Password: account.Password,
		})
	}
	if err := controlService.BootstrapTestAccounts(startupContext, bootstrapTestAccounts); err != nil {
		return err
	}
	// Optional provisioning cannot consume the core bootstrap deadline.
	provisionContext, cancelProvision := context.WithTimeout(signalContext, 30*time.Second)
	recipient := initializeBeichenDelivery(provisionContext, controlService)
	cancelProvision()

	usageStore := usage.NewStore(sqlDB)
	gateway := dataplane.NewGateway(dbClient, usageStore, cacheStore, securityManager, dataplane.Config{
		ConnectTimeout:        cfg.UpstreamConnectTimeout,
		ResponseHeaderTimeout: cfg.UpstreamResponseHeaderTimeout,
		MaxRequestBytes:       cfg.GatewayMaxRequestBytes,
		RequestBodyTimeout:    cfg.GatewayBodyTimeout,
		ResourceRouteTTL:      cfg.GatewayResourceRouteTTL,
		AllowedOrigin:         cfg.PublicAppURL,
	})
	newServer := func(addr, origin string, secure bool, workspace httpapi.SchoolWorkspace) *http.Server {
		api := httpapi.NewServer(controlService, securityManager, cacheStore, gateway,
			httpapi.HealthDependencies{Database: sqlDB, Cache: cacheStore, Schema: verifySchema, Release: os.Getenv("NEBULA_RELEASE_ID")},
			httpapi.Config{
				CookieSecure: secure, RefreshTTL: cfg.RefreshTTL, SSEHeartbeat: cfg.SSEHeartbeat,
				AllowedOrigin: origin, SchoolWorkspace: workspace,
				AllowLoopbackHTTP: cfg.AllowLoopbackHTTP(), TrustedHTTPSProxies: cfg.TrustedHTTPSProxies,
				ControlMaxRequestBytes: cfg.ControlMaxRequestBytes, ControlBodyTimeout: cfg.ControlBodyTimeout,
			},
		)
		return &http.Server{
			Addr: addr, Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 1 << 20,
		}
	}
	httpServer := newServer(cfg.HTTPAddress, cfg.PublicAppURL, cfg.CookieSecure(), httpapi.SchoolWorkspace{})
	httpListener, err := net.Listen("tcp", httpServer.Addr)
	if err != nil {
		return fmt.Errorf("listen on HTTP address: %w", err)
	}
	endpoints := []serverEndpoint{{httpServer, httpListener}}
	server := newServerRuntime()
	addr, origin, dir := os.Getenv("LAB_MAINTENANCE_TLS_ADDR"), os.Getenv("LAB_MAINTENANCE_TLS_ORIGIN"), os.Getenv("LAB_MAINTENANCE_TLS_DIR")
	if addr != "" || origin != "" || dir != "" {
		workspace, workspaceErr := httpapi.ParseSchoolWorkspace(
			os.Getenv("LAB_BEICHEN_WORKSPACE_TEACHER_ID"), os.Getenv("LAB_BEICHEN_WORKSPACE_URL"), origin)
		if workspaceErr != nil {
			slog.Warn("school browser workspace unavailable", "reason", workspaceErr)
		}
		secureServer := newServer(addr, origin, true, workspace)
		listener, cert, err := openMaintenanceListener(secureServer, dir, origin)
		if err != nil {
			slog.Error("maintenance HTTPS unavailable", "reason", err)
		} else {
			endpoints = append(endpoints, serverEndpoint{secureServer, listener})
			fingerprint := labtls.Fingerprint(cert)
			var notice http.Handler
			if smtpConfigured {
				release := os.Getenv("LAB_MAINTENANCE_RELEASE")
				var noticeDone <-chan struct{}
				notice, _, noticeDone = newCertificateNotice(server.work, release, origin,
					os.Getenv("LAB_CERTIFICATE_NOTICE_REQUEST_SHA256"), os.Getenv("LAB_CERTIFICATE_NOTICE_EXPIRES_AT"),
					func(ctx context.Context, digest []byte) error {
						return controlService.SendCertificateNotice(ctx, digest, release, origin, fingerprint)
					})
				if noticeDone != nil {
					server.workers = append(server.workers, serverWorker{"certificate notice", noticeDone})
				}
			}
			secureServer.Handler = maintenanceHandler(secureServer.Handler, smtpConfigured, notice,
				newSchoolFrontend(schoolFrontendOrigin))
			if recipient != nil {
				secureServer.Handler = recipientHandler(*recipient, secureServer.Handler)
			}
			slog.Info("maintenance HTTPS certificate", "origin", origin, "sha256", fingerprint)
		}
	}
	server.startWorker("terminal pending", func(ctx context.Context) { usage.RunTerminalPending(ctx, sqlDB) })
	server.startWorker("Beichen sync", controlService.Beichen().Run)
	server.startWorker("Beichen receipts", func(ctx context.Context) { controlService.Beichen().RunReceipts(ctx, usageStore) })
	server.startWorker("Beichen probes", func(ctx context.Context) { controlService.Beichen().RunProbes(ctx, cfg.BeichenProbesEnabled) })
	server.startWorker("catalog materialization", func(ctx context.Context) {
		materialize := func() {
			runContext, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			if err := controlService.MaterializeBeichenCatalogs(runContext); err != nil && ctx.Err() == nil {
				slog.Warn("北辰目录物化未完成", "error", err)
			}
		}
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for lifecycle.Draining(ctx).Err() == nil && ctx.Err() == nil {
			materialize()
			select {
			case <-ctx.Done():
				return
			case <-lifecycle.Draining(ctx).Done():
				return
			case <-ticker.C:
			}
		}
	})
	runtimeStarted = true
	return server.serve(signalContext, endpoints, func() error {
		return errors.Join(cacheStore.Close(), dbClient.Close())
	})
}

func configureBeichen(ctx context.Context, service *controlplane.Service, channels, token, legacyGroups string) error {
	service.Beichen().ConfigurePanelFallback(token)
	if legacyGroups != "" {
		if err := service.Beichen().ConfigurePanel(token, legacyGroups); err != nil {
			return err
		}
	}
	if channels == "" {
		slog.Info("未提供 BEICHEN_CHANNELS_JSON，跳过北辰渠道预配置")
		return nil
	}
	result, err := service.ProvisionBeichenChannels(ctx, channels, token)
	if err != nil {
		return err
	}
	slog.Info("北辰渠道数据库配置已核对", "bound", result.Bound, "disabled", result.Disabled,
		"awaiting_web_access", result.AwaitingAccess)
	return nil
}

func maintenanceHandler(next http.Handler, mailEnabled bool, notice, frontend http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if notice != nil && p == certificateNoticePath {
			notice.ServeHTTP(w, r)
			return
		}
		if p == "/.well-known/nebula-maintenance" {
			requestbody.Refuse(w, r)
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			if mailEnabled {
				_, _ = w.Write([]byte(`{"email_delivery":"smtp_configured"}`))
			} else {
				_, _ = w.Write([]byte(`{"email_delivery":"log_only"}`))
			}
			return
		}
		// Keep API path parameters, headers and queries intact for the existing handlers.
		if strings.HasPrefix(p, "/api/v1/") || strings.HasPrefix(p, "/v1/") ||
			strings.HasPrefix(p, "/v1beta/models/") || p == "/v2/rerank" {
			next.ServeHTTP(w, r)
			return
		}
		requestbody.Refuse(w, r)
		frontend.ServeHTTP(w, r)
	})
}
