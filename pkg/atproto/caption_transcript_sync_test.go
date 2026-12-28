package atproto

import (
	"bytes"
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/spid"
)

// TAML transcripts and chunks arrive from streamers' repos and from nodes'
// server repos alike, transcripts are indexed by the media they transcribe,
// and an update replaces a record.
func TestHandleCreateUpdateIndexesTamlRecords(t *testing.T) {
	ctx := context.Background()
	atsync, mod, _ := offlineSynchronizer(t)

	const (
		streamer = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
		node     = "did:web:node.example"
		media    = "at://did:plc:aaaaaaaaaaaaaaaaaaaaaaaa/place.stream.livestream/3live000000000"
	)
	index := func(repo, collection, rkey string, marshal func(*bytes.Buffer) error) {
		t.Helper()
		var buf bytes.Buffer
		require.NoError(t, marshal(&buf))
		cid, err := spid.GetCIDFromBytes(buf.Bytes())
		require.NoError(t, err)
		bs := buf.Bytes()
		require.NoError(t, atsync.handleCreateUpdate(ctx, repo, syntax.RecordKey(rkey), &bs, cid.String(),
			syntax.NSID(collection), false, false, ""))
	}
	chunk := func(text string) *ingdasl.TamlChunk {
		return &ingdasl.TamlChunk{
			LexiconTypeID: "ing.dasl.taml.chunk", Transcript: "at://" + streamer + "/ing.dasl.taml.transcript/3tr000000000a",
			StartMs: 1500, Text: text, Timings: []int64{300, 300}, CreatedAt: "2026-09-30T12:01:00.000Z",
		}
	}
	transcript := func(chunkURI string) *ingdasl.TamlTranscript {
		return &ingdasl.TamlTranscript{
			LexiconTypeID: "ing.dasl.taml.transcript",
			Media: ingdasl.TamlTranscript_Media{TamlTranscript_HostedMedia: &ingdasl.TamlTranscript_HostedMedia{
				LexiconTypeID: "ing.dasl.taml.transcript#hostedMedia", Record: media,
				Audio: &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: "at://did:plc:owner/ing.dasl.muxl.track/3track", Cid: "bafyreihqa34cjfazoikjlq4zd4lqfl2t4nmrqxlxbnsahb7tmcyhvpqpbi"},
			}},
			Language:  "en",
			Chunks:    []comatproto.RepoStrongRef{{Uri: chunkURI, Cid: "bafy"}},
			CreatedAt: "2026-09-30T12:01:00.000Z",
		}
	}
	chunkURI := "at://" + streamer + "/ing.dasl.taml.chunk/3tr000000000a-1"
	for _, text := range []string{"hello world", "hello world", "hello there"} {
		// Delivered twice (cursor replay, two relays) and then updated.
		c := chunk(text)
		index(streamer, "ing.dasl.taml.chunk", "3tr000000000a-1", func(b *bytes.Buffer) error { return c.MarshalCBOR(b) })
	}
	index(streamer, "ing.dasl.taml.transcript", "3tr000000000a", func(b *bytes.Buffer) error { return transcript(chunkURI).MarshalCBOR(b) })
	index(node, "ing.dasl.taml.transcript", "3tr000000000b", func(b *bytes.Buffer) error { return transcript(chunkURI).MarshalCBOR(b) })

	rows, err := mod.GetTamlTranscriptsByMedia(ctx, media)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.ElementsMatch(t, []string{streamer, node}, []string{rows[0].RepoDID, rows[1].RepoDID})
	chunks, err := mod.GetTamlChunks(ctx, []string{chunkURI})
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	rec, err := chunks[0].ToRecord()
	require.NoError(t, err)
	require.Equal(t, "hello there", rec.Text, "the update replaced the chunk")
}
