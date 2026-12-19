package vod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

// ErrRedactAllSegments refuses a "both" redaction that would excise 100% of a VOD's segments.
var ErrRedactAllSegments = errors.New("cannot excise every segment of the video; delete the video instead")

// RedactLiveSegments permanently redacts ("both", "audio", or "video") all live/DVR segments
// of streamerDID whose time span overlaps [from, to], across both RAM buffers and completed
// live-rec/ recording objects in store.
func RedactLiveSegments(ctx context.Context, state *statedb.StatefulDB, store blob.Store, mm *media.MediaManager, streamerDID string, from, to time.Time, mode string) (int, error) {
	if state != nil {
		unlock, err := state.GetNamedLock("media-redact:" + streamerDID)
		if err != nil {
			return 0, fmt.Errorf("acquire redaction lock: %w", err)
		}
		defer unlock()
	}
	count, _, err := RedactLiveSegmentsUnlocked(ctx, state, store, mm, streamerDID, from, to, mode)
	return count, err
}

// RedactLiveSegmentsUnlocked performs RedactLiveSegments when the caller already holds
// the per-streamer "media-redact:<did>" lock, also returning any affected livestream URIs.
func RedactLiveSegmentsUnlocked(ctx context.Context, state *statedb.StatefulDB, store blob.Store, mm *media.MediaManager, streamerDID string, from, to time.Time, mode string) (int, []string, error) {
	if !isValidRedactMode(mode) {
		return 0, nil, fmt.Errorf("invalid redaction mode %q", mode)
	}
	fromMs, toMs := from.UnixMilli(), to.UnixMilli()
	if toMs <= fromMs {
		return 0, nil, fmt.Errorf("end must be after start")
	}

	var cert, keyPEM []byte
	if mode != constants.RedactModeBoth {
		var err error
		if mm != nil {
			cert, keyPEM, err = mm.RedactionSigner()
		} else {
			cert, keyPEM, err = media.EphemeralRedactionSigner()
		}
		if err != nil {
			return 0, nil, fmt.Errorf("prepare redaction signer: %w", err)
		}
	}

	redactedStarts := map[int64]bool{}
	seenLivestreams := map[string]bool{}
	var livestreamURIs []string
	var redactErr error

	// RedactLiveWindow uses an inclusive [fromMs, toMs] end while redaction matches [fromMs, toMs).
	windowFromMs, windowToMs := fromMs, toMs-1
	replInits := map[int64]map[string][]byte{}

	var buffered []media.BufferedSegment
	if mm != nil {
		buffered = mm.BufferedSegments(streamerDID)
	}
	var objs []statedb.S3Segment
	if state != nil && store != nil {
		var err error
		objs, err = state.ListCompletedS3SegmentsForRepo(ctx, streamerDID)
		if err != nil {
			return 0, nil, fmt.Errorf("list live recordings: %w", err)
		}
	}

	// Build a global next-start index across RAM and all completed objects so boundary
	// segments at the end of an object resolve accurately against the next object.
	allStarts := make([]int64, 0, len(buffered))
	for _, seg := range buffered {
		allStarts = append(allStarts, seg.Start.UnixMilli())
	}
	for _, obj := range objs {
		for _, seg := range obj.Segments {
			allStarts = append(allStarts, seg.StartMs)
		}
	}
	sort.Slice(allStarts, func(i, j int) bool { return allStarts[i] < allStarts[j] })
	nextStart := map[int64]int64{}
	for i := 0; i+1 < len(allStarts); i++ {
		if allStarts[i+1] > allStarts[i] && allStarts[i+1]-allStarts[i] <= 15_000 {
			nextStart[allStarts[i]] = allStarts[i+1]
		}
	}

	segmentOverlaps := func(segStart int64, readRaw func() ([]byte, error)) bool {
		if segStart >= toMs {
			return false
		}
		if segStart >= fromMs {
			return true
		}
		if ns, ok := nextStart[segStart]; ok {
			return ns > fromMs
		}
		if fromMs-segStart > 15_000 {
			return false
		}
		if readRaw != nil {
			if raw, rerr := readRaw(); rerr == nil && len(raw) > 0 {
				if durMs, derr := media.SegmentDurationMs(ctx, raw); derr == nil && durMs > 0 {
					return segStart+durMs > fromMs
				}
			}
		}
		return segStart+2500 > fromMs
	}

	// 1. Redact in-memory buffered segments + active livehls window.
	if mm != nil {
		matchStarts := map[int64]bool{}
		var minMatchMs, maxMatchMs int64
		for _, seg := range buffered {
			segStart := seg.Start.UnixMilli()
			segData := seg.Data
			if segmentOverlaps(segStart, func() ([]byte, error) { return segData, nil }) {
				matchStarts[segStart] = true
				if len(matchStarts) == 1 || segStart < minMatchMs {
					minMatchMs = segStart
				}
				if segStart > maxMatchMs {
					maxMatchMs = segStart
				}
			}
		}
		if len(matchStarts) > 0 {
			redactedCache := map[int64][]byte{}
			if mode != constants.RedactModeBoth {
				for _, seg := range buffered {
					ms := seg.Start.UnixMilli()
					if !matchStarts[ms] {
						continue
					}
					repl, rerr := media.RedactCanonicalSegment(ctx, seg.Data, mode, streamerDID, cert, keyPEM)
					if rerr != nil {
						return 0, nil, rerr
					}
					redactedCache[ms] = repl
					if inits, ierr := media.ExtractTrackInits(ctx, repl); ierr == nil && len(inits) > 0 {
						replInits[ms] = inits
					}
				}
			}
			mm.MutateBufferedSegments(streamerDID, minMatchMs, maxMatchMs, func(startMs int64, data []byte) ([]byte, bool) {
				if !matchStarts[startMs] {
					return data, true
				}
				redactedStarts[startMs] = true
				if mode == constants.RedactModeBoth {
					return nil, false
				}
				return redactedCache[startMs], true
			})
			windowFromMs = min(windowFromMs, minMatchMs)
			windowToMs = max(windowToMs, maxMatchMs)
			mm.RedactLiveWindowWithInits(streamerDID, windowFromMs, windowToMs, mode == constants.RedactModeBoth, replInits)
		}
	}

	// 2. Redact completed live-rec/ objects in playbackStore + statedb.
	if state != nil && store != nil {
		for _, obj := range objs {
			if len(obj.Segments) == 0 {
				continue
			}

			var r blob.Reader
			openObj := func() (blob.Reader, error) {
				if r != nil {
					return r, nil
				}
				var oerr error
				r, oerr = store.Open(ctx, obj.Key)
				return r, oerr
			}

			objMatches := false
			matchIdx := make([]bool, len(obj.Segments))
			var scanOff int64
			for i, seg := range obj.Segments {
				segOff := scanOff
				scanOff += seg.Size
				segSize := seg.Size
				if segmentOverlaps(seg.StartMs, func() ([]byte, error) {
					rd, oerr := openObj()
					if oerr != nil {
						return nil, oerr
					}
					buf := make([]byte, segSize)
					if _, rerr := rd.ReadAt(buf, segOff); rerr != nil && !errors.Is(rerr, io.EOF) {
						return nil, rerr
					}
					return buf, nil
				}) {
					matchIdx[i] = true
					objMatches = true
				}
			}
			if !objMatches {
				if r != nil {
					_ = r.Close()
				}
				continue
			}
			if obj.LivestreamURI != "" && !seenLivestreams[obj.LivestreamURI] {
				seenLivestreams[obj.LivestreamURI] = true
				livestreamURIs = append(livestreamURIs, obj.LivestreamURI)
			}

			var err error
			r, err = openObj()
			if err != nil {
				if errors.Is(err, blob.ErrNotFound) {
					continue
				}
				return 0, nil, fmt.Errorf("open recording %s: %w", obj.Key, err)
			}

			var newSegs []s3.RecordedSegment
			newKey := fmt.Sprintf("live-rec/%s/%s-redacted-%s.m4s", streamerDID, time.Now().UTC().Format("2006-01-02T15-04-05"), uuid.NewString()[:8])
			w, err := store.NewWriter(ctx, newKey, "video/iso.segment")
			if err != nil {
				_ = r.Close()
				return 0, nil, fmt.Errorf("open redacted writer: %w", err)
			}

			var curOff int64
			var newSize int64
			for i, seg := range obj.Segments {
				segOff := curOff
				curOff += seg.Size
				if !matchIdx[i] {
					n, cerr := io.Copy(w, io.NewSectionReader(r, segOff, seg.Size))
					if cerr != nil {
						redactErr = cerr
						break
					}
					newSize += n
					newSegs = append(newSegs, seg)
					continue
				}
				redactedStarts[seg.StartMs] = true
				windowFromMs = min(windowFromMs, seg.StartMs)
				windowToMs = max(windowToMs, seg.StartMs)
				if mode == constants.RedactModeBoth {
					continue
				}
				rawBuf := make([]byte, seg.Size)
				if _, rerr := r.ReadAt(rawBuf, segOff); rerr != nil && !errors.Is(rerr, io.EOF) {
					redactErr = rerr
					break
				}
				repl, rerr := media.RedactCanonicalSegment(ctx, rawBuf, mode, streamerDID, cert, keyPEM)
				if rerr != nil {
					redactErr = rerr
					break
				}
				if inits, ierr := media.ExtractTrackInits(ctx, repl); ierr == nil && len(inits) > 0 {
					replInits[seg.StartMs] = inits
				}
				if _, werr := w.Write(repl); werr != nil {
					redactErr = werr
					break
				}
				newSize += int64(len(repl))
				newSegs = append(newSegs, s3.RecordedSegment{
					StartMs: seg.StartMs,
					Size:    int64(len(repl)),
				})
			}
			_ = r.Close()
			if redactErr != nil {
				_ = w.Abort()
				return 0, nil, redactErr
			}

			if len(newSegs) == 0 {
				_ = w.Abort()
				if err := state.DeleteS3SegmentIfKey(ctx, obj.ID, obj.Key); err != nil {
					return 0, nil, fmt.Errorf("delete recording index %s: %w", obj.ID, err)
				}
				if err := store.Delete(ctx, obj.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
					return 0, nil, fmt.Errorf("delete redacted recording %s: %w", obj.Key, err)
				}
				continue
			}

			if err := w.Complete(); err != nil {
				_ = w.Abort()
				return 0, nil, fmt.Errorf("complete redacted recording: %w", err)
			}
			if err := state.CompareAndSwapS3SegmentObject(ctx, obj.ID, obj.Key, newKey, newSize, newSegs); err != nil {
				_ = store.Delete(ctx, newKey)
				return 0, nil, fmt.Errorf("update recording index: %w", err)
			}
			if err := store.Delete(ctx, obj.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
				return 0, nil, fmt.Errorf("delete superseded recording %s: %w", obj.Key, err)
			}
		}
	}

	if mm != nil && len(redactedStarts) > 0 {
		mm.RedactLiveWindowWithInits(streamerDID, windowFromMs, windowToMs, mode == constants.RedactModeBoth, replInits)
	}
	if len(redactedStarts) == 0 {
		return 0, nil, ErrClipNotFound
	}
	return len(redactedStarts), livestreamURIs, nil
}

// RedactVODInput carries the resolved root VOD record and original-timeline millisecond bounds to redact.
type RedactVODInput struct {
	RepoDID     string
	VideoURI    string
	UploadID    string
	VideoRecord *placestream.Video
	OldBlobCID  string
	OldMeta     *Metafile
	OrigStartMS int64
	OrigEndMS   int64
	Mode        string
	SigningKey  string
}

// RedactVODResult returns the rewritten content blob CID, updated video record, and published tracks.
type RedactVODResult struct {
	RedactedSegments int
	NewBlobCID       string
	VideoURI         string
	VideoCID         string
	VideoRecord      *placestream.Video
	Tracks           []PublishedTrack
	BlobSize         int64
	DurationMS       int64
	ProbeJSON        string
	WallStartMs      *int64
	WallEndMs        *int64
}

// RepointUpload points an upload (and its draft) at a redacted replacement blob.
func RepointUpload(ctx context.Context, state *statedb.StatefulDB, uploadID, signingKey string, res *RedactVODResult) error {
	if err := state.SetUploadProcessed(ctx, uploadID, res.DurationMS, res.NewBlobCID, signingKey, res.ProbeJSON, res.BlobSize); err != nil {
		return fmt.Errorf("update redacted upload %s: %w", uploadID, err)
	}
	_ = state.SetUploadTrackURIs(ctx, uploadID, "")
	_ = state.SyncDraftFromUpload(ctx, uploadID)
	return nil
}

// RedactVOD rewrites a root sourceTracks VOD blob with the specified range redacted ("both", "audio",
// or "video"), preserves original segment StartTicks across jump-cuts so downstream #sourceClip records
// never shift, updates the user's track & video records in place, and purges the unredacted blob + sidecars.
func RedactVOD(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, store blob.Store, mm *media.MediaManager, in RedactVODInput) (*RedactVODResult, error) {
	if !isValidRedactMode(in.Mode) {
		return nil, fmt.Errorf("invalid redaction mode %q", in.Mode)
	}
	if in.OrigEndMS <= in.OrigStartMS {
		return nil, fmt.Errorf("endMs must be greater than startMs")
	}
	if in.OldMeta == nil || len(in.OldMeta.Tracks) == 0 {
		return nil, ErrClipNotFound
	}
	var aturi syntax.ATURI
	if in.VideoURI != "" {
		var err error
		aturi, err = syntax.ParseATURI(in.VideoURI)
		if err != nil {
			return nil, fmt.Errorf("parse video URI: %w", err)
		}
	} else if in.UploadID == "" {
		return nil, fmt.Errorf("video URI or upload ID is required")
	}

	// Pick lowest-ID track (matching canonical segment storage order) and reference video/first track for timing.
	var firstTrack *MetafileTrack
	var firstID string
	var refTrack *MetafileTrack
	for tid := range in.OldMeta.Tracks {
		tr := in.OldMeta.Tracks[tid]
		if len(tr.Segments) == 0 {
			continue
		}
		if firstID == "" || len(tid) < len(firstID) || (len(tid) == len(firstID) && tid < firstID) {
			firstID = tid
			tCopy := tr
			firstTrack = &tCopy
		}
		if tr.Type == "video" && refTrack == nil {
			tCopy := tr
			refTrack = &tCopy
		}
	}
	if firstTrack == nil {
		return nil, ErrClipNotFound
	}
	if refTrack == nil {
		refTrack = firstTrack
	}
	totalSegs := len(firstTrack.Segments)
	if len(refTrack.Segments) != totalSegs || refTrack.Timescale == 0 {
		return nil, fmt.Errorf("inconsistent VOD track segment table")
	}

	ts := float64(refTrack.Timescale)
	startTicks := uint64(max(int64(0), int64(float64(in.OrigStartMS)/1e3*ts)))
	endTicks := uint64(max(int64(1), int64(float64(in.OrigEndMS)/1e3*ts)))

	redactIdx := make([]bool, totalSegs)
	redactedCount := 0
	var cursor uint64
	var minWallStartMs, maxWallEndMs *int64
	for i, seg := range refTrack.Segments {
		segOrigStart := cursor
		if seg.StartTicks != nil {
			segOrigStart = *seg.StartTicks
		}
		segOrigEnd := segOrigStart + seg.DurationTicks
		if segOrigEnd > startTicks && segOrigStart < endTicks {
			redactIdx[i] = true
			redactedCount++
			if seg.WallStartMs != nil {
				ws := *seg.WallStartMs
				durMS := max(int64(1), int64(float64(seg.DurationTicks)*1e3/ts))
				we := ws + durMS
				if minWallStartMs == nil || ws < *minWallStartMs {
					minWallStartMs = &ws
				}
				if maxWallEndMs == nil || we > *maxWallEndMs {
					maxWallEndMs = &we
				}
			}
		}
		cursor = segOrigEnd
	}
	if redactedCount == 0 {
		return nil, ErrClipNotFound
	}
	if in.Mode == constants.RedactModeBoth && redactedCount >= totalSegs {
		return nil, ErrRedactAllSegments
	}

	// Precompute each track's per-segment original StartTicks, WallStartMs, and ClippingPolicy before any segments are excised.
	origStartsByTrack := map[string][]uint64{}
	origWallsByTrack := map[string][]*int64{}
	origPolicyByTrack := map[string][]string{}
	for tid, tr := range in.OldMeta.Tracks {
		starts := make([]uint64, len(tr.Segments))
		walls := make([]*int64, len(tr.Segments))
		policies := make([]string, len(tr.Segments))
		var cur uint64
		for i, seg := range tr.Segments {
			s := cur
			if seg.StartTicks != nil {
				s = *seg.StartTicks
			}
			starts[i] = s
			if seg.WallStartMs != nil {
				ws := *seg.WallStartMs
				walls[i] = &ws
			}
			policies[i] = seg.ClippingPolicy
			cur = s + seg.DurationTicks
		}
		origStartsByTrack[tid] = starts
		origWallsByTrack[tid] = walls
		origPolicyByTrack[tid] = policies
	}

	var cert, keyPEM []byte
	var err error
	if in.Mode != constants.RedactModeBoth {
		if mm != nil {
			cert, keyPEM, err = mm.RedactionSigner()
		} else {
			cert, keyPEM, err = media.EphemeralRedactionSigner()
		}
		if err != nil {
			return nil, fmt.Errorf("prepare redaction signer: %w", err)
		}
	}

	oldContentKey := BlobsPrefix + in.OldBlobCID + ".mp4"
	contentReader, err := store.Open(ctx, oldContentKey)
	if err != nil {
		return nil, fmt.Errorf("open VOD content blob: %w", err)
	}
	defer contentReader.Close()

	readSeg := muxl.RunMuxlReadSegments
	if in.OldMeta.FlatHeaderSize == 0 {
		readSeg = muxl.RunMuxlReadSegmentsAtFileOffset
	}

	stagingKey := StagingPrefix + "redact-" + uuid.NewString() + ".mp4"
	defer func() { _ = store.Delete(ctx, stagingKey) }()

	pr, pw := io.Pipe()
	hasher := bdasl.NewWriter()
	counter := &countingWriter{}
	mb := newFragmentMetafileBuilder(ctx, store)

	staging, err := store.NewWriter(ctx, stagingKey, "video/mp4")
	if err != nil {
		return nil, fmt.Errorf("open staging writer: %w", err)
	}
	defer staging.Close()

	var survivingIndices []int
	feedErrCh := make(chan error, 1)
	go func() {
		var ferr error
		for i := 0; i < totalSegs; i++ {
			if in.Mode == constants.RedactModeBoth && redactIdx[i] {
				continue
			}
			rawGOP, rerr := readSeg(ctx, contentReader, contentReader.Size(), firstTrack.Segments[i].Offset, 1)
			if rerr != nil {
				ferr = fmt.Errorf("read GOP %d: %w", i, rerr)
				break
			}
			outGOP := rawGOP
			if redactIdx[i] {
				outGOP, rerr = media.RedactCanonicalSegment(ctx, rawGOP, in.Mode, in.RepoDID, cert, keyPEM)
				if rerr != nil {
					ferr = fmt.Errorf("redact GOP %d: %w", i, rerr)
					break
				}
			}
			survivingIndices = append(survivingIndices, i)
			if _, werr := pw.Write(outGOP); werr != nil {
				ferr = werr
				break
			}
		}
		_ = pw.CloseWithError(ferr)
		feedErrCh <- ferr
	}()

	tee := io.TeeReader(pr, io.MultiWriter(hasher, counter, staging))
	eventCh := make(chan *muxl.MuxlEvent, 16)
	unwrapErrCh := make(chan error, 1)
	go func() {
		unwrapErrCh <- muxl.RunMuxlUnwrapEvents(ctx, tee, eventCh)
		close(eventCh)
	}()

	var obsErr error
	for ev := range eventCh {
		if e := mb.Observe(ev, sortedTrackIDs(ev)); e != nil && obsErr == nil {
			obsErr = e
		}
	}
	uerr := <-unwrapErrCh
	ferr := <-feedErrCh
	if ferr != nil {
		return nil, ferr
	}
	if uerr != nil {
		return nil, fmt.Errorf("unwrap redacted VOD: %w", uerr)
	}
	if obsErr != nil {
		return nil, fmt.Errorf("build redacted metafile: %w", obsErr)
	}
	if err := staging.Complete(); err != nil {
		return nil, fmt.Errorf("complete redacted staging: %w", err)
	}

	newCID := hasher.CID()
	fragSize := counter.load()
	flatHeader, err := synthFlatHeaderForObjects(ctx, store, []string{stagingKey})
	if err != nil {
		return nil, fmt.Errorf("synthesize redacted flat header: %w", err)
	}
	blobSize := int64(len(flatHeader)) + fragSize
	newContentKey := BlobsPrefix + newCID + ".mp4"
	if err := assembleContentBlob(ctx, store, flatHeader, []string{stagingKey}, newContentKey); err != nil {
		return nil, fmt.Errorf("assemble redacted content blob: %w", err)
	}

	newMeta := mb.Finalize(newCID, fragSize)
	newMeta.FlatHeaderSize = int64(len(flatHeader))
	newMeta.ClippingPolicy = in.OldMeta.ClippingPolicy
	newMeta.SourceDID = in.OldMeta.SourceDID
	newMeta.SourceSigningKey = in.OldMeta.SourceSigningKey

	// Stamp original pre-redaction StartTicks, WallStartMs, ClippingPolicy, and jump-cut Discontinuity flags onto surviving segments.
	for tid, tr := range newMeta.Tracks {
		origStarts := origStartsByTrack[tid]
		origWalls := origWallsByTrack[tid]
		origPolicies := origPolicyByTrack[tid]
		if len(origStarts) == 0 || len(tr.Segments) != len(survivingIndices) {
			continue
		}
		for j, origIdx := range survivingIndices {
			if origIdx < len(origStarts) {
				st := origStarts[origIdx]
				tr.Segments[j].StartTicks = &st
			}
			if origIdx < len(origWalls) && origWalls[origIdx] != nil {
				ws := *origWalls[origIdx]
				tr.Segments[j].WallStartMs = &ws
			}
			if origIdx < len(origPolicies) && origPolicies[origIdx] != "" {
				tr.Segments[j].ClippingPolicy = origPolicies[origIdx]
			}
			if j > 0 && survivingIndices[j] > survivingIndices[j-1]+1 {
				tr.Segments[j].Discontinuity = true
			}
		}
		newMeta.Tracks[tid] = tr
	}

	populateMetafileFromStore(ctx, store, newCID, newMeta)
	if err := writeMetafile(ctx, store, newCID, newMeta); err != nil {
		return nil, fmt.Errorf("write redacted metafile: %w", err)
	}

	if cli != nil && atproto.ServerCarStore != nil {
		if err := PublishOrigin(ctx, cli, newCID, blobSize, "video/mp4"); err != nil {
			return nil, fmt.Errorf("publish redacted origin: %w", err)
		}
	}
	if state != nil {
		if err := state.IndexOwnMediaOrigin(ctx, newCID, blobSize, "video/mp4"); err != nil {
			log.Warn(ctx, "redactVOD: failed to index own media.origin", "cid", newCID, "error", err)
		}
	}

	probe := metafileToVODResult(newMeta)
	probeJSON, err := json.Marshal(probe)
	if err != nil {
		return nil, fmt.Errorf("marshal redacted probe: %w", err)
	}
	result := &RedactVODResult{
		RedactedSegments: redactedCount,
		NewBlobCID:       newCID,
		BlobSize:         blobSize,
		DurationMS:       probe.DurationMS,
		ProbeJSON:        string(probeJSON),
		WallStartMs:      minWallStartMs,
		WallEndMs:        maxWallEndMs,
	}
	var publishedTracks []PublishedTrack
	var videoURI, videoCID string
	var updatedVideoPtr *placestream.Video
	if in.VideoURI != "" {
		client, err := getUserXRPCClient(ctx, state, in.RepoDID)
		if err != nil {
			return nil, fmt.Errorf("get streamer xrpc client: %w", err)
		}
		var trackRefs []comatproto.RepoStrongRef
		if probe.Video != nil {
			ref, rec, err := publishTrackWithRecord(ctx, client, in.RepoDID, newCID, blobSize, probe.DurationMS, probe.Video.TrackID, "video", in.SigningKey, probe.Video, nil)
			if err != nil {
				return nil, err
			}
			trackRefs = append(trackRefs, *ref)
			publishedTracks = append(publishedTracks, PublishedTrack{URI: ref.Uri, CID: ref.Cid, Record: rec})
		}
		for i := range probe.Audio {
			a := &probe.Audio[i]
			ref, rec, err := publishTrackWithRecord(ctx, client, in.RepoDID, newCID, blobSize, probe.DurationMS, a.TrackID, "audio", in.SigningKey, nil, a)
			if err != nil {
				return nil, err
			}
			trackRefs = append(trackRefs, *ref)
			publishedTracks = append(publishedTracks, PublishedTrack{URI: ref.Uri, CID: ref.Cid, Record: rec})
		}

		updatedVideo := *in.VideoRecord
		updatedVideo.DurationMs = probe.DurationMS
		updatedVideo.Source = placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        trackRefs,
			},
		}
		if in.Mode != constants.RedactModeAudio {
			if thumb, terr := generateAndUploadThumbnailAt(ctx, client, store, newCID, -1); terr == nil && thumb != nil {
				updatedVideo.Thumb = thumb
			}
		}

		videoURI, videoCID, err = putVideoRecordWithRkey(ctx, client, in.RepoDID, aturi.RecordKey().String(), &updatedVideo)
		if err != nil {
			return nil, err
		}
		updatedVideoPtr = &updatedVideo
	} else if state != nil && in.UploadID != "" {
		if err := RepointUpload(ctx, state, in.UploadID, in.SigningKey, result); err != nil {
			return nil, err
		}
	}

	// Block direct access to the superseded CID in statedb first, then physically purge the unredacted blob + sidecars.
	if newCID != in.OldBlobCID {
		_ = contentReader.Close()
		if state != nil {
			if err := state.MarkBlobRedacted(ctx, in.OldBlobCID, in.RepoDID, oldContentKey); err != nil {
				return nil, fmt.Errorf("record redacted VOD blob %s: %w", in.OldBlobCID, err)
			}
		}
		if err := store.Delete(ctx, oldContentKey); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return nil, fmt.Errorf("delete superseded VOD blob %s: %w", oldContentKey, err)
		}
		if err := store.Delete(ctx, BlobsPrefix+in.OldBlobCID+".json"); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return nil, fmt.Errorf("delete superseded VOD metafile %s: %w", in.OldBlobCID, err)
		}
		if sbKeys, lerr := store.List(ctx, StoryboardPrefix+in.OldBlobCID+"/"); lerr == nil {
			for _, k := range sbKeys {
				_ = store.Delete(ctx, k)
			}
		}
	}

	result.VideoURI, result.VideoCID = videoURI, videoCID
	result.VideoRecord, result.Tracks = updatedVideoPtr, publishedTracks
	return result, nil
}

func isValidRedactMode(mode string) bool {
	switch mode {
	case constants.RedactModeBoth, constants.RedactModeAudio, constants.RedactModeVideo:
		return true
	default:
		return false
	}
}
