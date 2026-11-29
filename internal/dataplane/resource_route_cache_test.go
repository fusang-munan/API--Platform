package dataplane_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/cache"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type resourceRouteRESP struct {
	mu     sync.RWMutex
	values map[string]string
}

func newResourceRouteCache(t *testing.T) *cache.Store {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &resourceRouteRESP{values: map[string]string{}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go fixture.serve(conn)
		}
	}()
	store, err := cache.New("redis://"+listener.Addr().String()+"/0?protocol=2", 100)
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = store.Close()
		_ = listener.Close()
	})
	return store
}

func (fixture *resourceRouteRESP) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		command, err := readResourceRouteCommand(reader)
		if err != nil {
			return
		}
		var reply string
		switch strings.ToLower(command[0]) {
		case "hello":
			reply = "-ERR unknown command 'hello'\r\n"
		case "select", "client":
			reply = "+OK\r\n"
		case "ping":
			reply = "+PONG\r\n"
		case "set":
			fixture.mu.Lock()
			fixture.values[command[1]] = command[2]
			fixture.mu.Unlock()
			reply = "+OK\r\n"
		case "get":
			fixture.mu.RLock()
			value, found := fixture.values[command[1]]
			fixture.mu.RUnlock()
			if found {
				reply = fmt.Sprintf("$%d\r\n%s\r\n", len(value), value)
			} else {
				reply = "$-1\r\n"
			}
		default:
			reply = "-ERR unsupported fixture command\r\n"
		}
		if _, err := io.WriteString(conn, reply); err != nil {
			return
		}
	}
}

func readResourceRouteCommand(reader *bufio.Reader) ([]string, error) {
	head, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	count, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(head, "*")))
	if err != nil || count < 1 || count > 100 {
		return nil, fmt.Errorf("invalid fixture command header %q", head)
	}
	command := make([]string, 0, count)
	for range count {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		length, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(header, "$")))
		if err != nil || length < 0 || length > 16384 {
			return nil, fmt.Errorf("invalid fixture argument header %q", header)
		}
		payload := make([]byte, length+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return nil, err
		}
		command = append(command, string(payload[:length]))
	}
	return command, nil
}

func (f lifecycleFixture) gatewayWithResourceCache(t *testing.T, routeCache *cache.Store) *dataplane.Gateway {
	t.Helper()
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, f.db)))
	return dataplane.NewGateway(client, usage.NewStore(f.db), routeCache, f.manager, dataplane.Config{
		MaxRequestBytes: 4096, ResourceRouteTTL: time.Hour,
	})
}
