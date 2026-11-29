package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/config"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
)

func main() {
	cfg, err := config.LoadProviderCatalogWorker()
	if err != nil {
		slog.Error("load provider catalog worker configuration", "error", err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	client, sqlDB, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("open provider catalog database", "error", err)
		os.Exit(1)
	}
	defer client.Close()
	for _, warning := range cfg.SecurityWarnings {
		slog.Warn("security configuration", "reason", warning)
	}
	security, err := crypto.NewRuntimeManager(nil, nil, nil, cfg.ProviderEncryptionKey, time.Minute,
		crypto.KeyRotation{
			NextEncryptionKey:  cfg.NextProviderEncryptionKey,
			WriteNextEncrypted: cfg.WriteNextProviderEncryptionKey,
		})
	if err != nil {
		slog.Error("create credential decryptor", "error", err)
		os.Exit(1)
	}
	runner := &catalog.ProviderSyncRunner{
		DB:      sqlDB,
		Ent:     client,
		Decrypt: security.DecryptCredential,
	}
	run := func(daily bool) {
		var synced int
		var err error
		if daily {
			synced, err = runner.SyncActiveProviders(ctx)
		} else {
			synced, err = runner.RetryFailedProviders(ctx)
		}
		if err != nil {
			slog.Error("provider catalog sync incomplete", "synced_keys", synced, "error", err)
			return
		}
		if daily || synced > 0 {
			slog.Info("provider catalog sync completed", "synced_keys", synced)
		}
	}
	run(true)
	location := time.FixedZone("UTC+8", 8*60*60)
	retry := time.NewTicker(time.Minute)
	defer retry.Stop()
	for {
		now := time.Now().In(location)
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, location)
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-retry.C:
			timer.Stop()
			run(!time.Now().Before(next))
		case <-timer.C:
			run(true)
		}
	}
}
