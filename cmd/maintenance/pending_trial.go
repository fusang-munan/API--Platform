package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/starprince1234/Nebula-api/internal/config"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func runPendingTrialCommand(args []string) error {
	once := len(args) == 1 && args[0] == "--once"
	if !once && len(args) != 0 {
		return errors.New("usage: nebula-maintenance pending-trial [--once]")
	}
	databaseURL, err := config.LoadDatabaseURL()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	sqlDB, err := sql.Open(db.DriverName, databaseURL)
	if err != nil {
		return errors.New("pending trial could not connect to PostgreSQL")
	}
	defer sqlDB.Close()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	for ctx.Err() == nil {
		progress, err := usage.ScanBeichenPendingTrials(ctx, sqlDB, 0, func(p usage.PendingTrialProgress) {
			logger.InfoContext(ctx, "beichen_pending_trial_progress", "progress", p)
		})
		failed := err != nil || progress.Failures > 0
		args := []any{"progress", progress}
		next := time.Now().UTC().Add(time.Minute)
		if !once && ctx.Err() == nil {
			args = append(args, "next_sweep_at", next)
			if failed {
				args = append(args, "next_retry_at", next)
			}
		}
		level := slog.LevelInfo
		if failed && ctx.Err() == nil {
			level = slog.LevelWarn
		}
		logger.Log(ctx, level, "beichen_pending_trial_finished", args...)
		if once {
			if failed {
				return errors.New("pending trial finished with read failures")
			}
			return nil
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil
}
