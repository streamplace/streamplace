package records

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
)

const (
	alice    = "did:plc:alice"
	bob      = "did:plc:bob"
	videoURI = "at://did:plc:alice/place.stream.video/vod1"
	live1URI = "at://did:plc:alice/place.stream.livestream/live1"
	live2URI = "at://did:plc:alice/place.stream.livestream/live2"
)

type fixture struct {
	t *testing.T
	m model.Model
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	m, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	return &fixture{t: t, m: m}
}

func (f *fixture) video(uri string, mutate func(*placestream.Video)) {
	f.t.Helper()
	v := placestream.Video{
		LexiconTypeID: "place.stream.video",
		Title:         "a video",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        []comatproto.RepoStrongRef{},
			},
		},
	}
	if mutate != nil {
		mutate(&v)
	}
	require.NoError(f.t, f.m.UpsertVideo(context.Background(), v, syntax.ATURI(uri)))
}

func connections(uris ...string) func(*placestream.Video) {
	return func(v *placestream.Video) {
		for _, u := range uris {
			v.Connections = append(v.Connections, placestream.Video_Connections_Elem{
				Video_Connection: &placestream.Video_Connection{
					LexiconTypeID: "place.stream.video#connection",
					Ref:           &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: u, Cid: "bafy"},
				},
			})
		}
	}
}

// fixtureVersion is one transcript version in the index: source picks its
// provenance.method the way the writer and importer set it.
type fixtureVersion struct {
	repo, rkey, media, lang, source, engine string
	translated                              bool
	originMs                                int64
	derivedFrom                             string // URI
	chunks                                  [][]transcript.Word
}

func (f *fixture) transcript(v fixtureVersion) string {
	f.t.Helper()
	ctx := context.Background()
	uri := "at://" + v.repo + "/ing.dasl.taml.transcript/" + v.rkey
	rec := ingdasl.TamlTranscript{
		LexiconTypeID: "ing.dasl.taml.transcript",
		Media:         hostedMedia(v.media, nil),
		Language:      v.lang,
		CreatedAt:     "2026-09-30T12:00:00.000Z",
	}
	if v.originMs != 0 {
		rec.OriginMs = &v.originMs
	}
	method := map[string]string{"auto": "automatic", "human": "manual"}[v.source]
	if method != "" || v.engine != "" {
		rec.Provenance = &ingdasl.TamlTranscript_Provenance{}
		if method != "" {
			rec.Provenance.Method = &method
		}
		if v.engine != "" {
			rec.Provenance.Engine = &v.engine
		}
	}
	if v.translated {
		rec.TranslatedFrom = &comatproto.RepoStrongRef{Uri: "at://" + v.repo + "/ing.dasl.taml.transcript/original", Cid: "bafy"}
	}
	if v.derivedFrom != "" {
		rec.DerivedFrom = &comatproto.RepoStrongRef{Uri: v.derivedFrom, Cid: "bafy"}
	}
	for i, ws := range v.chunks {
		chunkURI := fmt.Sprintf("at://%s/ing.dasl.taml.chunk/%s-%d", v.repo, v.rkey, i)
		chunk := chunkRecord(uri, transcript.Encode(ws), rec.CreatedAt)
		ref, err := strongRef(chunkURI, chunk)
		require.NoError(f.t, err)
		rec.Chunks = append(rec.Chunks, ref)
		require.NoError(f.t, f.m.UpsertTamlChunk(ctx, *chunk, syntax.ATURI(chunkURI)))
	}
	require.NoError(f.t, f.m.UpsertTamlTranscript(ctx, rec, syntax.ATURI(uri)))
	return uri
}

func (f *fixture) provider(mutate func(*Provider)) *Provider {
	p := &Provider{Store: f.m, NodeDID: nodeDID}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func words(texts ...string) []transcript.Word {
	var out []transcript.Word
	var at int64
	for _, t := range texts {
		out = append(out, transcript.Word{Text: t, StartMs: at, EndMs: at + 400})
		at += 400
	}
	return out
}

func shifted(ws []transcript.Word, ms int64) []transcript.Word {
	out := make([]transcript.Word, len(ws))
	for i, w := range ws {
		out[i] = transcript.Word{Text: w.Text, StartMs: w.StartMs + ms, EndMs: w.EndMs + ms}
	}
	return out
}

func cueTimes(cues []captions.TimedCue) map[string][2]int64 {
	out := map[string][2]int64{}
	for _, c := range cues {
		out[c.Text] = [2]int64{c.Start.Milliseconds(), c.End.Milliseconds()}
	}
	return out
}

func TestProviderTracks(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, nil)

	// Alice's own captions, in two chunks, make one track.
	own := f.transcript(fixtureVersion{repo: alice, rkey: "a1", media: videoURI, lang: "EN", source: "human", chunks: [][]transcript.Word{words("hello", "world"), shifted(words("again"), 60_000)}})
	// Another source, another language, and a translation are each their own track.
	f.transcript(fixtureVersion{repo: alice, rkey: "a3", media: videoURI, lang: "en", source: "imported", chunks: [][]transcript.Word{words("imported")}})
	f.transcript(fixtureVersion{repo: alice, rkey: "a4", media: videoURI, lang: "es", translated: true, source: "human", chunks: [][]transcript.Word{words("hola")}})
	// The node's captions of her video are shown too.
	f.transcript(fixtureVersion{repo: nodeDID, rkey: "n1", media: videoURI, lang: "en", source: "auto", chunks: [][]transcript.Word{words("robot")}})
	// A stranger's transcripts naming her video are not, and don't replace hers.
	f.transcript(fixtureVersion{repo: bob, rkey: "b1", media: videoURI, lang: "en", source: "human", derivedFrom: own, chunks: [][]transcript.Word{words("spam")}})
	// Transcripts of other videos are not.
	f.transcript(fixtureVersion{repo: alice, rkey: "x1", media: "at://did:plc:alice/place.stream.video/other", lang: "fr", source: "human", chunks: [][]transcript.Word{words("non")}})

	p := f.provider(nil)
	tracks, err := p.Tracks(ctx, videoURI)
	require.NoError(t, err)

	got := map[string]captions.Track{}
	for _, tr := range tracks {
		got[tr.ID] = tr
	}
	require.Len(t, tracks, 4)
	require.Len(t, got, 4, "ids are unique")

	human := got[TrackID(alice, "en", "captions", "human")]
	require.Equal(t, captions.Track{
		ID: human.ID, Language: "EN", Kind: captions.KindCaptions, Source: captions.SourceHuman,
		Origin: captions.OriginRecord, Author: alice, Label: "EN (human)",
	}, human)
	require.Regexp(t, `^record-human-en-[0-9a-f]{8}$`, human.ID)

	require.Contains(t, got, TrackID(alice, "en", "captions", "imported"))
	require.Equal(t, captions.KindSubtitles, got[TrackID(alice, "es", "subtitles", "human")].Kind)
	require.Equal(t, nodeDID, got[TrackID(nodeDID, "en", "captions", "auto")].Author)

	again, err := p.Tracks(ctx, videoURI)
	require.NoError(t, err)
	require.Equal(t, tracks, again, "ids and order are stable")
	cues, err := p.Cues(ctx, videoURI, human.ID)
	require.NoError(t, err)
	require.Equal(t, map[string][2]int64{"hello world": {0, 800}, "again": {60_000, 60_400}}, cueTimes(cues), "every chunk of the version is shown")
}

func TestTrackIDDependsOnWhoWroteIt(t *testing.T) {
	a := TrackID(alice, "en", "captions", "human")
	require.Equal(t, a, TrackID(alice, "en", "captions", "human"))
	require.Equal(t, a, TrackID(alice, "EN", "captions", "human"), "the language case does not matter")
	require.NotEqual(t, a, TrackID(bob, "en", "captions", "human"))
	require.NotEqual(t, a, TrackID(alice, "en", "subtitles", "human"))
	require.Contains(t, TrackID(alice, "pt-BR", "captions", "auto"), "record-auto-pt-br-")
}

func TestProviderTrackModelFromEngine(t *testing.T) {
	f := newFixture(t)
	f.video(videoURI, nil)
	f.transcript(fixtureVersion{repo: alice, rkey: "g", media: videoURI, lang: "en", source: "auto", engine: "whisper-small-q5_1", chunks: [][]transcript.Word{words("hi")}})
	tracks, err := f.provider(nil).Tracks(context.Background(), videoURI)
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	require.Equal(t, "whisper-small-q5_1", tracks[0].Model)
}

// Of a video's versions, the latest by record key is current; a livestream's
// sessions are separate chains, and the latest of each is shown.
func TestProviderCurrentVersions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, connections(live1URI))
	v1 := f.transcript(fixtureVersion{repo: alice, rkey: "3aaa", media: videoURI, lang: "en", source: "human", chunks: [][]transcript.Word{words("first", "draft")}})
	f.transcript(fixtureVersion{repo: alice, rkey: "3bbb", media: videoURI, lang: "en", source: "human", derivedFrom: v1, chunks: [][]transcript.Word{words("corrected")}})
	cues, err := f.provider(nil).Cues(ctx, videoURI, TrackID(alice, "en", "captions", "human"))
	require.NoError(t, err)
	require.Equal(t, map[string][2]int64{"corrected": {0, 400}}, cueTimes(cues))

	const live = "at://did:plc:alice/place.stream.video/fromlive"
	f.video(live, connections(live1URI))
	origin := liveStart.UnixMilli()
	s1 := f.transcript(fixtureVersion{repo: alice, rkey: "3ccc", media: live1URI, lang: "en", source: "auto", originMs: origin, chunks: [][]transcript.Word{words("Session", "one.")}})
	f.transcript(fixtureVersion{repo: alice, rkey: "3ddd", media: live1URI, lang: "en", source: "auto", originMs: origin, derivedFrom: s1, chunks: [][]transcript.Word{words("Session", "one."), shifted(words("More."), 5000)}})
	f.transcript(fixtureVersion{repo: alice, rkey: "3eee", media: live1URI, lang: "en", source: "auto", originMs: origin + 60_000, chunks: [][]transcript.Word{words("Session", "two.")}})
	cues, err = f.provider(nil).Cues(ctx, live, TrackID(alice, "en", "captions", "auto"))
	require.NoError(t, err)
	require.Equal(t, map[string][2]int64{"Session one.": {0, 1000}, "More.": {5000, 6000}, "Session two.": {60_000, 61_000}}, cueTimes(cues))
}

func TestProviderCues(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, nil)
	f.transcript(fixtureVersion{repo: alice, rkey: "v", media: videoURI, lang: "en", source: "human", chunks: [][]transcript.Word{shifted(words("Second", "bit."), 60_000), shifted(words("First", "bit."), 1000)}})
	p := f.provider(nil)
	id := TrackID(alice, "en", "captions", "human")

	cues, err := p.Cues(ctx, videoURI, id)
	require.NoError(t, err)
	require.Equal(t, []captions.TimedCue{
		{ID: "1", Start: 1000 * time.Millisecond, End: 1800 * time.Millisecond, Text: "First bit."},
		{ID: "2", Start: 60_000 * time.Millisecond, End: 60_800 * time.Millisecond, Text: "Second bit."},
	}, cues, "authored chunks retain their exact spans in time order")

	_, err = p.Cues(ctx, videoURI, "record-human-en-00000000")
	require.ErrorIs(t, err, ErrTrackNotFound)
	_, err = p.Cues(ctx, "at://did:plc:alice/place.stream.video/nope", id)
	require.ErrorIs(t, err, ErrTrackNotFound)
	tracks, err := p.Tracks(ctx, "at://did:plc:alice/place.stream.video/nope")
	require.NoError(t, err)
	require.Empty(t, tracks)
}

func TestProviderToleratesBrokenTranscripts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, nil)
	uri := "at://" + alice + "/ing.dasl.taml.transcript/odd"
	// More durations than words: the extras are ignored.
	odd := &ingdasl.TamlChunk{LexiconTypeID: "ing.dasl.taml.chunk", Transcript: uri, Text: "one two three", Timings: []int64{500, 500, -100, 500, 500, 500}, CreatedAt: "2026-09-30T12:00:00.000Z"}
	oddURI := "at://" + alice + "/ing.dasl.taml.chunk/odd"
	require.NoError(t, f.m.UpsertTamlChunk(ctx, *odd, syntax.ATURI(oddURI)))
	method := "manual"
	rec := ingdasl.TamlTranscript{
		LexiconTypeID: "ing.dasl.taml.transcript", Media: hostedMedia(videoURI, nil), Language: "en",
		Provenance: &ingdasl.TamlTranscript_Provenance{Method: &method}, CreatedAt: "2026-09-30T12:00:00.000Z",
		Chunks: []comatproto.RepoStrongRef{
			// Listed with another CID: shown anyway, as unverified.
			{Uri: oddURI, Cid: "bafyreinotthischunkscidbutstillshowntoviewersaaaaaaaaaaaaaa"},
			// Not in the index at all: a gap.
			{Uri: "at://" + alice + "/ing.dasl.taml.chunk/missing", Cid: "bafy"},
		},
	}
	require.NoError(t, f.m.UpsertTamlTranscript(ctx, rec, syntax.ATURI(uri)))
	cues, err := f.provider(nil).Cues(ctx, videoURI, TrackID(alice, "en", "captions", "human"))
	require.NoError(t, err)
	require.Equal(t, []captions.TimedCue{
		{ID: "1", Start: 0, End: time.Second, Text: "one two"},
		{ID: "2", Start: 1100 * time.Millisecond, End: 1600 * time.Millisecond, Text: "three"},
	}, cues, "extra durations cannot extend authored cues or swallow their silence")
}

// The recording of a livestream VOD: two objects with ten minutes between them
// that the VOD does not have.
type fakeRecording struct{ spans []Span }

func (r fakeRecording) Spans(context.Context, []string) ([]Span, error) { return r.spans, nil }

var liveStart = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

func at(min, sec int) time.Time {
	return liveStart.Add(time.Duration(min)*time.Minute + time.Duration(sec)*time.Second)
}

// A clip of a livestream shows the transcript the streamer's repo has of it.
// The livestream's own can't be placed on it.
func TestProviderShowsAClipsTranscript(t *testing.T) {
	f := newFixture(t)
	f.video(videoURI, func(v *placestream.Video) {
		connections(live1URI)(v)
		isClip := true
		v.IsClip = &isClip
		v.Source.MediaDefs_SourceTracks.Tracks = []comatproto.RepoStrongRef{{Uri: "at://" + bob + "/ing.dasl.muxl.track/1", Cid: "bafy"}}
	})
	word := func(text string) [][]transcript.Word {
		return [][]transcript.Word{{{Text: text, StartMs: 0, EndMs: 500}}}
	}
	f.transcript(fixtureVersion{repo: bob, rkey: "live", media: live1URI, lang: "en", source: "auto", originMs: liveStart.UnixMilli(), chunks: word("Whole stream.")})
	f.transcript(fixtureVersion{repo: bob, rkey: "clip", media: videoURI, lang: "en", source: "auto", chunks: word("Clip.")})
	p := f.provider(nil)
	tracks, err := p.Tracks(context.Background(), videoURI)
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	cues, err := p.Cues(context.Background(), videoURI, tracks[0].ID)
	require.NoError(t, err)
	require.Len(t, cues, 1)
	require.Equal(t, "Clip.", cues[0].Text)
}

func TestProviderPlacesLiveCaptionsOnTheVideo(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, connections(live1URI))
	f.transcript(fixtureVersion{
		repo: alice, rkey: "l1", media: live1URI, lang: "en", source: "auto", originMs: liveStart.UnixMilli(),
		chunks: [][]transcript.Word{{
			{Text: "At", StartMs: 5000, EndMs: 5400}, {Text: "start.", StartMs: 5400, EndMs: 6400},
			// Nothing was being recorded at 15 minutes.
			{Text: "Unrecorded.", StartMs: 15 * 60_000, EndMs: 15*60_000 + 1000},
			// 21 minutes in, which is after the gap in the recording.
			{Text: "After", StartMs: 21 * 60_000, EndMs: 21*60_000 + 400}, {Text: "gap.", StartMs: 21*60_000 + 400, EndMs: 21*60_000 + 1400},
		}},
	})
	id := TrackID(alice, "en", "captions", "auto")

	t.Run("without recording spans the video starts at originMs", func(t *testing.T) {
		cues, err := f.provider(nil).Cues(ctx, videoURI, id)
		require.NoError(t, err)
		require.Equal(t, map[string][2]int64{
			"At start.":   {5000, 6400},
			"Unrecorded.": {15 * 60_000, 15*60_000 + 1000},
			"After gap.":  {21 * 60_000, 21*60_000 + 1000 + 400},
		}, cueTimes(cues))
	})

	t.Run("with spans, time between recordings is cut out", func(t *testing.T) {
		rec := fakeRecording{spans: []Span{
			// This node began writing 1s after the first segment's start time.
			{Start: at(0, 1), End: at(10, 1)},
			{Start: at(20, 1), End: at(30, 1)},
		}}
		cues, err := f.provider(func(p *Provider) { p.Recording = rec }).Cues(ctx, videoURI, id)
		require.NoError(t, err)
		require.Equal(t, map[string][2]int64{
			"At start.": {5000, 6400},
			// Speech in the gap lands where the next recording begins.
			"Unrecorded.": {600_000, 601_000},
			// 12:21:00 is 60s into the second object (12:20:01 less the 1s head start),
			// which starts at 600s on the VOD.
			"After gap.": {660_000, 661_400},
		}, cueTimes(cues))
	})
}

func TestProviderWithSeveralLivestreams(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, connections(live1URI, live2URI))
	// The same session's captions, on the second livestream record after a title change.
	f.transcript(fixtureVersion{repo: alice, rkey: "l1", media: live1URI, lang: "en", source: "auto", originMs: liveStart.UnixMilli(),
		chunks: [][]transcript.Word{{{Text: "One.", StartMs: 1000, EndMs: 2000}}}})
	f.transcript(fixtureVersion{repo: alice, rkey: "l2", media: live2URI, lang: "en", source: "auto", originMs: liveStart.UnixMilli(),
		chunks: [][]transcript.Word{{{Text: "Two.", StartMs: 3_000_000, EndMs: 3_001_000}}}})
	id := TrackID(alice, "en", "captions", "auto")

	t.Run("without the recording there is no telling where each livestream starts", func(t *testing.T) {
		tracks, err := f.provider(nil).Tracks(ctx, videoURI)
		require.NoError(t, err)
		require.Empty(t, tracks, "a track that cannot be placed is not offered")
	})

	t.Run("with it, one timeline covers both", func(t *testing.T) {
		rec := fakeRecording{spans: []Span{
			{Start: at(0, 0), End: at(30, 0)},
			{Start: at(50, 0), End: at(60, 0)}, // the second livestream, after 20 minutes off
		}}
		p := f.provider(func(p *Provider) { p.Recording = rec })
		cues, err := p.Cues(ctx, videoURI, id)
		require.NoError(t, err)
		// 3,000s in the session is 12:50:00, 1,800s of the first object plus 0 into the second.
		require.Equal(t, map[string][2]int64{"One.": {1000, 2000}, "Two.": {1_800_000, 1_801_000}}, cueTimes(cues))
	})
}

func TestProviderRecordsOfTheVideoBeatLiveRecords(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.video(videoURI, connections(live1URI))
	f.transcript(fixtureVersion{repo: alice, rkey: "live", media: live1URI, lang: "en", source: "auto", originMs: liveStart.UnixMilli(), chunks: [][]transcript.Word{words("from", "live")}})
	f.transcript(fixtureVersion{repo: alice, rkey: "vod", media: videoURI, lang: "en", source: "auto", chunks: [][]transcript.Word{shifted(words("from", "the", "video"), 2000)}})
	// Captions that came with the livestream are still offered.
	f.transcript(fixtureVersion{repo: alice, rkey: "ing", media: live1URI, lang: "en", source: "ingest", originMs: liveStart.UnixMilli(), chunks: [][]transcript.Word{words("cea")}})

	p := f.provider(nil)
	tracks, err := p.Tracks(ctx, videoURI)
	require.NoError(t, err)
	require.Len(t, tracks, 2)

	cues, err := p.Cues(ctx, videoURI, TrackID(alice, "en", "captions", "auto"))
	require.NoError(t, err)
	require.Len(t, cues, 1)
	require.Equal(t, "from the video", cues[0].Text)
	require.Equal(t, 2*time.Second, cues[0].Start)
}

func TestProviderClipsUseTheirSourceVideosCaptions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const parent = "at://did:plc:alice/place.stream.video/parent"
	const clip = "at://did:plc:alice/place.stream.video/clip"
	f.video(parent, nil)
	f.video(clip, func(v *placestream.Video) {
		v.Source = placestream.Video_Source{MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{
			LexiconTypeID: "place.stream.media.defs#sourceClip", Video: parent, Start: 10_000, End: 20_000,
		}}
	})
	f.transcript(fixtureVersion{repo: alice, rkey: "p", media: parent, lang: "en", source: "human", chunks: [][]transcript.Word{{
		{Text: "before", StartMs: 2000, EndMs: 3000},
		{Text: "straddles", StartMs: 9_500, EndMs: 10_500}, // half in
		{Text: "inside.", StartMs: 12_000, EndMs: 13_000},
		{Text: "right", StartMs: 19_500, EndMs: 20_500},
		{Text: "outside", StartMs: 25_000, EndMs: 26_000},
	}}})
	cues, err := f.provider(nil).Cues(ctx, clip, TrackID(alice, "en", "captions", "human"))
	require.NoError(t, err)
	require.Equal(t, map[string][2]int64{
		"straddles": {0, 500},
		"inside.":   {2000, 3000},
		"right":     {9500, 10_000},
	}, cueTimes(cues), "shifted by the clip's start and cut to its length")
	f.transcript(fixtureVersion{repo: alice, rkey: "auto", media: parent, lang: "en", source: "auto", chunks: [][]transcript.Word{{
		{Text: "short", StartMs: 19_900, EndMs: 19_950},
	}}})
	ac, err := f.provider(nil).Cues(ctx, clip, TrackID(alice, "en", "captions", "auto"))
	require.NoError(t, err)
	require.Equal(t, map[string][2]int64{"short": {9900, 10_000}}, cueTimes(ac), "minimum cue duration cannot extend past the clip")

	// The parent is unaffected.
	pc, err := f.provider(nil).Cues(ctx, parent, TrackID(alice, "en", "captions", "human"))
	require.NoError(t, err)
	require.NotEmpty(t, pc)
}

func TestTimelineOffset(t *testing.T) {
	spans := []Span{{Start: at(0, 2), End: at(10, 2)}, {Start: at(20, 0), End: at(25, 0)}, {Start: at(26, 0), End: at(27, 0)}}
	tl := newTimeline(spans, at(0, 0)) // the first segment began 2s before the first object was opened
	tests := []struct {
		name string
		at   time.Time
		want time.Duration
	}{
		{"the first segment is the start of the video", at(0, 0), 0},
		{"inside the first object", at(3, 30), 3*time.Minute + 30*time.Second},
		{"before the first segment is negative", at(0, 0).Add(-3 * time.Second), -3 * time.Second},
		{"the end of the first object", at(10, 0), 10 * time.Minute},
		{"a gap lands on the next object", at(15, 0), 10 * time.Minute},
		{"inside the second object", at(22, 0), 10*time.Minute + 2*time.Minute + 2*time.Second},
		{"a second gap", at(25, 30), 10*time.Minute + 5*time.Minute},
		{"inside the third object", at(26, 30), 15*time.Minute + 32*time.Second},
		{"after the last object keeps counting", at(40, 0), 15*time.Minute + 14*time.Minute + 2*time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tl.offset(tt.at))
		})
	}
}

func TestProviderStoreErrorsSurface(t *testing.T) {
	p := &Provider{Store: failingStore{}}
	_, err := p.Tracks(context.Background(), videoURI)
	require.Error(t, err)
	_, err = p.Tracks(context.Background(), "not a uri")
	require.Error(t, err)
}

type failingStore struct{}

func (failingStore) GetVideoByURI(context.Context, string) (*placestream.Video, error) {
	return nil, errors.New("db is down")
}

func (failingStore) GetTamlTranscriptsByMedia(context.Context, string) ([]*model.TamlTranscript, error) {
	return nil, errors.New("db is down")
}

func (failingStore) GetTamlChunks(context.Context, []string) ([]*model.TamlChunk, error) {
	return nil, errors.New("db is down")
}
