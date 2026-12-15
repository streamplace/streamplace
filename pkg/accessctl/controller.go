// Package accessctl implements access.Manager on top of statedb: it merges
// environment-seeded lists (SP_ADMIN_DIDS, SP_ALLOWED_STREAMS, SP_SYNDICATE)
// with stored grants and policy, answering every gate from an in-memory snapshot.
package accessctl

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

// refreshInterval bounds how stale a node's snapshot can be when another
// node sharing statedb edits grants or policy.
const refreshInterval = 30 * time.Second

// Controller is the node's access.Manager.
type Controller struct {
	cli   *config.CLI
	state *statedb.StatefulDB
	mod   model.Model

	// reloadMu serializes snapshot reloads and local mutations so an older
	// background refresh read cannot overwrite a newer grant/policy change.
	reloadMu sync.Mutex

	mu sync.RWMutex
	// grants: role -> subject DID -> grant row.
	grants map[string]map[string]statedb.AccessGrant
	// policy: role -> mode, only for known roles the policy record sets explicitly.
	policy map[string]string
}

var _ access.Manager = (*Controller)(nil)

// New loads the snapshot and starts a background refresh that stops with ctx.
func New(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, mod model.Model) (*Controller, error) {
	c := &Controller{
		cli:    cli,
		state:  state,
		mod:    mod,
		grants: map[string]map[string]statedb.AccessGrant{},
		policy: map[string]string{},
	}
	if err := c.importSyndicatedRepos(ctx); err != nil {
		return nil, err
	}
	if err := c.Reload(ctx); err != nil {
		return nil, err
	}
	go c.refreshLoop(ctx)
	return c, nil
}

func (c *Controller) authority() string {
	return c.cli.BroadcasterDID()
}

// Reload replaces the in-memory snapshot from statedb.
func (c *Controller) Reload(ctx context.Context) error {
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()
	return c.reloadLocked(ctx)
}

func (c *Controller) reloadLocked(ctx context.Context) error {
	rows, err := c.state.ListAccessGrants(ctx, c.authority())
	if err != nil {
		return err
	}
	grants := map[string]map[string]statedb.AccessGrant{}
	for _, g := range rows {
		if !access.ValidRole(g.Role) {
			continue
		}
		if grants[g.Role] == nil {
			grants[g.Role] = map[string]statedb.AccessGrant{}
		}
		if _, dup := grants[g.Role][g.SubjectDID]; !dup {
			grants[g.Role][g.SubjectDID] = g
		}
	}
	policy := map[string]string{}
	rec, err := c.state.GetAccessPolicy(ctx, c.authority())
	if err != nil {
		return err
	}
	if rec != nil {
		for _, rm := range rec.Roles {
			if access.ValidRole(rm.Role) && access.ValidMode(rm.Mode) && rm.Role != access.RoleAdmin {
				policy[rm.Role] = rm.Mode
			}
		}
	}
	c.mu.Lock()
	c.grants = grants
	c.policy = policy
	c.mu.Unlock()
	return nil
}

func (c *Controller) refreshLoop(ctx context.Context) {
	t := time.NewTicker(refreshInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.Reload(ctx); err != nil && ctx.Err() == nil {
				log.Error(ctx, "access: failed to refresh snapshot", "error", err)
			}
		}
	}
}

// Modes returns the effective mode of every role: stored policy, then
// --access-policy, then defaults that preserve existing node behavior.
func (c *Controller) Modes() map[string]string {
	c.mu.RLock()
	policy := c.policy
	c.mu.RUnlock()

	modes := map[string]string{access.RoleAdmin: access.ModeAllowlist}

	pick := func(role, def string) string {
		if m, ok := policy[role]; ok {
			return m
		}
		if m, ok := c.cli.AccessPolicy[role]; ok {
			return m
		}
		return def
	}

	streamerDefault := access.ModeAllowlist
	if c.openStreamServer() {
		streamerDefault = access.ModeOpen
	}
	vodDefault := streamerDefault
	if c.cli.BetaInviteDID != "" {
		vodDefault = access.ModeAllowlist
	}
	syndicateDefault := access.ModeOff
	if len(c.cli.Syndicate) > 0 {
		syndicateDefault = access.ModeAllowlist
		for _, d := range c.cli.Syndicate {
			if d == "*" {
				syndicateDefault = access.ModeOpen
			}
		}
	}

	modes[access.RoleStreamer] = pick(access.RoleStreamer, streamerDefault)
	modes[access.RoleSyndicate] = pick(access.RoleSyndicate, syndicateDefault)
	modes[access.RoleVOD] = pick(access.RoleVOD, vodDefault)

	if c.cli.WideOpen {
		modes[access.RoleStreamer] = access.ModeOpen
		modes[access.RoleVOD] = access.ModeOpen
	}
	if c.cli.DisableSyndication {
		modes[access.RoleSyndicate] = access.ModeOff
	}
	return modes
}

func (c *Controller) openStreamServer() bool {
	return len(c.cli.AllowedStreams) == 0 || (c.cli.TestStream && len(c.cli.AllowedStreams) == 1)
}

// Allowed implements access.Checker.
func (c *Controller) Allowed(ctx context.Context, did, role string) bool {
	if !access.ValidRole(role) {
		return false
	}
	if role == access.RoleAdmin {
		return did != "" && c.isAdmin(did)
	}
	// SP_DISABLE_SYNDICATION is an operator kill switch even for admins.
	if role == access.RoleSyndicate && c.cli.DisableSyndication {
		return false
	}
	if did != "" && c.isAdmin(did) {
		return true
	}
	switch c.Modes()[role] {
	case access.ModeOff:
		return false
	case access.ModeOpen:
		// did:key callers never get streamer from open mode.
		if role == access.RoleStreamer && strings.HasPrefix(did, constants.DID_KEY_PREFIX) {
			return c.granted(did, role)
		}
		return true
	case access.ModeAllowlist:
		if did == "" {
			return false
		}
		return c.granted(did, role)
	}
	return false
}

func (c *Controller) isAdmin(did string) bool {
	return c.granted(did, access.RoleAdmin)
}

func (c *Controller) granted(did, role string) bool {
	if c.envGranted(did, role) {
		return true
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.grants[role][did]
	return ok
}

func (c *Controller) envGranted(did, role string) bool {
	var list []string
	switch role {
	case access.RoleAdmin:
		list = c.cli.AdminDIDs
	case access.RoleStreamer:
		list = c.cli.AllowedStreams
	case access.RoleVOD:
		if c.cli.BetaInviteDID == "" {
			list = c.cli.AllowedStreams
		}
	case access.RoleSyndicate:
		list = c.cli.Syndicate
	default:
		return false
	}
	for _, d := range list {
		if d != "*" && d == did {
			return true
		}
	}
	return false
}

// ListGrants implements access.Manager.
func (c *Controller) ListGrants(ctx context.Context, role string) ([]placestream.AccessDefs_GrantView, error) {
	if role != "" && !access.ValidRole(role) {
		return nil, fmt.Errorf("unknown role %q", role)
	}
	var out []placestream.AccessDefs_GrantView
	seed := func(r string, dids []string) {
		if role != "" && role != r {
			return
		}
		for _, d := range dids {
			if d == "*" || d == "" {
				continue
			}
			out = append(out, placestream.AccessDefs_GrantView{
				Subject: d,
				Role:    r,
				Source:  access.SourceEnvironment,
			})
		}
	}
	seed(access.RoleAdmin, c.cli.AdminDIDs)
	seed(access.RoleStreamer, c.cli.AllowedStreams)
	if c.cli.BetaInviteDID == "" {
		seed(access.RoleVOD, c.cli.AllowedStreams)
	}
	seed(access.RoleSyndicate, c.cli.Syndicate)

	rows, err := c.state.ListAccessGrants(ctx, c.authority())
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if !access.ValidRole(rows[i].Role) {
			continue
		}
		if role != "" && rows[i].Role != role {
			continue
		}
		out = append(out, grantView(&rows[i]))
	}
	if out == nil {
		out = []placestream.AccessDefs_GrantView{}
	}
	return out, nil
}

func grantView(g *statedb.AccessGrant) placestream.AccessDefs_GrantView {
	uri, cid, author := g.URI, g.CID, g.AuthorDID
	v := placestream.AccessDefs_GrantView{
		Uri:       &uri,
		Cid:       &cid,
		Subject:   g.SubjectDID,
		Role:      g.Role,
		Source:    access.SourceSpace,
		CreatedBy: &author,
	}
	if rec, err := g.Record(); err == nil {
		createdAt := rec.CreatedAt
		v.CreatedAt = &createdAt
		v.Note = rec.Note
	}
	return v
}

// CreateGrant implements access.Manager.
func (c *Controller) CreateGrant(ctx context.Context, author, subject, role string, note *string) (*placestream.AccessDefs_GrantView, error) {
	if !access.ValidRole(role) {
		return nil, fmt.Errorf("unknown role %q", role)
	}
	if !strings.HasPrefix(subject, "did:") {
		return nil, fmt.Errorf("subject must be a DID, got %q", subject)
	}
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()

	rec := &placestream.AccessGrant{
		Subject:   subject,
		Role:      role,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Note:      note,
	}
	g, err := c.state.EnsureAccessGrant(ctx, c.authority(), author, rec)
	if err != nil {
		return nil, err
	}
	if err := c.reloadLocked(ctx); err != nil {
		return nil, err
	}
	v := grantView(g)
	return &v, nil
}

// DeleteGrant implements access.Manager.
func (c *Controller) DeleteGrant(ctx context.Context, uri string) error {
	if strings.TrimSpace(uri) == "" {
		return access.ErrEnvironmentGrant
	}
	ref, err := access.ParseGrantURI(uri)
	if err != nil {
		return err
	}
	if ref.Authority != c.authority() {
		return access.ErrNotFound
	}
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()

	g, err := c.state.GetAccessGrant(ctx, uri)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return access.ErrNotFound
		}
		return err
	}
	if err := c.state.DeleteAccessGrant(ctx, uri); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return access.ErrNotFound
		}
		return err
	}
	if g.Role == access.RoleSyndicate {
		if err := c.state.UnsyndicateRepo(g.SubjectDID); err != nil {
			log.Warn(ctx, "failed to clear syndicated repo flag after grant revocation", "did", g.SubjectDID, "error", err)
		}
	}
	return c.reloadLocked(ctx)
}

// UpdatePolicy implements access.Manager, preserving unknown stored roles.
func (c *Controller) UpdatePolicy(ctx context.Context, roles []placestream.AccessDefs_RoleMode) error {
	for _, rm := range roles {
		if rm.Role == access.RoleAdmin {
			return fmt.Errorf("the admin role is always %s", access.ModeAllowlist)
		}
		if !access.ValidRole(rm.Role) {
			return fmt.Errorf("unknown role %q", rm.Role)
		}
		if !access.ValidMode(rm.Mode) {
			return fmt.Errorf("unknown mode %q", rm.Mode)
		}
	}
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()

	err := c.state.UpdateAccessPolicy(ctx, c.authority(), func(current *placestream.AccessPolicy) (*placestream.AccessPolicy, error) {
		merged := map[string]string{}
		var unknown []placestream.AccessDefs_RoleMode
		if current != nil {
			for _, rm := range current.Roles {
				if access.ValidRole(rm.Role) {
					merged[rm.Role] = rm.Mode
				} else {
					unknown = append(unknown, rm)
				}
			}
		}
		for _, rm := range roles {
			merged[rm.Role] = rm.Mode
		}
		rec := &placestream.AccessPolicy{UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
		for _, role := range access.Roles {
			if m, ok := merged[role]; ok {
				rec.Roles = append(rec.Roles, placestream.AccessDefs_RoleMode{Role: role, Mode: m})
			}
		}
		rec.Roles = append(rec.Roles, unknown...)
		if rec.Roles == nil {
			rec.Roles = []placestream.AccessDefs_RoleMode{}
		}
		return rec, nil
	})
	if err != nil {
		return err
	}
	return c.reloadLocked(ctx)
}

// GrantSyndicate implements access.Manager: grants the syndicate role and, if
// no syndicate policy was explicitly configured, switches from the implicit off
// default to allowlist so the grant takes effect without overriding explicit off.
func (c *Controller) GrantSyndicate(ctx context.Context, author, subject string) error {
	if _, err := c.CreateGrant(ctx, author, subject, access.RoleSyndicate, nil); err != nil {
		return err
	}
	return c.ensureSyndicateAllowlistIfUnset(ctx)
}

func (c *Controller) ensureSyndicateAllowlistIfUnset(ctx context.Context) error {
	if c.cli.DisableSyndication || c.cli.AccessPolicy[access.RoleSyndicate] != "" || len(c.cli.Syndicate) > 0 {
		return nil
	}
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()

	updated := false
	err := c.state.UpdateAccessPolicy(ctx, c.authority(), func(current *placestream.AccessPolicy) (*placestream.AccessPolicy, error) {
		merged := map[string]string{}
		var unknown []placestream.AccessDefs_RoleMode
		if current != nil {
			for _, rm := range current.Roles {
				if rm.Role == access.RoleSyndicate {
					// Explicit stored policy (including off) stays authoritative.
					return nil, nil
				}
				if access.ValidRole(rm.Role) && access.ValidMode(rm.Mode) && rm.Role != access.RoleAdmin {
					merged[rm.Role] = rm.Mode
				} else {
					unknown = append(unknown, rm)
				}
			}
		}
		merged[access.RoleSyndicate] = access.ModeAllowlist
		rec := &placestream.AccessPolicy{UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
		for _, role := range access.Roles {
			if m, ok := merged[role]; ok {
				rec.Roles = append(rec.Roles, placestream.AccessDefs_RoleMode{Role: role, Mode: m})
			}
		}
		rec.Roles = append(rec.Roles, unknown...)
		updated = true
		return rec, nil
	})
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	return c.reloadLocked(ctx)
}

func syndicatedRepoImportKey(authority string) string {
	return fmt.Sprintf("access-syndicated-repos-imported:%s", authority)
}

// importSyndicatedRepos performs a one-time import of pre-upgrade Repo.Syndicated
// flags into syndicate access grants so existing syndicated accounts keep media
// pull access after upgrading, while respecting any explicit syndicate=off policy.
func (c *Controller) importSyndicatedRepos(ctx context.Context) error {
	key := syndicatedRepoImportKey(c.authority())
	unlock, err := c.state.WaitForNamedLock(ctx, key)
	if err != nil {
		return fmt.Errorf("lock syndicated-repo import: %w", err)
	}
	defer unlock()

	done, err := c.state.GetConfig(key)
	if err != nil {
		return fmt.Errorf("check syndicated-repo import marker: %w", err)
	}
	if done != nil {
		return nil
	}
	// If this node already has stored access-control state (policy or grants),
	// it is already running access control and any missing syndicate grant may
	// have been explicitly revoked — do not resurrect access from Repo.Syndicated.
	existingPolicy, err := c.state.GetAccessPolicy(ctx, c.authority())
	if err != nil {
		return fmt.Errorf("check existing access policy before syndicated-repo import: %w", err)
	}
	existingGrants, err := c.state.ListAccessGrants(ctx, c.authority())
	if err != nil {
		return fmt.Errorf("check existing access grants before syndicated-repo import: %w", err)
	}
	if existingPolicy != nil || len(existingGrants) > 0 {
		if err := c.state.PutConfig(key, []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
			return fmt.Errorf("record syndicated-repo import marker: %w", err)
		}
		return nil
	}
	dids, err := c.state.ListSyndicatedRepos()
	if err != nil {
		return fmt.Errorf("list syndicated repos: %w", err)
	}
	imported := 0
	note := "imported from syndicated repos"
	for _, did := range dids {
		if !strings.HasPrefix(did, "did:") {
			continue
		}
		if _, err := c.CreateGrant(ctx, c.authority(), did, access.RoleSyndicate, &note); err != nil {
			return fmt.Errorf("import syndicated repo %s: %w", did, err)
		}
		imported++
	}
	if imported > 0 {
		if err := c.ensureSyndicateAllowlistIfUnset(ctx); err != nil {
			return fmt.Errorf("enable syndicate allowlist after import: %w", err)
		}
		log.Log(ctx, "imported syndicated repos into access grants", "count", imported)
	}
	if err := c.state.PutConfig(key, []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return fmt.Errorf("record syndicated-repo import marker: %w", err)
	}
	return nil
}

func betaInviteImportKey(authority, issuer string) string {
	return fmt.Sprintf("access-beta-invites-imported:%s:%s", authority, issuer)
}

// ImportBetaInvites performs a one-time import of indexed place.stream.beta.invite
// records from --beta-invite-did whose feature matches a known role.
func (c *Controller) ImportBetaInvites(ctx context.Context) error {
	if c.cli.BetaInviteDID == "" || c.mod == nil {
		return nil
	}
	key := betaInviteImportKey(c.authority(), c.cli.BetaInviteDID)
	unlock, err := c.state.WaitForNamedLock(ctx, key)
	if err != nil {
		return fmt.Errorf("lock beta-invite import: %w", err)
	}
	defer unlock()

	done, err := c.state.GetConfig(key)
	if err != nil {
		return fmt.Errorf("check beta-invite import marker: %w", err)
	}
	if done != nil {
		return nil
	}
	invites, err := c.mod.ListBetaInvites(ctx, c.cli.BetaInviteDID)
	if err != nil {
		return fmt.Errorf("list beta invites: %w", err)
	}
	imported := 0
	for _, inv := range invites {
		if !access.ValidRole(inv.Feature) {
			continue
		}
		if !strings.HasPrefix(inv.DID, "did:") {
			log.Warn(ctx, "skipping beta invite with non-DID subject during import", "uri", inv.URI, "did", inv.DID)
			continue
		}
		note := inv.URI
		if _, err := c.CreateGrant(ctx, c.cli.BetaInviteDID, inv.DID, inv.Feature, &note); err != nil {
			return fmt.Errorf("import beta invite %s: %w", inv.URI, err)
		}
		imported++
	}
	if err := c.state.PutConfig(key, []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return fmt.Errorf("record beta-invite import marker: %w", err)
	}
	if imported > 0 {
		log.Log(ctx, "imported beta invites into access grants", "issuer", c.cli.BetaInviteDID, "count", imported)
	}
	return nil
}
