package transcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"

	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
)

// GStreamerEngine implements Engine using Streamplace's bundled software
// GStreamer codecs (svtav1enc for AV1, x264enc for H.264, plus libav/dav1d
// decoders). GPU acceleration is intentionally out of scope here.
type GStreamerEngine struct {
	Signer      *Signer
	Concurrency int // max parallel GoP workers in ModeVOD (defaults to 2)
}

func NewGStreamerEngine(signer *Signer, concurrency int) *GStreamerEngine {
	if concurrency <= 0 {
		concurrency = max(1, min(2, runtime.NumCPU()/2))
	}
	return &GStreamerEngine{Signer: signer, Concurrency: concurrency}
}

func (e *GStreamerEngine) Transcode(ctx context.Context, spec JobSpec, in <-chan Segment, out chan<- Segment) error {
	if e.Signer == nil {
		return errors.New("gstreamer transcode engine requires a signer")
	}
	videoTargets := make([]Target, 0, len(spec.Targets))
	for _, t := range spec.Targets {
		if t.MediaType == "" || t.MediaType == "video" {
			videoTargets = append(videoTargets, t)
		}
	}
	if len(videoTargets) == 0 {
		for range in {
		}
		return nil
	}

	if spec.Mode == ModeLive {
		return e.transcodeLive(ctx, spec, videoTargets, in, out)
	}
	return e.transcodeVOD(ctx, spec, videoTargets, in, out)
}

// transcodeLive keeps at most one latest GoP pending when encoding falls behind
// real time so live renditions stay near the live edge instead of accumulating lag.
func (e *GStreamerEngine) transcodeLive(ctx context.Context, spec JobSpec, targets []Target, in <-chan Segment, out chan<- Segment) error {
	latest := make(chan Segment, 1)
	go func() {
		defer close(latest)
		for seg := range in {
			// Replace any unconsumed stale GoP with the newest arrival.
			select {
			case <-latest:
			default:
			}
			select {
			case latest <- seg:
			case <-ctx.Done():
				return
			}
		}
	}()

	for seg := range latest {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		emitted, err := e.transcodeGoP(ctx, spec, targets, seg)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Warn(ctx, "gstreamer live transcode: skipping GoP", "seq", seg.Seq, "error", err)
			continue
		}
		for _, s := range emitted {
			select {
			case out <- s:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

// transcodeVOD transcodes every GoP losslessly across a bounded worker pool and
// emits results in strict input GoP order so concatenated track blobs stay monotonic.
func (e *GStreamerEngine) transcodeVOD(ctx context.Context, spec JobSpec, targets []Target, in <-chan Segment, out chan<- Segment) error {
	workers := e.Concurrency
	if workers < 1 {
		workers = 1
	}

	type indexedJob struct {
		idx int
		seg Segment
	}
	type indexedResult struct {
		idx      int
		segments []Segment
		err      error
	}

	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan indexedJob, workers)
	results := make(chan indexedResult, workers*2)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if jobCtx.Err() != nil {
					return
				}
				segs, err := e.transcodeGoP(jobCtx, spec, targets, j.seg)
				select {
				case results <- indexedResult{idx: j.idx, segments: segs, err: err}:
				case <-jobCtx.Done():
					return
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		idx := 0
		for seg := range in {
			select {
			case jobs <- indexedJob{idx: idx, seg: seg}:
				idx++
			case <-jobCtx.Done():
				return
			}
		}
	}()

	go func() {
		wg.Wait()
		close(results)
	}()

	pending := map[int][]Segment{}
	nextEmit := 0
	var firstErr error
	for res := range results {
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
				cancel()
			}
			continue
		}
		pending[res.idx] = res.segments
		for {
			segs, ok := pending[nextEmit]
			if !ok {
				break
			}
			delete(pending, nextEmit)
			nextEmit++
			for _, s := range segs {
				select {
				case out <- s:
				case <-jobCtx.Done():
					if firstErr != nil {
						return firstErr
					}
					return jobCtx.Err()
				}
			}
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func (e *GStreamerEngine) transcodeGoP(ctx context.Context, spec JobSpec, targets []Target, seg Segment) ([]Segment, error) {
	srcVideo, srcCodec, srcTS, _, _, err := sourceVideoInfo(ctx, seg.Data)
	if err != nil {
		return nil, err
	}
	fmp4, err := WrapFMP4(ctx, srcVideo)
	if err != nil {
		return nil, err
	}
	decChain, err := videoDecoderChain(srcCodec)
	if err != nil {
		return nil, err
	}

	// Single decode + tee fan-out across all requested targets for this GoP.
	encodedByTarget, err := runTranscodePipeline(ctx, fmp4, decChain, targets, spec.Mode, srcTS)
	if err != nil {
		return nil, err
	}

	out := make([]Segment, 0, len(targets))
	for _, t := range targets {
		mp4 := encodedByTarget[t.ID]
		if len(mp4) == 0 {
			return nil, fmt.Errorf("transcode target %q (track %d) produced 0 bytes", t.Name, t.ID)
		}
		signed, err := RetimeAndSign(ctx, srcVideo, srcTS, mp4, t.ID, spec.SourceDID, e.Signer)
		if err != nil {
			return nil, fmt.Errorf("retime/sign target %q: %w", t.Name, err)
		}
		out = append(out, Segment{
			TrackID: t.ID,
			Seq:     seg.Seq,
			Data:    signed,
		})
	}
	return out, nil
}

func videoDecoderChain(codec string) (string, error) {
	c := strings.ToLower(strings.TrimSpace(codec))
	switch {
	case strings.HasPrefix(c, "avc"), strings.Contains(c, "h264"):
		return "h264parse ! avdec_h264", nil
	case strings.HasPrefix(c, "av01"), strings.Contains(c, "av1"):
		return "av1parse ! avdec_libdav1d", nil
	case strings.HasPrefix(c, "hev1"), strings.HasPrefix(c, "hvc1"), strings.Contains(c, "h265"), strings.Contains(c, "hevc"):
		return "h265parse ! avdec_h265", nil
	case strings.HasPrefix(c, "vp09"), strings.Contains(c, "vp9"):
		return "vp9parse ! avdec_vp9", nil
	case strings.HasPrefix(c, "vp08"), strings.Contains(c, "vp8"):
		return "avdec_vp8", nil
	default:
		return "", fmt.Errorf("unsupported source video codec %q", codec)
	}
}

func videoEncoderChain(t Target, mode Mode, idx int) (string, error) {
	switch normalizeCodecFamily(t.Codec) {
	case "av1":
		preset := 8
		if mode == ModeLive {
			preset = 10
		}
		if t.Preset != nil {
			preset = *t.Preset
		}
		props := []string{fmt.Sprintf("preset=%d", preset)}
		if t.CRF != nil {
			props = append(props, fmt.Sprintf("crf=%d", *t.CRF))
		} else if t.Bitrate > 0 {
			// svtav1enc target-bitrate is in kbps.
			props = append(props, fmt.Sprintf("target-bitrate=%d", max(100, t.Bitrate/1000)))
		} else {
			props = append(props, "crf=28")
		}
		if t.Bitrate > 0 && t.CRF != nil {
			props = append(props, fmt.Sprintf("max-bitrate=%d", max(100, t.Bitrate/1000)))
		}
		return fmt.Sprintf("svtav1enc %s ! av1parse name=av1parse_%d disable-passthrough=true", strings.Join(props, " "), idx), nil
	case "h264":
		kbps := 2000
		if t.Bitrate > 0 {
			kbps = max(100, t.Bitrate/1000)
		}
		speed := "veryfast"
		tune := ""
		bframes := ""
		if mode == ModeLive {
			speed = "ultrafast"
			tune = " tune=zerolatency"
			bframes = " bframes=0"
		}
		return fmt.Sprintf("x264enc speed-preset=%s%s%s bitrate=%d ! h264parse config-interval=-1", speed, tune, bframes, kbps), nil
	default:
		return "", fmt.Errorf("unsupported target video codec %q", t.Codec)
	}
}

// runTranscodePipeline decodes fmp4 once and encodes all targets in parallel
// via a GStreamer tee, returning raw fragmented MP4 bytes per target track ID.
func runTranscodePipeline(ctx context.Context, fmp4 []byte, decChain string, targets []Target, mode Mode, timescale uint32) (map[uint32][]byte, error) {
	gstinit.InitGST()
	if timescale == 0 {
		timescale = 90000
	}

	var b strings.Builder
	fmt.Fprintf(&b, "appsrc name=src format=bytes is-live=false ! qtdemux ! queue ! %s ! videoconvert ! tee name=t", decChain)
	for i, t := range targets {
		encChain, err := videoEncoderChain(t, mode, i)
		if err != nil {
			return nil, err
		}
		w := evenDim(t.Width)
		h := evenDim(t.Height)
		fpsCap := ""
		rateElem := ""
		if t.FPSNum > 0 && t.FPSDen > 0 {
			rateElem = " ! videorate"
			fpsCap = fmt.Sprintf(",framerate=%d/%d", t.FPSNum, t.FPSDen)
		}
		fmt.Fprintf(&b, " t. ! queue%s ! videoscale ! video/x-raw,format=I420,width=%d,height=%d%s ! %s ! mp4mux fragment-duration=10000 movie-timescale=%d trak-timescale=%d ! appsink name=sink_%d sync=false async=false",
			rateElem, w, h, fpsCap, encChain, timescale, timescale, i)
	}

	launched, err := gst.ParseLaunch(b.String())
	if err != nil {
		return nil, fmt.Errorf("parse transcode pipeline: %w", err)
	}
	pipeline, ok := launched.(gst.Pipeline)
	if !ok {
		return nil, errors.New("transcode element is not a pipeline")
	}

	srcEle := pipeline.GetByName("src")
	if srcEle == nil {
		return nil, errors.New("missing appsrc element")
	}

	buffers := make(map[uint32]*bytes.Buffer, len(targets))
	for i, t := range targets {
		sinkEle := pipeline.GetByName(fmt.Sprintf("sink_%d", i))
		if sinkEle == nil {
			return nil, fmt.Errorf("missing appsink sink_%d", i)
		}
		buf := &bytes.Buffer{}
		buffers[t.ID] = buf
		sinkEle.(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
			NewSample: media.WriterNewSample(ctx, buf),
		})
		if av1p := pipeline.GetByName(fmt.Sprintf("av1parse_%d", i)); av1p != nil {
			media.AttachAV1CodecDataProbe(av1p)
		}
	}

	srcEle.(app.AppSrc).SetCallbacks(&app.AppSrcCallbacks{
		NeedData: media.ReaderNeedDataIncremental(ctx, bytes.NewReader(fmp4)),
	})

	busErr := make(chan error, 1)
	go func() { busErr <- media.HandleBusMessages(ctx, pipeline) }()

	if pipeline.SetState(gst.StatePlaying) == gst.StateChangeFailure {
		_ = pipeline.SetState(gst.StateNull)
		return nil, errors.New("failed to start transcode pipeline")
	}
	defer func() { _ = pipeline.SetState(gst.StateNull) }()

	if err := <-busErr; err != nil {
		return nil, fmt.Errorf("transcode pipeline error: %w", err)
	}
	_ = pipeline.SetState(gst.StateNull)

	out := make(map[uint32][]byte, len(targets))
	for tid, buf := range buffers {
		out[tid] = bytes.Clone(buf.Bytes())
	}
	return out, nil
}
