package director

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

// liveRecPrefix namespaces in-progress livestream recordings in the store
// (keys are liveRecPrefix + <did>/ + <timestamp>.m4s).
const liveRecPrefix = "live-rec/"

// storeCutoverEvery rolls local/blob.Store DVR objects over promptly so older DVR
// segments become readable and reapable quickly while RetainSegments covers the head.
const storeCutoverEvery = 30 * time.Second

// dvrReapInterval throttles background DVR window reaping during an active stream.
const dvrReapInterval = 15 * time.Second

type liveRecorder interface {
	AddSegment(ctx context.Context, data []byte, start time.Time) error
	Cutover(ctx context.Context) error
	CutoverStrict(ctx context.Context) error
	Close(ctx context.Context) error
	SetLivestreamURI(uri string)
}

// shouldRecordLivestream reports whether repoDID holds the vod role and has
// not opted out via server settings (defaults on for accounts with vod access).
func (ss *StreamSession) shouldRecordLivestream(ctx context.Context, repoDID string) (bool, error) {
	if !ss.cli.Allowed(ctx, repoDID, access.RoleVOD) {
		return false, nil
	}

	settings, err := ss.mod.GetServerSettings(ctx, ss.cli.BroadcasterHost, repoDID)
	if err != nil {
		return false, fmt.Errorf("live recording: failed to load server settings: %w", err)
	}
	if settings == nil {
		return true, nil
	}
	spsettings, err := settings.ToStreamplaceServerSettings()
	if err != nil {
		return false, fmt.Errorf("live recording: failed to decode server settings: %w", err)
	}
	return spsettings.LivestreamRecording == nil || *spsettings.LivestreamRecording, nil
}

func dvrPolicyForRepo(ctx context.Context, mod model.Model, repoDID string) (enabled bool, windowSeconds int64) {
	enabled = constants.DefaultDVREnabled
	windowSeconds = int64(constants.DefaultDVRWindowSeconds)
	if mod == nil {
		return enabled, windowSeconds
	}
	meta, err := mod.GetMetadataConfiguration(ctx, repoDID)
	if err != nil || meta == nil {
		return enabled, windowSeconds
	}
	cfg, err := meta.ToStreamplaceMetadataConfiguration()
	if err != nil || cfg.DistributionPolicy == nil {
		return enabled, windowSeconds
	}
	if cfg.DistributionPolicy.DvrEnabled != nil {
		enabled = *cfg.DistributionPolicy.DvrEnabled
	}
	if cfg.DistributionPolicy.DvrWindowSeconds != nil {
		windowSeconds = *cfg.DistributionPolicy.DvrWindowSeconds
	}
	return enabled, windowSeconds
}

func (ss *StreamSession) dvrPolicy(ctx context.Context, repoDID string) (enabled bool, windowSeconds int64) {
	return dvrPolicyForRepo(ctx, ss.mod, repoDID)
}

type dvrModeRecorder struct {
	state   *statedb.StatefulDB
	dvrOnly func() bool
}

func (r dvrModeRecorder) RecordStart(ctx context.Context, userDID, bucket, key, livestreamURI string, started time.Time) (string, error) {
	return r.state.RecordStartWithMode(ctx, userDID, bucket, key, livestreamURI, started, r.dvrOnly())
}

func (r dvrModeRecorder) RecordComplete(ctx context.Context, id string, parts int32, size int64, segments []s3.RecordedSegment) error {
	return r.state.RecordComplete(ctx, id, parts, size, segments)
}

func (r dvrModeRecorder) RecordAbort(ctx context.Context, id string) error {
	return r.state.RecordAbort(ctx, id)
}

func (ss *StreamSession) startS3Upload(ctx context.Context, repoDID string) error {
	recordVOD, err := ss.shouldRecordLivestream(ctx, repoDID)
	if err != nil {
		return err
	}
	dvrEnabled, _ := ss.dvrPolicy(ctx, repoDID)
	ss.dvrOnly.Store(!recordVOD)

	keyPrefix := liveRecPrefix + repoDID + "/"
	var rec s3.Recorder
	if ss.statefulDB != nil {
		rec = dvrModeRecorder{state: ss.statefulDB, dvrOnly: ss.dvrOnly.Load}
	}
	var u liveRecorder
	switch {
	case ss.cli.S3Configured():
		u = s3.NewS3Uploader(ss.cli.S3Config(), repoDID, keyPrefix, s3.DefaultCutoverEvery, rec)
	case ss.vodStore != nil:
		u = newStoreRecorder(ss.vodStore, repoDID, keyPrefix, storeCutoverEvery, rec)
	default:
		return errRoleDeclined
	}
	if recordVOD || dvrEnabled {
		ss.mm.RetainSegments(repoDID, s3.MaxOpenObjectAge)
	}
	if ls, err := ss.mod.GetLatestLivestreamForRepo(repoDID); err != nil {
		log.Warn(ctx, "live recording: failed to resolve initial livestream URI; first object starts untagged", "error", err, "repoDID", repoDID)
	} else if ls != nil {
		u.SetLivestreamURI(ls.URI)
	}
	ss.s3Mu.Lock()
	ss.s3Uploader = u
	ss.vodRecording = recordVOD
	ss.lastVODCheck = time.Now()
	ss.s3Mu.Unlock()
	log.Log(ctx, "live segment recorder ready", "s3", ss.cli.S3Configured(), "vodRecording", recordVOD, "dvrEnabled", dvrEnabled, "repoDID", repoDID)
	return nil
}

func (ss *StreamSession) uploader() liveRecorder {
	ss.s3Mu.Lock()
	defer ss.s3Mu.Unlock()
	return ss.s3Uploader
}

type s3WorkItem struct {
	u  liveRecorder
	fn func(liveRecorder)
}

// enqueueUploader runs live recording operations strictly in FIFO order so mode changes,
// cutovers, and segment writes never overtake one another.
func (ss *StreamSession) enqueueUploader(ctx context.Context, f func(u liveRecorder)) {
	ss.s3Mu.Lock()
	u := ss.s3Uploader
	if u == nil {
		ss.s3Mu.Unlock()
		return
	}
	ss.s3Queue = append(ss.s3Queue, s3WorkItem{u: u, fn: f})
	if ss.s3Running {
		ss.s3Mu.Unlock()
		return
	}
	ss.s3Running = true
	done := make(chan struct{})
	ss.s3Drained = done
	ss.s3Mu.Unlock()

	run := func() {
		finished := false
		defer func() {
			if finished {
				return
			}
			ss.s3Mu.Lock()
			ss.s3Running = false
			close(done)
			ss.s3Mu.Unlock()
		}()
		for {
			ss.s3Mu.Lock()
			if len(ss.s3Queue) == 0 {
				ss.s3Queue = nil
				ss.s3Running = false
				finished = true
				close(done)
				ss.s3Mu.Unlock()
				return
			}
			next := ss.s3Queue[0]
			ss.s3Queue[0] = s3WorkItem{}
			ss.s3Queue = ss.s3Queue[1:]
			ss.s3Mu.Unlock()
			next.fn(next.u)
		}
	}
	if ss.g != nil {
		ss.Go(ctx, func() error {
			run()
			return nil
		})
	} else {
		go run()
	}
}

func (ss *StreamSession) waitS3Queue() {
	for {
		ss.s3Mu.Lock()
		if !ss.s3Running {
			ss.s3Mu.Unlock()
			return
		}
		ch := ss.s3Drained
		ss.s3Mu.Unlock()
		<-ch
	}
}

func (ss *StreamSession) s3Upload(ctx context.Context, notif *media.NewSegmentNotification) {
	segDVREnabled := constants.DefaultDVREnabled
	segDVRWindow := int64(constants.DefaultDVRWindowSeconds)
	if dp := notif.Segment.DistributionPolicy; dp != nil {
		if dp.DVREnabled != nil {
			segDVREnabled = *dp.DVREnabled
		}
		if dp.DVRWindowSeconds != nil {
			segDVRWindow = *dp.DVRWindowSeconds
		}
	}

	ss.s3Mu.Lock()
	if time.Since(ss.lastVODCheck) >= 5*time.Second {
		ss.lastVODCheck = time.Now()
		ss.s3Mu.Unlock()
		if rec, err := ss.shouldRecordLivestream(ctx, notif.Segment.RepoDID); err == nil {
			ss.s3Mu.Lock()
			ss.vodRecording = rec
		} else {
			ss.s3Mu.Lock()
		}
	}
	vodRec := ss.vodRecording
	shouldReap := !vodRec && segDVRWindow > 0 && time.Since(ss.lastDVRReap) >= dvrReapInterval
	if shouldReap {
		ss.lastDVRReap = time.Now()
	}
	ss.s3Mu.Unlock()

	if !vodRec && !segDVREnabled {
		ss.s3Cutover(ctx)
		return
	}

	wantDVROnly := !vodRec
	if ss.mm != nil {
		ss.mm.RetainSegments(notif.Segment.RepoDID, s3.MaxOpenObjectAge)
	}
	segData := notif.Muxl
	segStart := notif.Segment.StartTime

	ss.enqueueUploader(ctx, func(u liveRecorder) {
		if ss.dvrOnly.Load() != wantDVROnly {
			if err := u.CutoverStrict(ctx); err != nil {
				log.Error(ctx, "live recording: cutover before mode change failed", "error", err)
				return
			}
			ss.dvrOnly.Store(wantDVROnly)
		}
		if err := u.AddSegment(ctx, segData, segStart); err != nil {
			log.Error(ctx, "live recording: AddSegment failed", "error", err)
		}
	})
	if shouldReap && ss.vodStore != nil {
		repoDID := notif.Segment.RepoDID
		ss.Go(ctx, func() error {
			cutoff := time.Now().Add(-time.Duration(segDVRWindow) * time.Second)
			if _, _, rerr := ReapExpiredDVRSegments(ctx, ss.statefulDB, ss.vodStore, ss.mod, repoDID, cutoff); rerr != nil {
				log.Warn(ctx, "DVR window reaper failed", "repoDID", repoDID, "error", rerr)
			}
			return nil
		})
	}
}

func (ss *StreamSession) s3Cutover(ctx context.Context) {
	ss.enqueueUploader(ctx, func(u liveRecorder) {
		_ = u.Cutover(ctx)
	})
}

func (ss *StreamSession) s3CutoverSync(ctx context.Context) error {
	ss.s3Mu.Lock()
	u := ss.s3Uploader
	ss.s3Mu.Unlock()
	if u == nil {
		return nil
	}
	ss.waitS3Queue()
	return u.CutoverStrict(ctx)
}

func (ss *StreamSession) s3Close(ctx context.Context) {
	ss.s3Mu.Lock()
	u := ss.s3Uploader
	vodRec := ss.vodRecording
	ss.s3Uploader = nil
	ss.s3Mu.Unlock()
	if u == nil {
		return
	}
	ss.waitS3Queue()
	if err := u.Close(context.Background()); err != nil {
		log.Error(ctx, "error closing live recording", "error", err)
	}
	if !vodRec && ss.vodStore != nil {
		_, win := ss.dvrPolicy(context.Background(), ss.repoDID)
		if win > 0 {
			cutoff := time.Now().Add(-time.Duration(win) * time.Second)
			_, _, _ = ReapExpiredDVRSegments(context.Background(), ss.statefulDB, ss.vodStore, ss.mod, ss.repoDID, cutoff)
		}
	}
}

// ReapIdleDVRRecordings sweeps completed DVR-only objects across all repos with a finite
// dvrWindowSeconds so recordings left behind when a stream ends still expire on schedule.
func (d *Director) ReapIdleDVRRecordings(ctx context.Context) {
	if d.statefulDB == nil || d.vodStore == nil {
		return
	}
	repos, err := d.statefulDB.ListCompletedDVROnlyRepos(ctx)
	if err != nil {
		log.Warn(ctx, "DVR expiry sweep: list repos failed", "error", err)
		return
	}
	now := time.Now()
	for _, repoDID := range repos {
		if ctx.Err() != nil {
			return
		}
		_, win := dvrPolicyForRepo(ctx, d.mod, repoDID)
		if win <= 0 {
			continue
		}
		cutoff := now.Add(-time.Duration(win) * time.Second)
		if _, _, rerr := ReapExpiredDVRSegments(ctx, d.statefulDB, d.vodStore, d.mod, repoDID, cutoff); rerr != nil {
			log.Warn(ctx, "DVR expiry sweep failed", "repoDID", repoDID, "error", rerr)
		}
	}
}

func (d *Director) runDVRExpiryLoop(ctx context.Context) error {
	ticker := time.NewTicker(dvrReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.ReapIdleDVRRecordings(ctx)
		}
	}
}

// ReapExpiredDVRSegments deletes or compacts completed live-rec/ objects for repoDID whose segments
// are older than cutoff, while pinning any segments overlapped by non-gated #sourceLivestream clips.
func ReapExpiredDVRSegments(ctx context.Context, state *statedb.StatefulDB, store blob.Store, mod model.Model, repoDID string, cutoff time.Time) (reaped int, compacted int, err error) {
	if state == nil || store == nil {
		return 0, 0, nil
	}
	unlock, err := state.GetNamedLock("media-redact:" + repoDID)
	if err != nil {
		return 0, 0, err
	}
	defer unlock()

	objs, err := state.ListCompletedS3SegmentsForRepo(ctx, repoDID)
	if err != nil {
		return 0, 0, err
	}
	var pinned [][2]int64
	if mod != nil {
		pinned, err = mod.ListActiveLivestreamClipRanges(ctx, repoDID)
		if err != nil {
			return 0, 0, err
		}
	}
	cutoffMs := cutoff.UnixMilli()
	isPinned := func(startMs int64) bool {
		// Pin 10s before clip start so a leading GOP overlapping the clip start stays intact.
		for _, r := range pinned {
			if startMs >= r[0]-10_000 && startMs <= r[1] {
				return true
			}
		}
		return false
	}

	for _, obj := range objs {
		if !obj.DVROnly || len(obj.Segments) == 0 {
			continue
		}
		var kept []s3.RecordedSegment
		var keptRanges [][2]int64
		var off int64
		dropped := 0
		for _, seg := range obj.Segments {
			if seg.StartMs >= cutoffMs || isPinned(seg.StartMs) {
				kept = append(kept, seg)
				keptRanges = append(keptRanges, [2]int64{off, seg.Size})
			} else {
				dropped++
			}
			off += seg.Size
		}
		if dropped == 0 {
			continue
		}
		if len(kept) == 0 {
			if err := state.DeleteS3SegmentIfKey(ctx, obj.ID, obj.Key); err != nil {
				if errors.Is(err, statedb.ErrStaleS3Segment) {
					continue
				}
				return reaped, compacted, err
			}
			if err := store.Delete(ctx, obj.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
				return reaped, compacted, err
			}
			reaped++
			continue
		}
		newKey := fmt.Sprintf("%s%s/%s-pinned-%d.m4s", liveRecPrefix, repoDID, time.Now().UTC().Format("2006-01-02T15-04-05"), time.Now().UnixNano()%1_000_000)
		newSize, err := copySegmentRanges(ctx, store, obj.Key, newKey, keptRanges)
		if err != nil {
			return reaped, compacted, err
		}
		if err := state.CompareAndSwapS3SegmentObject(ctx, obj.ID, obj.Key, newKey, newSize, kept); err != nil {
			_ = store.Delete(ctx, newKey)
			if errors.Is(err, statedb.ErrStaleS3Segment) {
				continue
			}
			return reaped, compacted, err
		}
		if err := store.Delete(ctx, obj.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return reaped, compacted, err
		}
		compacted++
	}
	return reaped, compacted, nil
}

func copySegmentRanges(ctx context.Context, store blob.Store, srcKey, dstKey string, ranges [][2]int64) (int64, error) {
	r, err := store.Open(ctx, srcKey)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	w, err := store.NewWriter(ctx, dstKey, "video/iso.segment")
	if err != nil {
		return 0, err
	}
	defer w.Close()
	var written int64
	for _, rng := range ranges {
		n, err := io.Copy(w, io.NewSectionReader(r, rng[0], rng[1]))
		if err != nil {
			return 0, err
		}
		written += n
	}
	if err := w.Complete(); err != nil {
		return 0, err
	}
	return written, nil
}

// storeRecorder implements liveRecorder over any blob.Store (e.g. local FileStore),
// recording bare canonical MUXL batches into live-rec/<did>/ and indexing them in statedb.
type storeRecorder struct {
	store        blob.Store
	userDID      string
	keyPrefix    string
	cutoverEvery time.Duration
	recorder     s3.Recorder

	mu            sync.Mutex
	livestreamURI string

	segCh     chan storeRecCmd
	done      chan error
	closeOnce sync.Once
	closeErr  error
	closed    atomic.Bool
	closing   sync.RWMutex
}

type storeRecCmd struct {
	seg     []byte
	start   time.Time
	cutover bool
	ack     chan error
}

type activeStoreUpload struct {
	key           string
	recordID      string
	livestreamURI string
	writer        blob.Writer
	started       time.Time
	totalSize     int64
	segments      []s3.RecordedSegment
}

func newStoreRecorder(store blob.Store, userDID, keyPrefix string, cutoverEvery time.Duration, recorder s3.Recorder) *storeRecorder {
	if cutoverEvery <= 0 {
		cutoverEvery = storeCutoverEvery
	}
	r := &storeRecorder{
		store:        store,
		userDID:      userDID,
		keyPrefix:    keyPrefix,
		cutoverEvery: cutoverEvery,
		recorder:     recorder,
		segCh:        make(chan storeRecCmd, 32),
		done:         make(chan error, 1),
	}
	go r.loop(context.Background())
	return r
}

func (r *storeRecorder) SetLivestreamURI(uri string) {
	r.mu.Lock()
	r.livestreamURI = uri
	r.mu.Unlock()
}

func (r *storeRecorder) getLivestreamURI() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.livestreamURI
}

func (r *storeRecorder) AddSegment(ctx context.Context, data []byte, start time.Time) error {
	r.closing.RLock()
	defer r.closing.RUnlock()
	if r.closed.Load() {
		return fmt.Errorf("store recorder closed")
	}
	seg := append([]byte(nil), data...)
	select {
	case r.segCh <- storeRecCmd{seg: seg, start: start}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *storeRecorder) Cutover(ctx context.Context) error {
	return r.CutoverStrict(ctx)
}

func (r *storeRecorder) CutoverStrict(ctx context.Context) error {
	r.closing.RLock()
	if r.closed.Load() {
		r.closing.RUnlock()
		return nil
	}
	ack := make(chan error, 1)
	select {
	case r.segCh <- storeRecCmd{cutover: true, ack: ack}:
		r.closing.RUnlock()
	case <-ctx.Done():
		r.closing.RUnlock()
		return ctx.Err()
	}
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *storeRecorder) Close(ctx context.Context) error {
	r.closeOnce.Do(func() {
		r.closing.Lock()
		r.closed.Store(true)
		close(r.segCh)
		r.closing.Unlock()
		if err := <-r.done; err != nil {
			r.closeErr = err
		}
	})
	return r.closeErr
}

type pendingStoreComplete struct {
	key       string
	recordID  string
	totalSize int64
	segments  []s3.RecordedSegment
}

func (r *storeRecorder) loop(ctx context.Context) {
	ctx = log.WithLogValues(ctx, "func", "director.storeRecorder")
	var current *activeStoreUpload
	var pendingCompletes []pendingStoreComplete
	objSeq := 0

	abortCurrent := func() {
		if current == nil {
			return
		}
		_ = current.writer.Abort()
		if r.recorder != nil && current.recordID != "" {
			_ = r.recorder.RecordAbort(ctx, current.recordID)
		}
		current = nil
	}

	flushPendingCompletes := func() error {
		if r.recorder == nil || len(pendingCompletes) == 0 {
			return nil
		}
		var firstErr error
		remaining := pendingCompletes[:0]
		for _, p := range pendingCompletes {
			if err := r.recorder.RecordComplete(ctx, p.recordID, 1, p.totalSize, p.segments); err != nil {
				log.Error(ctx, "storeRecorder: RecordComplete retry failed", "key", p.key, "error", err)
				if firstErr == nil {
					firstErr = err
				}
				remaining = append(remaining, p)
			}
		}
		pendingCompletes = remaining
		return firstErr
	}

	completeCurrent := func() error {
		pendingErr := flushPendingCompletes()
		if current == nil {
			return pendingErr
		}
		if len(current.segments) == 0 {
			abortCurrent()
			return pendingErr
		}
		if err := current.writer.Complete(); err != nil {
			abortCurrent()
			return err
		}
		done := current
		current = nil
		if r.recorder != nil && done.recordID != "" {
			if err := r.recorder.RecordComplete(ctx, done.recordID, 1, done.totalSize, done.segments); err != nil {
				log.Error(ctx, "storeRecorder: RecordComplete failed; retaining for retry", "key", done.key, "error", err)
				pendingCompletes = append(pendingCompletes, pendingStoreComplete{
					key:       done.key,
					recordID:  done.recordID,
					totalSize: done.totalSize,
					segments:  done.segments,
				})
				if pendingErr == nil {
					return err
				}
			}
		}
		return pendingErr
	}

	startCurrent := func(firstSegment time.Time) error {
		objSeq++
		now := time.Now()
		key := fmt.Sprintf("%s%s-%d.m4s", r.keyPrefix, now.UTC().Format("2006-01-02T15-04-05"), objSeq)
		w, err := r.store.NewWriter(ctx, key, "video/iso.segment")
		if err != nil {
			return err
		}
		uri := r.getLivestreamURI()
		var recID string
		if r.recorder != nil {
			id, rerr := r.recorder.RecordStart(ctx, r.userDID, "local", key, uri, firstSegment)
			if rerr != nil {
				log.Error(ctx, "storeRecorder: RecordStart failed; aborting writer", "key", key, "error", rerr)
				_ = w.Abort()
				return rerr
			}
			recID = id
		}
		current = &activeStoreUpload{
			key:           key,
			recordID:      recID,
			livestreamURI: uri,
			writer:        w,
			started:       now,
		}
		return nil
	}

	for cmd := range r.segCh {
		if cmd.cutover {
			err := completeCurrent()
			if err != nil {
				log.Error(ctx, "storeRecorder: cutover failed", "error", err)
			}
			if cmd.ack != nil {
				cmd.ack <- err
			}
			continue
		}
		_ = flushPendingCompletes()
		now := time.Now()
		if current != nil && (now.Sub(current.started) >= r.cutoverEvery || current.livestreamURI != r.getLivestreamURI()) {
			if err := completeCurrent(); err != nil {
				log.Error(ctx, "storeRecorder: rollover failed", "error", err)
			}
		}
		if current == nil {
			if err := startCurrent(cmd.start); err != nil {
				log.Error(ctx, "storeRecorder: start failed", "error", err)
				continue
			}
		}
		n, err := current.writer.Write(cmd.seg)
		if err != nil {
			log.Error(ctx, "storeRecorder: write failed", "key", current.key, "error", err)
			abortCurrent()
			continue
		}
		current.totalSize += int64(n)
		current.segments = append(current.segments, s3.RecordedSegment{
			StartMs: cmd.start.UnixMilli(),
			Size:    int64(len(cmd.seg)),
		})
	}
	r.done <- completeCurrent()
}
