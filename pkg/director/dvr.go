package director

import (
	"context"
	"errors"
	"time"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/statedb"
)

const (
	// dvrCutoverEvery is how often the recording of a stream with DVR starts a
	// new object, and so how often its track records are updated.
	dvrCutoverEvery = 30 * time.Second
	// dvrSweepEvery is how often recordings that are over are tidied up.
	dvrSweepEvery = 15 * time.Second
	// recordingIdle is how long without a new object ends a recording.
	recordingIdle = 4 * dvrCutoverEvery
	// recordingGrace is how long the objects of a finished DVR recording, and
	// the older versions of its tracks, stay for players still using them.
	recordingGrace = time.Hour
)

func (d *Director) sweepRecordingsLoop(ctx context.Context) error {
	ticker := time.NewTicker(dvrSweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.sweepRecordings(ctx)
		}
	}
}

// sweepRecordings finishes recordings that have ended, however they did, and
// deletes what was only recorded for DVR once nobody can rewind to it.
func (d *Director) sweepRecordings(ctx context.Context) {
	if d.recordings == nil {
		return
	}
	each := func(what string, list func(context.Context, time.Time) ([]statedb.RecordedTrack, error), before time.Time, do func(context.Context, string, string) error) {
		sessions, err := list(ctx, before)
		if err != nil {
			log.Warn(ctx, "recording sweep failed", "step", what, "error", err)
			return
		}
		for _, s := range sessions {
			if err := do(ctx, s.RepoDID, s.Session); err != nil {
				log.Warn(ctx, "recording sweep failed", "step", what, "streamer", s.RepoDID, "session", s.Session, "error", err)
			}
		}
	}
	now := time.Now().UTC()
	each("finish", d.statefulDB.IdleRecordedSessions, now.Add(-recordingIdle), d.recordings.Finish)
	each("drop objects", d.statefulDB.EndedRecordedSessions, now.Add(-recordingGrace), d.recordings.DropObjects)

	repos, err := d.statefulDB.ListCompletedDVROnlyRepos(ctx)
	if err != nil {
		log.Warn(ctx, "recording sweep failed", "step", "expire", "error", err)
		return
	}
	for _, did := range repos {
		window := recordingGrace // DVR is off, or was when this was recorded
		if enabled, seconds := streamerDVRPolicy(ctx, d.mod, did); enabled && seconds > 0 {
			window = time.Duration(seconds) * time.Second
		}
		if err := expireDVRObjects(ctx, d.statefulDB, d.vodStore, did, now.Add(-window)); err != nil {
			log.Warn(ctx, "recording sweep failed", "step", "expire", "streamer", did, "error", err)
		}
	}
}

// streamerDVRPolicy is the DVR policy a streamer has now, from their metadata
// configuration.
func streamerDVRPolicy(ctx context.Context, mod model.Model, did string) (enabled bool, windowSeconds int64) {
	var policy localdb.DistributionPolicy
	if meta, err := mod.GetMetadataConfiguration(ctx, did); err == nil && meta != nil {
		if cfg, err := meta.ToStreamplaceMetadataConfiguration(); err == nil && cfg.DistributionPolicy != nil {
			policy.DVREnabled, policy.DVRWindowSeconds = cfg.DistributionPolicy.DvrEnabled, cfg.DistributionPolicy.DvrWindowSeconds
		}
	}
	return policy.DVR()
}

// expireDVRObjects deletes did's objects recorded only for DVR, and not part of
// a published recording, whose last segment started before cutoff.
func expireDVRObjects(ctx context.Context, state *statedb.StatefulDB, store blob.Store, did string, cutoff time.Time) error {
	unlock, err := state.GetNamedLock(statedb.StreamMediaLock(did))
	if err != nil {
		return err
	}
	defer unlock()
	objs, err := state.ListCompletedS3SegmentsForRepo(ctx, did)
	if err != nil {
		return err
	}
	for _, obj := range objs {
		if !obj.DVROnly || obj.Session != "" || len(obj.Segments) == 0 || obj.Segments[len(obj.Segments)-1].StartMs >= cutoff.UnixMilli() {
			continue
		}
		// The object first: without its row, a later sweep wouldn't find it.
		if err := store.Delete(ctx, obj.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return err
		}
		if err := state.DeleteS3SegmentIfKey(ctx, obj.ID, obj.Key); err != nil && !errors.Is(err, statedb.ErrStaleS3Segment) {
			return err
		}
	}
	return nil
}
