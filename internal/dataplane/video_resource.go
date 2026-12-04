package dataplane

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

var errResourceRouteUnavailable = errors.New("owned resource route is unavailable")

func videoResourceID(body []byte) string {
	payload := jsonObject(body)
	for _, field := range []string{"id", "task_id"} {
		if id := rawString(payload[field]); validResourceID(id) {
			return id
		}
	}
	return ""
}

func (g *Gateway) ownedResourceRoute(ctx context.Context, key *ent.APIKey, resourceID string) (usage.VideoCreation, error) {
	creation, err := g.usage.VideoCreationRoute(ctx, key.ID, key.OwnerUserID, key.ProjectID, resourceID,
		time.Now().Add(-g.config.ResourceRouteTTL))
	if errors.Is(err, sql.ErrNoRows) {
		return usage.VideoCreation{}, errResourceRouteUnavailable
	}
	return creation, err
}
