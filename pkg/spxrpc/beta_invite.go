package spxrpc

import (
	"context"
	"fmt"

	"stream.place/streamplace/pkg/access"
)

const vodInviteFeature = access.RoleVOD

// betaFeatureGranted reports whether did holds feature when feature is a known
// access role. Beta invites announce access and no longer grant it directly.
func (s *Server) betaFeatureGranted(ctx context.Context, did, feature string) (bool, error) {
	if !access.ValidRole(feature) {
		return false, nil
	}
	return s.cli.Allowed(ctx, did, feature), nil
}

// betaFeatureStatus reports an account's access status for a feature as one of
// "granted", "requested", or "none". "granted" folds together both a trusted
// invite and the open self-hosted fallback (see betaFeatureGranted); a pending
// place.stream.beta.request downgrades "none" to "requested".
func (s *Server) betaFeatureStatus(ctx context.Context, did, feature string) (string, error) {
	granted, err := s.betaFeatureGranted(ctx, did, feature)
	if err != nil {
		return "", err
	}
	if granted {
		return "granted", nil
	}
	requested, err := s.model.HasBetaRequest(ctx, did, feature)
	if err != nil {
		return "", fmt.Errorf("look up beta request: %w", err)
	}
	if requested {
		return "requested", nil
	}
	return "none", nil
}

// allowVODUpload is the gate that runs on every VOD upload attempt.
// Returns nil when the caller is allowed; otherwise a forbidden-style
// error suitable for surfacing back to the client.
func (s *Server) allowVODUpload(ctx context.Context, did string) error {
	if !s.cli.Allowed(ctx, did, access.RoleVOD) {
		return fmt.Errorf("VOD upload not allowed for %s", did)
	}
	return nil
}
