package spxrpc

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"gorm.io/gorm"

	"stream.place/streamplace/pkg/log"
)

// storedSessionClient is how the node writes to did's repo when the request
// brought no OAuth session for it: a caller its PDS vouched for (service
// auth), a peer node relaying a call, or a moderator acting for a streamer.
// It uses the newest session did stored here by signing in with OAuth,
// refreshed when it is close to expiring. Without one, the account has to
// sign in to this node once, which the 404 says.
func (s *Server) storedSessionClient(ctx context.Context, did string) (*oatproxy.OAuthSession, *oatproxy.XrpcClient, error) {
	session, err := s.statefulDB.GetSessionByDID(did)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Error(ctx, "failed to get stored session", "did", did, "error", err)
		return nil, nil, echo.NewHTTPError(http.StatusInternalServerError, "error getting stored session")
	}
	if session != nil {
		session, err = s.op.RefreshIfNeeded(session)
		if err != nil {
			log.Error(ctx, "failed to refresh stored session", "did", did, "error", err)
			return nil, nil, echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("error refreshing stored session: %v", err))
		}
	}
	if session == nil {
		return nil, nil, echo.NewHTTPError(http.StatusNotFound, fmt.Sprintf("streamer session not found: %s has to sign in to this node with OAuth once so it can act for them", did))
	}
	client, err := s.op.GetXrpcClient(session)
	if err != nil {
		log.Error(ctx, "failed to get client for stored session", "did", did, "error", err)
		return nil, nil, echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("error getting stored session client: %v", err))
	}
	return session, client, nil
}
