package records

import (
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/model"
)

const liveURI = "at://" + streamer + "/place.stream.livestream/3abc"

// indexedText is the words of the transcripts of media the index has, by the
// repo they are in, read the way a player would.
func indexedText(t *testing.T, m model.Model, media string) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := m.GetTamlTranscriptsByMedia(ctx, media)
	require.NoError(t, err)
	out := map[string]string{}
	for _, row := range rows {
		rec, err := row.ToRecord()
		require.NoError(t, err)
		for _, ref := range rec.Chunks {
			chunks, err := m.GetTamlChunks(ctx, []string{ref.Uri})
			require.NoError(t, err)
			require.Len(t, chunks, 1)
			require.Equal(t, chunks[0].CID, ref.Cid, "listed by the CID it has now")
			chunk, err := chunks[0].ToRecord()
			require.NoError(t, err)
			out[row.URI] += chunk.Text + "|"
		}
	}
	return out
}

func TestRedactLiveTranscript(t *testing.T) {
	f := newFixture(t)
	h := newHarness(t, func(c *Config) { c.Index = f.m; c.Chunking.TargetSpan = 10 * time.Second })
	audio := &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: "at://" + streamer + "/ing.dasl.muxl.track/3audio", Cid: "bafyone"}
	h.w.cfg.Audio = func(context.Context, string) *comatproto.RepoStrongRef { return audio }
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "my", "address", "is", "secret")
	say(h, autoTrack, "c2", 11_000, "ok.")
	say(h, autoTrack, "c3", 12_000, "moving", "on")
	h.buffered(streamer, 7)
	h.flushed()
	text := func() string {
		for _, v := range indexedText(t, f.m, liveURI) {
			return v
		}
		return ""
	}
	require.Equal(t, "my address is secret ok.|moving on|", text())

	// "secret" and "moving" go: from a finished chunk, and from the one still
	// growing. A word that was about to be written goes too, and so does one
	// that turns up later.
	say(h, autoTrack, "c4", 13_000, "unwritten")
	h.buffered(streamer, 1)
	audio = &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: audio.Uri, Cid: "bafytwo"}
	at := func(ms int64) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	require.NoError(t, h.w.Redact(context.Background(), streamer, []string{liveURI}, at(950), at(1000)))
	require.NoError(t, h.w.Redact(context.Background(), streamer, []string{liveURI}, at(12_000), at(12_200)))
	require.NoError(t, h.w.Redact(context.Background(), streamer, []string{liveURI}, at(13_000), at(13_500)))
	require.Equal(t, "my address is ok.|on|", text())
	// Even one that was already on its way to the writer.
	h.w.session(streamer).take(captions.Event{Streamer: streamer, Track: autoTrack, Cue: captions.Cue{ID: "queued", Start: at(13_050), End: at(13_100), Text: "queued", Final: true}})
	say(h, autoTrack, "late", 13_100, "straggler")
	say(h, autoTrack, "c5", 14_000, "goodbye")
	h.w.StopSession(streamer)
	require.Equal(t, "my address is ok.|on goodbye|", text())

	rows, err := f.m.GetTamlTranscriptsByMedia(context.Background(), liveURI)
	require.NoError(t, err)
	require.Len(t, rows, 1, "rewritten in place, so no version with the words is left")
	rec, err := rows[0].ToRecord()
	require.NoError(t, err)
	require.Equal(t, audio, rec.Media.TamlTranscript_HostedMedia.Audio)
}

func TestRewriteFinishedTranscripts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	h := newHarness(t, func(c *Config) { c.Index = f.m })
	const video = "at://" + streamer + "/place.stream.video/3vod"
	words := func(ws ...transcript.Word) [][]transcript.Word { return [][]transcript.Word{ws} }
	hello := transcript.Word{Text: "Hello", StartMs: 0, EndMs: 500}
	secret := transcript.Word{Text: "secret.", StartMs: 500, EndMs: 1000}
	bye := transcript.Word{Text: "Bye.", StartMs: 3000, EndMs: 3500}
	old := &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: "at://" + streamer + "/ing.dasl.muxl.track/3audio", Cid: "bafyold"}
	put := func(repo, rkey string, ws [][]transcript.Word) {
		f.transcript(fixtureVersion{repo: repo, rkey: rkey, media: video, lang: "en", source: "auto", chunks: ws})
	}
	put(streamer, "3a", words(hello, secret, bye))
	put(nodeDID, "3b", words(secret))
	put("did:plc:stranger", "3c", words(hello, secret))
	rows, err := f.m.GetTamlTranscriptsByMedia(ctx, video)
	require.NoError(t, err)
	for _, row := range rows {
		rec, err := row.ToRecord()
		require.NoError(t, err)
		rec.Media.TamlTranscript_HostedMedia.Audio = old
		require.NoError(t, f.m.UpsertTamlTranscript(ctx, rec, syntax.ATURI(row.URI)))
	}

	now := &comatproto.RepoStrongRef{LexiconTypeID: old.LexiconTypeID, Uri: old.Uri, Cid: "bafynew"}
	refs, err := h.w.Rewrite(ctx, streamer, video, now, 600, 900, false)
	require.NoError(t, err)
	uri := func(repo, rkey string) string { return recordURI(repo, "ing.dasl.taml.transcript", rkey) }
	require.Equal(t, map[string]string{
		uri(streamer, "3a"):           "Hello Bye.|",
		uri("did:plc:stranger", "3c"): "Hello secret.|", // not this node's to write
	}, indexedText(t, f.m, video))
	require.Nil(t, refs[uri(nodeDID, "3b")])
	require.Contains(t, refs, uri(nodeDID, "3b"))
	require.Contains(t, h.repos.deleted, uri(nodeDID, "3b"), "a transcript with nothing left in it is deleted")
	for _, c := range only(h.repos.snapshot(), "ing.dasl.taml.transcript") {
		require.Equal(t, now, c.rec.(*ingdasl.TamlTranscript).Media.TamlTranscript_HostedMedia.Audio)
	}
	for _, c := range only(h.repos.snapshot(), "ing.dasl.taml.chunk") {
		require.Equal(t, []int64{500, -2500, 500}, c.chunk().Timings, "the words around the cut keep their times")
	}
}

// Cutting a range out of the media moves what follows it up.
func TestRewriteClosesTheGap(t *testing.T) {
	f := newFixture(t)
	h := newHarness(t, func(c *Config) { c.Index = f.m })
	const video = "at://" + streamer + "/place.stream.video/3vod"
	f.video(video, nil)
	f.transcript(fixtureVersion{repo: streamer, rkey: "3a", media: video, lang: "en", source: "human", chunks: [][]transcript.Word{
		{{Text: "Hello", StartMs: 0, EndMs: 500}, {Text: "secret.", StartMs: 1500, EndMs: 2000}},
		{{Text: "Bye.", StartMs: 5000, EndMs: 5500}},
	}})
	_, err := h.w.Rewrite(context.Background(), streamer, video, nil, 1000, 3000, true)
	require.NoError(t, err)
	cues, err := f.provider(nil).Cues(context.Background(), video, TrackID(streamer, "en", "captions", "human"))
	require.NoError(t, err)
	require.Equal(t, map[string][2]int64{"Hello": {0, 500}, "Bye.": {3000, 3500}}, cueTimes(cues))
}

// With timings only as fine as a caption, any word of it could be the one.
func TestCutWordsTakesWholeCaptions(t *testing.T) {
	words := []transcript.Word{{Text: "a", StartMs: 0, EndMs: 10}, {Text: "b", StartMs: 10, EndMs: 20}, {Text: "c", StartMs: 30, EndMs: 40}}
	require.Equal(t, words[1:], cutWords(words, 0, 5, false))
	require.Equal(t, words[2:], cutWords(words, 0, 5, true))
}
