package mail

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestLocalMailLogRequiresExplicitOptIn(t *testing.T) {
	var output bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(prior) })
	const secret = "fixture-invitation-token"
	for _, optIn := range []bool{false, true} {
		output.Reset()
		if err := NewLogSender(optIn).Send(context.Background(), "local@example.test", "Invitation", secret); err != nil {
			t.Fatal(err)
		}
		if logged := strings.Contains(output.String(), secret); logged != optIn {
			t.Fatalf("secret occurrence %t, want %t", logged, optIn)
		}
	}
}
