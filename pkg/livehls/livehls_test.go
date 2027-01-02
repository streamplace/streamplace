package livehls

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/muxl"
)

func initEvent() *muxl.MuxlEvent {
	return &muxl.MuxlEvent{
		Type:       "init",
		Data:       []byte("INIT"), // 4 bytes — stands in for ftyp+moov
		TrackInits: map[string][]byte{"1": []byte("VINIT"), "2": []byte("AINIT")},
		Catalog: &muxl.MuxlCatalog{
			Video: &muxl.MuxlCatalogVideo{Renditions: map[string]muxl.MuxlVideoConfig{
				"v": {Codec: "avc1.640028", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 90000, TrackID: 1}, CodedWidth: 1280, CodedHeight: 720},
			}},
			Audio: &muxl.MuxlCatalogAudio{Renditions: map[string]muxl.MuxlAudioConfig{
				"a": {Codec: "mp4a.40.2", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 48000, TrackID: 2}, SampleRate: 48000, NumberOfChannels: 2},
			}},
		},
	}
}

func segEvent(v, a []byte) *muxl.MuxlEvent {
	return &muxl.MuxlEvent{
		Type:         "segment",
		Tracks:       map[string][]byte{"1": v, "2": a},
		Durations:    map[string]uint64{"1": 90000, "2": 48000}, // 1s each
		SampleCounts: map[string]uint32{"1": 30, "2": 50},
	}
}

func segURI(seq uint64) string { return fmt.Sprintf("seg%d.m4s", seq) }

func TestWriterStoresSegmentsInMemory(t *testing.T) {
	w := NewWriter()
	if err := w.Observe(initEvent()); err != nil {
		t.Fatal(err)
	}
	v1 := bytes.Repeat([]byte{0xAA}, 100)
	a1 := bytes.Repeat([]byte{0xBB}, 40)
	v2 := bytes.Repeat([]byte{0xCC}, 110)
	a2 := bytes.Repeat([]byte{0xDD}, 42)
	if err := w.Observe(segEvent(v1, a1)); err != nil {
		t.Fatal(err)
	}
	if err := w.Observe(segEvent(v2, a2)); err != nil {
		t.Fatal(err)
	}

	// Track 1 (video): two segments, media sequences 0 and 1.
	tr1 := w.Track("1")
	if tr1.Type != "video" || tr1.Width != 1280 || tr1.Height != 720 {
		t.Errorf("track1 config wrong: %+v", tr1)
	}
	if len(tr1.Segments) != 2 {
		t.Fatalf("track1 should have 2 segments, got %d", len(tr1.Segments))
	}
	if tr1.Segments[0].Seq != 0 || tr1.Segments[0].Size() != 100 ||
		tr1.Segments[0].DurationTicks != 90000 || tr1.Segments[0].SampleCount != 30 {
		t.Errorf("track1 seg0 wrong: %+v", tr1.Segments[0])
	}
	if tr1.Segments[1].Seq != 1 || tr1.Segments[1].Size() != 110 {
		t.Errorf("track1 seg1 wrong: %+v", tr1.Segments[1])
	}
	// Segment bytes are served verbatim from memory, addressed by media seq.
	if !bytes.Equal(w.SegmentData("1", 0), v1) || !bytes.Equal(w.SegmentData("1", 1), v2) {
		t.Errorf("track1 SegmentData did not return the verbatim segment bytes")
	}
	if string(w.InitSegment("1")) != "VINIT" {
		t.Errorf("track1 init = %q, want VINIT", w.InitSegment("1"))
	}

	// Track 2 (audio).
	tr2 := w.Track("2")
	if tr2.Type != "audio" || tr2.SampleRate != 48000 || tr2.Channels != 2 {
		t.Errorf("track2 config wrong: %+v", tr2)
	}
	if !bytes.Equal(w.SegmentData("2", 0), a1) || !bytes.Equal(w.SegmentData("2", 1), a2) {
		t.Errorf("track2 SegmentData did not return the verbatim segment bytes")
	}
}

func TestCutoverKeepsMediaSequence(t *testing.T) {
	old := NewWriter(WithRetention(time.Minute), WithMinFragment(time.Second))
	require.NoError(t, old.Observe(initEvent()))
	require.NoError(t, old.Observe(segEvent([]byte("public"), []byte("public"))))

	next := old.Cutover()
	if hasSegments, expired := next.Status(); hasSegments || expired {
		t.Fatal("a fresh window is empty but must not be discarded")
	}
	require.NoError(t, old.Observe(segEvent([]byte("late public"), []byte("late public"))))
	if got := old.SegmentData("1", 1); got != nil {
		t.Fatalf("an in-flight feed added to the sealed window: %q", got)
	}
	require.NoError(t, next.Observe(initEvent()))
	part := segEvent([]byte("pre"), []byte("pre"))
	part.Durations["1"] /= 2
	part.Durations["2"] /= 2
	require.NoError(t, next.Observe(part))
	pending := next.MediaPlaylist("1", "init.mp4", segURI)
	require.Contains(t, pending, "#EXT-X-MEDIA-SEQUENCE:1\n")
	require.NotContains(t, pending, "seg1.m4s", "the first fragment is not yet complete")
	require.NoError(t, next.Observe(segEvent([]byte("view"), []byte("view"))))
	pl := next.MediaPlaylist("1", "init.mp4", segURI)
	if !strings.Contains(pl, "#EXT-X-MEDIA-SEQUENCE:1\n") || !strings.Contains(pl, "\nseg1.m4s\n") {
		t.Fatalf("preview reuses the public playlist's sequence or URL:\n%s", pl)
	}
	if got := next.SegmentData("1", 1); string(got) != "preview" || next.SegmentData("1", 0) != nil {
		t.Fatalf("preview must serve only the new sequence, got %q", got)
	}
}

func TestMediaPlaylistLiveThenFinalize(t *testing.T) {
	w := NewWriter()
	_ = w.Observe(initEvent())
	_ = w.Observe(segEvent(bytes.Repeat([]byte{1}, 100), bytes.Repeat([]byte{2}, 40)))

	pl := w.MediaPlaylist("1", "init1.mp4", segURI)
	for _, want := range []string{
		`#EXT-X-MAP:URI="init1.mp4"`,
		"#EXT-X-MEDIA-SEQUENCE:0",
		"#EXTINF:1.000000,",
		"seg0.m4s",
	} {
		if !strings.Contains(pl, want) {
			t.Errorf("live playlist missing %q:\n%s", want, pl)
		}
	}
	if strings.Contains(pl, "#EXT-X-ENDLIST") {
		t.Error("a live playlist must not carry EXT-X-ENDLIST")
	}

	w.Finalize()
	pl = w.MediaPlaylist("1", "init1.mp4", segURI)
	if !strings.Contains(pl, "#EXT-X-ENDLIST") || !strings.Contains(pl, "#EXT-X-PLAYLIST-TYPE:VOD") {
		t.Errorf("finalized playlist must be a VOD playlist with ENDLIST:\n%s", pl)
	}
}

func TestSlidingWindowEvictsAndAdvancesMediaSequence(t *testing.T) {
	w := NewWriter(WithWindow(2))
	_ = w.Observe(initEvent())
	for i := 0; i < 4; i++ {
		_ = w.Observe(segEvent([]byte{byte(i)}, []byte{byte(i)}))
	}
	tr := w.Track("1")
	if len(tr.Segments) != 2 {
		t.Fatalf("window=2 should advertise 2 segments, got %d", len(tr.Segments))
	}
	// 4 emitted, 2 advertised → media sequences 2 and 3 are listed.
	if tr.Segments[0].Seq != 2 || tr.Segments[1].Seq != 3 {
		t.Errorf("expected advertised seqs [2,3], got [%d,%d]", tr.Segments[0].Seq, tr.Segments[1].Seq)
	}
	pl := w.MediaPlaylist("1", "i", segURI)
	if !strings.Contains(pl, "#EXT-X-MEDIA-SEQUENCE:2") || strings.Contains(pl, "seg1.m4s") {
		t.Errorf("expected the playlist to start at seq 2 and not list seq 1:\n%s", pl)
	}
	// A segment that has left the playlist is still served for a while (a
	// player a little behind asks for it), up to a playlist's worth of grace.
	if w.SegmentData("1", 0) == nil || w.SegmentData("1", 1) == nil {
		t.Errorf("segments just off the playlist must still be served")
	}
	if w.SegmentData("1", 3) == nil {
		t.Errorf("segment 3 should still be retained")
	}
	for i := 4; i < 8; i++ {
		_ = w.Observe(segEvent([]byte{byte(i)}, []byte{byte(i)}))
	}
	if w.SegmentData("1", 0) != nil || w.SegmentData("1", 3) != nil {
		t.Errorf("beyond the grace (2×window) segments are dropped")
	}
	if w.SegmentData("1", 4) == nil {
		t.Errorf("segment 4 is within the grace and still served")
	}
}

// Signed segments shorter than the minimum fragment are joined into one
// fragment, advertised only once it spans the minimum; the join is a byte
// append and the fragment carries the summed timing.
func TestMinFragmentJoinsTinySegments(t *testing.T) {
	frame := func(b byte) *muxl.MuxlEvent {
		ev := segEvent([]byte{b}, []byte{b})
		ev.Durations = map[string]uint64{"1": 3000, "2": 1600} // one frame at 30fps
		ev.SampleCounts = map[string]uint32{"1": 1, "2": 1}
		return ev
	}
	w := NewWriter(WithWindow(12), WithMinFragment(500*time.Millisecond))
	_ = w.Observe(initEvent())
	_ = w.Observe(segEvent([]byte("A"), []byte("a"))) // 1s: a fragment on its own
	for i := 0; i < 6; i++ {
		_ = w.Observe(frame(byte('0' + i))) // 0.2s so far: open, not advertised
	}
	if got := len(w.Track("1").Segments); got != 1 {
		t.Fatalf("an open fragment must not be advertised: want 1 listed, got %d", got)
	}
	if w.SegmentData("1", 1) != nil {
		t.Errorf("an open fragment must not be served")
	}
	_ = w.Observe(segEvent([]byte("B"), []byte("b"))) // joins: 1.2s, closes
	tr := w.Track("1")
	if len(tr.Segments) != 2 {
		t.Fatalf("want 2 fragments advertised, got %d", len(tr.Segments))
	}
	f := tr.Segments[1]
	if f.Seq != 1 || f.SampleCount != 36 || f.DurationTicks != 6*3000+90000 {
		t.Errorf("fragment timing wrong: seq=%d samples=%d ticks=%d", f.Seq, f.SampleCount, f.DurationTicks)
	}
	if got := string(w.SegmentData("1", 1)); got != "012345B" {
		t.Errorf("fragment bytes are the pieces in order, got %q", got)
	}
	pl := w.MediaPlaylist("1", "i", segURI)
	if !strings.Contains(pl, "#EXTINF:1.200000,\nseg1.m4s") || !strings.Contains(pl, "#EXT-X-TARGETDURATION:2") {
		t.Errorf("playlist should carry the joined fragment:\n%s", pl)
	}
	// A stream that ends mid-fragment publishes what it has.
	_ = w.Observe(frame('x'))
	w.Finalize()
	if n := len(w.Track("1").Segments); n != 3 {
		t.Errorf("finalize closes the open fragment: want 3, got %d", n)
	}
	if got := string(w.SegmentData("1", 2)); got != "x" {
		t.Errorf("closed tail fragment served, got %q", got)
	}
}

func TestRetentionEvictsStaleSegments(t *testing.T) {
	w := NewWriter(WithWindow(12), WithRetention(30*time.Second))
	clk := time.Unix(1000, 0)
	w.now = func() time.Time { return clk }

	if err := w.Observe(initEvent()); err != nil {
		t.Fatal(err)
	}
	_ = w.Observe(segEvent([]byte{1}, []byte{1})) // seq 0 @ t=1000
	clk = clk.Add(20 * time.Second)
	_ = w.Observe(segEvent([]byte{2}, []byte{2})) // seq 1 @ t=1020

	// t=1035, cutoff t=1005: seg0 (t=1000) ages out, seg1 (t=1020) survives.
	clk = time.Unix(1035, 0)
	if hasSegments, expired := w.Status(); !hasSegments || expired {
		t.Fatal("window with a fresh segment must not be expired")
	}
	tr := w.Track("1")
	if len(tr.Segments) != 1 || tr.Segments[0].Seq != 1 {
		t.Fatalf("want only seg1 retained, got %d segments", len(tr.Segments))
	}
	if w.SegmentData("1", 0) != nil {
		t.Error("aged-out seg0 must not be served")
	}

	// t=1060: both past retention (a stalled/ended stream) → window empties, so
	// a retrying player stops replaying the stale tail.
	clk = time.Unix(1060, 0)
	if hasSegments, expired := w.Status(); hasSegments || !expired {
		t.Error("all segments past retention → window must be empty and expired")
	}
	if pl := w.MediaPlaylist("1", "i", segURI); strings.Contains(pl, "seg1.m4s") {
		t.Errorf("aged-out segment must not appear in the playlist:\n%s", pl)
	}
}

func TestMasterPlaylist(t *testing.T) {
	w := NewWriter()
	_ = w.Observe(initEvent())
	_ = w.Observe(segEvent(bytes.Repeat([]byte{1}, 100), bytes.Repeat([]byte{2}, 40)))

	m := w.MasterPlaylist(func(tid string) string { return "track" + tid + ".m3u8" })
	for _, want := range []string{
		"#EXT-X-MEDIA:TYPE=AUDIO",
		`GROUP-ID="audio"`,
		"#EXT-X-STREAM-INF:",
		"RESOLUTION=1280x720",
		"track1.m3u8",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("master playlist missing %q:\n%s", want, m)
		}
	}
}

// A multi-track push (AV1 source plus an H.264 fallback) is two variants, each
// with its own codec, so a player that can't decode AV1 picks the H.264 one.
func TestMasterPlaylistAV1AndH264(t *testing.T) {
	w := NewWriter()
	ev := initEvent()
	ev.TrackInits = map[string][]byte{"1": []byte("AV1INIT"), "2": []byte("VINIT"), "3": []byte("AINIT")}
	ev.Catalog.Video.Renditions = map[string]muxl.MuxlVideoConfig{
		"av1":  {Codec: "av01.0.12M.08", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 90000, TrackID: 1}, CodedWidth: 3840, CodedHeight: 2160},
		"h264": {Codec: "avc1.640028", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 90000, TrackID: 2}, CodedWidth: 1920, CodedHeight: 1080},
	}
	ev.Catalog.Audio.Renditions = map[string]muxl.MuxlAudioConfig{
		"a": {Codec: "opus", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 48000, TrackID: 3}, SampleRate: 48000, NumberOfChannels: 2},
	}
	if err := w.Observe(ev); err != nil {
		t.Fatal(err)
	}
	seg := &muxl.MuxlEvent{
		Type:         "segment",
		Tracks:       map[string][]byte{"1": {1}, "2": {2}, "3": {3}},
		Durations:    map[string]uint64{"1": 90000, "2": 90000, "3": 48000},
		SampleCounts: map[string]uint32{"1": 120, "2": 60, "3": 50},
	}
	if err := w.Observe(seg); err != nil {
		t.Fatal(err)
	}
	m := w.MasterPlaylist(func(tid string) string { return "track" + tid + ".m3u8" })
	for _, want := range []string{
		`CODECS="av01.0.12M.08,opus",RESOLUTION=3840x2160` + "\ntrack1.m3u8",
		`CODECS="avc1.640028,opus",RESOLUTION=1920x1080` + "\ntrack2.m3u8",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("master playlist missing %q:\n%s", want, m)
		}
	}
}

func TestPrimaryAudioTrackID(t *testing.T) {
	w := NewWriter()
	_ = w.Observe(initEvent())
	_ = w.Observe(segEvent(bytes.Repeat([]byte{1}, 100), bytes.Repeat([]byte{2}, 40)))

	got := w.PrimaryAudioTrackID()
	if got != "2" {
		t.Errorf("PrimaryAudioTrackID() = %q, want %q", got, "2")
	}
}

// A run of tiny segments (an encoder keyframing every scene cut) must not
// evict whole seconds of media out of a count window: with a duration floor
// the window grows past the count until it again spans that much media.
func TestMinDurationKeepsWindowFromShrinking(t *testing.T) {
	short := func(frames uint64) *muxl.MuxlEvent {
		ev := segEvent([]byte("v"), []byte("a"))
		ev.Durations = map[string]uint64{"1": 3000 * frames, "2": 1600 * frames} // 1 frame at 30fps
		ev.SampleCounts = map[string]uint32{"1": uint32(frames), "2": uint32(frames)}
		return ev
	}
	w := NewWriter(WithWindow(4), WithMinDuration(3*time.Second))
	_ = w.Observe(initEvent())
	for i := 0; i < 4; i++ {
		_ = w.Observe(segEvent([]byte("v"), []byte("a"))) // 4s of 1s segments
	}
	for i := 0; i < 6; i++ {
		_ = w.Observe(short(1)) // six one-frame segments
	}
	tr := w.Track("1")
	// Count alone would keep the last 4 (four frames, 0.13s of media). The
	// floor keeps enough whole-second segments for 3s: 3 of them + 6 frames.
	if len(tr.Segments) != 9 {
		t.Fatalf("expected 9 segments retained (3 full + 6 frames), got %d", len(tr.Segments))
	}
	if tr.Segments[0].Seq != 1 {
		t.Errorf("expected the window to start at seq 1, got %d", tr.Segments[0].Seq)
	}
	total := 0.0
	for _, s := range tr.Segments {
		total += s.seconds(tr.Timescale)
	}
	if total < 3 {
		t.Errorf("window spans %.2fs, want at least 3s", total)
	}
	// Back to full-length segments: the count window applies again.
	for i := 0; i < 6; i++ {
		_ = w.Observe(segEvent([]byte("v"), []byte("a")))
	}
	if n := len(w.Track("1").Segments); n != 4 {
		t.Errorf("expected the count window (4) once whole segments return, got %d", n)
	}
	// Without a timescale the floor can't be measured and count applies.
	w2 := NewWriter(WithWindow(2), WithMinDuration(time.Hour))
	for i := 0; i < 5; i++ {
		_ = w2.Observe(short(1))
	}
	if n := len(w2.Track("1").Segments); n != 2 {
		t.Errorf("no timescale: expected count window 2, got %d", n)
	}
}

func TestVideoTracks(t *testing.T) {
	w := NewWriter()
	ev := initEvent()
	ev.TrackInits["100"] = []byte("RINIT")
	ev.Catalog.Video.Renditions["r"] = muxl.MuxlVideoConfig{Codec: "avc1.64001e", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 90000, TrackID: 100}, CodedWidth: 640, CodedHeight: 360}
	if err := w.Observe(ev); err != nil {
		t.Fatal(err)
	}
	seg := segEvent([]byte{1}, []byte{2})
	seg.Tracks["100"] = []byte{3}
	seg.Durations["100"] = 90000
	seg.SampleCounts["100"] = 30
	if err := w.Observe(seg); err != nil {
		t.Fatal(err)
	}
	got := w.VideoTracks()
	if len(got) != 2 {
		t.Fatalf("want 2 video tracks, got %+v", got)
	}
	if got[0].ID != "1" || got[0].Height != 720 || got[1].ID != "100" || got[1].Height != 360 || got[1].Codec != "avc1.64001e" {
		t.Fatalf("unexpected tracks %+v", got)
	}
}

func TestDVRMasterPlaylistOmitsUnarchivedRenditions(t *testing.T) {
	w := NewWriter(WithWindow(2))
	w.SetDVR(true, 10*time.Minute)

	if err := w.Observe(initEvent()); err != nil {
		t.Fatal(err)
	}
	renInit := &muxl.MuxlEvent{
		Type:       "init",
		TrackInits: map[string][]byte{"100": []byte("RINIT")},
		Catalog: &muxl.MuxlCatalog{
			Video: &muxl.MuxlCatalogVideo{
				Renditions: map[string]muxl.MuxlVideoConfig{
					"r": {Codec: "avc1.64001e", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 90000, TrackID: 100}, CodedWidth: 640, CodedHeight: 360},
				},
			},
		},
	}
	if err := w.ObserveUnarchived(renInit); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		segTime := time.UnixMilli(int64(1000 + i*1000))
		if err := w.ObserveAt(segEvent([]byte{1}, []byte{2}), segTime); err != nil {
			t.Fatal(err)
		}
		renSeg := &muxl.MuxlEvent{
			Type:         "segment",
			Tracks:       map[string][]byte{"100": {byte(10 + i)}},
			Durations:    map[string]uint64{"100": 90000},
			SampleCounts: map[string]uint32{"100": 30},
		}
		if err := w.ObserveUnarchivedAt(renSeg, segTime); err != nil {
			t.Fatal(err)
		}
	}

	master := w.MasterPlaylist(func(trackID string) string { return "/track/" + trackID })
	if !strings.Contains(master, "/track/1") {
		t.Fatalf("expected archived source video track in DVR master playlist:\n%s", master)
	}
	if strings.Contains(master, "/track/100") {
		t.Fatalf("expected unarchived transcoded rendition to be omitted from DVR master playlist:\n%s", master)
	}

	// Redacting [5000, 5000] (seq 4) purges the cached unarchived rendition fragment even on track-only redaction (excise=false).
	if w.SegmentData("100", 4) == nil {
		t.Fatal("expected unarchived rendition seq 4 in RAM before redaction")
	}
	w.RedactRange(5000, 5000, false)
	if got := w.SegmentData("100", 4); got != nil {
		t.Fatalf("expected unarchived rendition seq 4 to be purged on redaction, got %v", got)
	}
	tr100 := w.Track("100")
	if tr100 == nil || len(tr100.Segments) != 2 {
		t.Fatalf("expected 2 advertised unarchived rendition segments, got %+v", tr100)
	}
	if tr100.Segments[1].Seq != tr100.Segments[0].Seq+1 || !tr100.Segments[1].Discontinuity {
		t.Fatalf("expected consecutive advertised seqs across cut with discontinuity, got %+v", tr100.Segments)
	}
	lastSeq := tr100.Segments[len(tr100.Segments)-1].Seq
	if srcs := w.SegmentSources("100", lastSeq); srcs != nil {
		t.Fatalf("expected unarchived rendition SegmentSources to be nil, got %v", srcs)
	}
	if w.SegmentData("100", lastSeq) == nil {
		t.Fatalf("expected unredacted unarchived rendition seq %d to remain playable", lastSeq)
	}

	w.SetDVR(false, 0)
	liveMaster := w.MasterPlaylist(func(trackID string) string { return "/track/" + trackID })
	if !strings.Contains(liveMaster, "/track/100") {
		t.Fatalf("expected transcoded rendition to remain in non-DVR live master playlist:\n%s", liveMaster)
	}
}

func TestDVRStartFollowsTheFootageAndTheCap(t *testing.T) {
	now := time.UnixMilli(1_000_000_000_000)
	first := now
	w := NewWriter(WithWindow(2))
	w.now = func() time.Time { return now }
	require.NoError(t, w.Observe(initEvent()))
	require.NoError(t, w.ObserveAt(segEvent([]byte{1}, []byte{2}), now))
	require.True(t, w.DVRStart().IsZero(), "nothing to rewind to with DVR off")

	w.SetDVR(true, 0)
	require.True(t, first.Equal(w.DVRStart()))
	for range 25 {
		now = now.Add(time.Hour)
		require.NoError(t, w.ObserveAt(segEvent([]byte{1}, []byte{2}), now))
	}
	require.True(t, now.Add(-MaxDVRWindow).Equal(w.DVRStart()), "a stream without a limit rewinds 24 hours")

	w.SetDVR(true, 48*time.Hour)
	require.True(t, now.Add(-MaxDVRWindow).Equal(w.DVRStart()), "a longer limit is still 24 hours")
	w.SetDVR(true, 2*time.Hour)
	require.True(t, now.Add(-2*time.Hour).Equal(w.DVRStart()))
}

func makeTFDTChunk(tfdt uint64, payload byte) []byte {
	// Minimal moof(traf(tfdt v1)) + mdat box so firstTFDT parses baseMediaDecodeTime.
	tfdtBox := []byte{
		0, 0, 0, 20, 't', 'f', 'd', 't',
		1, 0, 0, 0,
		byte(tfdt >> 56), byte(tfdt >> 48), byte(tfdt >> 40), byte(tfdt >> 32),
		byte(tfdt >> 24), byte(tfdt >> 16), byte(tfdt >> 8), byte(tfdt),
	}
	trafBox := append([]byte{0, 0, 0, 28, 't', 'r', 'a', 'f'}, tfdtBox...)
	moofBox := append([]byte{0, 0, 0, 36, 'm', 'o', 'o', 'f'}, trafBox...)
	mdatBox := []byte{0, 0, 0, 9, 'm', 'd', 'a', 't', payload}
	return append(moofBox, mdatBox...)
}

func TestLiveDVRInitRevisionsTFDTDiscontinuityAndConsecutiveCutSeqs(t *testing.T) {
	w := NewWriter(WithWindow(6))
	w.SetDVR(true, 0)
	require.NoError(t, w.Observe(initEvent()))

	for i := 0; i < 3; i++ {
		ev := segEvent(makeTFDTChunk(uint64(i)*90000, byte(i+1)), []byte{byte(i + 1)})
		require.NoError(t, w.ObserveAt(ev, time.UnixMilli(int64(1000+i*1000))))
	}

	// Mid-stream SPS/PPS init update + backward tfdt reset on segment 3.
	init2 := initEvent()
	init2.TrackInits["1"] = []byte("VINIT_V2")
	require.NoError(t, w.Observe(init2))
	for i := 0; i < 2; i++ {
		ev := segEvent(makeTFDTChunk(uint64(i)*90000, byte(10+i)), []byte{byte(10 + i)})
		require.NoError(t, w.ObserveAt(ev, time.UnixMilli(int64(4000+i*1000))))
	}

	require.Equal(t, []byte("VINIT"), w.InitSegmentRev("1", 0))
	require.Equal(t, []byte("VINIT_V2"), w.InitSegmentRev("1", 1))

	plBefore := w.MediaPlaylist("1", "/live?seg=init&track=1", segURI)
	require.Contains(t, plBefore, `#EXT-X-MAP:URI="/live?seg=init-0&track=1"`)
	require.Contains(t, plBefore, "#EXT-X-DISCONTINUITY\n#EXT-X-MAP:URI=\"/live?seg=init-1&track=1\"")

	// Excising middle segment (t=2000ms) renumbers surviving segments consecutively with no sequence gap.
	touched := w.RedactRange(2000, 2000, true)
	require.Greater(t, touched, 0)

	tr := w.Track("1")
	require.Len(t, tr.Segments, 4)
	for i := 1; i < len(tr.Segments); i++ {
		require.Equal(t, tr.Segments[i-1].Seq+1, tr.Segments[i].Seq, "surviving sequence numbers must stay consecutive")
	}
	require.GreaterOrEqual(t, tr.Segments[0].Seq, uint64(5), "media sequence must advance monotonically on middle cut")
	plAfter := w.MediaPlaylist("1", "/live?seg=init&track=1", segURI)
	require.Contains(t, plAfter, fmt.Sprintf("#EXT-X-MEDIA-SEQUENCE:%d", tr.Segments[0].Seq))
	require.NotNil(t, w.SegmentData("1", tr.Segments[1].Seq))
}

func TestRedactRangeRejectsLateCanonicalAndRenditionFeeds(t *testing.T) {
	w := NewWriter(WithWindow(6), WithMinFragment(500*time.Millisecond))
	w.SetDVR(true, 0)
	require.NoError(t, w.Observe(initEvent()))
	renInit := &muxl.MuxlEvent{
		Type:       "init",
		TrackInits: map[string][]byte{"100": []byte("RINIT")},
		Catalog: &muxl.MuxlCatalog{
			Video: &muxl.MuxlCatalogVideo{
				Renditions: map[string]muxl.MuxlVideoConfig{
					"r": {Codec: "avc1.64001e", Container: muxl.MuxlContainer{Kind: "cmaf", Timescale: 90000, TrackID: 100}, CodedWidth: 640, CodedHeight: 360},
				},
			},
		},
	}
	require.NoError(t, w.ObserveUnarchived(renInit))

	t0 := time.UnixMilli(10000)
	t1 := time.UnixMilli(12000)
	t2 := time.UnixMilli(14000)
	t3 := time.UnixMilli(16000)

	require.NoError(t, w.ObserveAt(segEvent([]byte{1}, []byte{2}), t0))
	// Excising [12000, 12000] before queued canonical/rendition feeds arrive blocks both.
	w.RedactRange(12000, 12000, true)
	// Non-excise redaction on [14000, 14000] blocks unarchived rendition and keeps canonical RAM data nil.
	w.RedactRange(14000, 14000, false)

	// Late canonical + rendition feeds arrive for excised t1.
	require.NoError(t, w.ObserveAt(segEvent([]byte{9, 9}, []byte{8, 8}), t1))
	require.NoError(t, w.ObserveUnarchivedAt(&muxl.MuxlEvent{
		Type:         "segment",
		Tracks:       map[string][]byte{"100": {99}},
		Durations:    map[string]uint64{"100": 90000},
		SampleCounts: map[string]uint32{"100": 30},
	}, t1))

	// Late canonical + rendition feeds arrive for audio/video-redacted t2.
	require.NoError(t, w.ObserveAt(segEvent([]byte{7, 7}, []byte{6, 6}), t2))
	require.NoError(t, w.ObserveUnarchivedAt(&muxl.MuxlEvent{
		Type:         "segment",
		Tracks:       map[string][]byte{"100": {77}},
		Durations:    map[string]uint64{"100": 90000},
		SampleCounts: map[string]uint32{"100": 30},
	}, t2))

	// Unredacted t3 arrives normally.
	require.NoError(t, w.ObserveAt(segEvent([]byte{3}, []byte{4}), t3))
	require.NoError(t, w.ObserveUnarchivedAt(&muxl.MuxlEvent{
		Type:         "segment",
		Tracks:       map[string][]byte{"100": {33}},
		Durations:    map[string]uint64{"100": 90000},
		SampleCounts: map[string]uint32{"100": 30},
	}, t3))

	tr1 := w.Track("1")
	require.Len(t, tr1.Segments, 3, "excised t1 must not enter track 1")
	require.Equal(t, []int64{10000}, tr1.Segments[0].SourceStarts)
	require.Equal(t, []int64{14000}, tr1.Segments[1].SourceStarts)
	require.True(t, tr1.Segments[1].Discontinuity, "segment after dropped excised feed must carry discontinuity")
	require.Nil(t, w.SegmentData("1", tr1.Segments[1].Seq), "late canonical feed for non-excise redacted range must not cache unredacted bytes")
	require.Equal(t, uint32(1), tr1.Segments[1].Rev)
	require.Equal(t, []int64{14000}, w.SegmentSources("1", tr1.Segments[1].Seq))
	require.Equal(t, []byte{3}, w.SegmentData("1", tr1.Segments[2].Seq))

	tr100 := w.Track("100")
	require.Len(t, tr100.Segments, 1, "unarchived rendition must drop both excised t1 and track-redacted t2")
	require.Equal(t, []int64{16000}, tr100.Segments[0].SourceStarts)
	require.Equal(t, []byte{33}, w.SegmentData("100", tr100.Segments[0].Seq))

	// Cutover preserves recorded redactions so late feeds cannot reappear on a cutover window either.
	next := w.Cutover()
	require.NoError(t, next.Observe(initEvent()))
	require.NoError(t, next.ObserveAt(segEvent([]byte{9}, []byte{8}), t1))
	require.Empty(t, next.Track("1").Segments)
}

func TestRedactRangeWithInitsServesReplacementMapForRedactedSegments(t *testing.T) {
	w := NewWriter(WithWindow(6), WithMinFragment(500*time.Millisecond))
	w.SetDVR(true, 0)
	require.NoError(t, w.Observe(initEvent()))

	t0 := time.UnixMilli(10000)
	t1 := time.UnixMilli(12000)
	t2 := time.UnixMilli(14000)
	require.NoError(t, w.ObserveAt(segEvent([]byte{1}, []byte{2}), t0))
	require.NoError(t, w.ObserveAt(segEvent([]byte{3}, []byte{4}), t1))
	require.NoError(t, w.ObserveAt(segEvent([]byte{5}, []byte{6}), t2))

	replVideoInit := []byte("REDACTED-VIDEO-INIT")
	w.RedactRangeWithInits(12000, 12000, false, map[int64]map[string][]byte{
		12000: {
			"1": replVideoInit,
			"2": []byte("AINIT"), // unchanged audio track deduplicates onto init-0
		},
	})

	segURI := func(seq uint64) string { return fmt.Sprintf("/live?seg=%d.m4s", seq) }
	videoPL := w.MediaPlaylist("1", "/live?seg=init&track=1", segURI)
	require.Contains(t, videoPL, `#EXT-X-MAP:URI="/live?seg=init-0&track=1"`)
	require.Contains(t, videoPL, `#EXT-X-MAP:URI="/live?seg=init-1&track=1"`)
	require.Equal(t, []byte("VINIT"), w.InitSegmentRev("1", 0))
	require.Equal(t, replVideoInit, w.InitSegmentRev("1", 1))
	require.Equal(t, []byte("VINIT"), w.InitSegment("1"), "live curInit must stay on original encoder setup")

	// Unchanged audio track keeps single init without switching maps.
	audioPL := w.MediaPlaylist("2", "/live?seg=init&track=2", segURI)
	require.Contains(t, audioPL, `#EXT-X-MAP:URI="/live?seg=init&track=2"`)
	require.NotContains(t, audioPL, "init-1")
}
