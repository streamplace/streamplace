package statedb

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

func TestMigrateAccessGrantURIs(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", DataDir: t.TempDir(), BroadcasterHost: "node.example"}
	state, err := MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)

	authority := "did:web:node.example"
	author := "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
	subject := "did:plc:44ybard66vv44zksje25o7dz"
	now := time.Now().UTC().Truncate(time.Second)

	rec := &placestream.AccessGrant{
		Subject:   subject,
		Role:      "streamer",
		CreatedAt: now.Format(time.RFC3339),
	}
	var buf bytes.Buffer
	require.NoError(t, rec.MarshalCBOR(&buf))
	cid, err := spid.GetCIDFromBytes(buf.Bytes())
	require.NoError(t, err)

	legacyURI := "at://" + authority + "/space/place.stream.access.control/self/" + author + "/place.stream.access.grant/3jui7kd54zh2y"
	alreadyNewURI := "at:space/" + authority + "/place.stream.access.control/self/" + author + "/place.stream.access.grant/3jui7kd54zh2z"
	badLegacyURI := "at://not-a-did/space/place.stream.access.control/self/" + author + "/place.stream.access.grant/3jui7kd54zh30"

	for _, g := range []AccessGrant{
		{
			URI:          legacyURI,
			AuthorityDID: authority,
			SubjectDID:   subject,
			Role:         "streamer",
			AuthorDID:    author,
			Data:         buf.Bytes(),
			CID:          cid.String(),
			CreatedAt:    now,
		},
		{
			URI:          alreadyNewURI,
			AuthorityDID: authority,
			SubjectDID:   "did:plc:alreadynewdid000000000000",
			Role:         "vod",
			AuthorDID:    author,
			Data:         buf.Bytes(),
			CID:          cid.String(),
			CreatedAt:    now.Add(time.Second),
		},
		{
			URI:          badLegacyURI,
			AuthorityDID: authority,
			SubjectDID:   "did:plc:badrow0000000000000000000",
			Role:         "streamer",
			AuthorDID:    author,
			Data:         buf.Bytes(),
			CID:          cid.String(),
			CreatedAt:    now.Add(2 * time.Second),
		},
	} {
		require.NoError(t, state.DB.Create(&g).Error)
	}

	require.NoError(t, migrateAccessGrantURIs(ctx, state.DB))

	expectedNewURI := "at:space/" + authority + "/place.stream.access.control/self/" + author + "/place.stream.access.grant/3jui7kd54zh2y"
	migrated, err := state.GetAccessGrant(ctx, expectedNewURI)
	require.NoError(t, err)
	require.Equal(t, cid.String(), migrated.CID)
	require.Equal(t, buf.Bytes(), migrated.Data)
	require.Equal(t, subject, migrated.SubjectDID)

	// Already-new and unparseable legacy rows are untouched.
	_, err = state.GetAccessGrant(ctx, alreadyNewURI)
	require.NoError(t, err)
	_, err = state.GetAccessGrant(ctx, badLegacyURI)
	require.NoError(t, err)

	// Duplicate (authority, subject, role) insert is rejected by the unique index.
	err = state.DB.Create(&AccessGrant{
		URI:          "at:space/" + authority + "/place.stream.access.control/self/" + author + "/place.stream.access.grant/3jui7kd54zh99",
		AuthorityDID: authority,
		SubjectDID:   subject,
		Role:         "streamer",
		AuthorDID:    author,
		Data:         buf.Bytes(),
		CID:          cid.String(),
		CreatedAt:    now.Add(time.Minute),
	}).Error
	require.Error(t, err)

	// Second run is a no-op and succeeds.
	require.NoError(t, migrateAccessGrantURIs(ctx, state.DB))
	gotAgain, err := state.GetAccessGrant(ctx, expectedNewURI)
	require.NoError(t, err)
	require.Equal(t, migrated.CID, gotAgain.CID)
}

func TestHasSession(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", DataDir: t.TempDir()}
	state, err := MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)

	did := "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
	require.False(t, state.HasSession(did))

	require.NoError(t, state.CreateOAuthSession("jkt-1", &oatproxy.OAuthSession{
		DownstreamDPoPJKT: "jkt-1",
		DID:               did,
	}))
	require.True(t, state.HasSession(did))
	require.False(t, state.HasSession("did:plc:44ybard66vv44zksje25o7dz"))
}

func TestMigrateAccessGrantURIsWaitsForConcurrentSQLiteWriter(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	cli := &config.CLI{DBURL: "sqlite://" + dbPath, DataDir: t.TempDir(), BroadcasterHost: "node.example"}

	s1, err := MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)
	s2, err := MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)

	// Hold an active write transaction on s2 while s1 runs the migration;
	// BEGIN IMMEDIATE must wait on busy_timeout rather than failing with SQLITE_BUSY.
	tx2 := s2.DB.Begin()
	require.NoError(t, tx2.Error)
	require.NoError(t, tx2.Exec("CREATE TABLE IF NOT EXISTS _lock_probe (id INTEGER)").Error)

	done := make(chan error, 1)
	go func() {
		done <- migrateAccessGrantURIs(ctx, s1.DB)
	}()

	time.Sleep(50 * time.Millisecond)
	require.NoError(t, tx2.Commit().Error)
	require.NoError(t, <-done)
}
