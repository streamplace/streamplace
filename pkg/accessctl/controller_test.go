package accessctl

import (
	"bytes"
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

const (
	admin    = "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
	alice    = "did:plc:44ybard66vv44zksje25o7dz"
	bob      = "did:plc:z72i7hdynmk6r22z27h6tvur"
	issuer   = "did:plc:issuer0000000000000000000"
	testKey  = "did:key:zTestStream"
	authorit = "did:web:node.example"
)

func newController(t *testing.T, cli *config.CLI) *Controller {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cli.BroadcasterHost = "node.example"
	cli.DBURL = ":memory:"
	cli.DataDir = t.TempDir()
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	c, err := New(ctx, cli, state, mod)
	require.NoError(t, err)
	return c
}

func TestDefaultsMatchLegacyEnvironmentSemantics(t *testing.T) {
	ctx := context.Background()

	t.Run("fresh node is open for streaming and vod, closed for syndication", func(t *testing.T) {
		c := newController(t, &config.CLI{})
		m := c.Modes()
		require.Equal(t, access.ModeOpen, m[access.RoleStreamer])
		require.Equal(t, access.ModeOpen, m[access.RoleVOD])
		require.Equal(t, access.ModeOff, m[access.RoleSyndicate])
		require.Equal(t, access.ModeAllowlist, m[access.RoleAdmin])
		require.True(t, c.Allowed(ctx, "", access.RoleStreamer))
		require.True(t, c.Allowed(ctx, alice, access.RoleStreamer))
		require.False(t, c.Allowed(ctx, testKey, access.RoleStreamer), "did:key never gets open mode")
		require.True(t, c.Allowed(ctx, alice, access.RoleVOD))
		require.False(t, c.Allowed(ctx, alice, access.RoleSyndicate))
		require.False(t, c.Allowed(ctx, alice, access.RoleAdmin))
		require.False(t, c.Allowed(ctx, alice, "viewer"))
	})

	t.Run("auto test stream alone keeps streamer and vod open", func(t *testing.T) {
		c := newController(t, &config.CLI{TestStream: true, AllowedStreams: []string{testKey}})
		require.Equal(t, access.ModeOpen, c.Modes()[access.RoleStreamer])
		require.Equal(t, access.ModeOpen, c.Modes()[access.RoleVOD])
		require.True(t, c.Allowed(ctx, testKey, access.RoleStreamer))
		require.True(t, c.Allowed(ctx, alice, access.RoleStreamer))
	})

	t.Run("SP_ALLOWED_STREAMS seeds allowlist for streamer and vod", func(t *testing.T) {
		c := newController(t, &config.CLI{AllowedStreams: []string{alice, testKey}})
		require.Equal(t, access.ModeAllowlist, c.Modes()[access.RoleStreamer])
		require.Equal(t, access.ModeAllowlist, c.Modes()[access.RoleVOD])
		require.True(t, c.Allowed(ctx, alice, access.RoleStreamer))
		require.True(t, c.Allowed(ctx, testKey, access.RoleStreamer))
		require.False(t, c.Allowed(ctx, bob, access.RoleStreamer))
		require.True(t, c.Allowed(ctx, alice, access.RoleVOD))
		require.False(t, c.Allowed(ctx, bob, access.RoleVOD))
	})

	t.Run("SP_BETA_INVITE_DID sets vod default to allowlist without env grants", func(t *testing.T) {
		c := newController(t, &config.CLI{BetaInviteDID: issuer, AllowedStreams: []string{alice}})
		require.Equal(t, access.ModeAllowlist, c.Modes()[access.RoleVOD])
		require.False(t, c.Allowed(ctx, alice, access.RoleVOD))
		grants, err := c.ListGrants(ctx, access.RoleVOD)
		require.NoError(t, err)
		require.Empty(t, grants)
	})

	t.Run("SP_SYNDICATE list, wildcard, and kill switch", func(t *testing.T) {
		c := newController(t, &config.CLI{Syndicate: []string{alice}})
		require.Equal(t, access.ModeAllowlist, c.Modes()[access.RoleSyndicate])
		require.True(t, c.Allowed(ctx, alice, access.RoleSyndicate))
		require.False(t, c.Allowed(ctx, bob, access.RoleSyndicate))

		c = newController(t, &config.CLI{Syndicate: []string{"*"}})
		require.Equal(t, access.ModeOpen, c.Modes()[access.RoleSyndicate])
		require.True(t, c.Allowed(ctx, bob, access.RoleSyndicate))

		c = newController(t, &config.CLI{AdminDIDs: []string{admin}, Syndicate: []string{"*"}, DisableSyndication: true})
		require.Equal(t, access.ModeOff, c.Modes()[access.RoleSyndicate])
		require.False(t, c.Allowed(ctx, bob, access.RoleSyndicate))
		require.False(t, c.Allowed(ctx, admin, access.RoleSyndicate), "kill switch overrides admin")
		require.True(t, c.Allowed(ctx, admin, access.RoleStreamer))
	})

	t.Run("SP_WIDE_OPEN forces streamer and vod open, not admin", func(t *testing.T) {
		c := newController(t, &config.CLI{WideOpen: true, AllowedStreams: []string{alice}, BetaInviteDID: issuer})
		require.Equal(t, access.ModeOpen, c.Modes()[access.RoleStreamer])
		require.Equal(t, access.ModeOpen, c.Modes()[access.RoleVOD])
		require.True(t, c.Allowed(ctx, bob, access.RoleStreamer))
		require.True(t, c.Allowed(ctx, bob, access.RoleVOD))
		require.False(t, c.Allowed(ctx, bob, access.RoleAdmin))
	})

	t.Run("SP_ADMIN_DIDS implies every role", func(t *testing.T) {
		c := newController(t, &config.CLI{AdminDIDs: []string{admin}})
		for _, role := range access.Roles {
			require.True(t, c.Allowed(ctx, admin, role), role)
		}
	})

	t.Run("SP_ACCESS_POLICY seeds modes and stored record overrides it", func(t *testing.T) {
		c := newController(t, &config.CLI{
			AdminDIDs:    []string{admin},
			AccessPolicy: map[string]string{access.RoleStreamer: access.ModeAllowlist, access.RoleVOD: access.ModeOff},
		})
		require.Equal(t, access.ModeAllowlist, c.Modes()[access.RoleStreamer])
		require.Equal(t, access.ModeOff, c.Modes()[access.RoleVOD])
		require.False(t, c.Allowed(ctx, alice, access.RoleStreamer))
		require.True(t, c.Allowed(ctx, admin, access.RoleStreamer))
		require.NoError(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleStreamer, Mode: access.ModeOpen}}))
		require.Equal(t, access.ModeOpen, c.Modes()[access.RoleStreamer])
	})
}

func TestPolicyAndGrants(t *testing.T) {
	ctx := context.Background()
	c := newController(t, &config.CLI{AdminDIDs: []string{admin}})

	require.NoError(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleStreamer, Mode: access.ModeAllowlist}}))
	require.False(t, c.Allowed(ctx, "", access.RoleStreamer))
	require.False(t, c.Allowed(ctx, alice, access.RoleStreamer))
	require.True(t, c.Allowed(ctx, admin, access.RoleStreamer))

	// CreateGrant is idempotent and emits at:space/... URIs.
	g1, err := c.CreateGrant(ctx, admin, alice, access.RoleStreamer, nil)
	require.NoError(t, err)
	require.NotNil(t, g1.Uri)
	ref, err := access.ParseGrantURI(*g1.Uri)
	require.NoError(t, err)
	require.Equal(t, authorit, ref.Authority)
	require.Equal(t, admin, ref.Author)
	g2, err := c.CreateGrant(ctx, admin, alice, access.RoleStreamer, nil)
	require.NoError(t, err)
	require.Equal(t, *g1.Uri, *g2.Uri)
	require.True(t, c.Allowed(ctx, alice, access.RoleStreamer))

	grants, err := c.ListGrants(ctx, "")
	require.NoError(t, err)
	require.Len(t, grants, 2)
	require.Equal(t, access.SourceEnvironment, grants[0].Source)
	require.Nil(t, grants[0].Uri)
	require.Equal(t, access.SourceSpace, grants[1].Source)
	require.Equal(t, alice, grants[1].Subject)

	// Revoke grant & error paths.
	require.ErrorIs(t, c.DeleteGrant(ctx, ""), access.ErrEnvironmentGrant)
	require.NoError(t, c.DeleteGrant(ctx, *g1.Uri))
	require.False(t, c.Allowed(ctx, alice, access.RoleStreamer))
	require.ErrorIs(t, c.DeleteGrant(ctx, *g1.Uri), access.ErrNotFound)
	require.ErrorIs(t, c.DeleteGrant(ctx, access.GrantURI("did:web:other.example", admin, "3jui7kd54zh2y")), access.ErrNotFound)
	require.Error(t, c.DeleteGrant(ctx, "at://did:web:node.example/place.stream.access.grant/3jui7kd54zh2y"))

	// Partial policy update & validation.
	require.NoError(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleVOD, Mode: access.ModeOff}}))
	m := c.Modes()
	require.Equal(t, access.ModeAllowlist, m[access.RoleStreamer])
	require.Equal(t, access.ModeOff, m[access.RoleVOD])
	require.Error(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleAdmin, Mode: access.ModeOpen}}))
	require.Error(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleVOD, Mode: "sometimes"}}))
	require.Error(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: "viewer", Mode: access.ModeOpen}}))

	// Space admin grant implies everything.
	_, err = c.CreateGrant(ctx, admin, bob, access.RoleAdmin, nil)
	require.NoError(t, err)
	require.True(t, c.Allowed(ctx, bob, access.RoleAdmin))
	require.True(t, c.Allowed(ctx, bob, access.RoleVOD))

	// Bad inputs.
	_, err = c.CreateGrant(ctx, admin, "alice.example", access.RoleStreamer, nil)
	require.Error(t, err)
	_, err = c.CreateGrant(ctx, admin, alice, "viewer", nil)
	require.Error(t, err)
}

func TestForkDatabaseUpgradeAndUnknownRolePreservation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	cli := &config.CLI{
		BroadcasterHost: "node.example",
		DBURL:           "sqlite://" + dbPath,
		DataDir:         t.TempDir(),
		AdminDIDs:       []string{admin},
	}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)

	// Seed a database in the exact form written by the pre-upstream branch.
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)

	rec := &placestream.AccessGrant{
		Subject:   alice,
		Role:      access.RoleStreamer,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	var buf bytes.Buffer
	require.NoError(t, rec.MarshalCBOR(&buf))
	cid, err := spid.GetCIDFromBytes(buf.Bytes())
	require.NoError(t, err)

	legacyURI := "at://" + authorit + "/space/place.stream.access.control/self/" + admin + "/place.stream.access.grant/3jui7kd54zh2y"
	require.NoError(t, state.DB.Create(&statedb.AccessGrant{
		URI:          legacyURI,
		AuthorityDID: authorit,
		SubjectDID:   alice,
		Role:         access.RoleStreamer,
		AuthorDID:    admin,
		Data:         buf.Bytes(),
		CID:          cid.String(),
		CreatedAt:    time.Now().UTC(),
	}).Error)

	// Also seed a viewer grant row (unknown role in this build).
	viewerRec := &placestream.AccessGrant{
		Subject:   bob,
		Role:      "viewer",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	var vbuf bytes.Buffer
	require.NoError(t, viewerRec.MarshalCBOR(&vbuf))
	vcid, err := spid.GetCIDFromBytes(vbuf.Bytes())
	require.NoError(t, err)
	require.NoError(t, state.DB.Create(&statedb.AccessGrant{
		URI:          "at://" + authorit + "/space/place.stream.access.control/self/" + admin + "/place.stream.access.grant/3jui7kd54zh2z",
		AuthorityDID: authorit,
		SubjectDID:   bob,
		Role:         "viewer",
		AuthorDID:    admin,
		Data:         vbuf.Bytes(),
		CID:          vcid.String(),
		CreatedAt:    time.Now().UTC(),
	}).Error)

	// Seed a stored policy record containing known roles plus viewer=open.
	require.NoError(t, state.PutAccessPolicy(ctx, authorit, &placestream.AccessPolicy{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Roles: []placestream.AccessDefs_RoleMode{
			{Role: "viewer", Mode: access.ModeOpen},
			{Role: access.RoleStreamer, Mode: access.ModeAllowlist},
			{Role: access.RoleVOD, Mode: access.ModeAllowlist},
			{Role: access.RoleSyndicate, Mode: access.ModeOpen},
		},
	}))

	// Reopen twice to exercise MakeDB's startup migration twice.
	state1, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	state2, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)

	c, err := New(ctx, cli, state2, mod)
	require.NoError(t, err)

	// Decisions match the migrated policy and grant.
	m := c.Modes()
	require.Equal(t, access.ModeAllowlist, m[access.RoleStreamer])
	require.Equal(t, access.ModeAllowlist, m[access.RoleVOD])
	require.Equal(t, access.ModeOpen, m[access.RoleSyndicate])
	require.True(t, c.Allowed(ctx, alice, access.RoleStreamer))
	require.False(t, c.Allowed(ctx, bob, access.RoleStreamer))
	require.False(t, c.Allowed(ctx, bob, "viewer"))

	// ListGrants returns the rewritten at:space/... URI for alice's streamer grant.
	grants, err := c.ListGrants(ctx, access.RoleStreamer)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.NotNil(t, grants[0].Uri)
	require.Equal(t, "at:space/"+authorit+"/place.stream.access.control/self/"+admin+"/place.stream.access.grant/3jui7kd54zh2y", *grants[0].Uri)

	// Updating policy preserves the unknown viewer entry in statedb.
	require.NoError(t, c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleVOD, Mode: access.ModeOpen}}))
	stored, err := state1.GetAccessPolicy(ctx, authorit)
	require.NoError(t, err)
	require.NotNil(t, stored)
	var sawViewer bool
	for _, rm := range stored.Roles {
		if rm.Role == "viewer" {
			sawViewer = true
			require.Equal(t, access.ModeOpen, rm.Mode)
		}
	}
	require.True(t, sawViewer, "unknown role entry must survive updatePolicy")
}

func TestImportBetaInvites(t *testing.T) {
	ctx := context.Background()
	c := newController(t, &config.CLI{BetaInviteDID: issuer})

	putInvite := func(repo, subject, feature, rkey string) string {
		uri := "at://" + repo + "/place.stream.beta.invite/" + rkey
		aturi, err := syntax.ParseATURI(uri)
		require.NoError(t, err)
		require.NoError(t, c.mod.UpsertBetaInvite(ctx, placestream.BetaInvite{
			Did:       subject,
			Feature:   feature,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}, aturi))
		return uri
	}

	vodInviteURI := putInvite(issuer, alice, "vod", "3jui7kd54zh2a")
	putInvite(issuer, alice, "unknown-beta-feature", "3jui7kd54zh2b")
	putInvite("did:plc:untrusted00000000000000", bob, "vod", "3jui7kd54zh2c")

	require.False(t, c.Allowed(ctx, alice, access.RoleVOD))
	require.NoError(t, c.ImportBetaInvites(ctx))
	require.True(t, c.Allowed(ctx, alice, access.RoleVOD))
	require.False(t, c.Allowed(ctx, bob, access.RoleVOD))

	grants, err := c.ListGrants(ctx, access.RoleVOD)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, alice, grants[0].Subject)
	require.NotNil(t, grants[0].CreatedBy)
	require.Equal(t, issuer, *grants[0].CreatedBy)
	require.NotNil(t, grants[0].Note)
	require.Equal(t, vodInviteURI, *grants[0].Note)

	// A new invite arriving after the one-time import does NOT auto-grant on re-run.
	putInvite(issuer, bob, "vod", "3jui7kd54zh2d")
	require.NoError(t, c.ImportBetaInvites(ctx))
	require.False(t, c.Allowed(ctx, bob, access.RoleVOD))
}

func TestConcurrentUpdatePolicyAndCreateGrant(t *testing.T) {
	ctx := context.Background()
	c := newController(t, &config.CLI{AdminDIDs: []string{admin}})

	// Concurrent policy updates to distinct roles must both survive.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs <- c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleStreamer, Mode: access.ModeAllowlist}})
	}()
	go func() {
		defer wg.Done()
		errs <- c.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleVOD, Mode: access.ModeOff}})
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	m := c.Modes()
	require.Equal(t, access.ModeAllowlist, m[access.RoleStreamer])
	require.Equal(t, access.ModeOff, m[access.RoleVOD])

	// Concurrent CreateGrant for the same (subject, role) produces exactly one row,
	// so deleting the returned URI revokes access completely.
	const n = 4
	uris := make([]string, n)
	var gwg sync.WaitGroup
	gerrs := make(chan error, n)
	for i := range n {
		gwg.Add(1)
		go func(idx int) {
			defer gwg.Done()
			g, err := c.CreateGrant(ctx, admin, alice, access.RoleStreamer, nil)
			if err != nil {
				gerrs <- err
				return
			}
			uris[idx] = *g.Uri
		}(i)
	}
	gwg.Wait()
	close(gerrs)
	for err := range gerrs {
		require.NoError(t, err)
	}
	for i := 1; i < n; i++ {
		require.Equal(t, uris[0], uris[i])
	}
	grants, err := c.ListGrants(ctx, access.RoleStreamer)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.NoError(t, c.DeleteGrant(ctx, uris[0]))
	require.False(t, c.Allowed(ctx, alice, access.RoleStreamer))
}

func TestImportSyndicatedReposAndGrantSyndicate(t *testing.T) {
	ctx := context.Background()

	// Pre-upgrade statedb with a Repo.Syndicated row and no access config:
	// upgrading imports the grant and switches implicit syndicate=off to allowlist.
	cli := &config.CLI{
		DBURL:           ":memory:",
		DataDir:         t.TempDir(),
		BroadcasterHost: "node.example",
		AdminDIDs:       []string{admin},
	}
	state, err := statedb.MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)
	require.NoError(t, state.SyndicateRepo(alice))

	c, err := New(ctx, cli, state, nil)
	require.NoError(t, err)
	require.Equal(t, access.ModeAllowlist, c.Modes()[access.RoleSyndicate])
	require.True(t, c.Allowed(ctx, alice, access.RoleSyndicate))
	require.False(t, c.Allowed(ctx, bob, access.RoleSyndicate))

	// Revoking the imported grant denies alice and is not re-imported on restart.
	grants, err := c.ListGrants(ctx, access.RoleSyndicate)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.NoError(t, c.DeleteGrant(ctx, *grants[0].Uri))
	require.False(t, c.Allowed(ctx, alice, access.RoleSyndicate))
	repo, err := state.GetRepo(alice)
	require.NoError(t, err)
	require.NotNil(t, repo)
	require.False(t, repo.Syndicated, "deleting a syndicate grant clears Repo.Syndicated")

	c2, err := New(ctx, cli, state, nil)
	require.NoError(t, err)
	require.False(t, c2.Allowed(ctx, alice, access.RoleSyndicate))

	// A node already running access control (stored policy present, no import marker)
	// must NOT resurrect a previously revoked syndicate grant from a stale Repo.Syndicated flag.
	revokedCLI := &config.CLI{
		DBURL:           ":memory:",
		DataDir:         t.TempDir(),
		BroadcasterHost: "node.example",
		AdminDIDs:       []string{admin},
	}
	revokedState, err := statedb.MakeDB(ctx, revokedCLI, nil, nil)
	require.NoError(t, err)
	require.NoError(t, revokedState.SyndicateRepo(alice))
	require.NoError(t, revokedState.PutAccessPolicy(ctx, revokedCLI.BroadcasterDID(), &placestream.AccessPolicy{
		Roles: []placestream.AccessDefs_RoleMode{{Role: access.RoleSyndicate, Mode: access.ModeAllowlist}},
	}))
	revokedCtrl, err := New(ctx, revokedCLI, revokedState, nil)
	require.NoError(t, err)
	require.False(t, revokedCtrl.Allowed(ctx, alice, access.RoleSyndicate), "stale Repo.Syndicated must not resurrect revoked grant on access-control node")

	// Explicitly setting syndicate=off stays authoritative even when GrantSyndicate
	// is called afterwards.
	require.NoError(t, c2.UpdatePolicy(ctx, []placestream.AccessDefs_RoleMode{{Role: access.RoleSyndicate, Mode: access.ModeOff}}))
	require.NoError(t, c2.GrantSyndicate(ctx, admin, bob))
	require.Equal(t, access.ModeOff, c2.Modes()[access.RoleSyndicate])
	require.False(t, c2.Allowed(ctx, bob, access.RoleSyndicate))

	// Fresh node with no access config: GrantSyndicate promotes implicit off to
	// allowlist so the syndicated account's media can be pulled immediately.
	fresh := newController(t, &config.CLI{AdminDIDs: []string{admin}})
	require.Equal(t, access.ModeOff, fresh.Modes()[access.RoleSyndicate])
	require.NoError(t, fresh.GrantSyndicate(ctx, admin, bob))
	require.Equal(t, access.ModeAllowlist, fresh.Modes()[access.RoleSyndicate])
	require.True(t, fresh.Allowed(ctx, bob, access.RoleSyndicate))
	require.False(t, fresh.Allowed(ctx, alice, access.RoleSyndicate))

	// A node configured with --access-policy syndicate=allowlist (and zero remaining
	// grants after an admin revoked one) must NOT resurrect access from Repo.Syndicated.
	flagAllowCLI := &config.CLI{
		DBURL:           ":memory:",
		DataDir:         t.TempDir(),
		BroadcasterHost: "node.example",
		AdminDIDs:       []string{admin},
		AccessPolicy:    map[string]string{access.RoleSyndicate: access.ModeAllowlist},
	}
	flagAllowState, err := statedb.MakeDB(ctx, flagAllowCLI, nil, nil)
	require.NoError(t, err)
	require.NoError(t, flagAllowState.SyndicateRepo(alice))
	flagAllowCtrl, err := New(ctx, flagAllowCLI, flagAllowState, nil)
	require.NoError(t, err)
	require.False(t, flagAllowCtrl.Allowed(ctx, alice, access.RoleSyndicate))

	// Explicit --access-policy syndicate=off is never overridden by import or GrantSyndicate.
	offCLI := &config.CLI{
		DBURL:           ":memory:",
		DataDir:         t.TempDir(),
		BroadcasterHost: "node.example",
		AdminDIDs:       []string{admin},
		AccessPolicy:    map[string]string{access.RoleSyndicate: access.ModeOff},
	}
	offState, err := statedb.MakeDB(ctx, offCLI, nil, nil)
	require.NoError(t, err)
	require.NoError(t, offState.SyndicateRepo(alice))
	offCtrl, err := New(ctx, offCLI, offState, nil)
	require.NoError(t, err)
	require.Equal(t, access.ModeOff, offCtrl.Modes()[access.RoleSyndicate])
	require.False(t, offCtrl.Allowed(ctx, alice, access.RoleSyndicate))
	require.NoError(t, offCtrl.GrantSyndicate(ctx, admin, bob))
	require.False(t, offCtrl.Allowed(ctx, bob, access.RoleSyndicate))
}
