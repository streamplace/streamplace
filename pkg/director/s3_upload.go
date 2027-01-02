package director

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/vod"
)

// liveRecorder writes a stream's canonical segments into recording objects.
type liveRecorder interface {
	AddSegment(ctx context.Context, data []byte, start time.Time, livestreamURI string) error
	Cutover(ctx context.Context) error
	Close(ctx context.Context) error
}

type recorderTrackKey struct {
	trackID     uint32
	isRendition bool
}

// perTrackRecorder demuxes canonical MUXL segments by MP4 track ID and writes
// each track to its own object stream (live-rec/<did>/<trackId>/... for source
// tracks, live-rec/<did>/r<trackId>/... for transcoded renditions).
type perTrackRecorder struct {
	mu        sync.Mutex
	tracks    map[recorderTrackKey]liveRecorder
	makeTrack func(trackID uint32, isRendition bool) liveRecorder
}

func newPerTrackRecorder(makeTrack func(trackID uint32, isRendition bool) liveRecorder) *perTrackRecorder {
	return &perTrackRecorder{
		tracks:    map[recorderTrackKey]liveRecorder{},
		makeTrack: makeTrack,
	}
}

func (p *perTrackRecorder) track(tid uint32, isRendition bool) liveRecorder {
	k := recorderTrackKey{trackID: tid, isRendition: isRendition}
	p.mu.Lock()
	defer p.mu.Unlock()
	u := p.tracks[k]
	if u == nil {
		u = p.makeTrack(tid, isRendition)
		p.tracks[k] = u
	}
	return u
}

func (p *perTrackRecorder) AddSegment(ctx context.Context, data []byte, start time.Time, livestreamURI string) error {
	return p.addTracks(ctx, data, start, livestreamURI, false)
}

func (p *perTrackRecorder) AddRendition(ctx context.Context, data []byte, start time.Time, livestreamURI string) error {
	return p.addTracks(ctx, data, start, livestreamURI, true)
}

func (p *perTrackRecorder) addTracks(ctx context.Context, data []byte, start time.Time, livestreamURI string, isRendition bool) error {
	chunks, err := media.SplitCanonicalTracks(ctx, data)
	if err != nil || len(chunks) == 0 {
		return p.track(0, isRendition).AddSegment(ctx, data, start, livestreamURI)
	}
	tids := make([]uint32, 0, len(chunks))
	for tid := range chunks {
		tids = append(tids, tid)
	}
	slices.Sort(tids)
	var errs []error
	for _, tid := range tids {
		if err := p.track(tid, isRendition).AddSegment(ctx, chunks[tid], start, livestreamURI); err != nil {
			errs = append(errs, fmt.Errorf("track %d: %w", tid, err))
		}
	}
	return errors.Join(errs...)
}

func (p *perTrackRecorder) Cutover(ctx context.Context) error {
	p.mu.Lock()
	recorders := make([]liveRecorder, 0, len(p.tracks))
	for _, u := range p.tracks {
		recorders = append(recorders, u)
	}
	p.mu.Unlock()
	var errs []error
	for _, u := range recorders {
		if err := u.Cutover(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *perTrackRecorder) Close(ctx context.Context) error {
	p.mu.Lock()
	recorders := make([]liveRecorder, 0, len(p.tracks))
	for _, u := range p.tracks {
		recorders = append(recorders, u)
	}
	p.mu.Unlock()
	var errs []error
	for _, u := range recorders {
		if err := u.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// recordingMode is why a stretch of a stream is recorded. An object has one.
type recordingMode struct {
	vod bool // for a VOD of the livestream
	dvr bool // for viewers to rewind to
	// publish keeps ing.dasl.muxl.track records of the recording up to date in
	// the streamer's repo.
	publish bool
}

// liveRecPrefix namespaces in-progress livestream recordings in the S3 bucket
// (keys are liveRecPrefix + <did>/ + <timestamp>.m4s).
const liveRecPrefix = "live-rec/"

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
		// No settings record at all: default on for beta users.
		return true, nil
	}
	spsettings, err := settings.ToStreamplaceServerSettings()
	if err != nil {
		return false, fmt.Errorf("live recording: failed to decode server settings: %w", err)
	}
	// Default on: record unless the streamer explicitly set the flag to false.
	return spsettings.LivestreamRecording == nil || *spsettings.LivestreamRecording, nil
}

// startS3Upload takes up recording the stream: the record role's start. It
// installs the uploader last, so on an error there is nothing to put down.
// Whether a segment is recorded depends on the policy it carries (see
// recordingMode), which can change while the stream runs.
func (ss *StreamSession) startS3Upload(ctx context.Context, repoDID string) error {
	if !ss.cli.Allowed(ctx, repoDID, access.RoleVOD) {
		// Info, not Debug: this fires once per stream session, and it's the
		// answer to "why does this streamer have no recording?" — a question
		// that once cost a production debugging session at Debug level.
		log.Log(ctx, "live recording disabled for streamer (not in VOD beta)", "repoDID", repoDID)
		return errRoleDeclined
	}
	// live-rec/ namespaces the in-progress livestream recordings away from the
	// finalized VOD blobs (blobs/) and anything else in the bucket, with one
	// object stream per track ID.
	u := newPerTrackRecorder(func(trackID uint32, isRendition bool) liveRecorder {
		keyPrefix := liveRecPrefix + repoDID + "/"
		if isRendition {
			keyPrefix = fmt.Sprintf("%s%s/r%d/", liveRecPrefix, repoDID, trackID)
		} else if trackID > 0 {
			keyPrefix = fmt.Sprintf("%s%s/%d/", liveRecPrefix, repoDID, trackID)
		}
		rec := sessionRecorder{ss: ss, trackID: trackID, isRendition: isRendition}
		if ss.cli.S3Configured() {
			return s3.NewS3Uploader(ss.cli.S3Config(), repoDID, keyPrefix, s3.DefaultCutoverEvery, rec)
		}
		return newStoreRecorder(ss.vodStore, repoDID, keyPrefix, rec)
	})
	// The object being uploaded can't be read back until it completes, so
	// hold the stream's segments in memory that long for clips to draw on.
	ss.mm.RetainSegments(repoDID, s3.MaxOpenObjectAge)
	ss.s3Mu.Lock()
	ss.s3Uploader = u
	ss.s3Mu.Unlock()
	log.Log(ctx, "S3 upload enabled", "bucket", ss.cli.S3Bucket, "endpoint", ss.cli.S3Endpoint, "repoDID", repoDID)
	return nil
}

// s3InOrder applies op to the live recording and returns true, or returns false
// if there is none. Op runs after every
// earlier S3 operation of the session. prepare runs right away, so archive
// copies waiting on their captions overlap instead of adding up. Nothing is
// skipped: op runs even after the session is cancelled, and s3Close lets it
// finish before it closes that recording.
func (ss *StreamSession) s3InOrder(ctx context.Context, prepare func(context.Context) []byte, op func(context.Context, liveRecorder, []byte) error) bool {
	ss.s3Mu.Lock()
	u := ss.s3Uploader
	if u == nil {
		ss.s3Mu.Unlock()
		return false
	}
	ss.s3Pending.Add(1)
	prev, done := ss.s3Prev, make(chan struct{})
	ss.s3Prev = done
	ss.s3Mu.Unlock()
	ss.Go(ctx, func() error {
		defer ss.s3Pending.Done()
		defer close(done)
		var data []byte
		if prepare != nil {
			data = prepare(ctx)
		}
		if prev != nil {
			<-prev
		}
		return op(context.WithoutCancel(ctx), u, data)
	})
	return true
}

func (ss *StreamSession) s3Upload(ctx context.Context, notif *media.NewSegmentNotification) recordingMode {
	// notif.ArchiveCopy is the bare canonical segment (with its captions laid
	// out again for the recording, which can take seconds); it concatenates
	// directly (the S3 uploader synthesizes one init and prepends it per object).
	uri := ss.recordingLivestreamURI(ctx, notif)
	start := notif.Segment.StartTime
	mode := ss.recordingMode(ctx, notif)
	if mode == (recordingMode{}) {
		ss.s3Cutover(ctx)
		return recordingMode{}
	}
	ss.s3InOrder(ctx, notif.ArchiveCopy, func(ctx context.Context, u liveRecorder, seg []byte) error {
		ss.setRecordingMode(ctx, u, mode)
		if err := u.AddSegment(ctx, seg, start, uri); err != nil {
			return err
		}
		if mode.dvr && time.Since(ss.recordingCut) >= dvrCutoverEvery {
			ss.recordingCut = time.Now()
			return u.Cutover(ctx)
		}
		return nil
	})
	return mode
}

// s3UploadRendition records transcoded video rendition tracks into their own
// per-track recording objects using the source segment's original recording
// mode so async transcodes never cross recording policy boundaries.
func (ss *StreamSession) s3UploadRendition(ctx context.Context, addendum []byte, notif *media.NewSegmentNotification, mode recordingMode) {
	if len(addendum) == 0 || notif == nil || mode == (recordingMode{}) {
		return
	}
	uri := ss.recordingLivestreamURI(ctx, notif)
	start := notif.Segment.StartTime
	data := append([]byte(nil), addendum...)
	ss.s3InOrder(ctx, nil, func(ctx context.Context, u liveRecorder, _ []byte) error {
		cur := ss.recording.Load()
		if cur == nil || cur.recordingMode != mode {
			return nil
		}
		if pt, ok := u.(*perTrackRecorder); ok {
			return pt.AddRendition(ctx, data, start, uri)
		}
		return u.AddSegment(ctx, data, start, uri)
	})
}

// recordingMode reads what to record a segment for from its own policy, and
// from the streamer's settings on this node.
func (ss *StreamSession) recordingMode(ctx context.Context, notif *media.NewSegmentNotification) recordingMode {
	if time.Since(ss.vodChecked) >= 5*time.Second {
		if vod, err := ss.shouldRecordLivestream(ctx, notif.Segment.RepoDID); err != nil {
			log.Warn(ctx, "live recording: can't tell whether to record, going on as before", "error", err)
		} else {
			// Without S3, recordings are only kept for streamers who ask for DVR.
			ss.recordVOD = vod && ss.cli.S3Configured()
		}
		ss.vodChecked = time.Now()
	}
	dvr, _ := notif.Segment.DistributionPolicy.DVR()
	return recordingMode{vod: ss.recordVOD, dvr: dvr, publish: notif.Segment.DistributionPolicy.KeepsRecords()}
}

// setRecordingMode closes the current object when the next segment is recorded
// for something else. Runs in s3InOrder.
func (ss *StreamSession) setRecordingMode(ctx context.Context, u liveRecorder, mode recordingMode) {
	was := ss.recording.Load()
	if was != nil && was.recordingMode == mode {
		return
	}
	if was != nil {
		if err := u.Cutover(ctx); err != nil {
			log.Error(ctx, "live recording: lost the object before a change of policy", "error", err)
		}
	}
	now := &sessionRecording{recordingMode: mode}
	if mode.publish {
		if was != nil && was.tracks != nil {
			now.tracks = was.tracks
		} else {
			now.tracks = ss.recordings.NewLiveTracks(ss.repoDID)
		}
	}
	ss.recording.Store(now)
	ss.recordingCut = time.Now()
}

// sessionRecording is what the current recording object is for, and the track
// records it goes into.
type sessionRecording struct {
	recordingMode
	tracks *vod.LiveTracks
}

// sessionRecorder indexes recording objects, and hands completed ones to the
// tracks they extend.
type sessionRecorder struct {
	ss          *StreamSession
	trackID     uint32
	isRendition bool
}

func (r sessionRecorder) RecordStart(ctx context.Context, userDID, bucket, key, livestreamURI string, started time.Time) (string, error) {
	rec := r.ss.recording.Load()
	return r.ss.statefulDB.RecordStartForTrack(ctx, userDID, bucket, key, livestreamURI, started, rec != nil && !rec.vod, r.trackID, r.isRendition)
}

func (r sessionRecorder) RecordComplete(ctx context.Context, id string, parts int32, size int64, segments []s3.RecordedSegment) error {
	if err := r.ss.statefulDB.RecordComplete(ctx, id, parts, size, segments); err != nil {
		return err
	}
	if rec := r.ss.recording.Load(); rec != nil && rec.tracks != nil {
		r.ss.extendTracks(ctx, rec.tracks, id)
	}
	return nil
}

func (r sessionRecorder) RecordAbort(ctx context.Context, id string) error {
	return r.ss.statefulDB.RecordAbort(ctx, id)
}

// extendTracks publishes the longer tracks a completed object makes, after
// those of every earlier object, without holding the recorder up.
func (ss *StreamSession) extendTracks(ctx context.Context, tracks *vod.LiveTracks, objectID string) {
	ss.s3Mu.Lock()
	defer ss.s3Mu.Unlock()
	prev, done := ss.tracksPrev, make(chan struct{})
	ss.tracksPrev = done
	go func() {
		defer close(done)
		if prev != nil {
			<-prev
		}
		if err := tracks.Add(ctx, objectID); err != nil {
			log.Error(ctx, "failed to publish the live recording's tracks; they go with the next object", "streamer", ss.repoDID, "error", err)
		}
	}()
}

// flushRecording completes the current object and publishes the tracks it
// extends, so what was streamed up to now can be read back.
func (ss *StreamSession) flushRecording(ctx context.Context) error {
	cut := make(chan error, 1)
	if !ss.s3InOrder(ctx, nil, func(ctx context.Context, u liveRecorder, _ []byte) error {
		ss.recordingCut = time.Now()
		err := u.Cutover(ctx)
		cut <- err
		return err
	}) {
		return nil
	}
	select {
	case err := <-cut:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	return ss.waitTracks(ctx)
}

func (ss *StreamSession) waitTracks(ctx context.Context) error {
	ss.s3Mu.Lock()
	last := ss.tracksPrev
	ss.s3Mu.Unlock()
	if last == nil {
		return nil
	}
	select {
	case <-last:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// recordingLivestreamURI returns the URI of the place.stream.livestream record
// notif was signed under, which tags it in the recording so that finalizing a
// livestream selects exactly its own segments. A segment's manifest takes the
// repo's latest livestream, so when one brings a record the recording hasn't
// seen (each "update livestream" mints one, a chapter), that record is still
// the latest. Segments signed before the change keep the previous URI.
func (ss *StreamSession) recordingLivestreamURI(ctx context.Context, notif *media.NewSegmentNotification) string {
	ls := notif.Metadata.Livestream
	if ls == nil || reflect.DeepEqual(ls, ss.s3Livestream) {
		return ss.s3LivestreamURI
	}
	latest, err := ss.mod.GetLatestLivestreamForRepo(notif.Segment.RepoDID)
	if err != nil || latest == nil {
		log.Warn(ctx, "live recording: failed to resolve the segment's livestream; tagging it with the previous one", "error", err)
		return ss.s3LivestreamURI
	}
	ss.s3Livestream, ss.s3LivestreamURI = ls, latest.URI
	return latest.URI
}

// s3Cutover completes the current live-recording object so it's immediately
// finalize-able. Called when a segment arrives that is not part of a live
// (published) stream — i.e. the livestream just ended, or hasn't started — so
// the recording is closed out promptly rather than lingering un-completed until
// stream teardown.
func (ss *StreamSession) s3Cutover(ctx context.Context) {
	ss.s3InOrder(ctx, nil, func(ctx context.Context, u liveRecorder, _ []byte) error {
		err := u.Cutover(ctx)
		// What comes next is another recording.
		ss.recording.Store(nil)
		return err
	})
}

// s3Close puts recording down, flushing the current object so finalize can
// find it: the record role's stop, whether the session ended or another
// node took the job over. Segments already handed to the recording go in
// first.
func (ss *StreamSession) s3Close(ctx context.Context) {
	ss.s3Mu.Lock()
	u := ss.s3Uploader
	ss.s3Uploader = nil
	ss.s3Mu.Unlock()
	if u == nil {
		return
	}
	ss.s3Pending.Wait()
	// the session context may already be canceled, so we need a new one
	err := u.Close(context.Background())
	if err != nil {
		log.Error(ctx, "error closing live recording", "error", err)
	}
	if err := ss.waitTracks(context.Background()); err != nil {
		log.Error(ctx, "error publishing the live recording's last tracks", "error", err)
	}
}
