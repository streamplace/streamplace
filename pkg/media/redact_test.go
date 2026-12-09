package media

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/muxl"
)

func mintSignedTestSegments(t *testing.T, count int) [][]byte {
	t.Helper()
	gstinit.InitGST()
	ctx := context.Background()

	// 2s total with 1s keyframes -> 2 GOPs when count == 2.
	pipelineDesc := "videotestsrc pattern=smpte num-buffers=60 ! video/x-raw,format=I420,width=320,height=240,framerate=30/1 ! x264enc key-int-max=30 bframes=0 tune=zerolatency speed-preset=ultrafast ! h264parse ! mp4mux name=mux fragment-duration=500 ! appsink name=sink sync=false " +
		"audiotestsrc wave=sine num-buffers=94 samplesperbuffer=1024 ! audio/x-raw,rate=48000,channels=2 ! audioconvert ! fdkaacenc ! aacparse ! mux."
	fmp4, err := runOneShotSinkPipeline(ctx, pipelineDesc)
	require.NoError(t, err)

	cert, keyPEM, err := EphemeralRedactionSigner()
	require.NoError(t, err)
	manifest := redactionManifest("did:plc:teststreamer", "source", map[string]any{
		"distributionPolicy": map[string]any{
			"clippingPolicy": constants.ClippingPolicyMods,
		},
	})

	segCh := make(chan []byte, 16)
	errCh := make(chan error, 1)
	go func() {
		errCh <- muxl.RunMuxlSignSegment(ctx, bytes.NewReader(fmp4), muxl.SignerInput{
			CertPEM:         cert,
			KeyPEM:          keyPEM,
			TrackManifest:   manifest,
			WrapperManifest: manifest,
			Alg:             "es256k",
		}, nil, segCh, nil)
		close(segCh)
	}()

	var segs [][]byte
	for seg := range segCh {
		segs = append(segs, append([]byte(nil), seg...))
	}
	require.NoError(t, <-errCh)
	require.GreaterOrEqual(t, len(segs), count)
	return segs
}

func TestRedactCanonicalSegmentAudioAndVideo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	segs := mintSignedTestSegments(t, 2)
	cert, keyPEM, err := EphemeralRedactionSigner()
	require.NoError(t, err)

	// 1. Audio redaction: video track bytes remain identical; audio track is replaced and verifies.
	origVideo, err := ExtractTrackChunk(ctx, segs[0], "1")
	require.NoError(t, err)
	origAudio, err := ExtractTrackChunk(ctx, segs[0], "2")
	require.NoError(t, err)
	require.NotEmpty(t, origVideo)
	require.NotEmpty(t, origAudio)

	audioRedacted, err := RedactCanonicalSegment(ctx, segs[0], constants.RedactModeAudio, "did:plc:teststreamer", cert, keyPEM)
	require.NoError(t, err)

	afterAudioVideo, err := ExtractTrackChunk(ctx, audioRedacted, "1")
	require.NoError(t, err)
	afterAudioAudio, err := ExtractTrackChunk(ctx, audioRedacted, "2")
	require.NoError(t, err)
	require.Equal(t, origVideo, afterAudioVideo, "audio redaction must preserve original signed video track verbatim")
	require.NotEqual(t, origAudio, afterAudioAudio, "audio redaction must replace original audio bytes")

	// Verify C2PA signatures on mixed [unredacted seg0 -> audio-redacted seg1] stream and decode via GStreamer.
	audioRedactedSeg1, err := RedactCanonicalSegment(ctx, segs[1], constants.RedactModeAudio, "did:plc:teststreamer", cert, keyPEM)
	require.NoError(t, err)
	combinedAudio := append(append([]byte(nil), segs[0]...), audioRedactedSeg1...)
	verifyOut, err := muxl.RunMuxlVerify(ctx, bytes.NewReader(combinedAudio))
	require.NoError(t, err)
	var verifyDoc struct {
		Segments []segmentValidation `json:"segments"`
	}
	require.NoError(t, json.Unmarshal([]byte(verifyOut), &verifyDoc))
	for _, s := range verifyDoc.Segments {
		require.NotEqual(t, "Invalid", s.ValidationState)
	}
	var flatAudio bytes.Buffer
	require.NoError(t, muxl.RunMuxlWrap(ctx, bytes.NewReader(combinedAudio), "flat", &flatAudio))
	md, err := ValidateMP4MediaData(ctx, flatAudio.Bytes())
	require.NoError(t, err)
	require.NotEmpty(t, md.Video)
	require.NotEmpty(t, md.Audio)

	// 2. Video redaction: audio track bytes remain identical; video track is replaced with black frames, preserves exact duration & timescale, and decodes across boundary.
	num, den := rationalFramerate(60, 90000, 180180)
	require.Equal(t, 30000, num)
	require.Equal(t, 1001, den)

	videoRedactedSeg1, err := RedactCanonicalSegment(ctx, segs[1], constants.RedactModeVideo, "did:plc:teststreamer", cert, keyPEM)
	require.NoError(t, err)
	require.Equal(t, constants.ClippingPolicyMods, ExtractSegmentClippingPolicy(ctx, videoRedactedSeg1), "redaction must preserve burned S2PA clippingPolicy")
	origEvents1, err := unwrapMuxlEvents(ctx, segs[1])
	require.NoError(t, err)
	redEvents1, err := unwrapMuxlEvents(ctx, videoRedactedSeg1)
	require.NoError(t, err)
	origCat1, _ := catalogAndTracks(origEvents1)
	redCat1, _ := catalogAndTracks(redEvents1)
	var origTS, redTS uint32
	for _, vc := range origCat1.Video.Renditions {
		origTS = vc.Timescale()
	}
	for _, vc := range redCat1.Video.Renditions {
		redTS = vc.Timescale()
	}
	require.Equal(t, origTS, redTS, "video redaction must preserve source video track timescale")
	var origDurTicks, redDurTicks uint64
	for _, ev := range origEvents1 {
		origDurTicks += ev.Durations["1"]
	}
	for _, ev := range redEvents1 {
		redDurTicks += ev.Durations["1"]
	}
	require.Equal(t, origDurTicks, redDurTicks, "video redaction must preserve exact video track tick duration")

	origAudio1, err := ExtractTrackChunk(ctx, segs[1], "2")
	require.NoError(t, err)
	afterVideoAudio1, err := ExtractTrackChunk(ctx, videoRedactedSeg1, "2")
	require.NoError(t, err)
	require.Equal(t, origAudio1, afterVideoAudio1, "video redaction must preserve original signed audio track verbatim")

	combinedVideo := append(append([]byte(nil), segs[0]...), videoRedactedSeg1...)
	var flatVideo bytes.Buffer
	require.NoError(t, muxl.RunMuxlWrap(ctx, bytes.NewReader(combinedVideo), "flat", &flatVideo))
	mdVideo, err := ValidateMP4MediaData(ctx, flatVideo.Bytes())
	require.NoError(t, err)
	require.NotEmpty(t, mdVideo.Video)
	require.NotEmpty(t, mdVideo.Audio)
}
