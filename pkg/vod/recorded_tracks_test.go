package vod

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

const recordedDID = "did:plc:streamer"

var recordedStart = time.UnixMilli(1_790_000_000_000)

type recordingFixture struct {
	t     *testing.T
	pds   *fakePDS
	files *blob.FileStore
	r     *Recordings
	live  *LiveTracks
}

func newRecordingFixture(t *testing.T) *recordingFixture {
	t.Helper()
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "example.com", ServerHost: "node.example.com", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	files, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	pds := &fakePDS{}
	r := &Recordings{
		CLI: cli, State: state, Store: WithRecordedTracks(files, state),
		SigningKey: func(string) string { return "did:key:z1" },
		client:     func(context.Context, string) (XRPCClient, error) { return pds, nil },
	}
	return &recordingFixture{t: t, pds: pds, files: files, r: r, live: r.NewLiveTracks(recordedDID)}
}

// record completes a recording object whose segments start at the given
// seconds, and adds it to the live tracks.
func (f *recordingFixture) record(key string, segs [][]byte, seconds ...int) {
	f.t.Helper()
	ctx := context.Background()
	body := bytes.Join(segs, nil)
	require.NoError(f.t, writeBlob(ctx, f.files, key, body))
	var index []s3.RecordedSegment
	for i, seg := range segs {
		index = append(index, s3.RecordedSegment{StartMs: f.at(seconds[i]).UnixMilli(), Size: int64(len(seg))})
	}
	id, err := f.r.State.RecordStartWithMode(ctx, recordedDID, "bucket", key, "at://live", f.at(seconds[0]), true)
	require.NoError(f.t, err)
	require.NoError(f.t, f.r.State.RecordComplete(ctx, id, 1, int64(len(body)), index))
	require.NoError(f.t, f.live.Add(ctx, id))
}

func (f *recordingFixture) at(second int) time.Time {
	return recordedStart.Add(time.Duration(second) * time.Second)
}

// tracks returns the recording's rows, video first.
func (f *recordingFixture) tracks() []*statedb.RecordedTrack {
	f.t.Helper()
	rows, err := f.r.State.RecordedTracksForSession(context.Background(), f.live.session)
	require.NoError(f.t, err)
	return rows
}

func (f *recordingFixture) read(cid string) ([]byte, *Metafile, error) {
	ctx := context.Background()
	data, err := readWholeBlob(ctx, f.r.Store, BlobsPrefix+cid+".mp4")
	if err != nil {
		return nil, nil, err
	}
	meta, err := readMetafile(ctx, f.r.Store, cid)
	return data, meta, err
}

// trackBytes is what a track of just these segments holds.
func trackBytes(t *testing.T, id string, segs ...[]byte) []byte {
	t.Helper()
	var out []byte
	for _, seg := range segs {
		require.NoError(t, unwrapEach(context.Background(), bytes.NewReader(seg), func(ev *muxl.MuxlEvent) error {
			if isSegmentEvent(ev) {
				out = append(out, ev.Tracks[id]...)
			}
			return nil
		}))
	}
	return out
}

// While a stream is live its track records stay put and their content grows;
// every version of it can be read, and the last is what a VOD of it would have.
func TestLiveTracksGrow(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	segs := liveSegments(t)
	var told []string
	f.r.Published = func(_ context.Context, did string) { told = append(told, did) }

	f.record("one.m4s", segs[:1], 0)
	first := f.tracks()
	require.Len(t, first, 2)
	require.Len(t, f.pds.writes, 2)
	for i, id := range []string{"1", "2"} {
		w := f.pds.writes[i]
		require.Equal(t, "com.atproto.repo.applyWrites#create", w["$type"])
		require.Equal(t, constants.MUXL_TRACK, w["collection"])
		require.Equal(t, bdasl.CID(trackBytes(t, id, segs[0])), w["value"].(map[string]any)["content"].(map[string]any)["cid"])
		data, meta, err := f.read(first[i].CID)
		require.NoError(t, err)
		require.Equal(t, trackBytes(t, id, segs[0]), data)
		require.True(t, meta.Recording)
		require.Equal(t, f.at(0).UnixMilli(), meta.Tracks[id].Segments[0].WallStartMs)
	}

	f.record("two.m4s", segs[1:], 2)
	second := f.tracks()
	require.Equal(t, []string{recordedDID, recordedDID}, told)
	require.Len(t, f.pds.writes, 4)
	for i, id := range []string{"1", "2"} {
		w := f.pds.writes[2+i]
		require.Equal(t, "com.atproto.repo.applyWrites#update", w["$type"])
		require.Equal(t, f.pds.writes[i]["rkey"], w["rkey"], "the same record is updated")
		require.Equal(t, first[i].URI, second[i].URI)
		require.Equal(t, second[i].CID, second[i].PublishedCID)
		data, meta, err := f.read(second[i].CID)
		require.NoError(t, err)
		require.Equal(t, trackBytes(t, id, segs...), data)
		require.Len(t, meta.Tracks[id].Segments, 2)
		require.Nil(t, meta.Tracks[id].Segments[1].StartTicks)

		// A player that has the first version goes on reading it.
		data, _, err = f.read(first[i].CID)
		require.NoError(t, err)
		require.Equal(t, trackBytes(t, id, segs[0]), data)
		// This node says it has the latest one.
		key, err := f.r.State.OwnMediaOriginKey(ctx, second[i].CID)
		require.NoError(t, err)
		require.Equal(t, rkeyOf(second[i].URI), key)
	}

	// The end: the tracks move to blobs of their own, and the recording goes.
	require.NoError(t, f.r.Finish(ctx, recordedDID, f.live.session))
	require.Len(t, f.pds.writes, 4, "nothing changed, so nothing is written")
	vod, err := splitRecordings(ctx, f.files, StagingPrefix+"vod", []string{"one.m4s", "two.m4s"}, nil)
	require.NoError(t, err)
	refs, err := recordedRefs(ctx, f.r.State, recordedDID, vod)
	require.NoError(t, err)
	require.Len(t, refs, 2, "a VOD of the stream uses the records it already has")
	require.NoError(t, f.r.DropObjects(ctx, recordedDID, f.live.session))
	_, err = f.files.Open(ctx, "one.m4s")
	require.ErrorIs(t, err, blob.ErrNotFound)
	for i, id := range []string{"1", "2"} {
		data, meta, err := f.read(second[i].CID)
		require.NoError(t, err)
		require.Equal(t, trackBytes(t, id, segs...), data)
		require.False(t, meta.Recording)
		_, _, err = f.read(first[i].CID)
		require.ErrorIs(t, err, blob.ErrNotFound)
	}
}

func (f *recordingFixture) redact(mode string, from, to time.Time) *Redaction {
	f.t.Helper()
	ctx := context.Background()
	rd := &Redaction{Recordings: f.r, DID: recordedDID, Mode: mode, Hit: HitWallClock(from, to)}
	mm := media.NewOffline(f.r.CLI)
	require.NoError(f.t, rd.Stream(ctx, mm, from, to))
	require.NoError(f.t, rd.Recorded(ctx, mm, from, to))
	require.NoError(f.t, rd.Purge(ctx))
	return rd
}

// Cutting a moment out of a live stream changes its tracks' content, but not
// what later times in them mean; the stream goes on from there.
func TestRedactLiveTracks(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	segs := liveSegments(t)
	// Three GoPs on one timeline: the second object starts with the fixture's
	// second GoP, so the first can be told from it.
	f.record("one.m4s", segs, 0, 2)
	before := f.tracks()

	from, to := f.at(0).Add(500*time.Millisecond), f.at(0).Add(600*time.Millisecond)
	cutFrom, cutTo := f.redact(constants.RedactModeBoth, from, to).Cut(from, to)
	require.True(t, f.at(0).Equal(cutFrom))
	require.True(t, f.at(2).Equal(cutTo), "up to the next segment")
	after := f.tracks()
	for i, id := range []string{"1", "2"} {
		require.Equal(t, before[i].URI, after[i].URI)
		data, meta, err := f.read(after[i].CID)
		require.NoError(t, err)
		require.Equal(t, trackBytes(t, id, segs[1]), data)
		_, _, err = f.read(before[i].CID)
		require.ErrorIs(t, err, blob.ErrNotFound, "what was cut out can't be read by its old CID")
		seg := meta.Tracks[id].Segments[0]
		require.NotNil(t, seg.StartTicks, "the start of the stream is still the start of the timeline")
		require.Greater(t, *seg.StartTicks, uint64(0))
		require.Equal(t, after[i].CID, after[i].PublishedCID)
	}
	_, err := f.files.Open(ctx, "one.m4s")
	require.ErrorIs(t, err, blob.ErrNotFound)

	// The session that is recording notices, and adds to what is left.
	f.record("two.m4s", segs[1:], 4)
	for i, id := range []string{"1", "2"} {
		row := f.tracks()[i]
		require.Equal(t, before[i].URI, row.URI)
		require.Equal(t, bdasl.CID(trackBytes(t, id, segs[1], segs[1])), row.CID)
	}

	// Cutting out all of it deletes the records.
	f.redact(constants.RedactModeBoth, f.at(0), f.at(10))
	require.Empty(t, f.tracks())
	require.Len(t, f.pds.deleted, 2)
}

func TestRedactFinishedTracks(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	segs := liveSegments(t)
	f.record("one.m4s", segs, 0, 2)
	require.NoError(t, f.r.Finish(ctx, recordedDID, f.live.session))
	before := f.tracks()

	from, to := f.at(2).Add(500*time.Millisecond), f.at(2).Add(600*time.Millisecond)
	rd := f.redact(constants.RedactModeAudio, from, to)
	require.Equal(t, 1, rd.Segments)
	// The whole segment went silent, so its words have to go too.
	cutFrom, cutTo := rd.Cut(from, to)
	require.True(t, f.at(2).Equal(cutFrom))
	require.Greater(t, cutTo.Sub(cutFrom), 900*time.Millisecond)
	after := f.tracks()
	require.Equal(t, before[0].CID, after[0].CID, "the picture isn't touched")
	require.NotEqual(t, before[1].CID, after[1].CID)
	_, _, err := f.read(before[1].CID)
	require.ErrorIs(t, err, blob.ErrNotFound)

	data, meta, err := f.read(after[1].CID)
	require.NoError(t, err)
	kept := trackBytes(t, "2", segs[0])
	require.Equal(t, kept, data[:len(kept)])
	require.NotContains(t, string(data), string(trackBytes(t, "2", segs[1])))
	audio := meta.Tracks["2"]
	_, was, err := f.read(before[0].CID)
	require.NoError(t, err)
	require.InDelta(t, metafileTrackDurationMS(was.Tracks["1"]), metafileTrackDurationMS(audio), 100, "silence takes the time the sound did")
	require.Equal(t, f.at(2).UnixMilli(), audio.Segments[1].WallStartMs)
	last := f.pds.writes[len(f.pds.writes)-1]
	require.Equal(t, after[1].CID, last["value"].(map[string]any)["content"].(map[string]any)["cid"])

	// Black frames come from another encoder, so they need their own init.
	f.redact(constants.RedactModeVideo, f.at(2), f.at(3))
	_, meta, err = f.read(f.tracks()[0].CID)
	require.NoError(t, err)
	picture := meta.Tracks["1"]
	require.Empty(t, picture.Segments[0].InitCID)
	require.NotEmpty(t, picture.Segments[1].InitCID)
	_, err = readWholeBlob(ctx, f.r.Store, BlobsPrefix+picture.Segments[1].InitCID+".mp4")
	require.NoError(t, err)

	// What was only recorded for DVR still goes away.
	ended, err := f.r.State.EndedRecordedSessions(ctx, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, ended, 1)
	require.NoError(t, f.r.DropObjects(ctx, recordedDID, ended[0].Session))
	_, err = f.files.Open(ctx, "one.m4s")
	require.ErrorIs(t, err, blob.ErrNotFound)
	ended, err = f.r.State.EndedRecordedSessions(ctx, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Empty(t, ended)
}

// Once media is cut out, a time of the track isn't how long it has played.
func TestPlayedMS(t *testing.T) {
	after := uint64(4000)
	track := MetafileTrack{Type: "video", Timescale: 1000, Segments: []MetafileSegment{{DurationTicks: 2000}, {DurationTicks: 2000, StartTicks: &after}}}
	for at, played := range map[int64]int64{0: 0, 1500: 1500, 2000: 2000, 3000: 2000, 4000: 2000, 5000: 3000, 9000: 4000} {
		require.Equal(t, played, track.PlayedMS(at), at)
	}
	v := &videoCaptionView{clock: &track}
	cues := []captions.TimedCue{{Text: "after the cut", Start: 2500 * time.Millisecond, End: 3500 * time.Millisecond}}
	require.Equal(t, []captions.TimedCue{{Text: "after the cut", Start: 500 * time.Millisecond, End: 1500 * time.Millisecond}}, v.clip(cues, 4000, 6000))
}

type countingStore struct {
	blob.Store
	opened []string
}

func (s *countingStore) Open(ctx context.Context, key string) (blob.Reader, error) {
	s.opened = append(s.opened, key)
	return s.Store.Open(ctx, key)
}

// A range of a growing track opens only the recordings that hold it.
func TestRecordedTrackOpensOnlyWhatIsRead(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	segs := liveSegments(t)
	for i := range 4 {
		f.record(fmt.Sprintf("%d.m4s", i), segs[i%2:i%2+1], i*2)
	}
	files := &countingStore{Store: f.files}
	row := f.tracks()[0]
	r, err := WithRecordedTracks(files, f.r.State).Open(ctx, BlobsPrefix+row.CID+".mp4")
	require.NoError(t, err)
	defer r.Close()
	want, _, err := f.read(row.CID)
	require.NoError(t, err)
	files.opened = nil
	got := make([]byte, 100)
	_, err = r.ReadAt(got, r.Size()-100)
	require.NoError(t, err)
	require.Equal(t, want[len(want)-100:], got)
	require.Equal(t, []string{"3.m4s"}, files.opened)
}

// Media signed for nobody is whoever's records name it, as long as they agree.
func TestOwnsUnsignedMedia(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	const thief = "did:plc:thief"
	require.NoError(t, writeBlob(ctx, f.files, BlobsPrefix+"bafyimported.mp4", []byte("media")))
	require.NoError(t, writeMetafile(ctx, f.files, "bafyimported", &Metafile{BlobCID: "bafyimported"}))
	owns := func(did string) bool {
		own, err := (&Redaction{Recordings: f.r, DID: did}).Owns(ctx, "bafyimported")
		require.NoError(t, err)
		return own
	}
	record := func(did string) {
		rec := trackRecord(TrackBlob{ID: 1, CID: "bafyimported", Size: 5, Type: "audio", Codec: "opus"}, "", "2026-12-29T00:00:00Z")
		cid, data, err := encodeRecord(rec)
		require.NoError(t, err)
		require.NoError(t, f.r.State.IndexOwnTrack(ctx, rec, "at://"+did+"/ing.dasl.muxl.track/1", cid, data))
	}
	require.False(t, owns(recordedDID))
	record(recordedDID)
	require.True(t, owns(recordedDID))
	require.False(t, owns(thief))
	record(thief)
	require.False(t, owns(thief))
}

// Transcripts name the main mix, not a stem that comes before it.
func TestLiveAudioTrackIsTheMainMix(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	row := func(session string, id, group uint32) *statedb.RecordedTrack {
		return &statedb.RecordedTrack{
			URI: fmt.Sprintf("at://%s/ing.dasl.muxl.track/%s-%d", recordedDID, session, id), RepoDID: recordedDID,
			Session: session, TrackID: id, Group: group, Type: "audio", RecordCID: "bafyrec", CreatedAt: time.Now(),
		}
	}
	require.NoError(t, f.r.State.SaveRecordedTracks(ctx, []*statedb.RecordedTrack{row("3a", 2, 0), row("3b", 2, 2), row("3b", 3, 1), row("3b", 4, 1)}, nil))
	got, err := f.r.State.LiveAudioTrack(ctx, recordedDID)
	require.NoError(t, err)
	require.Equal(t, "3b", got.Session, "the latest recording")
	require.Equal(t, uint32(3), got.TrackID)
}

func TestRecordedRange(t *testing.T) {
	ctx := context.Background()
	f := newRecordingFixture(t)
	segs := liveSegments(t)
	f.record("one.m4s", segs, 0, 2)
	clip := func(from, to int) *Clip {
		c, err := FindClip(ctx, f.r.State, f.r.Store, fakeBuffer{}, recordedDID, f.at(from), f.at(to), false)
		require.NoError(t, err)
		return c
	}
	_, meta, err := f.read(f.tracks()[0].CID)
	require.NoError(t, err)
	first := ticksMS(meta.Tracks["1"].Segments[0].DurationTicks, meta.Tracks["1"].Timescale)
	whole := metafileTrackDurationMS(meta.Tracks["1"])

	rng, err := f.r.RecordedRange(ctx, recordedDID, clip(2, 3))
	require.NoError(t, err)
	require.Equal(t, first+1, rng.StartMS, "the first whole millisecond of the segment")
	require.Equal(t, whole, rng.EndMS)
	require.Equal(t, []string{f.tracks()[0].URI, f.tracks()[1].URI}, []string{rng.Tracks[0].Uri, rng.Tracks[1].Uri})

	// A segment the tracks don't have yet can't be clipped from them.
	recordObject(t, f.r.State, f.r.Store, recordedDID, "later.m4s", segs[:1], []time.Time{f.at(4)})
	rng, err = f.r.RecordedRange(ctx, recordedDID, clip(2, 5))
	require.NoError(t, err)
	require.Nil(t, rng)
}
