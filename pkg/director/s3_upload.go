package director

import (
	"context"
	"fmt"
	"reflect"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/s3"
)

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
func (ss *StreamSession) startS3Upload(ctx context.Context, repoDID string) error {
	record, err := ss.shouldRecordLivestream(ctx, repoDID)
	if err != nil {
		return err
	}
	if !record {
		// Info, not Debug: this fires once per stream session, and it's the
		// answer to "why does this streamer have no recording?" — a question
		// that once cost a production debugging session at Debug level.
		log.Log(ctx, "live recording disabled for streamer (not in VOD beta, or recording turned off in settings)", "repoDID", repoDID)
		return errRoleDeclined
	}
	cfg := ss.cli.S3Config()
	// live-rec/ namespaces the in-progress livestream recordings away from the
	// finalized VOD blobs (blobs/) and anything else in the bucket.
	keyPrefix := liveRecPrefix + repoDID + "/"
	u := s3.NewS3Uploader(cfg, repoDID, keyPrefix, s3.DefaultCutoverEvery, ss.statefulDB)
	// The object being uploaded can't be read back until it completes, so
	// hold the stream's segments in memory that long for clips to draw on.
	ss.mm.RetainSegments(repoDID, s3.MaxOpenObjectAge)
	ss.s3Mu.Lock()
	ss.s3Uploader = u
	ss.s3Mu.Unlock()
	log.Log(ctx, "S3 upload enabled", "bucket", ss.cli.S3Bucket, "endpoint", ss.cli.S3Endpoint, "repoDID", repoDID)
	return nil
}

// s3InOrder applies op to the live recording, if there is one, after every
// earlier S3 operation of the session. prepare runs right away, so archive
// copies waiting on their captions overlap instead of adding up. Nothing is
// skipped: op runs even after the session is cancelled, and s3Close lets it
// finish before it closes that recording. NewSegment, the only caller, runs
// on the director's dispatch goroutine, which orders s3Prev.
func (ss *StreamSession) s3InOrder(ctx context.Context, prepare func(context.Context) []byte, op func(context.Context, *s3.S3Uploader, []byte) error) {
	ss.s3Mu.Lock()
	u := ss.s3Uploader
	if u == nil {
		ss.s3Mu.Unlock()
		return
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
}

func (ss *StreamSession) s3Upload(ctx context.Context, notif *media.NewSegmentNotification) {
	// notif.ArchiveCopy is the bare canonical segment (with its captions laid
	// out again for the recording, which can take seconds); it concatenates
	// directly (the S3 uploader synthesizes one init and prepends it per object).
	uri := ss.recordingLivestreamURI(ctx, notif)
	start := notif.Segment.StartTime
	ss.s3InOrder(ctx, notif.ArchiveCopy, func(ctx context.Context, u *s3.S3Uploader, seg []byte) error {
		return u.AddSegment(ctx, seg, start, uri)
	})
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
	ss.s3InOrder(ctx, nil, func(ctx context.Context, u *s3.S3Uploader, _ []byte) error {
		return u.Cutover(ctx)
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
		log.Error(ctx, "error closing S3 upload", "error", err)
	}
}
