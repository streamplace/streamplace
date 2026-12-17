package spxrpc

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
)

const (
	testInviteIssuer = "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
	testInvitee      = "did:plc:44ybard66vv44zksje25o7dz"
	testRando        = "did:plc:z72i7hdynmk6r22z27h6tvur"
)

func putInvite(t *testing.T, m model.Model, repoDID, subjectDID, feature string) {
	t.Helper()
	rkey := feature + "-test"
	aturi, err := syntax.ParseATURI("at://" + repoDID + "/place.stream.beta.invite/" + rkey)
	require.NoError(t, err)
	require.NoError(t, m.UpsertBetaInvite(context.Background(), placestream.BetaInvite{
		LexiconTypeID: "place.stream.beta.invite",
		Did:           subjectDID,
		Feature:       feature,
		CreatedAt:     "2026-01-01T00:00:00Z",
	}, aturi))
}

func TestAllowVODUpload_RoleGate(t *testing.T) {
	t.Run("beta-invite-did defaults vod to allowlist and ignores raw invites", func(t *testing.T) {
		s := newAccessTestServer(t, &config.CLI{BetaInviteDID: testInviteIssuer})
		putInvite(t, s.model, testInviteIssuer, testInvitee, vodInviteFeature)
		require.Error(t, s.allowVODUpload(context.Background(), testInvitee))

		_, err := s.cli.Access.CreateGrant(context.Background(), testInviteIssuer, testInvitee, access.RoleVOD, nil)
		require.NoError(t, err)
		require.NoError(t, s.allowVODUpload(context.Background(), testInvitee))
		require.Error(t, s.allowVODUpload(context.Background(), testRando))
	})

	t.Run("no beta-invite-did mirrors streamer allowlist defaults", func(t *testing.T) {
		s := newAccessTestServer(t, &config.CLI{})
		require.NoError(t, s.allowVODUpload(context.Background(), testInvitee))

		s = newAccessTestServer(t, &config.CLI{AllowedStreams: []string{testInvitee}})
		require.NoError(t, s.allowVODUpload(context.Background(), testInvitee))
		require.Error(t, s.allowVODUpload(context.Background(), testRando))
	})
}
