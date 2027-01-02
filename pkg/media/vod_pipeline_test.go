package media

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/test/remote"
)

// TestRunVODPipeline_h264Opus exercises the full VOD pipeline on the
// h264 + opus test fixture. The pipeline should:
//
//  1. Read the file via RandomAccessSrcBin
//  2. Parse via parsebin (yielding video/x-h264 + audio/x-opus pads)
//  3. Transcode opus -> AAC via fdkaacenc
//  4. Pass h264 through h264parse
//  5. Mux to fragmented MP4
//  6. Hand off through appsink to our writer
//
// We don't assert byte-level structure here; just that we got non-trivial
// fMP4 output that starts with the ftyp box.
//
// We skip withNoGSTLeaks for this test: parsebin loads ~160 typefind
// factories on first use that stay alive in gstreamer's global registry
// for the rest of the process. They register independently of the leak
// tracer's baseline, so the leak check inevitably reports them as leaks
// even after the pipeline is fully torn down. That's registry overhead,
// not a real leak.
func TestRunVODPipeline_h264Opus(t *testing.T) {
	gstinit.InitGST()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = log.WithLogValues(ctx, "test", "TestRunVODPipeline_h264Opus")

	fixture, err := os.ReadFile(getFixture("5sec.mp4"))
	require.NoError(t, err)

	out := &bytes.Buffer{}
	res, err := RunVODPipeline(ctx, bytes.NewReader(fixture), int64(len(fixture)), out)
	require.NoError(t, err)
	require.Len(t, res.Audio, 1)
	require.Equal(t, "mpeg", res.Audio[0].Codec)
	require.Equal(t, 4, res.Audio[0].MPEGVersion, "Opus was transcoded to AAC")
	require.Greater(t, out.Len(), 1024, "expected non-trivial fMP4 output")

	// ftyp box is at offset 4 in the standard MP4 layout: [size(4)] [type(4)].
	require.GreaterOrEqual(t, out.Len(), 8)
	require.Equal(t, "ftyp", string(out.Bytes()[4:8]), "expected output to start with ftyp box")
}

func TestRunVODPipeline_av1TwelveAAC(t *testing.T) {
	gstinit.InitGST()
	ctx := context.Background()
	src, err := os.ReadFile(getFixture("av1-12-aac.mp4"))
	require.NoError(t, err)

	var out bytes.Buffer
	res, err := RunVODPipeline(ctx, bytes.NewReader(src), int64(len(src)), &out)
	require.NoError(t, err)
	require.NotNil(t, res.Video)
	require.Equal(t, "x-av1", res.Video.Codec)
	require.Len(t, res.Audio, 12)

	// Read the muxed bytes independently; the IDs on published records must
	// resolve to the matching tracks, not just be twelve distinct integers.
	events, err := segmentMuxlEvents(ctx, out.Bytes())
	require.NoError(t, err)
	cat, data := catalogAndTracks(events)
	require.Len(t, data, 13)
	video := videoTracks(cat)
	require.Len(t, video, 1)
	require.Equal(t, video[0].TrackID(), res.Video.TrackID)
	audio := audioTracks(cat)
	require.Len(t, audio, 12)
	var formats [][2]int
	for i, a := range audio {
		probe := res.Audio[i]
		require.Equal(t, a.TrackID(), probe.TrackID)
		require.True(t, isAACCodec(a.Codec))
		require.Equal(t, "mpeg", probe.Codec)
		require.Equal(t, 4, probe.MPEGVersion)
		require.Equal(t, int(a.SampleRate), probe.Rate)
		formats = append(formats, [2]int{probe.Rate, probe.Channels})
	}
	var want [][2]int
	for _, rate := range []int{16000, 22050, 24000, 32000, 44100, 48000} {
		want = append(want, [2]int{rate, 1}, [2]int{rate, 2})
	}
	require.ElementsMatch(t, want, formats)
}

// TestRunVODPipeline_av1Opus: an AV1 upload passes its video through av1parse
// into the fMP4 and reports the codec it carries.
func TestRunVODPipeline_av1Opus(t *testing.T) {
	gstinit.InitGST()
	ctx := log.WithLogValues(context.Background(), "test", "TestRunVODPipeline_av1Opus")

	fixture, err := os.ReadFile(getFixture("av1-opus-frag.mp4"))
	require.NoError(t, err)

	out := &bytes.Buffer{}
	res, err := RunVODPipeline(ctx, bytes.NewReader(fixture), int64(len(fixture)), out)
	require.NoError(t, err)
	require.Equal(t, "x-av1", res.Video.Codec)
	require.Equal(t, 320, res.Video.Width)
	require.Equal(t, "ftyp", string(out.Bytes()[4:8]), "expected output to start with ftyp box")
	require.True(t, bytes.Contains(out.Bytes(), []byte("av01")), "the output's video sample entry is AV1")
}

// TestRunVODPipeline_h264AAC_RocketLeague exercises a real-world
// recording (Rocket League gameplay, 30 s, 1080p60, h264 + AAC, no
// B-frames). This is the kind of upload an actual user would push,
// as opposed to the short fixture used by the smoke test above —
// real-world parsebin behavior around stream collections is what we
// want to lock down here.
func TestRunVODPipeline_h264AAC_RocketLeague(t *testing.T) {
	gstinit.InitGST()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = log.WithLogValues(ctx, "test", "TestRunVODPipeline_h264AAC_RocketLeague")

	fixture, err := os.ReadFile(remote.RemoteFixture("eb34493396ec3606e3f6d5543c7f695b6ec4b8959c083ffbd04623ea16ed9598/RocketLeague_30s_1sGOP-1080p60_NoBframes.mp4"))
	require.NoError(t, err)

	out := &bytes.Buffer{}
	_, err = RunVODPipeline(ctx, bytes.NewReader(fixture), int64(len(fixture)), out)
	require.NoError(t, err)
	require.Greater(t, out.Len(), 1024, "expected non-trivial fMP4 output")
	require.GreaterOrEqual(t, out.Len(), 8)
	require.Equal(t, "ftyp", string(out.Bytes()[4:8]), "expected output to start with ftyp box")
}

// TestRunVODPipeline_h264AAC_TheFinals is a regression test for a
// parsebin/aacparse interaction that crashes the static gstreamer-full
// build with a stack overflow. The fixture is a 10s h264+AAC clip
// transcoded from a "THE FINALS" gameplay recording — both codecs are
// fully supported, but something about this particular AAC track
// causes parsebin's caps_notify_cb to re-run autoplug every time
// aacparse fixes its src caps. Each cycle plugs another aacparse in
// front of the previous one, recursing until SIGSEGV.
//
// Reproduces in static gstreamer-full builds (`make static-test`) and
// crashes the entire test binary when triggered. Dynamic dev builds
// against system gstreamer don't hit it. Expected post-fix behavior:
// pipeline runs to completion and emits a normal fMP4 stream.
func TestRunVODPipeline_h264AAC_TheFinals(t *testing.T) {
	gstinit.InitGST()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = log.WithLogValues(ctx, "test", "TestRunVODPipeline_h264AAC_TheFinals")

	fixture, err := os.ReadFile(remote.RemoteFixture("8d03302f5fcf2b5e13e2be48af5340dbd28b2d77ac1875a693c52adff45438c4/THE-FINALS-2026-05-16-7-44-18-PM.h264.tiny.10s.mp4"))
	require.NoError(t, err)

	out := &bytes.Buffer{}
	_, err = RunVODPipeline(ctx, bytes.NewReader(fixture), int64(len(fixture)), out)
	require.NoError(t, err)
	require.Greater(t, out.Len(), 1024, "expected non-trivial fMP4 output")
	require.GreaterOrEqual(t, out.Len(), 8)
	require.Equal(t, "ftyp", string(out.Bytes()[4:8]), "expected output to start with ftyp box")
}

// TestRunVODPipeline_h265TranscodeToAV1 verifies that an HEVC upload is
// accepted and transcoded to AV1 on ingest instead of failing with
// ErrUnsupportedCodec.
func TestRunVODPipeline_h265TranscodeToAV1(t *testing.T) {
	gstinit.InitGST()
	ctx := log.WithLogValues(context.Background(), "test", "TestRunVODPipeline_h265TranscodeToAV1")

	launched, err := gst.ParseLaunch(
		"videotestsrc num-buffers=30 ! video/x-raw,format=I420,width=320,height=180,framerate=30/1 ! x265enc speed-preset=ultrafast ! h265parse ! mp4mux ! appsink name=sink sync=false async=false",
	)
	require.NoError(t, err)
	pipe := launched.(gst.Pipeline)
	var srcBuf bytes.Buffer
	pipe.GetByName("sink").(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
		NewSample: WriterNewSample(ctx, &srcBuf),
	})
	busErr := make(chan error, 1)
	go func() { busErr <- HandleBusMessages(ctx, pipe) }()
	require.NotEqual(t, gst.StateChangeFailure, pipe.SetState(gst.StatePlaying))
	require.NoError(t, <-busErr)
	_ = pipe.SetState(gst.StateNull)
	require.Greater(t, srcBuf.Len(), 128)

	var out bytes.Buffer
	res, err := RunVODPipeline(ctx, bytes.NewReader(srcBuf.Bytes()), int64(srcBuf.Len()), &out)
	require.NoError(t, err)
	require.NotNil(t, res.Video)
	require.Equal(t, "x-av1", res.Video.Codec)
	require.Equal(t, 320, res.Video.Width)
	require.Equal(t, 180, res.Video.Height)
	require.True(t, bytes.Contains(out.Bytes(), []byte("av01")), "expected AV1 sample entry in fMP4 output")
}
