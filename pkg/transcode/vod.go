package transcode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
)

// VODTranscodeInput identifies one source video track to transcode into station
// derived ing.dasl.muxl.track renditions.
type VODTranscodeInput struct {
	SourceCID string
	SourceURI string
	SourceDID string
	// Targets overrides the runtime branding ladder when non-empty (tests / custom jobs).
	Targets []Target
}

// TranscodeVODTrack reads a canonical single-track source video blob from store,
// transcodes it through engine in ModeVOD, streams each resulting rendition
// directly into staged blob storage + metafile, publishes place.stream.media.origin,
// and commits each rendition's ing.dasl.muxl.track to this node's station server
// repo with derivedFrom -> SourceCID.
func TranscodeVODTrack(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, store blob.Store, engine Engine, in VODTranscodeInput) ([]vod.TrackBlob, error) {
	if store == nil {
		return nil, errors.New("vod transcode: playback store not configured")
	}
	if engine == nil {
		return nil, errors.New("vod transcode: engine not configured")
	}
	if in.SourceCID == "" {
		return nil, errors.New("vod transcode: sourceCID is required")
	}

	meta, err := vod.ReadMetafile(ctx, store, in.SourceCID)
	if err != nil {
		return nil, fmt.Errorf("read source metafile %s: %w", in.SourceCID, err)
	}
	var srcTrack *vod.MetafileTrack
	for _, tr := range meta.Tracks {
		if tr.Type == "video" && len(tr.Segments) > 0 {
			t := tr
			srcTrack = &t
			break
		}
	}
	if srcTrack == nil {
		return nil, nil // audio-only or empty track: nothing to video-transcode
	}

	targets := in.Targets
	if len(targets) == 0 {
		var broadcasterDID, legacy string
		if cli != nil {
			broadcasterDID = cli.BroadcasterDID()
			legacy = cli.TranscodeRenditions
		}
		ladder := ResolveLadderForEngine(state, broadcasterDID, legacy, engine)
		targets = TargetsForSource(ladder, int(srcTrack.Width), int(srcTrack.Height), srcTrack.Codec)
	}
	if len(targets) == 0 {
		log.Log(ctx, "vod transcode: no targets needed for source", "cid", in.SourceCID, "codec", srcTrack.Codec, "width", srcTrack.Width, "height", srcTrack.Height)
		return nil, nil
	}

	r, err := store.Open(ctx, vod.BlobsPrefix+in.SourceCID+".mp4")
	if err != nil {
		return nil, fmt.Errorf("open source blob %s: %w", in.SourceCID, err)
	}
	defer r.Close()

	creator := in.SourceDID
	if creator == "" {
		creator = meta.SourceDID
	}
	jobID := spid.TIDClock.Next().String()
	spec := JobSpec{
		JobID:          jobID,
		Mode:           ModeVOD,
		SourceDID:      creator,
		SourceTrackCID: in.SourceCID,
		SourceTrackURI: in.SourceURI,
		Targets:        targets,
	}

	jobCtx, cancelJob := context.WithCancel(ctx)
	defer cancelJob()

	inCh := make(chan Segment, 4)
	outCh := make(chan Segment, 8)
	feedErr := make(chan error, 1)
	go func() {
		defer close(inCh)
		for i, seg := range srcTrack.Segments {
			if jobCtx.Err() != nil {
				feedErr <- jobCtx.Err()
				return
			}
			buf := make([]byte, seg.Size)
			off := meta.FlatHeaderSize + seg.Offset
			if _, rerr := r.ReadAt(buf, off); rerr != nil && !errors.Is(rerr, io.EOF) {
				cancelJob()
				feedErr <- fmt.Errorf("read source segment %d: %w", i, rerr)
				return
			}
			select {
			case inCh <- Segment{TrackID: 1, Seq: uint64(i), Data: buf}:
			case <-jobCtx.Done():
				feedErr <- jobCtx.Err()
				return
			}
		}
		feedErr <- nil
	}()

	engErr := make(chan error, 1)
	go func() {
		defer close(outCh)
		err := engine.Transcode(jobCtx, spec, inCh, outCh)
		if err != nil {
			cancelJob()
		}
		engErr <- err
	}()

	// Stream each target's canonical segments directly into staged storage via io.Pipe
	// so long recordings stay O(1 GoP) in memory instead of buffering full outputs.
	type targetSink struct {
		pw     *io.PipeWriter
		done   chan struct{}
		tracks []vod.TrackBlob
		err    error
	}
	sinks := make(map[uint32]*targetSink, len(targets))
	var writeErr error
	for seg := range outCh {
		if writeErr != nil || len(seg.Data) == 0 {
			continue
		}
		sink := sinks[seg.TrackID]
		if sink == nil {
			pr, pw := io.Pipe()
			sink = &targetSink{pw: pw, done: make(chan struct{})}
			sinks[seg.TrackID] = sink
			tid := seg.TrackID
			staging := fmt.Sprintf("%stranscode-%s-t%d", vod.StagingPrefix, jobID, tid)
			go func() {
				defer close(sink.done)
				defer pr.Close()
				sink.tracks, sink.err = vod.StoreCanonicalTracks(jobCtx, store, staging, pr)
				if sink.err != nil {
					cancelJob()
				}
			}()
		}
		if _, werr := sink.pw.Write(seg.Data); werr != nil {
			writeErr = fmt.Errorf("stream transcoded track %d: %w", seg.TrackID, werr)
			cancelJob()
		}
	}

	eErr := <-engErr
	fErr := <-feedErr
	abortErr := primaryError(eErr, fErr, writeErr)
	for _, sink := range sinks {
		if abortErr != nil {
			_ = sink.pw.CloseWithError(abortErr)
		} else {
			_ = sink.pw.Close()
		}
	}
	tids := make([]uint32, 0, len(sinks))
	for tid, sink := range sinks {
		<-sink.done
		tids = append(tids, tid)
	}
	slices.Sort(tids)

	var sinkErr error
	for _, tid := range tids {
		if sinks[tid].err != nil {
			sinkErr = fmt.Errorf("store transcoded track %d: %w", tid, sinks[tid].err)
			break
		}
	}
	if err := primaryError(eErr, fErr, sinkErr, writeErr); err != nil {
		return nil, err
	}

	var produced []vod.TrackBlob
	for _, tid := range tids {
		for _, tb := range sinks[tid].tracks {
			produced = append(produced, tb)
			if cli != nil && cli.ServerHost != "" && atproto.ServerRepo != nil {
				if err := vod.PublishOrigin(ctx, cli, tb.CID, tb.Size, "video/mp4"); err != nil {
					return nil, fmt.Errorf("publish rendition origin %s: %w", tb.CID, err)
				}
				if state != nil {
					_ = state.IndexOwnMediaOrigin(ctx, tb.CID, tb.Size, "video/mp4")
				}
				rec := vod.BuildDerivedTrackRecord(tb, in.SourceCID, in.SourceURI, tb.Signer, "")
				if _, _, err := vod.PublishStationTrack(ctx, cli, state, "", rec); err != nil {
					return nil, fmt.Errorf("publish station rendition track %s: %w", tb.CID, err)
				}
			}
		}
	}
	log.Log(ctx, "vod transcode complete", "sourceCid", in.SourceCID, "renditions", len(produced))
	return produced, nil
}

// primaryError returns the first non-cancellation error, falling back to the
// first non-nil error if all failures are context cancellations.
func primaryError(errs ...error) error {
	var first error
	for _, err := range errs {
		if err == nil {
			continue
		}
		if first == nil {
			first = err
		}
		if !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return first
}
