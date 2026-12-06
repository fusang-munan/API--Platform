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

// The caller remains the sole reader. Closing the body on timeout wakes an
// outstanding read without a goroutine or buffer dedicated to reading it.
func observeSSETail(ctx context.Context, body io.ReadCloser, observer *sseObserver, buffer []byte) error {
	deadline, cancel := context.WithTimeout(context.WithoutCancel(ctx), usageTailGrace)
	defer cancel()
	stop := context.AfterFunc(deadline, func() { _ = body.Close() })
	defer stop()
	for remaining := maxUsageTailBytes; remaining > 0; {
		select {
		case <-lifecycle.Forced(ctx):
			return context.Canceled
		default:
		}
		n, err := body.Read(buffer[:min(remaining, len(buffer))])
		observer.observe(buffer[:n])
		remaining -= n
		if observer.failed || observer.terminal && observer.adapter != modelbinding.AdapterGoogleGeminiV1beta && !observer.wantsTrailingUsage() {
			return err
		}
		if deadline.Err() != nil {
			return errUsageTailTimeout
		}
		if err != nil {
			return err
		}
	}
	return errUsageTailLimit
}
