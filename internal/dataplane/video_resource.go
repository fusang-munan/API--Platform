package dataplane

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/cache"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

var errResourceRouteUnavailable = errors.New("owned resource route is unavailable")

func scopedResourceType(resourceType string, keyID uuid.UUID) string {
	return "v2:" + keyID.String() + ":" + resourceType
}

func videoResourceID(body []byte) string {
	payload := jsonObject(body)
	for _, field := range []string{"id", "task_id"} {
		if id := rawString(payload[field]); validResourceID(id) {
			return id
		}
	}
	return ""
}

func (g *Gateway) ownedResourceRoute(ctx context.Context, keyID uuid.UUID, resourceType, resourceID string) (uuid.UUID, uuid.UUID, error) {
	// Old cache records contain only the binding. The original creation call
	// can independently prove ownership for many existing video resources.
	binding, credential, err := g.usage.VideoCreationRoute(ctx, keyID, resourceID, time.Now().Add(-g.config.ResourceRouteTTL))
	if err == nil {
		return binding, credential, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return binding, credential, err
	}
	if g.cache == nil {
		return uuid.Nil, uuid.Nil, errResourceRouteUnavailable
	}
	value, err := g.cache.GetGatewayResourceRoute(ctx, scopedResourceType(resourceType, keyID), resourceID)
	if errors.Is(err, cache.ErrSessionMissing) {
		return uuid.Nil, uuid.Nil, errResourceRouteUnavailable
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	bindingText, credentialText, found := strings.Cut(value, "/")
	if !found {
		return uuid.Nil, uuid.Nil, errResourceRouteUnavailable
	}
	binding, err = uuid.Parse(bindingText)
	if err != nil {
		return uuid.Nil, uuid.Nil, errResourceRouteUnavailable
	}
	credential, err = uuid.Parse(credentialText)
	if err != nil {
		return uuid.Nil, uuid.Nil, errResourceRouteUnavailable
	}
	return binding, credential, nil
}

func (g *Gateway) rememberResourceRoute(ctx context.Context, resourceType, resourceID string, keyID uuid.UUID, candidate usage.CallRoute) {
	if g.cache == nil {
		return
	}
	ctx, cancel := usageFinishContext(ctx)
	defer cancel()
	value := candidate.BindingID.String() + "/" + candidate.CredentialID.String()
	_ = g.cache.SetGatewayResourceRoute(ctx, scopedResourceType(resourceType, keyID), resourceID, value, g.config.ResourceRouteTTL)
}
