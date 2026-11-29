package dataplane

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func TestWebSocketAccessHighFrequencyUsesPeriodicChecks(t *testing.T) {
	var queries, closes atomic.Int32
	var revoked atomic.Bool
	checked := make(chan struct{}, 1)
	closed := make(chan int, 1)
	permit, stop := monitorWebSocketAccess(context.Background(), func(context.Context) error {
		queries.Add(1)
		select {
		case checked <- struct{}{}:
		default:
		}
		if revoked.Load() {
			return domain.NewError(domain.CodeNotFound, "fixture revoked access")
		}
		return nil
	}, func(code int, _ string) {
		closes.Add(1)
		closed <- code
	})
	defer stop()

	const workers, framesPerWorker = 8, 10000
	begin := time.Now()
	var refused atomic.Int32
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for range framesPerWorker {
				if !permit() {
					refused.Add(1)
				}
			}
		}()
	}
	group.Wait()
	if n := refused.Load(); n != 0 {
		t.Fatalf("refused %d healthy frames", n)
	}
	if n, max := queries.Load(), int32(time.Since(begin)/webSocketAccessCheckInterval)+1; n > max {
		t.Fatalf("%d checks while forwarding %d frames, want at most %d periodic checks", n, workers*framesPerWorker, max)
	}
	select {
	case <-checked:
	case <-time.After(3 * time.Second):
		t.Fatal("background authorization never checked the database")
	}
	revoked.Store(true)
	select {
	case code := <-closed:
		if code != websocket.ClosePolicyViolation {
			t.Fatalf("close code %d, want policy violation", code)
		}
	case <-time.After(webSocketAccessMaxAge + time.Second):
		t.Fatal("background verification did not close revoked connection")
	}
	stop()
	if permit() || closes.Load() != 1 {
		t.Fatalf("revoked connection accepted a frame or closed %d times", closes.Load())
	}
}
