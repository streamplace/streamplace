package vod

import (
	"bytes"
	"context"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	upstream "github.com/streamplace/muxl/go"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/placestream"
)

// reconnectCaptionFixture reads back the captions of a recording whose streamer
// reconnected before the last GoP, split into a blob per track.
func reconnectCaptionFixture(t *testing.T, changeLanguage bool) (*videoCaptionView, time.Duration) {
	t.Helper()
	store, tracks, gops := captionedRecording(t, changeLanguage, false)
	out := &videoCaptionView{cues: map[string][]captions.TimedCue{}}
	for _, track := range tracks {
		require.NoError(t, (&VideoCaptions{Store: store}).addArchived(context.Background(), track.CID, "did:plc:alice", out))
	}
	return out, gops[0] + gops[1] + 100*time.Millisecond
}

// captionedRecording is a recording of three GoPs, with a reconnect before the
// last, and a caption 100 ms into each: or, when late, into all but the first. It
// also returns how long the first two are.
func captionedRecording(t *testing.T, changeLanguage, late bool) (blob.Store, []TrackBlob, [2]time.Duration) {
	t.Helper()
	ctx := context.Background()
	eng, err := upstream.NewWASM(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, eng.Close(ctx)) })
	data, err := os.ReadFile(getFixture("h264-opus-frag.mp4"))
	require.NoError(t, err)
	ch := make(chan *upstream.Event, 32)
	errs := make(chan error, 1)
	go func() { errs <- eng.SegmentEvents(ctx, bytes.NewReader(data), ch); close(ch) }()
	var source []*upstream.Event
	var scale uint32
	for ev := range ch {
		if ev.Catalog != nil && ev.Catalog.Video != nil {
			for _, c := range ev.Catalog.Video.Renditions {
				if c.TrackID() == 1 {
					scale = c.Timescale()
				}
			}
		}
		if ev.Type == "segment" {
			source = append(source, ev)
		}
	}
	require.NoError(t, <-errs)
	require.GreaterOrEqual(t, len(source), 2)
	require.NotZero(t, scale)
	var joined []byte
	for i, index := range []int{0, 1, 0} {
		ev := source[index]
		var part []byte
		for _, id := range []string{"1", "2"} {
			part = append(part, ev.Tracks[id]...)
		}
		start := captionTicks(ev.FirstDecodeTimes["1"], scale).Milliseconds() + 100
		lang, label, text, id := "en", "auto", "English speech", "english"
		if i == 1 {
			id = "english-two"
		}
		if i == 2 {
			id = "reconnected"
			if changeLanguage {
				lang, label, text = "es", "human", "Habla española"
			}
		}
		if i > 0 || !late {
			part, err = eng.AddTextTrack(ctx, part, upstream.TextTrack{TrackID: 100, Language: lang, Label: label}, []upstream.TextCue{{ID: id, Text: text, Start: uint64(start), End: uint64(start + 300)}})
			require.NoError(t, err)
		}
		events := make(chan *upstream.Event, 8)
		go func() { errs <- eng.UnwrapEvents(ctx, bytes.NewReader(part), events); close(events) }()
		for event := range events {
			if event.Type != "segment" {
				continue
			}
			var keys []string
			for key := range event.Tracks {
				keys = append(keys, key)
			}
			sort.Slice(keys, func(i, j int) bool {
				a, _ := strconv.ParseUint(keys[i], 10, 32)
				b, _ := strconv.ParseUint(keys[j], 10, 32)
				return a < b
			})
			for _, key := range keys {
				joined = append(joined, event.Tracks[key]...)
			}
		}
		require.NoError(t, <-errs)
	}
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	const sourceKey = "reconnect-source.m4s"
	require.NoError(t, writeBlob(ctx, store, sourceKey, joined))
	tracks, err := splitRecordings(ctx, store, StagingPrefix+"reconnect", []string{sourceKey}, nil)
	require.NoError(t, err)
	require.Len(t, tracks, 3)
	return store, tracks, [2]time.Duration{captionTicks(source[0].Durations["1"], scale), captionTicks(source[1].Durations["1"], scale)}
}

// blobsByURI stands in for the index: a track's URI is its blob's CID.
type blobsByURI struct{}

func (blobsByURI) GetVideoByURI(context.Context, string) (*placestream.Video, error) { return nil, nil }
func (blobsByURI) TrackBlobs(_ context.Context, refs []comatproto.RepoStrongRef) ([]string, error) {
	var out []string
	for _, ref := range refs {
		out = append(out, ref.Uri)
	}
	return out, nil
}

// Captions that begin partway through a recording are redacted with the GoP they
// are in, and what is after the cut moves only if the picture does.
func TestRedactLateCaptions(t *testing.T) {
	ctx := context.Background()
	for mode, shift := range map[string]bool{constants.RedactModeAudio: false, constants.RedactModeBoth: true} {
		t.Run(mode, func(t *testing.T) {
			store, tracks, gops := captionedRecording(t, false, true)
			cues := func(tracks []TrackBlob) []captions.TimedCue {
				var refs []comatproto.RepoStrongRef
				for _, track := range tracks {
					refs = append(refs, comatproto.RepoStrongRef{Uri: track.CID})
				}
				out := &videoCaptionView{cues: map[string][]captions.TimedCue{}}
				require.NoError(t, (&VideoCaptions{Model: blobsByURI{}, Store: store}).readTracks(ctx, refs, "at://did:plc:alice/x/y", out))
				return out.cues["canonical-auto-en"]
			}
			before := cues(tracks)
			require.Len(t, before, 2)
			require.InDelta(t, (gops[0] + 100*time.Millisecond).Milliseconds(), before[0].Start.Milliseconds(), 1)

			mid := (gops[0] + gops[1]/2).Milliseconds()
			rd := &Redaction{
				Recordings: &Recordings{Store: store}, DID: "did:plc:alice", Mode: mode,
				Hit: func(_ MetafileSegment, startMS, endMS int64) bool { return startMS < mid+10 && endMS > mid-10 },
			}
			var after []TrackBlob
			for _, track := range tracks {
				meta, err := readMetafile(ctx, store, track.CID)
				require.NoError(t, err)
				meta.SourceDID = rd.DID
				require.NoError(t, writeMetafile(ctx, store, track.CID, meta))
				now, err := rd.Blob(ctx, nil, track.CID)
				require.NoError(t, err)
				after = append(after, now...)
			}
			got := cues(after)
			require.Len(t, got, 1)
			require.Equal(t, "reconnected", got[0].ID)
			want := before[1].Start
			if shift {
				want -= gops[1]
			}
			require.InDelta(t, want.Milliseconds(), got[0].Start.Milliseconds(), 2)
		})
	}
}

func TestVideoCaptionsReconnectKeepsConfigurationEpochs(t *testing.T) {
	out, want := reconnectCaptionFixture(t, true)
	english := out.cues["canonical-auto-en"]
	spanish := out.cues["canonical-human-es"]
	require.Len(t, english, 2, "a reused numeric ID must not relabel earlier English speech")
	require.Equal(t, "English speech", english[0].Text)
	require.Equal(t, []captions.TimedCue{{ID: "reconnected", Text: "Habla española", Start: want, End: want + 300*time.Millisecond}}, spanish)
}

func TestVideoCaptionsReconnectUsesContainingGoPClock(t *testing.T) {
	out, want := reconnectCaptionFixture(t, false)
	cues := out.cues["canonical-auto-en"]
	require.Len(t, cues, 3)
	require.Equal(t, want, cues[2].Start, "reset text uses its containing GoP's accumulated VOD clock")
}
