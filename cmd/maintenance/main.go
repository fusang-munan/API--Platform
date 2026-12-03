package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/starprince1234/Nebula-api/internal/config"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "healthcheck":
		err = checkHealth()
	case len(os.Args) >= 2 && os.Args[1] == "pending-trial":
		err = runPendingTrialCommand(os.Args[2:])
	case len(os.Args) == 1:
		err = runMaintenance()
	default:
		err = errors.New("usage: nebula-maintenance [healthcheck | pending-trial [--once]]")
	}
	if err != nil {
		slog.Error("maintenance failed", "error", err)
		os.Exit(1)
	}
}

func startupMarker() string {
	return filepath.Join(os.TempDir(), "nebula-maintenance-started")
}

func checkHealth() error {
	data, err := os.ReadFile(startupMarker())
	if err != nil {
		return err
	}
	startedAt, err := time.Parse(time.RFC3339Nano, string(data))
	if err != nil {
		return err
	}
	databaseURL, err := config.LoadDatabaseURL()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, sqlDB, err := db.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer client.Close()
	return usage.NewStore(sqlDB).CheckMaintenance(ctx, startedAt)
}

func runMaintenance() error {
	databaseURL, err := config.LoadDatabaseURL()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	startup, stopStartup := context.WithTimeout(ctx, 10*time.Second)
	defer stopStartup()
	client, sqlDB, err := db.Open(startup, databaseURL)
	if err != nil {
		return err
	}
	var startedAt time.Time
	if err := sqlDB.QueryRowContext(startup, "SELECT clock_timestamp()").Scan(&startedAt); err != nil {
		client.Close()
		return err
	}
	if err := os.WriteFile(startupMarker(), []byte(startedAt.Format(time.RFC3339Nano)), 0600); err != nil {
		client.Close()
		return err
	}
	stopStartup()
	store := usage.NewStore(sqlDB)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		runCycles(ctx, store, false, time.Minute, 40*time.Second)
	}()
	go func() {
		defer workers.Done()
		runCycles(ctx, store, true, time.Hour, 90*time.Second)
	}()

	<-ctx.Done()
	done := make(chan error, 1)
	go func() {
		workers.Wait()
		done <- client.Close()
	}()
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	select {
	case err := <-done:
		return err
	case <-timeout.C:
		return errors.New("maintenance shutdown timed out after 30 seconds")
	}
}

func runCycles(ctx context.Context, store *usage.Store, hourly bool, interval, budget time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		cycle, cancel := context.WithTimeout(ctx, budget)
		err := store.RunMaintenance(cycle, hourly)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("maintenance cycle failed", "hourly", hourly, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
