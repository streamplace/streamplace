package atproto

import (
	"bytes"
	"testing"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/events"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/devenv"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
)

// Relays pass malformed ops through, and replay them after a crash, so a panic
// here is a crash loop.
func TestMalformedCommitOpsAreSkipped(t *testing.T) {
	type op = indigoatproto.SyncSubscribeRepos_RepoOp
	dev := devenv.WithDevEnv(t)
	ctx := t.Context()
	acct := dev.CreateAccount(t)
	path := createBackfillRecord(t, acct, "place.stream.chat.message", "", chatMessageRecord(acct.DID, "hello"))
	good := liveCommit(t, ctx, acct, path)
	goodOp := good.Ops[0]

	const prevRev = "3lprev0000000"
	// deliver sends ops over the wire format and returns the chat messages
	// indexed, the repo rev held afterwards, and the handler's error.
	deliver := func(t *testing.T, ops ...*op) (int, string, error) {
		atsync, mod, _ := offlineSynchronizer(t)
		atsync.commitDedup = newFirehoseDeduper(dedupWindow)
		require.NoError(t, mod.UpdateRepo(&model.Repo{DID: acct.DID, Handle: acct.Handle, PDS: "http://127.0.0.1:1", Version: prevRev}))

		since := prevRev
		wire := *good
		wire.Since, wire.Ops = &since, ops
		var buf bytes.Buffer
		require.NoError(t, wire.MarshalCBOR(&buf))
		var evt indigoatproto.SyncSubscribeRepos_Commit
		require.NoError(t, evt.UnmarshalCBOR(&buf))
		rsc := atsync.repoStreamCallbacks(ctx, "wss://relay.example", &relayCursor{host: "wss://relay.example"}, func() {})
		handlerErr := recoverEvents(ctx, rsc.EventHandler)(ctx, &events.XRPCStreamEvent{RepoCommit: &evt})

		messages, err := mod.MostRecentChatMessages(acct.DID, time.Time{})
		require.NoError(t, err)
		row, err := mod.GetRepo(acct.DID)
		require.NoError(t, err)
		return len(messages), row.Version, handlerErr
	}

	otherPath := createBackfillRecord(t, acct, "place.stream.chat.message", "", chatMessageRecord(acct.DID, "other"))
	wrongCID := *liveCommit(t, ctx, acct, otherPath).Ops[0].Cid
	for name, bad := range map[string]*op{
		"create without cid":   {Action: "create", Path: path},
		"update without cid":   {Action: "update", Path: path},
		"cid mismatch":         {Action: "create", Path: path, Cid: &wrongCID},
		"record not in blocks": {Action: "create", Path: "place.stream.chat.message/3lmissing0000", Cid: goodOp.Cid},
	} {
		t.Run(name, func(t *testing.T) {
			indexed, rev, err := deliver(t, bad)
			require.NoError(t, err)
			require.Zero(t, indexed, "the malformed op is not indexed")
			require.Equal(t, prevRev, rev, "a rejected op must not claim the commit revision")
			indexed, rev, err = deliver(t, bad, goodOp)
			require.NoError(t, err)
			require.Equal(t, 1, indexed, "a valid op after it still is")
			require.Equal(t, prevRev, rev, "a partially applied commit must not claim the revision")
		})
	}

	t.Run("panic rejects only the event", func(t *testing.T) {
		_, rev, err := deliver(t, nil, goodOp)
		var panicErr *log.PanicError
		require.ErrorAs(t, err, &panicErr)
		require.Equal(t, prevRev, rev, "a commit we bailed out of must not be claimed")
	})
}
