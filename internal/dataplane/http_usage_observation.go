package dataplane

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

const (
	usageTailGrace        = 500 * time.Millisecond
	maxUsageTailBytes     = 256 << 10
	usageFormatProbeBytes = 512
)

var (
	errUsageTailTimeout = errors.New("timed out observing the upstream usage tail")
	errUsageTailLimit   = errors.New("upstream usage tail exceeded the observation limit")
)

func generatedUsage(adapter modelbinding.Adapter, path string) bool {
	switch adapter {
	case modelbinding.AdapterOpenaiCompatible, modelbinding.AdapterOpenaiResponses,
		modelbinding.AdapterAnthropic, modelbinding.AdapterGoogleGeminiV1beta:
		return jsonRequiresTerminal(adapter, path)
	}
	return false
}

func identityResponse(response *http.Response) bool {
	encoding := strings.TrimSpace(response.Header.Get("Content-Encoding"))
	return encoding == "" || strings.EqualFold(encoding, "identity")
}

// Select an observer using a small replayable prefix. Only the observation
// path changes. The original headers and body bytes still reach the client.
func observeAsSSE(response *http.Response, sniff bool) bool {
	declared := isSSEResponse(response)
	if !sniff {
		return declared
	}
	if !identityResponse(response) {
		return false
	}
	prefix := bufio.NewReaderSize(response.Body, usageFormatProbeBytes)
	response.Body = struct {
		io.Reader
		io.Closer
	}{prefix, response.Body}
	if _, err := prefix.Peek(1); err != nil {
		return declared
	}
	// Inspect only bytes buffered by the first read so an upstream pause
	// between chunks cannot delay forwarding a correctly labeled stream.
	raw, _ := prefix.Peek(prefix.Buffered())
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 {
		return declared
	}
	switch raw[0] {
	case '{', '[':
		return false
	case ':':
		return true
	}
	for _, field := range []string{"data:", "event:", "id:", "retry:"} {
		if bytes.HasPrefix(raw, []byte(field)) || bytes.HasPrefix([]byte(field), raw) {
			return true
		}
	}
	return declared
}

type usageTailChunk struct {
	data []byte
	err  error
}

// Read into bounded chunks on one goroutine so the caller can enforce a hard
// deadline even when the transport does not wake a blocked read on Close.
func observeSSETail(ctx context.Context, body io.ReadCloser, observer *sseObserver, buffer []byte) error {
	if len(buffer) == 0 {
		return errUsageTailLimit
	}
	done := make(chan struct{})
	chunks := make(chan usageTailChunk, 1)
	go func() {
		defer close(chunks)
		for remaining := maxUsageTailBytes; remaining > 0; {
			part := make([]byte, min(len(buffer), 32<<10, remaining))
			n, err := body.Read(part)
			select {
			case chunks <- usageTailChunk{data: part[:n], err: err}:
			case <-done:
				return
			}
			remaining -= n
			if err != nil {
				return
			}
		}
	}()
	defer close(done)
	timer := time.NewTimer(usageTailGrace)
	defer timer.Stop()
	for remaining := maxUsageTailBytes; remaining > 0; {
		select {
		case <-lifecycle.Forced(ctx):
			return context.Canceled
		case <-timer.C:
			go body.Close()
			return errUsageTailTimeout
		case chunk, open := <-chunks:
			if !open {
				return io.EOF
			}
			observed := min(len(chunk.data), remaining)
			observer.observe(chunk.data[:observed])
			remaining -= len(chunk.data)
			if observer.failed || observer.terminal && observer.adapter != modelbinding.AdapterGoogleGeminiV1beta && !observer.wantsTrailingUsage() {
				return chunk.err
			}
			if chunk.err != nil {
				return chunk.err
			}
		}
	}
	go body.Close()
	return errUsageTailLimit
}

// Closing an upstream body must not hold the terminal-usage transaction.
// The background closer itself is bounded even if Close never returns.
func closeUpstreamBody(body io.Closer) {
	if body == nil {
		return
	}
	go func() {
		done := make(chan struct{})
		go func() {
			_ = body.Close()
			close(done)
		}()
		timer := time.NewTimer(usageTailGrace)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}()
}

func limitSSECancellation(client, attempt context.Context, cancel context.CancelFunc) func() {
	stop := context.AfterFunc(client, func() {
		timer := time.NewTimer(usageTailGrace)
		defer timer.Stop()
		select {
		case <-attempt.Done():
		case <-lifecycle.Forced(client):
		case <-timer.C:
			cancel()
		}
	})
	return func() { stop() }
}
