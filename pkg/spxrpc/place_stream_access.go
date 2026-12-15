package spxrpc

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
)

func (s *Server) accessManager() (access.Manager, error) {
	if s.cli.Access == nil {
		return nil, echo.NewHTTPError(http.StatusNotImplemented, "access control is not configured on this node")
	}
	return s.cli.Access, nil
}

func policyView(ac access.Checker) placestream.AccessDefs_PolicyView {
	modes := ac.Modes()
	out := placestream.AccessDefs_PolicyView{Roles: make([]placestream.AccessDefs_RoleMode, 0, len(access.Roles))}
	for _, role := range access.Roles {
		out.Roles = append(out.Roles, placestream.AccessDefs_RoleMode{Role: role, Mode: modes[role]})
	}
	return out
}

func (s *Server) handlePlaceStreamAccessGetStatus(ctx context.Context) (*placestream.AccessGetStatus_Output, error) {
	ac, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	out := &placestream.AccessGetStatus_Output{
		Roles:  []string{},
		Policy: policyView(ac),
		Space:  access.SpaceURI(s.cli.BroadcasterDID()),
	}
	var did string
	if caller := GetCaller(ctx); caller != nil {
		did = caller.DID
	}
	if did != "" {
		out.Did = &did
		if s.statefulDB != nil {
			stored := s.statefulDB.HasSession(did)
			out.StoredSession = &stored
		}
	}
	for _, role := range access.Roles {
		if ac.Allowed(ctx, did, role) {
			out.Roles = append(out.Roles, role)
		}
	}
	return out, nil
}

func (s *Server) handlePlaceStreamAccessListGrants(ctx context.Context, role string) (*placestream.AccessListGrants_Output, error) {
	ac, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	if _, err := s.requireAdmin(ctx, "list grants"); err != nil {
		return nil, err
	}
	if role != "" && !access.ValidRole(role) {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "InvalidRole: unknown role "+role)
	}
	grants, err := ac.ListGrants(ctx, role)
	if err != nil {
		log.Error(ctx, "failed to list access grants", "err", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "unable to list grants")
	}
	return &placestream.AccessListGrants_Output{Grants: grants}, nil
}

// resolveSubject turns a DID or handle into a DID.
func (s *Server) resolveSubject(ctx context.Context, subject string) (string, error) {
	subject = strings.TrimSpace(strings.TrimPrefix(subject, "@"))
	if subject == "" {
		return "", errors.New("empty subject")
	}
	if strings.HasPrefix(subject, "did:") {
		if _, err := syntax.ParseDID(subject); err != nil {
			return "", err
		}
		return subject, nil
	}
	handle, err := syntax.ParseHandle(subject)
	if err != nil {
		return "", err
	}
	if s.ATSync != nil {
		repo, err := s.ATSync.SyncBlueskyRepoCached(ctx, subject)
		if err != nil {
			return "", err
		}
		if repo == nil || repo.DID == "" {
			return "", errors.New("handle did not resolve")
		}
		return repo.DID, nil
	}
	if s.identityDirectory != nil {
		ident, err := s.identityDirectory().LookupHandle(ctx, handle)
		if err != nil {
			return "", err
		}
		return ident.DID.String(), nil
	}
	return "", errors.New("handle resolution unavailable")
}

func (s *Server) handlePlaceStreamAccessCreateGrant(ctx context.Context, input *placestream.AccessCreateGrant_Input) (*placestream.AccessCreateGrant_Output, error) {
	ac, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	author, err := s.requireAdmin(ctx, "create grants")
	if err != nil {
		return nil, err
	}
	if !access.ValidRole(input.Role) {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "InvalidRole: unknown role "+input.Role)
	}
	subject, err := s.resolveSubject(ctx, input.Subject)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "InvalidSubject: "+err.Error())
	}
	grant, err := ac.CreateGrant(ctx, author, subject, input.Role, input.Note)
	if err != nil {
		log.Error(ctx, "failed to create access grant", "err", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "unable to create grant")
	}
	log.Log(ctx, "access grant created", "subject", subject, "role", input.Role, "by", author)
	return &placestream.AccessCreateGrant_Output{Grant: *grant}, nil
}

func (s *Server) handlePlaceStreamAccessDeleteGrant(ctx context.Context, input *placestream.AccessDeleteGrant_Input) (*placestream.AccessDeleteGrant_Output, error) {
	ac, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	author, err := s.requireAdmin(ctx, "delete grants")
	if err != nil {
		return nil, err
	}
	if err := ac.DeleteGrant(ctx, input.Uri); err != nil {
		if errors.Is(err, access.ErrEnvironmentGrant) {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "InvalidRequest: "+err.Error())
		}
		if errors.Is(err, access.ErrNotFound) {
			return nil, echo.NewHTTPError(http.StatusNotFound, "NotFound: no grant at that URI")
		}
		log.Error(ctx, "failed to delete access grant", "err", err, "uri", input.Uri)
		return nil, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	log.Log(ctx, "access grant deleted", "uri", input.Uri, "by", author)
	return &placestream.AccessDeleteGrant_Output{Success: true}, nil
}

func (s *Server) handlePlaceStreamAccessUpdatePolicy(ctx context.Context, input *placestream.AccessUpdatePolicy_Input) (*placestream.AccessUpdatePolicy_Output, error) {
	ac, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	author, err := s.requireAdmin(ctx, "update the access policy")
	if err != nil {
		return nil, err
	}
	if err := ac.UpdatePolicy(ctx, input.Roles); err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "InvalidRole: "+err.Error())
	}
	log.Log(ctx, "access policy updated", "roles", input.Roles, "by", author)
	return &placestream.AccessUpdatePolicy_Output{Policy: policyView(ac)}, nil
}
