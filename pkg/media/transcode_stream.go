package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/muxl"
)

// transcodeJob is one fed source segment awaiting its transcoded twin. token is
// opaque caller context (the validated-segment info), returned verbatim to
// onComplete so the caller can archive/distribute the completed segment.
type transcodeJob struct {
	src   []byte
	token any
}

// streamTranscoder runs ONE long-lived audio transcode for a single stream.
//
// Source segments are fed (via [streamTranscoder.Feed]) in arrival order into a
// continuous decode→encode pipeline whose output is re-segmented at the
// source's own video keyframes (muxl's segmenter, with the passed-through video
// as the cut clock). Because the encoder runs continuously, the transcoded
// audio is gapless — encoder priming happens once at stream start, not per
// segment — and the re-segmentation is a lossless regroup at boundaries
// identical to the source's. Each completed dual-codec segment is delivered to
// onComplete in order, ~1 GoP behind the fed segment (the encoder needs the
// next segment's head to finish the current one).
//
// Lifecycle: created per stream, Feed in order, Close on stream end (flushes the
// tail). Not safe for concurrent Feed; feed from one goroutine (the stream's
// validate path delivers segments in order).
type streamTranscoder struct {
	mm        *MediaManager
	target    string // codec being ADDED: "opus" (source AAC) or "aac" (source Opus)
	sessionID uint64 // ingest-session epoch this transcoder was built for; a newer
	// session rebuilds it (registry-owned: set under transcodersMu before the
	// transcoder is published to the map, read only by needsReset under the same
	// lock, so it needs no separate synchronization).
	signer     trackSigner
	onComplete func(token any, completed []byte)

	ctx    context.Context
	cancel context.CancelFunc
	feedW  *io.PipeWriter
	jobs   chan transcodeJob
	done   chan struct{}

	feedMu sync.Mutex  // serializes Feed so segments enter in order
	reaper *time.Timer // idle reaper; reset on Feed (set by the registry)
	fedSeq int         // per-instance feed counter (debug dump ordering); under feedMu

	mu      sync.Mutex
	started bool
	closed  bool
	err     error
}

// streamTranscoderIdle is how long a per-stream transcoder lingers with no new
// segment before it's flushed and torn down (the stream is presumed ended).
const streamTranscoderIdle = 30 * time.Second

// ingestSessionKey carries the per-ingest-session epoch down the validate path.
// SegmentAndSignElem stamps a fresh epoch on every live session's context (a new
// RTMP/WHIP connection = a new session, with a restarted media timeline);
// feedStreamTranscoder reads it so a reconnect rebuilds the continuous transcoder
// instead of feeding the restarted timeline into the previous session's
// still-running encoder — a large backwards PTS discontinuity that makes the
// encoder stop emitting audio and wedges the stream.
type ingestSessionKey struct{}

func withIngestSession(ctx context.Context, epoch uint64) context.Context {
	return context.WithValue(ctx, ingestSessionKey{}, epoch)
}

// ingestSessionFromContext returns the ingest-session epoch stamped on ctx, or 0
// if none — e.g. a segment replicated from another node (which is already
// dual-codec, so it never builds a transcoder) or a direct unit-test feed.
func ingestSessionFromContext(ctx context.Context) uint64 {
	epoch, _ := ctx.Value(ingestSessionKey{}).(uint64)
	return epoch
}

// trackSigner signs the track a node adds to complete a segment: the segment's
// own signer when ingested here, else this node's station.
type trackSigner struct {
	creator string // the manifest's dc:creator
	cert    []byte
	keyPEM  []byte                       // signed with in-wasm when set,
	sign    func([]byte) ([]byte, error) // else through this host callback
}

// segmentSignerKey carries an ingest session's signer down the validate path,
// alongside its epoch.
type segmentSignerKey struct{}

func withSegmentSigner(ctx context.Context, ms MediaSigner) context.Context {
	return context.WithValue(ctx, segmentSignerKey{}, ms)
}

// completionSigner returns the segment's own signer for a local ingest, else
// this node's station.
func (mm *MediaManager) completionSigner(ctx context.Context, local bool) (trackSigner, error) {
	if ms, ok := ctx.Value(segmentSignerKey{}).(*MediaSignerLocal); ok && local {
		return ms.trackSigner()
	}
	cert, keyPEM, err := mm.transcodeSigner()
	if err != nil {
		return trackSigner{}, err
	}
	return trackSigner{creator: mm.cli.BroadcasterDID(), cert: cert, keyPEM: keyPEM}, nil
}

// feedStreamTranscoder routes one source segment into the stream's continuous
// transcoder, creating it on first use. The completed dual-codec segment is
// distributed asynchronously (≈1 GoP later) via distributeSegment.
func (mm *MediaManager) feedStreamTranscoder(ctx context.Context, vs *validatedSegment, src []byte, target string, signer trackSigner) error {
	did := vs.repoDID
	sessionID := ingestSessionFromContext(ctx)
	mm.transcodersMu.Lock()
	t := mm.transcoders[did]
	if t != nil && t.needsReset(target, sessionID) {
		// The live encoder is wrong for the incoming segment:
		//   - a newer ingest session took over — the streamer reconnected (a rapid
		//     stop/start), which restarts the media timeline. Feeding that into the
		//     previous session's continuous encoder is a large backwards PTS jump
		//     that makes it stop emitting audio and wedges the stream;
		//   - the source codec swapped (the needed target flipped, e.g. a streamer
		//     dropped RTMP/AAC and picked up WHIP/Opus), so the pipeline expects the
		//     previous codec; or
		//   - the pipeline failed.
		// Flush + tear it down (async, so we don't block ingest — its tail segments
		// still complete) and rebuild. One seam at the boundary, clean after.
		old := t
		delete(mm.transcoders, did)
		t = nil
		log.Log(ctx, "resetting stream transcoder",
			"streamer", did, "from_target", old.target, "to_target", target,
			"from_session", old.sessionID, "to_session", sessionID)
		go func() {
			if err := old.Close(); err != nil {
				log.Error(ctx, "stream transcoder reset close failed", "streamer", did, "error", err)
			}
		}()
	}
	if t == nil {
		// The transcoder outlives any single request; carry log values but not
		// cancellation, and cancel explicitly on reap.
		streamCtx := context.WithoutCancel(ctx)
		t = mm.newStreamTranscoder(streamCtx, target, signer, func(token any, completed []byte) {
			v := token.(*validatedSegment)
			// The record lists the audio the delivered bytes carry, the
			// completed codec included.
			if events, err := unwrapMuxlEvents(streamCtx, completed); err == nil && v.mediaData != nil {
				if cat, _ := catalogAndTracks(events); cat != nil {
					v.mediaData.Audio = audioMediaData(cat)
				}
			}
			if err := mm.distributeSegment(context.WithoutCancel(streamCtx), v, completed); err != nil {
				log.Error(streamCtx, "distribute completed segment failed", "streamer", v.repoDID, "error", err)
			}
		})
		t.sessionID = sessionID
		t.reaper = time.AfterFunc(streamTranscoderIdle, func() { mm.reapStreamTranscoder(did, t) })
		mm.transcoders[did] = t
		log.Log(ctx, "stream transcoder started", "streamer", did, "target", target, "session", sessionID)
	}
	mm.transcodersMu.Unlock()

	t.reaper.Reset(streamTranscoderIdle)
	return t.Feed(src, vs)
}

// needsReset reports whether an existing per-stream transcoder must be torn down
// and rebuilt rather than fed the incoming segment:
//   - a newer ingest session took over (sessionID advanced — the streamer
//     reconnected, restarting the media timeline; the continuous encoder is still
//     at the old timeline, and a backwards PTS jump would make it stop emitting
//     audio and wedge the stream),
//   - the source codec swapped (target flipped — e.g. RTMP/AAC → WHIP/Opus
//     mid-stream), or
//   - its pipeline has failed.
//
// A stale straggler from an OLDER session (sessionID < t.sessionID) does NOT
// reset — the newer session keeps its encoder. In practice this can't arise: a
// session's segments are all fed (synchronously, before its ingest returns)
// before the next session starts, so feeds never interleave across sessions.
// Guarding on strict advance rather than inequality just makes that explicit and
// avoids any reset thrash if they ever did.
func (t *streamTranscoder) needsReset(target string, sessionID uint64) bool {
	return t.target != target || sessionID > t.sessionID || t.failed()
}

// failed reports whether the transcoder's pipeline has errored out.
func (t *streamTranscoder) failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err != nil
}

// isClosed reports whether the transcoder has been torn down (flushed + stopped).
func (t *streamTranscoder) isClosed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}

// reapStreamTranscoder flushes and removes an idle stream's transcoder (the
// flush emits its final buffered segment). Safe to call once per timer fire.
func (mm *MediaManager) reapStreamTranscoder(did string, t *streamTranscoder) {
	mm.transcodersMu.Lock()
	if mm.transcoders[did] == t {
		delete(mm.transcoders, did)
	}
	mm.transcodersMu.Unlock()
	if err := t.Close(); err != nil {
		log.Error(t.ctx, "stream transcoder reap close failed", "streamer", did, "error", err)
	}
}

// newStreamTranscoder starts a per-stream continuous transcoder. target is the
// codec to add; signer signs the track it adds. onComplete is invoked,
// in order, with each completed dual-codec segment (and its feed token).
func (mm *MediaManager) newStreamTranscoder(parent context.Context, target string, signer trackSigner, onComplete func(token any, completed []byte)) *streamTranscoder {
	ctx, cancel := context.WithCancel(parent)
	feedR, feedW := io.Pipe()
	t := &streamTranscoder{
		mm: mm, target: target, signer: signer, onComplete: onComplete,
		ctx: ctx, cancel: cancel, feedW: feedW,
		jobs: make(chan transcodeJob, 16), done: make(chan struct{}),
	}
	go func() {
		defer close(t.done)
		err := t.run(feedR)
		t.mu.Lock()
		if t.err == nil {
			t.err = err
		}
		t.mu.Unlock()
		feedR.CloseWithError(err) // unblock the appsrc feeder if still writing
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Error(ctx, "stream transcoder exited", "target", target, "error", err)
		}
	}()
	return t
}

// Feed pushes a source segment (bare canonical .m4s) in arrival order. The
// matching completed segment is delivered to onComplete later (≈1 GoP behind).
func (t *streamTranscoder) Feed(src []byte, token any) error {
	t.feedMu.Lock()
	defer t.feedMu.Unlock()

	// Debug: capture each source segment fed to THIS transcoder instance, in
	// feed order, so a wedging input sequence can be replayed into a
	// streamTranscoder in a test. No-op unless --segment-debug-dir is set. The
	// per-instance sequence number is baked into the name (not just the dump's
	// async wall-clock stamp) so a burst of sub-second feeds still sorts in feed
	// order. Numbering is per-instance, so the run that actually wedges (before
	// a reset rebuilds a fresh transcoder) is a self-contained 0..N sequence.
	seq := t.fedSeq
	t.fedSeq++
	t.mm.cli.DumpDebugSegment(t.ctx, fmt.Sprintf("transcoder-feed-%s-%05d.m4s", t.target, seq), bytes.NewReader(src))

	t.mu.Lock()
	switch {
	case t.closed:
		t.mu.Unlock()
		return fmt.Errorf("stream transcoder closed")
	case t.err != nil:
		err := t.err
		t.mu.Unlock()
		return err
	}
	first := !t.started
	t.started = true
	t.mu.Unlock()

	// The pipeline re-encodes the demux's first audio stream, so hand it only
	// the main group's source track (a stem may precede it in track-id order)
	// and one video track, its cut clock: the first, the source, whose
	// keyframes the segments were cut at. The job keeps the whole source to
	// append the result to.
	wantOpus := t.target == "aac"
	input, err := filterSegmentToCodec(t.ctx, src, wantOpus, func(muxl.MuxlVideoConfig, VideoCodec) bool { return true })
	if err != nil {
		return fmt.Errorf("select transcoder source audio: %w", err)
	}

	// Synthesize and write the init (ftyp+moov) once, then the segment bytes —
	// the same init-then-blind-concat the RTMP push feeder uses.
	if first {
		var init bytes.Buffer
		if err := muxl.RunMuxlWrapInit(t.ctx, bytes.NewReader(input), &init); err != nil {
			return fmt.Errorf("synthesize transcoder init: %w", err)
		}
		if _, err := t.feedW.Write(init.Bytes()); err != nil {
			return err
		}
	}
	// Enqueue the job before feeding the bytes so the consumer has the source
	// ready by the time its (lagging) transcoded twin emerges.
	select {
	case t.jobs <- transcodeJob{src: src, token: token}:
	case <-t.ctx.Done():
		return t.ctx.Err()
	}
	if _, err := t.feedW.Write(input); err != nil {
		return err
	}
	return nil
}

// Close flushes the tail (EOS → final segment) and tears the pipeline down.
func (t *streamTranscoder) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	started := t.started
	t.mu.Unlock()

	if t.reaper != nil {
		t.reaper.Stop()
	}
	t.feedW.Close() // EOS to the appsrc → flush the final fragment(s)
	if started {
		select {
		case <-t.done:
		case <-time.After(15 * time.Second):
			t.cancel() // pipeline wedged on shutdown — force it down
			<-t.done
		}
	} else {
		t.cancel()
		<-t.done
	}
	t.mu.Lock()
	err := t.err
	t.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
		return err
	}
	return nil
}

// run builds the continuous pipeline, drives muxl's segmenter over its output,
// and finishes each emitted transcoded segment against its source.
func (t *streamTranscoder) run(feedR *io.PipeReader) error {
	ctx := t.ctx
	pipeline, err := buildAudioTranscodePipeline(t.target)
	if err != nil {
		return err
	}
	defer func() {
		if pipeline.SetState(gst.StateNull) == gst.StateChangeFailure {
			log.Error(ctx, "stream transcode: set null failed")
		}
	}()

	srcEle := pipeline.GetByName("src")
	if srcEle == nil {
		return fmt.Errorf("stream transcode: src element not found")
	}
	srcEle.(app.AppSrc).SetCallbacks(&app.AppSrcCallbacks{
		NeedData: ReaderNeedDataIncremental(ctx, feedR),
	})

	// appsink output → io.Pipe → muxl streaming segmenter.
	muxR, muxW := io.Pipe()
	sink := pipeline.GetByName("sink")
	if sink == nil {
		return fmt.Errorf("stream transcode: sink element not found")
	}
	sink.(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
		NewSample: WriterNewSample(ctx, muxW),
	})

	eventCh := make(chan *muxl.MuxlEvent, 16)
	segErr := make(chan error, 1)
	go func() {
		segErr <- muxl.RunMuxlSegmenterEvents(ctx, muxR, eventCh)
		close(eventCh)
	}()

	busErr := make(chan error, 1)
	go func() {
		err := HandleBusMessages(ctx, pipeline)
		muxW.CloseWithError(err) // EOF/err to the muxl reader so it flushes + ends
		busErr <- err
	}()

	if pipeline.SetState(gst.StatePlaying) == gst.StateChangeFailure {
		return fmt.Errorf("stream transcode: set playing: state change failed")
	}

	// Consume per-GoP transcoded segments, pairing each 1:1 (in order) with the
	// source segment that produced it.
	var catalog *muxl.MuxlCatalog
	for ev := range eventCh {
		switch ev.Type {
		case "init":
			if ev.Catalog != nil {
				catalog = ev.Catalog
			}
			continue
		case "segment", "signed-segment":
		default:
			continue
		}

		audioTID, ok := audioTrackID(catalog)
		if !ok {
			log.Error(ctx, "stream transcode: no audio track in transcoded catalog")
			continue
		}
		transAudio := ev.Tracks[strconv.FormatUint(uint64(audioTID), 10)]

		var job transcodeJob
		select {
		case job = <-t.jobs:
		case <-ctx.Done():
			return ctx.Err()
		}
		if len(transAudio) == 0 {
			log.Error(ctx, "stream transcode: emitted segment missing audio track", "track", audioTID)
			continue
		}

		// Pass the WHOLE transcoded segment (video + audio), not the audio alone:
		// finishTranscodedSegment re-canonicalizes it to relabel the audio track,
		// and canonicalize needs the video keyframe as its cut clock to emit one
		// segment per GoP. Audio by itself has no keyframes to anchor on.
		transSeg := concatTracksByID(ev.Tracks)
		completed, err := t.mm.finishTranscodedSegment(ctx, job.src, transSeg, audioTID, t.signer)
		if err != nil {
			log.Error(ctx, "stream transcode: finish segment failed", "error", err)
			continue
		}
		t.onComplete(job.token, completed)
	}

	// eventCh closed: prefer a real pipeline/segmenter error over a clean EOF.
	if e := <-busErr; e != nil && !errors.Is(e, context.Canceled) {
		return e
	}
	if e := <-segErr; e != nil && !errors.Is(e, io.EOF) && !errors.Is(e, io.ErrClosedPipe) {
		return e
	}
	return nil
}

// finishTranscodedSegment assembles one completed dual-codec segment: relabel
// the freshly-segmented transcoded audio (the audio track transTID within
// transSeg) to a free track id so it won't collide with the source tracks, sign
// it as a c2pa.transcoded derivative of the source segment's audio (node
// identity), and add it to the source segment's tracks. The relabel is a
// lossless re-container (no re-encode), so the continuous encoder's gaplessness
// is preserved.
//
// transSeg is the FULL emitted transcoded segment (video + transcoded audio),
// not the audio track alone. The relabel goes through muxl's canonicalize,
// which re-segments its input; with audio only there are no keyframes to anchor
// on, so it falls back to a ~1s cadence and splits each ~2s GoP's audio in two —
// and only the first survived extraction, silently halving the transcoded track
// (every output segment carried ~1s of audio against ~2s of video, audible as
// the audio cutting out for the back half of each segment). Carrying the
// passed-through video as the cut clock makes canonicalize emit one segment per
// GoP, exactly like the source track.
func (mm *MediaManager) finishTranscodedSegment(ctx context.Context, srcSeg, transSeg []byte, transTID uint32, signer trackSigner) ([]byte, error) {
	events, err := unwrapMuxlEvents(ctx, srcSeg)
	if err != nil {
		return nil, fmt.Errorf("unwrap source segment: %w", err)
	}
	cat, tracks := catalogAndTracks(events)
	if cat == nil || cat.Audio == nil {
		return nil, fmt.Errorf("source segment has no audio track")
	}
	// The transcoder re-encodes the main group's source track (Feed filters
	// its input to it; completion runs only when the main group lacks a codec,
	// see completionTarget); the completed track joins that group so the
	// main-group consumers find it beside the source track.
	main := mainAudioTracks(audioTracks(cat))
	if len(main) == 0 {
		return nil, fmt.Errorf("source segment has no audio track")
	}
	srcAudio := main[0]
	var maxTID uint32
	if cat.Video != nil {
		for _, v := range cat.Video.Renditions {
			maxTID = maxU32(maxTID, v.TrackID())
		}
	}
	for _, a := range cat.Audio.Renditions {
		maxTID = maxU32(maxTID, a.TrackID())
	}
	sourceAudio := tracks[strconv.FormatUint(uint64(srcAudio.TrackID()), 10)]
	if len(sourceAudio) == 0 {
		return nil, fmt.Errorf("source audio track %d missing", srcAudio.TrackID())
	}
	freeTID := maxTID + 1
	var meta []muxl.CanonicalizeOption
	if srcAudio.AlternateGroup != 0 {
		meta = append(meta, muxl.WithTrackMeta(map[uint32]muxl.TrackMeta{freeTID: {AlternateGroup: srcAudio.AlternateGroup, Label: srcAudio.Label}}))
	}

	// Relabel transTID → freeTID: wrap the full segment to fMP4, canonicalize
	// with the remap (the video keyframe anchors one segment per GoP), extract
	// the relabeled audio track. Pure re-container; no re-encode. Concatenate the
	// track across every emitted segment so nothing is dropped if canonicalize
	// ever splits the GoP (see catalogAndTracks / concatTrackAcrossSegments).
	var fmp4 bytes.Buffer
	if err := muxl.RunMuxlWrap(ctx, bytes.NewReader(transSeg), "fmp4", &fmp4); err != nil {
		return nil, fmt.Errorf("wrap transcoded segment: %w", err)
	}
	canon, err := muxl.RunMuxlCanonicalize(ctx, fmp4.Bytes(), map[uint32]uint32{transTID: freeTID}, meta...)
	if err != nil {
		return nil, fmt.Errorf("relabel transcoded audio: %w", err)
	}
	canonEvents, err := unwrapMuxlEvents(ctx, canon)
	if err != nil {
		return nil, fmt.Errorf("unwrap relabeled audio: %w", err)
	}
	output := concatTrackAcrossSegments(canonEvents, freeTID)
	if len(output) == 0 {
		return nil, fmt.Errorf("relabeled audio track %d missing", freeTID)
	}

	signed, err := muxl.RunMuxlSignTranscode(ctx, muxl.TranscodeInput{
		Output:   output,
		Source:   sourceAudio,
		CertPEM:  signer.cert,
		KeyPEM:   signer.keyPEM,
		Sign:     signer.sign,
		Manifest: transcodeManifest(signer.creator),
	})
	if err != nil {
		return nil, fmt.Errorf("sign transcoded track: %w", err)
	}

	// The added track takes its place in ascending track-ID order, before any
	// text tracks, as archives require.
	tracks[strconv.FormatUint(uint64(freeTID), 10)] = signed
	return concatTracksByID(tracks), nil
}

// audioTrackID returns the lowest audio track id in a catalog: the transcoded
// catalog's only audio track.
func audioTrackID(cat *muxl.MuxlCatalog) (uint32, bool) {
	tracks := audioTracks(cat)
	if len(tracks) == 0 {
		return 0, false
	}
	return tracks[0].TrackID(), true
}
