package atproto

import (
	"bytes"
	"testing"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/events"
	"github.com/bluesky-social/indigo/events/schedulers/parallel"
	lexutil "github.com/bluesky-social/indigo/lex/util"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/devenv"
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

	otherPath := createBackfillRecord(t, acct, "place.stream.chat.message", "", chatMessageRecord(acct.DID, "other"))
	wrongCID := *liveCommit(t, ctx, acct, otherPath).Ops[0].Cid
	commitCIDs := []lexutil.LexLink{good.Commit, wrongCID} // distinct, or dedup drops the second

	const prevRev = "3lprev0000000"
	// deliver sends one commit per op list through a relay scheduler and returns
	// the chat messages indexed and the repo rev held afterwards.
	deliver := func(t *testing.T, commits ...[]*op) (int, string) {
		atsync, mod, _ := offlineSynchronizer(t)
		atsync.commitDedup = newFirehoseDeduper(dedupWindow)
		require.NoError(t, mod.UpdateRepo(&model.Repo{DID: acct.DID, Handle: acct.Handle, PDS: "http://127.0.0.1:1", Version: prevRev}))

		rsc := atsync.repoStreamCallbacks(ctx, "wss://relay.example", &relayCursor{host: "wss://relay.example"}, func() {})
		scheduler := parallel.NewScheduler(1, 1, "malformedtest", recoverEvents(ctx, rsc.EventHandler))
		since := prevRev
		for i, ops := range commits {
			wire := *good
			wire.Commit, wire.Since, wire.Ops = commitCIDs[i], &since, ops
			var buf bytes.Buffer
			require.NoError(t, wire.MarshalCBOR(&buf))
			var evt indigoatproto.SyncSubscribeRepos_Commit
			require.NoError(t, evt.UnmarshalCBOR(&buf))
			require.NoError(t, scheduler.AddWork(ctx, evt.Repo, &events.XRPCStreamEvent{RepoCommit: &evt}))
		}
		scheduler.Shutdown() // drains the repo's queue first

		messages, err := mod.MostRecentChatMessages(acct.DID, time.Time{})
		require.NoError(t, err)
		row, err := mod.GetRepo(acct.DID)
		require.NoError(t, err)
		return len(messages), row.Version
	}

	for name, bad := range map[string]*op{
		"create without cid":   {Action: "create", Path: path},
		"update without cid":   {Action: "update", Path: path},
		"cid mismatch":         {Action: "create", Path: path, Cid: &wrongCID},
		"record not in blocks": {Action: "create", Path: "place.stream.chat.message/3lmissing0000", Cid: goodOp.Cid},
	} {
		t.Run(name, func(t *testing.T) {
			indexed, _ := deliver(t, []*op{bad})
			require.Zero(t, indexed, "the malformed op is not indexed")
			indexed, _ = deliver(t, []*op{bad, goodOp})
			require.Equal(t, 1, indexed, "a valid op after it still is")
		})
	}

	t.Run("panic rejects only the event", func(t *testing.T) {
		panics := []*op{nil, goodOp}
		indexed, rev := deliver(t, panics)
		require.Zero(t, indexed)
		require.Equal(t, prevRev, rev, "a commit we bailed out of must not be claimed")
		indexed, rev = deliver(t, panics, []*op{goodOp})
		require.Equal(t, 1, indexed, "the repo's next event is still handled")
		require.Equal(t, good.Rev, rev)
	})
}
