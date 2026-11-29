package controlplane

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func (s *Service) StudentRecentCallsWindow(ctx context.Context, userID uuid.UUID, rangeValue string,
	start, end *time.Time, cursor *usage.StudentRecentCursor, limit int) (usage.StudentRecentCallsPage, error) {
	return s.usage.StudentRecentCallsWindow(ctx, userID, rangeValue, start, end, cursor, limit)
}
