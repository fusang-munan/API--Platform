package dataplane

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

type blockedUsageBody struct {
	closed chan struct{}
	once   sync.Once
}

func (b *blockedUsageBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}

func (b *blockedUsageBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestUsageTailHasHardDeadline(t *testing.T) {
	body := &blockedUsageBody{closed: make(chan struct{})}
	observer := sseObserver{adapter: modelbinding.AdapterOpenaiResponses}
	start := time.Now()
	err := observeSSETail(context.Background(), body, &observer, make([]byte, 32<<10))
	elapsed := time.Since(start)
	if !errors.Is(err, errUsageTailTimeout) || elapsed < usageTailGrace || elapsed > 650*time.Millisecond {
		t.Fatalf("tail deadline: elapsed=%s err=%v", elapsed, err)
	}
}

func TestSocketReadBudgetStopsOversizedTailFrame(t *testing.T) {
	const maximum = 512 << 10
	allowTail := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.delta","delta":"hi"}`))
		<-allowTail
		_ = conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte("x"), maximum))
	}))
	defer upstream.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	budget := newSocketReadBudget()
	frames := readSocketFrames(context.Background(), conn, maximum, budget)
	first := <-frames
	if first.err != nil || !bytes.Contains(first.data, []byte("delta")) {
		t.Fatalf("prelude frame: %q %v", first.data, first.err)
	}
	budget.begin(maxUsageTailBytes)
	close(allowTail)
	select {
	case frame := <-frames:
		t.Logf("oversized tail frame retained %d bytes", len(frame.data))
		if !errors.Is(frame.err, errSocketReadBudget) || len(frame.data) > maxUsageTailBytes+4<<10 {
			t.Fatalf("oversized tail frame escaped the read budget: bytes=%d err=%v", len(frame.data), frame.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("oversized tail frame was not stopped")
	}
}

func TestSocketReadBudgetAllowsFrameExactlyAtLimit(t *testing.T) {
	const maximum = 512 << 10
	allowTail := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.delta","delta":"hi"}`))
		<-allowTail
		_ = conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte("x"), maxUsageTailBytes))
	}))
	defer upstream.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	budget := newSocketReadBudget()
	frames := readSocketFrames(context.Background(), conn, maximum, budget)
	if first := <-frames; first.err != nil {
		t.Fatalf("prelude frame: %v", first.err)
	}
	budget.begin(maxUsageTailBytes)
	close(allowTail)
	select {
	case frame := <-frames:
		if frame.err != nil || len(frame.data) != maxUsageTailBytes {
			t.Fatalf("exact-limit frame: bytes=%d err=%v", len(frame.data), frame.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("exact-limit frame was not accepted")
	}
}
