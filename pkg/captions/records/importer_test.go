package records

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	glex "github.com/streamplace/glex/runtime"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

type applyCall struct {
	method string
	input  applyWritesInput
}

type fakePDS struct {
	mu    sync.Mutex
	calls []applyCall
	err   error
}

func (c *fakePDS) Do(ctx context.Context, method, contentType, path string, params map[string]any, body any, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	in, ok := body.(applyWritesInput)
	if !ok {
		return fmt.Errorf("unexpected body %T", body)
	}
	c.calls = append(c.calls, applyCall{path, in})
	return c.err
}

func (c *fakePDS) creates() (n int) {
	for _, call := range c.calls {
		for _, w := range call.input.Writes {
			if _, ok := w.(applyWritesCreate); ok {
				n++
			}
		}
	}
	return n
}

const sampleVTT = `WEBVTT

00:00:01.000 --> 00:00:03.000
Hello there, friend.

00:00:05.000 --> 00:00:07.500
General <i>Kenobi</i>!
`

func TestImportWritesANewVersion(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, nil)

	// What the caller has already: English transcripts, the latest of which
	// the import corrects, and the things it leaves alone.
	f.transcript(fixtureVersion{repo: alice, rkey: "3aaa", media: videoURI, lang: "en", source: "imported", chunks: [][]transcript.Word{words("old", "import")}})
	auto := f.transcript(fixtureVersion{repo: alice, rkey: "3bbb", media: videoURI, lang: "en", source: "auto", chunks: [][]transcript.Word{words("robot")}})
	f.transcript(fixtureVersion{repo: alice, rkey: "3ccc", media: videoURI, lang: "es", source: "imported", chunks: [][]transcript.Word{words("hola")}})
	f.transcript(fixtureVersion{repo: nodeDID, rkey: "3ddd", media: videoURI, lang: "en", source: "human", chunks: [][]transcript.Word{words("not", "hers")}})

	pds := &fakePDS{}
	imp := &Importer{Store: f.m}
	res, err := imp.Import(ctx, pds, alice, ImportInput{Video: videoURI, Language: "en", Format: "vtt", Body: sampleVTT})
	require.NoError(t, err)
	require.Len(t, res.URIs, 2)
	require.Regexp(t, `^at://did:plc:alice/ing\.dasl\.taml\.chunk/[a-z2-7]{13}-1$`, res.URIs[0])
	require.Regexp(t, `^at://did:plc:alice/ing\.dasl\.taml\.transcript/[a-z2-7]{13}$`, res.URIs[1])
	require.Equal(t, res.URIs[1], res.Transcript.Uri)

	// One atomic commit: the chunk, then the transcript that lists it.
	require.Len(t, pds.calls, 1)
	require.Equal(t, "com.atproto.repo.applyWrites", pds.calls[0].method)
	require.Equal(t, alice, pds.calls[0].input.Repo)
	require.Equal(t, 2, pds.creates())
	writes := pds.calls[0].input.Writes
	require.Equal(t, "ing.dasl.taml.chunk", writes[0].(applyWritesCreate).Collection)
	created := writes[1].(applyWritesCreate)
	require.Equal(t, "ing.dasl.taml.transcript", created.Collection)
	rec := created.Value.(*glex.LexiconTypeDecoder).Val.(*ingdasl.TamlTranscript)
	require.Equal(t, auto, rec.DerivedFrom.Uri, "the new transcript is a version of the caller's current one")
	chunk := writes[0].(applyWritesCreate).Value.(*glex.LexiconTypeDecoder).Val.(*ingdasl.TamlChunk)
	require.Equal(t, res.Transcript.Uri, chunk.Transcript)
	ref, err := strongRef(res.URIs[0], chunk)
	require.NoError(t, err)
	require.Equal(t, []comatproto.RepoStrongRef{ref}, rec.Chunks)
	cid, err := spid.GetCID(rec)
	require.NoError(t, err)
	require.Equal(t, cid.String(), res.Transcript.Cid)

	// The video now offers the new version, with the file's cues; the earlier
	// version stays in the repo and the index.
	p := f.provider(nil)
	cues, err := p.Cues(ctx, videoURI, TrackID(alice, "en", "captions", "imported"))
	require.NoError(t, err)
	require.Len(t, cues, 2)
	require.Equal(t, "Hello there, friend.", cues[0].Text)
	require.InDelta(t, 1000, cues[0].Start.Milliseconds(), 1)
	require.InDelta(t, 3000, cues[0].End.Milliseconds(), 1)
	require.Equal(t, "General Kenobi!", cues[1].Text)
	require.InDelta(t, 5000, cues[1].Start.Milliseconds(), 1)
	require.InDelta(t, 7500, cues[1].End.Milliseconds(), 1)
	rows, err := f.m.GetTamlTranscriptsByMedia(ctx, videoURI)
	require.NoError(t, err)
	require.Len(t, rows, 5)

	tracks, err := p.Tracks(ctx, videoURI)
	require.NoError(t, err)
	var sources []captions.Source
	for _, tr := range tracks {
		sources = append(sources, tr.Source)
	}
	require.ElementsMatch(t, []captions.Source{captions.SourceImported, captions.SourceImported, captions.SourceHuman}, sources,
		"imported en (new) and es, and the node's human track; the import replaces the auto captions it corrects")
}

// A track with a blob of its own is pinned by that blob: rewriting its record
// leaves the transcript's pin valid.
func TestImportPinsMuxlTrack(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	audio := "at://" + alice + "/ing.dasl.muxl.track/audio"
	track := ingdasl.MuxlTrack{
		Content: ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: "bafkr4iaudio"}},
		Media:   ingdasl.MuxlTrack_Media{MuxlTrack_Audio: &ingdasl.MuxlTrack_Audio{Codec: "opus", SampleRate: 48000, NumberOfChannels: 2}},
	}
	var data bytes.Buffer
	require.NoError(t, track.MarshalCBOR(&data))
	require.NoError(t, f.m.UpsertMuxlTrack(ctx, track, syntax.ATURI(audio), "bafyrecord", data.Bytes()))
	f.video(videoURI, func(v *placestream.Video) {
		v.Source.MediaDefs_SourceTracks.Tracks = []comatproto.RepoStrongRef{{Uri: audio, Cid: "bafyrecord"}}
	})
	_, err := (&Importer{Store: f.m}).Import(ctx, &fakePDS{}, alice, ImportInput{
		Video: videoURI, Language: "en", Format: "srt", Body: "1\n00:00:01,000 --> 00:00:02,000\nHello\n",
	})
	require.NoError(t, err)
	rows, err := f.m.GetTamlTranscriptsByMedia(ctx, videoURI)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	rec, err := rows[0].ToRecord()
	require.NoError(t, err)
	media := rec.Media.TamlTranscript_HostedMedia
	require.Equal(t, audio, *media.Audio.Record)
	require.Equal(t, "bafkr4iaudio", media.Audio.Pin.TamlTranscript_HostPin.Id)
}

func TestImportRecordFields(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	audio := "at://" + alice + "/place.stream.media.track/audio"
	require.NoError(t, f.m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		LexiconTypeID: "place.stream.media.track",
		Track: placestream.MediaTrack_Track{MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{
			LexiconTypeID: "place.stream.media.defs#muxlTrack", Blob: "bafkr4iblob", TrackId: "2", MediaType: "audio",
		}},
	}, syntax.ATURI(audio)))
	f.video(videoURI, func(v *placestream.Video) {
		v.Source.MediaDefs_SourceTracks.Tracks = []comatproto.RepoStrongRef{{Uri: audio, Cid: "bafyaudiotrack"}}
	})
	pds := &fakePDS{}
	res, err := (&Importer{Store: f.m}).Import(ctx, pds, alice, ImportInput{
		Video: videoURI, Language: "pt-BR", Format: "srt",
		Body: "1\n00:00:01,000 --> 00:00:02,000\nOlá mundo\n\n2\n00:01:00,000 --> 00:01:02,000\nDuas\nlinhas\n",
	})
	require.NoError(t, err)
	rows, err := f.m.GetTamlTranscriptsByMedia(ctx, videoURI)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	rec, err := rows[0].ToRecord()
	require.NoError(t, err)
	require.Equal(t, "pt-BR", rec.Language)
	require.Nil(t, rec.OriginMs, "a video's transcript counts from the start of the video")
	require.Nil(t, rec.DerivedFrom)
	require.Nil(t, rec.TranslatedFrom)
	media := rec.Media.TamlTranscript_HostedMedia
	require.Equal(t, videoURI, media.Record)
	require.Equal(t, audio, *media.Audio.Record)
	require.Equal(t, "bafyaudiotrack", media.Audio.Pin.TamlTranscript_HostPin.Id, "pinned by the audio track record")
	require.Nil(t, rec.Provenance.Method, "TAML has no method for captions from a file")
	require.Equal(t, "sentence", *rec.Provenance.TimingGranularity)
	require.Equal(t, "Streamplace", rec.Provenance.Producer.Name)

	chunks, err := f.m.GetTamlChunks(ctx, res.URIs[:1])
	require.NoError(t, err)
	chunk, err := chunks[0].ToRecord()
	require.NoError(t, err)
	require.Equal(t, "Olá mundo Duas\nlinhas", chunk.Text, "the cue's line break is kept")
	require.Equal(t, []int64{5, 6, 5, 6}, chunk.TokenLengths, "tokens keep the whitespace after them")
	require.Equal(t, int64(1000), chunk.StartMs)
	require.Equal(t, []int64{500, 500, -58000, 1000, 1000}, chunk.Timings)
}

func TestImportRefusals(t *testing.T) {
	f := newFixture(t)
	f.video(videoURI, nil)
	tests := []struct {
		name   string
		caller string
		in     ImportInput
		want   error
	}{
		{"someone else's video", bob, ImportInput{Video: videoURI, Language: "en", Format: "vtt", Body: sampleVTT}, ErrNotOwner},
		{"a video that does not exist", alice, ImportInput{Video: "at://did:plc:alice/place.stream.video/none", Language: "en", Format: "vtt", Body: sampleVTT}, ErrNotFound},
		{"not a video uri", alice, ImportInput{Video: live1URI, Language: "en", Format: "vtt", Body: sampleVTT}, ErrInvalidCaptions},
		{"garbage uri", alice, ImportInput{Video: "hello", Language: "en", Format: "vtt", Body: sampleVTT}, ErrInvalidCaptions},
		{"bad language", alice, ImportInput{Video: videoURI, Language: "english please", Format: "vtt", Body: sampleVTT}, ErrInvalidCaptions},
		{"bad format", alice, ImportInput{Video: videoURI, Language: "en", Format: "ass", Body: sampleVTT}, ErrInvalidCaptions},
		{"vtt without its header", alice, ImportInput{Video: videoURI, Language: "en", Format: "vtt", Body: "00:00:01.000 --> 00:00:02.000\nhi\n"}, ErrInvalidCaptions},
		{"a file with no cues", alice, ImportInput{Video: videoURI, Language: "en", Format: "srt", Body: "nothing to see here"}, ErrInvalidCaptions},
		{"cues without text", alice, ImportInput{Video: videoURI, Language: "en", Format: "vtt", Body: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n<i></i>\n"}, ErrInvalidCaptions},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pds := &fakePDS{}
			res, err := (&Importer{Store: f.m}).Import(context.Background(), pds, tt.caller, tt.in)
			require.ErrorIs(t, err, tt.want)
			require.Nil(t, res)
			require.Empty(t, pds.calls, "nothing is written")
		})
	}
}

func TestImportLeavesTheIndexAloneWhenThePDSRefuses(t *testing.T) {
	f := newFixture(t)
	f.video(videoURI, nil)
	keep := f.transcript(fixtureVersion{repo: alice, rkey: "keep", media: videoURI, lang: "en", source: "human", chunks: [][]transcript.Word{words("keep", "me")}})
	pds := &fakePDS{err: errors.New("PDS says no")}
	_, err := (&Importer{Store: f.m}).Import(context.Background(), pds, alice, ImportInput{Video: videoURI, Language: "en", Format: "vtt", Body: sampleVTT})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrInvalidCaptions)
	rows, err := f.m.GetTamlTranscriptsByMedia(context.Background(), videoURI)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, keep, rows[0].URI)
}

func TestImportRejectsFilesAboveTheAtomicWriteLimit(t *testing.T) {
	f := newFixture(t)
	f.video(videoURI, nil)
	pds := &fakePDS{}
	res, err := (&Importer{Store: f.m}).Import(context.Background(), pds, alice, ImportInput{
		Video: videoURI, Language: "en", Format: "vtt", Body: longVTT(400),
	})
	require.ErrorIs(t, err, ErrInvalidCaptions)
	require.ErrorContains(t, err, "the file needs 201 records; maximum is 200")
	require.Nil(t, res)
	require.Empty(t, pds.calls, "an oversized import must not partially write")
}

func TestImportAtTheAtomicWriteLimitIsOneCommit(t *testing.T) {
	f := newFixture(t)
	f.video(videoURI, nil)
	pds := &fakePDS{}
	res, err := (&Importer{Store: f.m}).Import(context.Background(), pds, alice, ImportInput{
		Video: videoURI, Language: "en", Format: "vtt", Body: longVTT(398),
	})
	require.NoError(t, err)
	require.Len(t, res.URIs, maxWritesPerCommit)
	require.Len(t, pds.calls, 1)
	require.Equal(t, maxWritesPerCommit, pds.creates())
}

// With the default chunking, two of these widely spaced cues form each chunk.
func longVTT(cues int) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for i := range cues {
		start := int64(i) * 330_000
		fmt.Fprintf(&b, "%s --> %s\nLine number %d.\n\n", vttTime(start), vttTime(start+2000), i)
	}
	return b.String()
}

func vttTime(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}
