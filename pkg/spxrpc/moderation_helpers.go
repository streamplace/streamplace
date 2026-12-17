package spxrpc

import (
	"context"
	"fmt"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/moderation"
)

// DelegatedModerationContext contains validated session and client for delegated moderation actions
type DelegatedModerationContext struct {
	ModeratorDID    string
	StreamerClient  *oatproxy.XrpcClient
	StreamerSession *oatproxy.OAuthSession
}

// GetDelegatedModerationContext identifies the moderator (OAuth or PDS
// service auth), checks their permission, and returns a client for the
// streamer's stored session.
// This consolidates the repeated pattern in all moderation handlers to eliminate duplication and fix security issues
func (s *Server) GetDelegatedModerationContext(
	ctx context.Context,
	streamerDID string,
	action string,
) (*DelegatedModerationContext, error) {

	// Step 1: Identify the moderator
	moderator := GetCaller(ctx)
	if moderator == nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "you are not authorized")
	}
	moderatorDID := moderator.DID

	// Step 2: Check permission
	permChecker := moderation.NewPermissionChecker(s.model)
	if err := permChecker.CheckPermission(ctx, moderatorDID, streamerDID, action); err != nil {
		log.Warn(ctx, "permission denied", "moderator", moderatorDID, "streamer", streamerDID, "action", action, "error", err)
		return nil, echo.NewHTTPError(http.StatusForbidden, fmt.Sprintf("permission denied: %v", err))
	}

	// Step 3: Act with the streamer's stored session
	streamerSession, client, err := s.storedSessionClient(ctx, streamerDID)
	if err != nil {
		return nil, err
	}

	return &DelegatedModerationContext{
		ModeratorDID:    moderatorDID,
		StreamerClient:  client,
		StreamerSession: streamerSession,
	}, nil
}
