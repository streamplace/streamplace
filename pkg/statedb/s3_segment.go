package statedb

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"stream.place/streamplace/pkg/s3"
)

// ErrStaleS3Segment indicates an S3Segment row's object key changed concurrently.
var ErrStaleS3Segment = errors.New("s3 segment object modified concurrently")

type S3Segment struct {
	ID      string `gorm:"column:id;primarykey"`
	RepoDID string `gorm:"column:user_did;index;index:idx_s3_segments_user_started,priority:1;not null"`
	// LivestreamURI ties this object to the place.stream.livestream it was
	// recorded for, so live-to-VOD finalize can enumerate exactly the objects
	// of one stream. May be empty for objects started before the URI was known.
	LivestreamURI string `gorm:"column:livestream_uri;index"`
	// DVROnly marks an object recorded for DVR and not for a VOD.
	DVROnly bool `gorm:"column:dvr_only;default:false"`
	// Session is the recording whose tracks the object is part of (see
	// RecordedTrack), if any.
	Session string `gorm:"column:session;index"`
	// TrackID is the single MP4 track ID stored in this object, or 0 for legacy
	// interleaved multi-track recording objects.
	TrackID uint32 `gorm:"column:track_id;default:0"`
	// IsRendition marks a station-transcoded video rendition recording object
	// (distinct from source video/audio/caption tracks).
	IsRendition bool   `gorm:"column:is_rendition;default:false"`
	Bucket      string `gorm:"column:bucket;not null"`
	Key         string `gorm:"column:key;not null"`
	URL         string `gorm:"column:url"`
	// StartedAt is the media start time of the object's earliest segment.
	// Segments can reach the uploader slightly out of start-time order, so
	// it's the first one queued until RecordComplete lowers it to the
	// earliest in the index.
	StartedAt   time.Time  `gorm:"column:started_at;index:idx_s3_segments_user_started,priority:2"`
	CompletedAt *time.Time `gorm:"column:completed_at"`
	// Segments indexes the object's segments, so a clip can range-read just
	// the ones it needs. Set on completion; empty for objects recorded before
	// the index existed, which clips skip.
	Segments  []s3.RecordedSegment `gorm:"column:segments;type:json;serializer:json"`
	Size      int64                `gorm:"column:size"`
	PartCount int32                `gorm:"column:part_count"`
	CreatedAt time.Time            `gorm:"column:created_at"`
	UpdatedAt time.Time            `gorm:"column:updated_at"`
}

func (s *S3Segment) TableName() string {
	return "s3_segments"
}

// RecordStart inserts a new S3Segment row at the start of a multipart upload
// and returns its ID. Implements s3.Recorder.
func (state *StatefulDB) RecordStart(ctx context.Context, repoDID, bucket, key, livestreamURI string, started time.Time) (string, error) {
	return state.RecordStartWithMode(ctx, repoDID, bucket, key, livestreamURI, started, false)
}

// RecordStartWithMode inserts a new S3Segment row tagged with whether it was recorded for DVR only.
func (state *StatefulDB) RecordStartWithMode(ctx context.Context, repoDID, bucket, key, livestreamURI string, started time.Time, dvrOnly bool) (string, error) {
	return state.RecordStartForTrack(ctx, repoDID, bucket, key, livestreamURI, started, dvrOnly, 0, false)
}

// RecordStartForTrack inserts a new S3Segment row for a single-track (trackID > 0)
// or legacy interleaved (trackID == 0) recording object.
func (state *StatefulDB) RecordStartForTrack(ctx context.Context, repoDID, bucket, key, livestreamURI string, started time.Time, dvrOnly bool, trackID uint32, isRendition bool) (string, error) {
	uu, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	seg := &S3Segment{
		ID:            uu.String(),
		RepoDID:       repoDID,
		LivestreamURI: livestreamURI,
		DVROnly:       dvrOnly,
		TrackID:       trackID,
		IsRendition:   isRendition,
		Bucket:        bucket,
		Key:           key,
		StartedAt:     started.UTC(),
	}
	if err := state.DB.WithContext(ctx).Create(seg).Error; err != nil {
		return "", err
	}
	return seg.ID, nil
}

// ListS3SegmentsForLivestream returns the completed S3 objects recorded for one
// livestream, ordered by StartedAt — i.e. the chronological byte order the
// objects must be concatenated in to reconstruct the stream. In-progress
// objects (CompletedAt == nil) are excluded; finalize runs after teardown, by
// which point every object of a finished stream has completed.
func (state *StatefulDB) ListS3SegmentsForLivestream(ctx context.Context, livestreamURI string) ([]S3Segment, error) {
	return state.ListS3SegmentsForLivestreams(ctx, []string{livestreamURI})
}

// ListS3SegmentsForLivestreams is ListS3SegmentsForLivestream over several
// livestream records at once, in one chronological order: a streamer who
// started a new livestream record mid-stream (a title change on some
// clients) split one recording across two records, and the VOD wants the
// objects of both in the order they were recorded.
func (state *StatefulDB) ListS3SegmentsForLivestreams(ctx context.Context, livestreamURIs []string) ([]S3Segment, error) {
	if len(livestreamURIs) == 0 {
		return nil, nil
	}
	var segs []S3Segment
	err := state.DB.WithContext(ctx).
		Where("livestream_uri IN ? AND completed_at IS NOT NULL AND NOT dvr_only", livestreamURIs).
		Order("started_at ASC, is_rendition ASC, track_id ASC").
		Find(&segs).Error
	if err != nil {
		return nil, err
	}
	return segs, nil
}

// ListAllS3SegmentsForLivestreams lists every completed S3Segment (both VOD and DVR-only)
// recorded under livestreamURIs in recording order, used to propagate redactions across copies.
func (state *StatefulDB) ListAllS3SegmentsForLivestreams(ctx context.Context, livestreamURIs []string) ([]S3Segment, error) {
	if len(livestreamURIs) == 0 {
		return nil, nil
	}
	var segs []S3Segment
	err := state.DB.WithContext(ctx).
		Where("livestream_uri IN ? AND completed_at IS NOT NULL", livestreamURIs).
		Order("started_at ASC, is_rendition ASC, track_id ASC").
		Find(&segs).Error
	if err != nil {
		return nil, err
	}
	return segs, nil
}

// ListS3SegmentsInRange returns repoDID's completed objects that may hold
// segments starting in [from, to], in recording order. An object's segments
// all start between its StartedAt and its CompletedAt, so this is a superset;
// callers pick the exact segments out of each object's index.
func (state *StatefulDB) ListS3SegmentsInRange(ctx context.Context, repoDID string, from, to time.Time) ([]S3Segment, error) {
	var segs []S3Segment
	err := state.DB.WithContext(ctx).
		Where("user_did = ? AND completed_at IS NOT NULL AND started_at <= ? AND completed_at >= ?", repoDID, to.UTC(), from.UTC()).
		Order("started_at ASC, is_rendition ASC, track_id ASC").
		Find(&segs).Error
	return segs, err
}

// LatestOpenS3Segment returns repoDID's most recently started object whose
// upload has not completed and that started at or after since, or nil.
func (state *StatefulDB) LatestOpenS3Segment(ctx context.Context, repoDID string, since time.Time) (*S3Segment, error) {
	var segs []S3Segment
	err := state.DB.WithContext(ctx).
		Where("user_did = ? AND completed_at IS NULL AND started_at >= ?", repoDID, since.UTC()).
		Order("started_at DESC").
		Limit(1).
		Find(&segs).Error
	if err != nil || len(segs) == 0 {
		return nil, err
	}
	return &segs[0], nil
}

// EarliestOpenSourceS3Segment returns repoDID's earliest still-open non-rendition
// recording object that started at or after since, or nil.
func (state *StatefulDB) EarliestOpenSourceS3Segment(ctx context.Context, repoDID string, since time.Time) (*S3Segment, error) {
	var segs []S3Segment
	err := state.DB.WithContext(ctx).
		Where("user_did = ? AND completed_at IS NULL AND NOT is_rendition AND started_at >= ?", repoDID, since.UTC()).
		Order("started_at ASC").
		Limit(1).
		Find(&segs).Error
	if err != nil || len(segs) == 0 {
		return nil, err
	}
	return &segs[0], nil
}

// RecordedSince reports whether any recording object of repoDID started at or
// after since.
func (state *StatefulDB) RecordedSince(ctx context.Context, repoDID string, since time.Time) (bool, error) {
	var ids []string
	err := state.DB.WithContext(ctx).Model(&S3Segment{}).
		Where("user_did = ? AND started_at >= ?", repoDID, since.UTC()).
		Limit(1).
		Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// CountOpenS3Segments counts the objects recorded for one livestream whose
// uploads have not completed yet.
func (state *StatefulDB) CountOpenS3Segments(ctx context.Context, livestreamURI string) (int64, error) {
	var n int64
	err := state.DB.WithContext(ctx).Model(&S3Segment{}).
		Where("livestream_uri = ? AND completed_at IS NULL AND NOT dvr_only", livestreamURI).
		Count(&n).Error
	return n, err
}

// RecordComplete marks an S3 multipart upload as completed and records the
// final part count, size and segment index. Implements s3.Recorder.
func (state *StatefulDB) RecordComplete(ctx context.Context, id string, parts int32, size int64, segments []s3.RecordedSegment) error {
	now := time.Now().UTC()
	row := S3Segment{CompletedAt: &now, Size: size, PartCount: parts, Segments: segments}
	cols := []string{"completed_at", "size", "part_count", "segments"}
	if len(segments) > 0 {
		earliest := segments[0].StartMs
		for _, seg := range segments[1:] {
			earliest = min(earliest, seg.StartMs)
		}
		row.StartedAt = time.UnixMilli(earliest).UTC()
		cols = append(cols, "started_at")
	}
	return state.DB.WithContext(ctx).Model(&S3Segment{ID: id}).Select(cols).Updates(&row).Error
}

// RecordAbort removes the row of an aborted S3 multipart upload: the object
// never comes into existence, so nothing should wait on it or read from it.
// Implements s3.Recorder.
func (state *StatefulDB) RecordAbort(ctx context.Context, id string) error {
	return state.DB.WithContext(ctx).Delete(&S3Segment{ID: id}).Error
}

// GetS3Segment fetches an S3Segment by ID. Returns (nil, nil) if not found.
func (state *StatefulDB) GetS3Segment(ctx context.Context, id string) (*S3Segment, error) {
	var seg S3Segment
	err := state.DB.WithContext(ctx).Where("id = ?", id).First(&seg).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &seg, nil
}

// FindS3SegmentAt locates the completed recording object key and byte range [off, off+size)
// holding repoDID's canonical segment with exact media start time startMs. When trackID > 0,
// single-track objects for trackID are preferred over legacy interleaved (trackID == 0) objects.
func (state *StatefulDB) FindS3SegmentAt(ctx context.Context, repoDID string, startMs int64, trackID uint32) (key string, off, size int64, ok bool, err error) {
	target := time.UnixMilli(startMs).UTC()
	objs, err := state.ListS3SegmentsInRange(ctx, repoDID, target, target)
	if err != nil {
		return "", 0, 0, false, err
	}
	findIn := func(wantTrack uint32) (string, int64, int64, bool) {
		for _, obj := range objs {
			if obj.TrackID != wantTrack {
				continue
			}
			var cur int64
			for _, seg := range obj.Segments {
				if seg.StartMs == startMs {
					return obj.Key, cur, seg.Size, true
				}
				cur += seg.Size
			}
		}
		return "", 0, 0, false
	}
	if trackID > 0 {
		if k, o, sz, found := findIn(trackID); found {
			return k, o, sz, true, nil
		}
	}
	if k, o, sz, found := findIn(0); found {
		return k, o, sz, true, nil
	}
	return "", 0, 0, false, nil
}

// ListCompletedDVROnlyRepos lists distinct repo DIDs that currently hold completed DVR-only recording objects.
func (state *StatefulDB) ListCompletedDVROnlyRepos(ctx context.Context) ([]string, error) {
	var repos []string
	err := state.DB.WithContext(ctx).
		Model(&S3Segment{}).
		Where("completed_at IS NOT NULL AND dvr_only").
		Distinct("user_did").
		Pluck("user_did", &repos).Error
	return repos, err
}

// ListCompletedS3SegmentsForRepo lists all completed recording objects for repoDID in recording order.
func (state *StatefulDB) ListCompletedS3SegmentsForRepo(ctx context.Context, repoDID string) ([]S3Segment, error) {
	var segs []S3Segment
	err := state.DB.WithContext(ctx).
		Where("user_did = ? AND completed_at IS NOT NULL", repoDID).
		Order("started_at ASC, is_rendition ASC, track_id ASC").
		Find(&segs).Error
	return segs, err
}

// CompareAndSwapS3SegmentObject atomically updates a completed S3Segment row only if its current Key still equals expectedOldKey.
func (state *StatefulDB) CompareAndSwapS3SegmentObject(ctx context.Context, id, expectedOldKey, newKey string, size int64, segments []s3.RecordedSegment) error {
	row := S3Segment{Key: newKey, Size: size, Segments: segments}
	cols := []string{"key", "size", "segments"}
	if len(segments) > 0 {
		earliest := segments[0].StartMs
		for _, seg := range segments[1:] {
			earliest = min(earliest, seg.StartMs)
		}
		row.StartedAt = time.UnixMilli(earliest).UTC()
		cols = append(cols, "started_at")
	}
	res := state.DB.WithContext(ctx).Model(&S3Segment{}).Where("id = ? AND key = ?", id, expectedOldKey).Select(cols).Updates(&row)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrStaleS3Segment
	}
	return nil
}

// DeleteS3SegmentIfKey removes a completed S3Segment row only if its current Key still equals expectedOldKey.
func (state *StatefulDB) DeleteS3SegmentIfKey(ctx context.Context, id, expectedOldKey string) error {
	res := state.DB.WithContext(ctx).Where("id = ? AND key = ?", id, expectedOldKey).Delete(&S3Segment{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrStaleS3Segment
	}
	return nil
}
