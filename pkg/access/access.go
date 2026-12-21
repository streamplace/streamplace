// Package access defines role-based access control vocabulary, modes,
// at:space URI helpers, and the Checker/Manager interfaces.
package access

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"stream.place/streamplace/pkg/placestream"
)

// Roles a node can grant. Admin implies every other role.
const (
	RoleAdmin     = "admin"
	RoleStreamer  = "streamer"
	RoleSyndicate = "syndicate"
	RoleVOD       = "vod"
)

// Roles lists every role in display order.
var Roles = []string{RoleAdmin, RoleStreamer, RoleSyndicate, RoleVOD}

// Modes decide how a role is held.
const (
	ModeOpen      = "open"
	ModeAllowlist = "allowlist"
	ModeOff       = "off"
)

// Grant sources reported in place.stream.access.defs#grantView.
const (
	SourceSpace       = "space"
	SourceEnvironment = "environment"
)

// Space addressing constants.
const (
	SpaceScheme      = "at:space/"
	SpaceType        = "place.stream.access.control"
	SpaceKey         = "self"
	GrantCollection  = "place.stream.access.grant"
	PolicyCollection = "place.stream.access.policy"
	PolicyRKey       = "self"
)

// ValidRole reports whether r is a role this node knows about.
func ValidRole(r string) bool {
	for _, known := range Roles {
		if known == r {
			return true
		}
	}
	return false
}

// ValidMode reports whether m is a mode this node knows about.
func ValidMode(m string) bool {
	return m == ModeOpen || m == ModeAllowlist || m == ModeOff
}

// ParsePolicy parses "role=mode,role=mode" (the --access-policy flag).
// The admin role cannot be set; it is always allowlist.
func ParsePolicy(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		role, mode, ok := strings.Cut(pair, "=")
		role, mode = strings.TrimSpace(role), strings.TrimSpace(mode)
		if !ok || !ValidRole(role) || !ValidMode(mode) {
			return nil, fmt.Errorf("expected role=mode with role in %v and mode in [%s %s %s], got %q", Roles, ModeOpen, ModeAllowlist, ModeOff, pair)
		}
		if role == RoleAdmin {
			return nil, fmt.Errorf("the admin role is always %s", ModeAllowlist)
		}
		out[role] = mode
	}
	return out, nil
}

// SpaceURI is the node's access-control space:
// at:space/{authority}/place.stream.access.control/self
func SpaceURI(authority string) string {
	return fmt.Sprintf("%s%s/%s/%s", SpaceScheme, authority, SpaceType, SpaceKey)
}

// GrantURI addresses one grant record inside the space:
// at:space/{authority}/place.stream.access.control/self/{author}/place.stream.access.grant/{rkey}
func GrantURI(authority, author, rkey string) string {
	return fmt.Sprintf("%s/%s/%s/%s", SpaceURI(authority), author, GrantCollection, rkey)
}

// PolicyURI addresses the node's single policy record, authored by the
// authority itself.
func PolicyURI(authority string) string {
	return fmt.Sprintf("%s/%s/%s/%s", SpaceURI(authority), authority, PolicyCollection, PolicyRKey)
}

// SpaceRecordRef is a parsed atproto permissioned-space record URI:
// at:space/{spaceDID}/{spaceType}/{skey}/{authorDID}/{collection}/{rkey}
type SpaceRecordRef struct {
	SpaceDID   string
	SpaceType  string
	SKey       string
	AuthorDID  string
	Collection string
	RKey       string
}

// ParseSpaceRecordURI parses a space record URI using the atproto space grammar.
// Both space authority and author must be valid DIDs (handles are rejected).
func ParseSpaceRecordURI(uri string) (SpaceRecordRef, error) {
	rest, ok := strings.CutPrefix(uri, SpaceScheme)
	if !ok {
		return SpaceRecordRef{}, fmt.Errorf("not an %s URI: %q", SpaceScheme, uri)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 6 {
		return SpaceRecordRef{}, fmt.Errorf("expected 6 path segments after %s, got %d: %q", SpaceScheme, len(parts), uri)
	}
	if _, err := syntax.ParseDID(parts[0]); err != nil {
		return SpaceRecordRef{}, fmt.Errorf("invalid space DID %q: %w", parts[0], err)
	}
	if _, err := syntax.ParseNSID(parts[1]); err != nil {
		return SpaceRecordRef{}, fmt.Errorf("invalid space type %q: %w", parts[1], err)
	}
	if _, err := syntax.ParseRecordKey(parts[2]); err != nil {
		return SpaceRecordRef{}, fmt.Errorf("invalid space key %q: %w", parts[2], err)
	}
	if _, err := syntax.ParseDID(parts[3]); err != nil {
		return SpaceRecordRef{}, fmt.Errorf("invalid author DID %q: %w", parts[3], err)
	}
	if _, err := syntax.ParseNSID(parts[4]); err != nil {
		return SpaceRecordRef{}, fmt.Errorf("invalid collection %q: %w", parts[4], err)
	}
	if _, err := syntax.ParseRecordKey(parts[5]); err != nil {
		return SpaceRecordRef{}, fmt.Errorf("invalid record key %q: %w", parts[5], err)
	}
	return SpaceRecordRef{
		SpaceDID:   parts[0],
		SpaceType:  parts[1],
		SKey:       parts[2],
		AuthorDID:  parts[3],
		Collection: parts[4],
		RKey:       parts[5],
	}, nil
}

// GrantRef is a parsed access grant URI.
type GrantRef struct {
	Authority string
	Author    string
	RKey      string
}

// ParseGrantURI validates that uri is a place.stream.access.grant record inside
// a place.stream.access.control/self space and returns its parts.
func ParseGrantURI(uri string) (GrantRef, error) {
	ref, err := ParseSpaceRecordURI(uri)
	if err != nil {
		return GrantRef{}, err
	}
	if ref.SpaceType != SpaceType || ref.SKey != SpaceKey || ref.Collection != GrantCollection {
		return GrantRef{}, fmt.Errorf("not a %s grant URI: %q", SpaceType, uri)
	}
	return GrantRef{Authority: ref.SpaceDID, Author: ref.AuthorDID, RKey: ref.RKey}, nil
}

// RewriteLegacySpaceURI converts a pre-upstream space URI of the form
// at://{A}/space/{T}/{S}/{AUTHOR}/{COLL}/{RKEY} to at:space/{A}/{T}/{S}/{AUTHOR}/{COLL}/{RKEY}.
// Returns rewritten=false when uri does not start with "at://".
func RewriteLegacySpaceURI(uri string) (string, bool, error) {
	rest, ok := strings.CutPrefix(uri, "at://")
	if !ok {
		return uri, false, nil
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 7 || parts[1] != "space" {
		return "", false, fmt.Errorf("not a legacy space record URI: %q", uri)
	}
	candidate := fmt.Sprintf("%s%s/%s/%s/%s/%s/%s", SpaceScheme, parts[0], parts[2], parts[3], parts[4], parts[5], parts[6])
	if _, err := ParseSpaceRecordURI(candidate); err != nil {
		return "", false, err
	}
	return candidate, true, nil
}

// Checker answers the single authorization question every gate in the node asks.
type Checker interface {
	// Allowed reports whether did holds role. did may be empty for an
	// anonymous caller; only open-mode roles are held anonymously.
	Allowed(ctx context.Context, did, role string) bool
	// Modes returns the effective mode of every role, after environment
	// overrides such as SP_WIDE_OPEN and SP_DISABLE_SYNDICATION.
	Modes() map[string]string
}

// Manager is a Checker that can also be administered.
type Manager interface {
	Checker
	// ListGrants returns every grant, or only those of role when non-empty.
	// Environment-seeded grants are included with SourceEnvironment.
	ListGrants(ctx context.Context, role string) ([]placestream.AccessDefs_GrantView, error)
	// CreateGrant grants role to subject (a DID) on behalf of author. It is
	// idempotent: an existing grant is returned unchanged.
	CreateGrant(ctx context.Context, author, subject, role string, note *string) (*placestream.AccessDefs_GrantView, error)
	// DeleteGrant revokes the grant at uri. Returns ErrNotFound when there
	// is no such grant.
	DeleteGrant(ctx context.Context, uri string) error
	// UpdatePolicy sets the mode of the given roles, keeping the rest.
	UpdatePolicy(ctx context.Context, roles []placestream.AccessDefs_RoleMode) error
	// GrantSyndicate grants the syndicate role and enables syndicate allowlist
	// when no explicit syndicate policy has been configured.
	GrantSyndicate(ctx context.Context, author, subject string) error
}

// ErrNotFound is returned by DeleteGrant when the URI matches nothing.
var ErrNotFound = errors.New("grant not found")

// ErrEnvironmentGrant is returned when attempting to delete a read-only
// environment-seeded grant.
var ErrEnvironmentGrant = errors.New("environment-seeded grants are read-only and cannot be deleted via the API")
