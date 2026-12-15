package spxrpc

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	placestreamtypes "stream.place/streamplace/pkg/placestream"
)

func (s *Server) handlePlaceStreamBroadcastGetBroadcaster(ctx context.Context) (*placestreamtypes.BroadcastGetBroadcaster_Output, error) {
	broadcaster := fmt.Sprintf("did:web:%s", s.cli.BroadcasterHost)
	server := fmt.Sprintf("did:web:%s", s.cli.ServerHost)
	out := &placestreamtypes.BroadcastGetBroadcaster_Output{
		Broadcaster: broadcaster,
		Server:      &server,
	}
	// Asked for on every dial by a peer pushing streams here (--peers):
	// the URL carries a self-signed certificate's hash, which rotates.
	if s.MoqURL != nil {
		if u := s.MoqURL(); u != "" {
			out.MoqURL = &u
		}
	}
	return out, nil
}

func (s *Server) handlePlaceStreamBroadcastGetSyndication(ctx context.Context, repo string) (*placestreamtypes.BroadcastDefs_SyndicationState, error) {
	ident, err := s.syndicationTarget(ctx, repo)
	if err != nil {
		return nil, err
	}
	return s.syndicationState(ctx, ident)
}

func (s *Server) handlePlaceStreamBroadcastSyndicate(ctx context.Context, body *placestreamtypes.BroadcastSyndicate_Input) (*placestreamtypes.BroadcastDefs_SyndicationState, error) {
	ident, err := s.syndicationTarget(ctx, body.Repo)
	if err != nil {
		return nil, err
	}
	did := ident.DID.String()
	caller := GetCaller(ctx)
	if err := s.statefulDB.SyndicateRepo(did); err != nil {
		return nil, fmt.Errorf("failed to syndicate %s: %w", did, err)
	}
	if s.cli.Access != nil {
		if _, err := s.cli.Access.CreateGrant(ctx, caller.DID, did, access.RoleSyndicate, nil); err != nil {
			return nil, fmt.Errorf("failed to grant syndicate access to %s: %w", did, err)
		}
	}
	log.Log(ctx, "admin syndicated repo", "did", did, "admin", caller.DID)
	// Syndication makes the repo a root: this sync backfills it, and the sweep
	// and deepener carry it from here.
	go func() {
		ctx := context.WithoutCancel(ctx)
		if _, err := s.ATSync.SyncBlueskyRepoCached(ctx, did); err != nil {
			log.Warn(ctx, "failed to sync syndicated repo", "did", did, "err", err)
		}
	}()
	return s.syndicationState(ctx, ident)
}

// syndicationTarget authorizes an admin and resolves repo, which is how the
// syndication endpoints verify the account exists.
func (s *Server) syndicationTarget(ctx context.Context, repo string) (*identity.Identity, error) {
	caller := GetCaller(ctx)
	if caller == nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "oauth session not found")
	}
	if !s.isAdminDID(caller.DID) {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "Unauthorized")
	}
	id, err := syntax.ParseAtIdentifier(repo)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "InvalidRequest").WithInternal(err)
	}
	ident, err := s.identityDirectory().Lookup(ctx, id)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusNotFound, "RepoNotFound").WithInternal(err)
	}
	return ident, nil
}

func (s *Server) syndicationState(ctx context.Context, ident *identity.Identity) (*placestreamtypes.BroadcastDefs_SyndicationState, error) {
	did := ident.DID.String()
	syncing, syndicated, err := s.ATSync.SyncState(ctx, did)
	if err != nil {
		return nil, fmt.Errorf("failed to get sync state for %s: %w", did, err)
	}
	out := &placestreamtypes.BroadcastDefs_SyndicationState{Did: did, Syncing: syncing, Syndicated: syndicated}
	if handle := ident.Handle.String(); model.IsUsableHandle(handle) {
		out.Handle = &handle
	}
	return out, nil
}
