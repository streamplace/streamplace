package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"stream.place/streamplace/pkg/log"
)

var vodPipelineTracer = otel.Tracer("vod-pipeline")

// elementaryStreamCaps lists the caps names that come out of a
// demuxer as already-elementary (one codec per pad). We use this set
// in parsebin's autoplug-continue callback to tell parsebin "stop
// here, don't plug another parser" — wireVideoChain and
// wireAudioChain plug all the parsing/decoding we need downstream.
// Keep this in sync with the codecs handled there.
var elementaryStreamCaps = map[string]bool{
	"video/x-h264": true,
	"video/x-av1":  true,
	"video/x-h265": true,
	"video/x-vp9":  true,
	"audio/mpeg":   true, // AAC (only — MP3 has no decoder linked, will fail in audioChainSpec)
	"audio/x-opus": true,
}

// ErrUnsupportedCodec is returned by RunVODPipeline when the input
// contains a stream we can't process. Currently: video that isn't H.264,
// AV1, HEVC, or VP9, or audio that isn't AAC or Opus. Opus is transcoded to
// AAC via fdkaacenc, and HEVC/VP9 are transcoded to AV1 via svtav1enc.
var ErrUnsupportedCodec = errors.New("unsupported codec")

// ErrPipelineStalled is returned when the pipeline produces no output for
// vodStallTimeout. The motivating case: a demuxer that reaches PLAYING but
// never produces a usable pad (e.g. the parsebin/aacparse recursion, or a
// codec gstreamer can't handle), leaving RunVODPipeline blocked forever on
// the bus. The watchdog converts that silent hang into this error.
var ErrPipelineStalled = errors.New("vod pipeline stalled")

const (
	// vodStallTimeout bounds how long the pipeline may produce zero new
	// output before we treat it as hung, cancel the context, and return
	// ErrPipelineStalled. A healthy stream emits its first fragment within
	// well under a second of PLAYING and fragments steadily thereafter, so
	// 30s of total silence means something wedged upstream.
	vodStallTimeout = 30 * time.Second
	// vodProgressInterval is the heartbeat/stall-check cadence. Each tick
	// logs a progress line and checks for a stall.
	vodProgressInterval = 5 * time.Second
)

// progressWriter wraps the appsink output writer to track how much fMP4 has
// been emitted and when the last write happened. The watchdog reads these
// to log a heartbeat and to detect a stall. All fields are touched from the
// gstreamer streaming thread (Write) and the watchdog goroutine (the
// readers), so access is atomic.
type progressWriter struct {
	w        io.Writer
	bytes    atomic.Int64
	samples  atomic.Int64
	lastNano atomic.Int64 // UnixNano of the most recent non-empty write
	stalled  atomic.Bool
}

func newProgressWriter(w io.Writer) *progressWriter {
	p := &progressWriter{w: w}
	p.lastNano.Store(time.Now().UnixNano())
	return p
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	if n > 0 {
		p.bytes.Add(int64(n))
		p.samples.Add(1)
		p.lastNano.Store(time.Now().UnixNano())
	}
	return n, err
}

// resetTimer marks "now" as the last-progress point. Called when the
// pipeline reaches PLAYING so the stall clock measures from the moment
// output could legitimately start, not from pipeline construction.
func (p *progressWriter) resetTimer() { p.lastNano.Store(time.Now().UnixNano()) }

func (p *progressWriter) idle() time.Duration {
	return time.Since(time.Unix(0, p.lastNano.Load()))
}

// VODResult bundles probe-derived metadata that the caller needs for
// downstream record creation. Track IDs identify tracks in the output MP4.
type VODResult struct {
	// DurationMS is the duration of the source as reported by gstreamer
	// after EOS, in milliseconds. Zero if the duration query failed
	// (rare; bug or live source).
	DurationMS int64 `json:"durationMs"`
	// Video is the video track's probe metadata. nil if no video pad
	// was wired (only happens when the input is audio-only, which the
	// pipeline rejects today via "no video stream found").
	Video *VODVideoTrack `json:"video,omitempty"`
	// Audio contains every muxed audio track in ascending track ID order.
	Audio []VODAudioTrack `json:"audioTracks,omitempty"`
}

// VODVideoTrack is per-track probe metadata for a video stream.
// Codec is the gstreamer caps name without the leading "video/" (e.g.
// "x-h264"); width/height are pixels; framerate is the parsebin-
// reported frame rate in num/den form (often non-integer for variable-
// frame-rate content).
type VODVideoTrack struct {
	TrackID uint32 `json:"trackId"`
	Codec   string `json:"codec"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	FPSNum  int    `json:"fpsNum"`
	FPSDen  int    `json:"fpsDen"`
}

// VODAudioTrack is per-track probe metadata for an audio stream. Codec
// is the gstreamer caps name (e.g. "x-opus", "mpeg"). For audio/mpeg
// callers should also consult MPEGVersion to disambiguate AAC vs MP3.
type VODAudioTrack struct {
	TrackID     uint32 `json:"trackId"`
	Codec       string `json:"codec"`
	Rate        int    `json:"rate"`
	Channels    int    `json:"channels"`
	MPEGVersion int    `json:"mpegVersion"`
}

// RunVODPipeline runs the gstreamer side of VOD processing: read the
// source media from src (size bytes total), parse it via parsebin,
// re-mux it to fragmented MP4, and write that fMP4 to out. Audio is
// transcoded to AAC via fdkaacenc when not already AAC; video passes
// through for H.264/AV1 and is transcoded to AV1 for HEVC/VP9. Anything
// else returns ErrUnsupportedCodec.
//
// The function blocks until the input is fully consumed or an error
// occurs. out is written from a gstreamer streaming thread, so it must
// be safe for concurrent use with this goroutine (typically an io.Pipe
// or a buffered writer fed by a single reader).
//
// On success, the returned VODResult carries probe metadata gathered
// during the run (track codec/dimensions, total duration) for use by
// the caller's downstream record-creation logic.
func RunVODPipeline(ctx context.Context, src io.ReaderAt, size int64, out io.Writer) (VODResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ctx = log.WithLogValues(ctx, "func", "RunVODPipeline")

	ctx, span := vodPipelineTracer.Start(ctx, "vod.RunVODPipeline", trace.WithAttributes(
		attribute.Int64("source_size_bytes", size),
	))
	defer span.End()

	log.Debug(ctx, "creating pipeline", "source_size", size)

	var result VODResult

	// Tracks fMP4 bytes flowing out of the appsink so the watchdog below
	// can emit progress and notice a stall.
	prog := newProgressWriter(out)

	pipeline := gst.NewPipeline("vod-process").(gst.Pipeline)
	defer func() {
		if pipeline.BlockSetState(gst.StateNull, gst.ClockTimeNone) == gst.StateChangeFailure {
			log.Error(ctx, "failed to set pipeline to null")
		}
	}()

	srcBin, err := RandomAccessSrcBin(ctx, "vod-src", src, size)
	if err != nil {
		return result, fmt.Errorf("source bin: %w", err)
	}
	if !pipeline.Add(srcBin) {
		return result, fmt.Errorf("add src bin to pipeline failed")
	}

	parsebin := gst.ElementFactoryMakeWithProperties("parsebin", map[string]any{
		"name":               "vod-parsebin",
		"expose-all-streams": true,
	})
	if parsebin == nil {
		return result, fmt.Errorf("create parsebin: element factory returned nil")
	}
	if !pipeline.Add(parsebin) {
		return result, fmt.Errorf("add parsebin to pipeline failed")
	}
	if !srcBin.Link(parsebin) {
		return result, fmt.Errorf("link src bin -> parsebin failed")
	}

	// Tell parsebin's autoplug machinery to stop at the elementary-stream
	// pads coming out of the demuxer. We plug our own h264parse / aacparse
	// / mpegaudioparse / opusdec etc. in wireVideoChain and wireAudioChain
	// downstream, so parsebin doesn't need to add another parser on top.
	//
	// Returning FALSE here is also our workaround for a parsebin bug
	// where audio/mpeg (AAC) triggers an unbounded recursion: aacparse-0
	// fixes its src caps on the first frame, the resulting "caps" notify
	// re-enters parsebin's pad_added_cb, which plugs aacparse-1, whose
	// caps notify plugs aacparse-2, and so on until the cgo stack
	// overflows and the process crashes. Stopping autoplug before any
	// parser is added keeps that loop from ever starting.
	autoplugID := parsebin.Connect("autoplug-continue", func(_ gst.Element, _ gst.Pad, caps *gst.Caps) bool {
		if caps == nil {
			return true
		}
		s := caps.GetStructure(0)
		if s == nil {
			return true
		}
		return !elementaryStreamCaps[s.GetName()]
	})
	defer parsebin.HandlerDisconnect(autoplugID)

	mp4mux := gst.ElementFactoryMakeWithProperties("mp4mux", map[string]any{
		"name":              "vod-mp4mux",
		"fragment-mode":     int32(0),
		"fragment-duration": uint32(1),
	})
	if mp4mux == nil {
		return result, fmt.Errorf("create mp4mux: element factory returned nil")
	}
	if !pipeline.Add(mp4mux) {
		return result, fmt.Errorf("add mp4mux to pipeline failed")
	}

	appsink := gst.ElementFactoryMakeWithProperties("appsink", map[string]any{
		"name":  "vod-appsink",
		"sync":  false,
		"async": false,
	})
	if appsink == nil {
		return result, fmt.Errorf("create appsink: element factory returned nil")
	}
	if !pipeline.Add(appsink) {
		return result, fmt.Errorf("add appsink to pipeline failed")
	}
	if !mp4mux.Link(appsink) {
		return result, fmt.Errorf("link mp4mux -> appsink failed")
	}

	appsink.(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
		NewSample: WriterNewSample(ctx, prog),
	})

	// mp4mux assigns consecutive track IDs when its sink pads are requested.
	// Serialize requests across both kinds: audio need not follow video.
	var (
		mu          sync.Mutex
		padErr      error
		nextTrackID = uint32(1)
		videoCaps   string
		audioPads   []gst.Pad
	)

	handlerID := parsebin.ConnectPadAdded(func(_ gst.Element, pad gst.Pad) {
		mu.Lock()
		defer mu.Unlock()
		if padErr != nil {
			return
		}
		caps := padCaps(pad)
		if caps == nil {
			log.Warn(ctx, "parsebin pad missing caps; ignoring", "pad", pad.GetName())
			return
		}
		s := caps.GetStructure(0)
		if s == nil {
			log.Warn(ctx, "parsebin caps missing structure; ignoring", "pad", pad.GetName())
			return
		}
		capsName := s.GetName()
		padCtx := log.WithLogValues(ctx, "pad", pad.GetName(), "caps", capsName)
		log.Debug(padCtx, "parsebin pad-added")
		switch {
		case strings.HasPrefix(capsName, "video/"):
			if result.Video != nil {
				log.Warn(padCtx, "additional video pad; ignoring (only one video stream supported)")
				return
			}
			if err := wireVideoChain(padCtx, pipeline, mp4mux, pad, s); err != nil {
				padErr = err
				pipeline.PostMessage(gst.NewMessageError(pipeline, "video chain failed", err))
				return
			}
			videoCaps = capsName
			result.Video = extractVideoTrack(capsName, s)
			if _, passthrough := VideoCodecForCaps(capsName); !passthrough {
				result.Video.Codec = "x-av1"
			}
			result.Video.TrackID = nextTrackID
			nextTrackID++
			log.Debug(padCtx, "video probe",
				"codec", result.Video.Codec,
				"width", result.Video.Width,
				"height", result.Video.Height,
				"fps_num", result.Video.FPSNum,
				"fps_den", result.Video.FPSDen,
			)
		case strings.HasPrefix(capsName, "audio/"):
			sinkPad, err := wireAudioChain(padCtx, pipeline, mp4mux, pad, s, nextTrackID)
			if err != nil {
				padErr = err
				pipeline.PostMessage(gst.NewMessageError(pipeline, "audio chain failed", err))
				return
			}
			audioPads = append(audioPads, sinkPad)
			result.Audio = append(result.Audio, VODAudioTrack{TrackID: nextTrackID})
			nextTrackID++
		default:
			log.Warn(padCtx, "non-A/V parsebin pad; ignoring")
		}
	})
	// Disconnecting before pipeline tear-down breaks the closure->pipeline
	// reference cycle that would otherwise pin every element alive past
	// the function's return.
	defer parsebin.HandlerDisconnect(handlerID)

	busErr := make(chan error, 1)
	go func() { busErr <- HandleBusMessages(ctx, pipeline) }()

	if pipeline.SetState(gst.StatePlaying) == gst.StateChangeFailure {
		err := fmt.Errorf("set playing: state change failed")
		span.RecordError(err)
		return result, err
	}
	log.Debug(ctx, "pipeline transitioned to PLAYING")

	// Watchdog + heartbeat. The bus loop polls ctx.Err() every ~1s, so a
	// cancel here unblocks the <-busErr wait below; without it a demuxer
	// that reaches PLAYING but never emits output hangs this goroutine
	// indefinitely. The same ticker logs an info-level progress line so a
	// healthy run is visible and a stall ("output_bytes=0" repeating) is
	// obvious before the timeout even fires.
	prog.resetTimer()
	watchdogDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(vodProgressInterval)
		defer ticker.Stop()
		for {
			select {
			case <-watchdogDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				idle := prog.idle()
				bytes, samples := prog.bytes.Load(), prog.samples.Load()
				if idle >= vodStallTimeout {
					prog.stalled.Store(true)
					log.Error(ctx, "vod pipeline stalled; cancelling",
						"output_bytes", bytes, "samples", samples,
						"idle_seconds", idle.Seconds())
					cancel()
					return
				}
				log.Log(ctx, "vod pipeline progress",
					"output_bytes", bytes, "samples", samples,
					"idle_seconds", idle.Seconds())
			}
		}
	}()

	busErrVal := <-busErr
	close(watchdogDone)
	if busErrVal != nil {
		if prog.stalled.Load() {
			err := fmt.Errorf("%w: no output for %s (%d bytes in %d samples)",
				ErrPipelineStalled, vodStallTimeout, prog.bytes.Load(), prog.samples.Load())
			span.RecordError(err)
			span.SetStatus(codes.Error, "stalled")
			return result, err
		}
		mu.Lock()
		pe := padErr
		mu.Unlock()
		if pe != nil {
			span.RecordError(pe)
			span.SetStatus(codes.Error, "pad-wiring")
			return result, pe
		}
		span.RecordError(busErrVal)
		span.SetStatus(codes.Error, "bus")
		return result, fmt.Errorf("pipeline: %w", busErrVal)
	}
	log.Debug(ctx, "pipeline EOS reached cleanly")

	// Query the pipeline's duration before tearing it down. gstreamer
	// reports it in nanoseconds (FormatTime); we expose milliseconds
	// because that's what place.stream.video's duration field takes.
	if durNS, ok := pipeline.QueryDuration(gst.FormatTime); ok {
		result.DurationMS = durNS / int64(time.Millisecond)
		span.SetAttributes(attribute.Int64("duration_ms", result.DurationMS))
		log.Debug(ctx, "queried pipeline duration", "duration_ms", result.DurationMS)
	} else {
		log.Warn(ctx, "pipeline duration query failed; record will report 0 ms")
	}

	mu.Lock()
	defer mu.Unlock()
	span.SetAttributes(
		attribute.Bool("got_video", result.Video != nil),
		attribute.Int("audio_tracks", len(audioPads)),
		attribute.String("video_caps", videoCaps),
	)
	if padErr != nil {
		span.RecordError(padErr)
		span.SetStatus(codes.Error, "pad-wiring")
		return result, padErr
	}
	if result.Video == nil {
		err := fmt.Errorf("no video stream found in input")
		span.RecordError(err)
		span.SetStatus(codes.Error, "no_video")
		return result, err
	}
	// Inspect negotiated muxer caps at EOS, after any resampling or AAC encoding.
	for i, pad := range audioPads {
		caps := pad.GetCurrentCaps()
		if caps == nil || caps.GetStructure(0) == nil {
			return result, fmt.Errorf("no negotiated caps for audio track %d", result.Audio[i].TrackID)
		}
		s := caps.GetStructure(0)
		a := &result.Audio[i]
		a.Codec = strings.TrimPrefix(s.GetName(), "audio/")
		rate, _ := s.GetInt("rate")
		channels, _ := s.GetInt("channels")
		version, _ := s.GetInt("mpegversion")
		a.Rate, a.Channels, a.MPEGVersion = int(rate), int(channels), int(version)
	}
	return result, nil
}

// extractVideoTrack pulls codec/dimensions/framerate out of a parsebin
// video pad's caps Structure.
func extractVideoTrack(capsName string, s *gst.Structure) *VODVideoTrack {
	t := &VODVideoTrack{Codec: strings.TrimPrefix(capsName, "video/")}
	if w, ok := s.GetInt("width"); ok {
		t.Width = int(w)
	}
	if h, ok := s.GetInt("height"); ok {
		t.Height = int(h)
	}
	if num, den, ok := s.GetFraction("framerate"); ok {
		t.FPSNum, t.FPSDen = int(num), int(den)
	}
	return t
}

type elemSpec struct {
	name  string
	props map[string]any
}

func wireVideoChain(ctx context.Context, pipeline gst.Pipeline, mp4mux gst.Element, pad gst.Pad, caps *gst.Structure) error {
	codec := caps.GetName()
	var specs []elemSpec
	if vc, ok := VideoCodecForCaps(codec); ok {
		parser := elemSpec{name: vc.Parser, props: map[string]any{"disable-passthrough": true}}
		if vc.Name == VideoH264.Name {
			parser.props["config-interval"] = int32(0)
		}
		specs = []elemSpec{{name: "queue"}, parser}
	} else {
		// Transcode HEVC and VP9 uploads (e.g. mobile/Bluesky videos) to high-quality AV1 on ingest.
		var dec []elemSpec
		switch codec {
		case "video/x-h265":
			dec = []elemSpec{{name: "h265parse"}, {name: "avdec_h265"}}
		case "video/x-vp9":
			dec = []elemSpec{{name: "vp9parse"}, {name: "avdec_vp9"}}
		default:
			return fmt.Errorf("%w: video codec %q (supported: h264, av1, h265, vp9)", ErrUnsupportedCodec, codec)
		}
		specs = append([]elemSpec{{name: "queue"}}, dec...)
		specs = append(specs,
			elemSpec{name: "videoconvert"},
			elemSpec{name: "svtav1enc", props: map[string]any{"preset": uint32(8), "crf": int32(26)}},
			elemSpec{name: "av1parse", props: map[string]any{"disable-passthrough": true}},
		)
	}
	chain, err := buildChain(pipeline, "vod-video", specs)
	if err != nil {
		return err
	}
	if err := linkChain(chain); err != nil {
		return err
	}
	if _, passthrough := VideoCodecForCaps(codec); !passthrough {
		AttachAV1CodecDataProbe(chain[len(chain)-1])
	}
	sinkPad := mp4mux.RequestPadSimple("video_%u")
	if sinkPad == nil {
		return fmt.Errorf("mp4mux: no video request pad")
	}
	if ret := pad.Link(chain[0].GetStaticPad("sink")); ret != gst.PadLinkOK {
		return fmt.Errorf("link parsebin -> video chain: %v", ret)
	}
	if ret := chain[len(chain)-1].GetStaticPad("src").Link(sinkPad); ret != gst.PadLinkOK {
		return fmt.Errorf("link video chain -> mp4mux: %v", ret)
	}
	syncAll(chain)
	log.Debug(ctx, "wired video chain", "codec", codec, "elements", chainNames(chain))
	return nil
}

// wireAudioChain returns the muxer sink pad so the caller can inspect its output format.
func wireAudioChain(ctx context.Context, pipeline gst.Pipeline, mp4mux gst.Element, pad gst.Pad, caps *gst.Structure, trackID uint32) (gst.Pad, error) {
	codec := caps.GetName()
	specs, transcoded, err := audioChainSpec(codec, caps)
	if err != nil {
		return nil, err
	}
	chain, err := buildChain(pipeline, fmt.Sprintf("vod-audio-%d", trackID), specs)
	if err != nil {
		return nil, err
	}
	if err := linkChain(chain); err != nil {
		return nil, err
	}
	sinkPad := mp4mux.RequestPadSimple("audio_%u")
	if sinkPad == nil {
		return nil, fmt.Errorf("mp4mux: no audio request pad")
	}
	if ret := pad.Link(chain[0].GetStaticPad("sink")); ret != gst.PadLinkOK {
		return nil, fmt.Errorf("link parsebin -> audio chain: %v", ret)
	}
	if ret := chain[len(chain)-1].GetStaticPad("src").Link(sinkPad); ret != gst.PadLinkOK {
		return nil, fmt.Errorf("link audio chain -> mp4mux: %v", ret)
	}
	syncAll(chain)
	log.Debug(ctx, "wired audio chain", "codec", codec, "transcoded", transcoded, "elements", chainNames(chain))
	return sinkPad, nil
}

func chainNames(elems []gst.Element) []string {
	names := make([]string, len(elems))
	for i, e := range elems {
		names[i] = e.GetName()
	}
	return names
}

// transcodeToAAC is the suffix used after a decoder when re-encoding to
// AAC for ingest into mp4mux. resample + convert insulate the encoder
// from arbitrary sample rates and channel layouts.
var transcodeToAAC = []elemSpec{
	{name: "audioconvert"},
	{name: "audioresample"},
	{name: "fdkaacenc"},
	{name: "aacparse"},
}

// audioChainSpec returns the per-element chain needed to land the given
// codec on mp4mux's audio sink, plus a flag indicating whether the chain
// re-encodes (i.e., input != AAC). Only the codecs whose decoders/encoders
// are actually linked into the static build are supported here: AAC
// (aacparse passthrough) and Opus (opusdec → fdkaacenc). MP3, Vorbis,
// FLAC, etc. are rejected with ErrUnsupportedCodec — the decoders they'd
// need (mpg123audiodec / vorbisdec / flacdec) aren't in the plugin list
// in the Makefile.
func audioChainSpec(codec string, caps *gst.Structure) (specs []elemSpec, transcoded bool, err error) {
	out := []elemSpec{{name: "queue"}}
	switch codec {
	case "audio/mpeg":
		ver, _ := caps.GetInt("mpegversion")
		if ver != 2 && ver != 4 {
			return nil, false, fmt.Errorf("%w: audio/mpeg mpegversion=%d", ErrUnsupportedCodec, ver)
		}
		// AAC (mpegversion 2 = MPEG-2 AAC, 4 = MPEG-4 AAC); pass through.
		out = append(out, elemSpec{name: "aacparse"})
		return out, false, nil
	case "audio/x-opus":
		out = append(out, elemSpec{name: "opusdec"})
		out = append(out, transcodeToAAC...)
		return out, true, nil
	default:
		return nil, false, fmt.Errorf("%w: audio codec %q", ErrUnsupportedCodec, codec)
	}
}

func buildChain(pipeline gst.Pipeline, prefix string, specs []elemSpec) ([]gst.Element, error) {
	out := make([]gst.Element, len(specs))
	for i, spec := range specs {
		props := map[string]any{}
		for k, v := range spec.props {
			props[k] = v
		}
		props["name"] = fmt.Sprintf("%s-%s-%d", prefix, spec.name, i)
		e := gst.ElementFactoryMakeWithProperties(spec.name, props)
		if e == nil {
			return nil, fmt.Errorf("create %s: element factory returned nil", spec.name)
		}
		if !pipeline.Add(e) {
			return nil, fmt.Errorf("add %s to pipeline failed", spec.name)
		}
		out[i] = e
	}
	return out, nil
}

func linkChain(elems []gst.Element) error {
	for i := 0; i < len(elems)-1; i++ {
		if !elems[i].Link(elems[i+1]) {
			return fmt.Errorf("link %s -> %s failed", elems[i].GetName(), elems[i+1].GetName())
		}
	}
	return nil
}

func syncAll(elems []gst.Element) {
	for _, e := range elems {
		e.SyncStateWithParent()
	}
}

// padCaps resolves a pad's current caps with fallbacks for the case
// parsebin emits its source pads before the caps event has propagated:
//
//  1. GetCurrentCaps — fast path, works once a CAPS event has fixed
//     the pad. For many inputs this is set at pad-added time.
//  2. GetStream().GetCaps — parsebin attaches a GstStream to each
//     exposed pad with the codec caps from its internal parser,
//     even before the downstream caps query has fixated. Works
//     reliably for parsebin and decodebin3.
//  3. GetAllowedCaps — fallback intersection of the pad's template
//     and the (still-empty) peer caps. Rarely fixes a codec name
//     directly but catches typed pad templates as a last resort.
//
// Returns nil if all three fall short, in which case the caller
// should log+ignore the pad — there's no productive way to wire it.
func padCaps(pad gst.Pad) *gst.Caps {
	if c := pad.GetCurrentCaps(); c != nil {
		return c
	}
	if stream := pad.GetStream(); stream != nil {
		if c := stream.GetCaps(); c != nil {
			return c
		}
	}
	if c := pad.GetAllowedCaps(); c != nil {
		return c
	}
	return nil
}
