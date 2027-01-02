package transcode

import (
	"bytes"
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
// transcodes it through engine in ModeVOD, stores each resulting rendition blob +
// metafile, publishes place.stream.media.origin, and commits each rendition's
// ing.dasl.muxl.track to this node's station server repo with derivedFrom -> SourceCID.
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
		ladder := ResolveLadder(state, broadcasterDID, legacy)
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

	inCh := make(chan Segment, 4)
	outCh := make(chan Segment, 8)
	feedErr := make(chan error, 1)
	go func() {
		defer close(inCh)
		for i, seg := range srcTrack.Segments {
			buf := make([]byte, seg.Size)
			off := meta.FlatHeaderSize + seg.Offset
			if _, rerr := r.ReadAt(buf, off); rerr != nil && !errors.Is(rerr, io.EOF) {
				feedErr <- fmt.Errorf("read source segment %d: %w", i, rerr)
				return
			}
			select {
			case inCh <- Segment{TrackID: 1, Seq: uint64(i), Data: buf}:
			case <-ctx.Done():
				feedErr <- ctx.Err()
				return
			}
		}
		feedErr <- nil
	}()

	engErr := make(chan error, 1)
	go func() {
		defer close(outCh)
		engErr <- engine.Transcode(ctx, spec, inCh, outCh)
	}()

	// Collect per-target canonical bytes in emitted GoP order.
	perTarget := make(map[uint32]*bytes.Buffer, len(targets))
	for seg := range outCh {
		buf := perTarget[seg.TrackID]
		if buf == nil {
			buf = &bytes.Buffer{}
			perTarget[seg.TrackID] = buf
		}
		_, _ = buf.Write(seg.Data)
	}
	if err := <-feedErr; err != nil {
		return nil, err
	}
	if err := <-engErr; err != nil {
		return nil, err
	}

	tids := make([]uint32, 0, len(perTarget))
	for tid := range perTarget {
		tids = append(tids, tid)
	}
	slices.Sort(tids)

	var produced []vod.TrackBlob
	for _, tid := range tids {
		buf := perTarget[tid]
		if buf.Len() == 0 {
			continue
		}
		staging := fmt.Sprintf("%stranscode-%s-t%d", vod.StagingPrefix, jobID, tid)
		stored, err := vod.StoreCanonicalTracks(ctx, store, staging, bytes.NewReader(buf.Bytes()))
		if err != nil {
			return nil, fmt.Errorf("store transcoded track %d: %w", tid, err)
		}
		for _, tb := range stored {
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
