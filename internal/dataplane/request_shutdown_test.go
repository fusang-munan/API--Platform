package dataplane

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

func TestForcedShutdownInterruptsDetachedHTTPAttempt(t *testing.T) {
	forced, force := context.WithCancel(context.Background())
	defer force()
	client, disconnect := context.WithCancel(lifecycle.WithDrain(context.Background(), context.Background(), forced))
	defer disconnect()
	request, err := http.NewRequestWithContext(client, http.MethodPost, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	attempt, _, cancel := beichenHTTPAttempt(request, time.Hour)
	defer cancel()
	httptrace.ContextClientTrace(attempt.Context()).GotConn(httptrace.GotConnInfo{})
	disconnect()
	force()
	select {
	case <-attempt.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("detached upstream attempt outlived forced shutdown")
	}
}

func TestForcedShutdownClosesWebSocketWithGoingAway(t *testing.T) {
	forced, force := context.WithCancel(context.Background())
	defer force()
	ctx := lifecycle.WithDrain(forced, context.Background(), forced)
	closed := make(chan int, 1)
	_, stop := monitorWebSocketAccess(ctx, func(context.Context) error { return nil }, func(code int, _ string) {
		closed <- code
	})
	defer stop()
	force()
	select {
	case code := <-closed:
		if code != websocket.CloseGoingAway {
			t.Fatalf("close code %d, want %d", code, websocket.CloseGoingAway)
		}
	case <-time.After(time.Second):
		t.Fatal("active WebSocket did not close after forced shutdown")
	}
}
