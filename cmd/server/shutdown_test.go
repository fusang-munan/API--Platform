package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

func TestShutdownWaitsForSSEWebSocketAndWorker(t *testing.T) {
	runtime := newServerRuntime()
	sseEnded, socketEnded, workerMayFinish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	runtime.startWorker("test terminal writer", func(ctx context.Context) {
		<-lifecycle.Draining(ctx).Done()
		select {
		case <-workerMayFinish:
		case <-ctx.Done():
		}
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-lifecycle.Draining(r.Context()).Done()
		close(sseEnded)
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, req *http.Request) {
		upgrader := websocket.Upgrader{}
		socket, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		defer socket.Close()
		stop := context.AfterFunc(req.Context(), func() { _ = socket.Close() })
		defer stop()
		if _, message, err := socket.ReadMessage(); err == nil && string(message) == "terminal usage" {
			close(socketEnded)
		}
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	signal, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runtime.serve(signal, []serverEndpoint{{&http.Server{Handler: mux}, listener}}, func() error {
			return nil
		})
	}()
	timeout, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	request, _ := http.NewRequestWithContext(timeout, http.MethodGet, "http://"+listener.Addr().String()+"/events", nil)
	events, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	socket, _, err := websocket.DefaultDialer.DialContext(timeout, "ws://"+listener.Addr().String()+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	cancel()
	select {
	case <-sseEnded:
	case <-timeout.Done():
		t.Fatal("idle SSE did not exit on drain")
	}
	select {
	case err := <-done:
		t.Fatalf("server exited before the hijacked request or worker: %v", err)
	default:
	}
	if err := socket.WriteMessage(websocket.TextMessage, []byte("terminal usage")); err != nil {
		t.Fatalf("in-flight WebSocket was closed during its grace period: %v", err)
	}
	select {
	case <-socketEnded:
	case <-timeout.Done():
		t.Fatal("WebSocket terminal message was not processed")
	}
	close(workerMayFinish)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-timeout.Done():
		t.Fatal("shutdown did not wait successfully")
	}
}

func TestShutdownDeadlineCoversCancellationAndStuckWorkers(t *testing.T) {
	runtime := newServerRuntime()
	defer runtime.force()
	unblock := make(chan struct{})
	defer close(unblock)
	runtime.startWorker("blocked worker", func(context.Context) { <-unblock })
	started, cancelled := make(chan struct{}), make(chan struct{})
	handler := runtime.trackRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
	}))
	request := httptest.NewRequest(http.MethodGet, "/stream", nil).WithContext(runtime.work)
	go handler.ServeHTTP(httptest.NewRecorder(), request)
	<-started
	start := time.Now()
	err := runtime.shutdown(nil, 10*time.Millisecond, 80*time.Millisecond, func() error {
		return errors.New("dependencies should stay open until the workers finish")
	})
	if err == nil || !strings.Contains(err.Error(), "shutdown timed out") ||
		!strings.Contains(err.Error(), "blocked worker") || time.Since(start) > time.Second {
		t.Fatalf("unexpected bounded shutdown result after %s: %v", time.Since(start), err)
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("request was not cancelled at the end of its grace period")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("draining server accepted traffic: %d", response.Code)
	}
}
