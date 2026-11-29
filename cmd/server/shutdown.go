package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

const (
	serverDrainGrace    = 20 * time.Second
	serverShutdownLimit = 30 * time.Second
)

type serverEndpoint struct {
	server   *http.Server
	listener net.Listener
}

type serverWorker struct {
	name string
	done <-chan struct{}
}

type serverRuntime struct {
	draining, work context.Context
	begin, force   context.CancelFunc
	mu             sync.Mutex
	active         int
	requestsDone   chan struct{}
	workers        []serverWorker
}

func newServerRuntime() *serverRuntime {
	draining, begin := context.WithCancel(context.Background())
	forced, force := context.WithCancel(context.Background())
	return &serverRuntime{draining: draining, work: lifecycle.WithDrain(forced, draining, forced),
		begin: begin, force: force, requestsDone: make(chan struct{})}
}

func (r *serverRuntime) trackRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		if r.draining.Err() != nil {
			r.mu.Unlock()
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}
		r.active++
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.active--
			if r.active == 0 && r.draining.Err() != nil {
				close(r.requestsDone)
			}
		}()
		// Tracking the handler also covers hijacked WebSockets, which http.Server
		// does not include in Shutdown.
		next.ServeHTTP(w, req)
	})
}

func (r *serverRuntime) startWorker(name string, run func(context.Context)) {
	done := make(chan struct{})
	r.workers = append(r.workers, serverWorker{name, done})
	go func() {
		defer close(done)
		run(r.work)
	}()
}

func (r *serverRuntime) serve(signal context.Context, endpoints []serverEndpoint, closeDependencies func() error) error {
	failures := make(chan error, len(endpoints))
	for _, endpoint := range endpoints {
		server := endpoint.server
		server.BaseContext = func(net.Listener) context.Context { return r.work }
		server.Handler = r.trackRequests(server.Handler)
		go func() {
			slog.Info("Nebula server listening", "address", endpoint.listener.Addr(), "tls", server.TLSConfig != nil)
			var err error
			if server.TLSConfig != nil {
				err = server.ServeTLS(endpoint.listener, "", "")
			} else {
				err = server.Serve(endpoint.listener)
			}
			failures <- fmt.Errorf("listener %s stopped: %w", server.Addr, err)
		}()
	}

	var serveErr error
	select {
	case <-signal.Done():
	case serveErr = <-failures:
	}
	err := r.shutdown(endpoints, serverDrainGrace, serverShutdownLimit, closeDependencies)
	return errors.Join(serveErr, err)
}

func (r *serverRuntime) shutdown(endpoints []serverEndpoint, grace, limit time.Duration, closeDependencies func() error) error {
	deadline, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	defer r.force()
	r.mu.Lock()
	r.begin()
	if r.active == 0 {
		close(r.requestsDone)
	}
	r.mu.Unlock()

	listenersDone := make(chan error, len(endpoints))
	for _, endpoint := range endpoints {
		go func() { listenersDone <- endpoint.server.Shutdown(deadline) }()
	}
	done := make(chan error, 1)
	go func() {
		var err error
		for range endpoints {
			err = errors.Join(err, <-listenersDone)
		}
		<-r.requestsDone
		for _, worker := range r.workers {
			<-worker.done
		}
		done <- errors.Join(err, closeDependencies())
	}()

	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		slog.Warn("graceful shutdown window elapsed; closing active connections", "grace", grace)
		r.force()
		for _, endpoint := range endpoints {
			go func() { _ = endpoint.server.Close() }()
		}
	case <-deadline.Done():
		return r.shutdownTimeout(limit)
	}
	select {
	case err := <-done:
		return err
	case <-deadline.Done():
		return r.shutdownTimeout(limit)
	}
}

func (r *serverRuntime) shutdownTimeout(limit time.Duration) error {
	r.mu.Lock()
	active := r.active
	r.mu.Unlock()
	pending := make([]string, 0, len(r.workers))
	for _, worker := range r.workers {
		select {
		case <-worker.done:
		default:
			pending = append(pending, worker.name)
		}
	}
	return fmt.Errorf("shutdown timed out after %s: active requests=%d, background workers=%v, listeners or dependency cleanup may still be pending", limit, active, pending)
}
