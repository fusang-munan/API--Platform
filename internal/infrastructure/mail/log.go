package mail

import (
	"context"
	"errors"
	"log/slog"
)

// LogSender is a local mail sink. Its default log omits the entire message.
type LogSender struct{ logSecrets bool }

func NewLogSender(logSecrets bool) *LogSender {
	return &LogSender{logSecrets: logSecrets}
}

func (s *LogSender) Send(_ context.Context, to, subject, text string) error {
	if s.logSecrets {
		slog.Info("local mail delivery", "to", to, "subject", subject, "body", text)
	} else {
		slog.Info("local mail delivery")
	}
	return nil
}

type UnavailableSender struct{}

func (UnavailableSender) Send(context.Context, string, string, string) error {
	return errors.New("SMTP delivery is unavailable")
}
