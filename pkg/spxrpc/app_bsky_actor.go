package spxrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/labstack/echo/v4"
	appbskytypes "stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/aqhttp"
)

func bskyCDNURL(kind, did, cid string) *string {
	ret := fmt.Sprintf("https://cdn.bsky.app/img/%s/plain/%s/%s@jpeg", kind, did, cid)
	return &ret
}

func (s *Server) handleAppBskyActorGetProfile(ctx context.Context, actor string) (*appbskytypes.ActorDefs_ProfileViewDetailed, error) {
	session := GetCaller(ctx)
	if session == nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "oauth session not found")
	}

	repo, err := s.ATSync.SyncBlueskyRepoCached(ctx, actor)
	if err != nil {
		return nil, err
	}

	if session.DID != repo.DID {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "this endpoint only implemented for the current user")
	}

	profile, err := s.model.GetBskyProfile(ctx, repo.DID, false)
	if err != nil {
		return nil, err
	}

	// user valid but we couldn't find their bsky profile, return a minimum thing
	if profile == nil {
		return &appbskytypes.ActorDefs_ProfileViewDetailed{
			Did:    repo.DID,
			Handle: repo.Handle,
		}, nil
	}

	out := &appbskytypes.ActorDefs_ProfileViewDetailed{
		Did:         repo.DID,
		Handle:      repo.Handle,
		DisplayName: profile.DisplayName,
		Description: profile.Description,
		Pronouns:    profile.Pronouns,
	}

	if profile.Banner != nil {
		out.Banner = bskyCDNURL("banner", repo.DID, profile.Banner.Ref.String())
	}

	if profile.Avatar != nil {
		out.Avatar = bskyCDNURL("avatar", repo.DID, profile.Avatar.Ref.String())
	}

	return out, nil
}

// Proxied so the login form's handle search doesn't go from viewers' browsers to a third party.
func (s *Server) handleAppBskyActorSearchActorsTypeahead(ctx context.Context, limit int, q string, term string) (*appbskytypes.ActorSearchActorsTypeahead_Output, error) {
	if q == "" {
		q = term
	}
	if q == "" {
		return &appbskytypes.ActorSearchActorsTypeahead_Output{Actors: []appbskytypes.ActorDefs_ProfileViewBasic{}}, nil
	}
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 100)
	query := url.Values{"q": {q}, "limit": {strconv.Itoa(limit)}}.Encode()
	if cached, found := s.TypeaheadCache.Get(query); found {
		if out, ok := cached.(*appbskytypes.ActorSearchActorsTypeahead_Output); ok {
			return out, nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cli.TypeaheadURL+"/xrpc/app.bsky.actor.searchActorsTypeahead?"+query, nil)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "failed to build typeahead request")
	}
	if s.cli.BroadcasterHost != "" {
		req.Header.Set("X-Client", s.cli.BroadcasterHost)
	}
	resp, err := aqhttp.DoTrusted(ctx, req)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadGateway, "typeahead unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, echo.NewHTTPError(http.StatusBadGateway, fmt.Sprintf("typeahead returned %d", resp.StatusCode))
	}
	var out appbskytypes.ActorSearchActorsTypeahead_Output
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, echo.NewHTTPError(http.StatusBadGateway, "failed to parse typeahead response")
	}
	s.TypeaheadCache.SetDefault(query, &out)
	return &out, nil
}
