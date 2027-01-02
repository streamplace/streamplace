package statedb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/ingdasl"
)

// StreamMediaLock names the lock held while a streamer's recordings, and the
// records of them, change.
func StreamMediaLock(did string) string { return "stream-media:" + did }

// RecordedTrack is an ing.dasl.muxl.track record this node keeps in a
// streamer's repo for a stretch of their livestream: the whole of one ingest
// session (DVR), whose content grows until it ends, or just a clip.
type RecordedTrack struct {
	URI     string `gorm:"column:uri;primarykey"`
	RepoDID string `gorm:"column:repo_did;index:idx_recorded_tracks_repo_end,priority:1"`
	// Session groups the tracks of one recording.
	Session     string `gorm:"column:session;index"`
	TrackID     uint32 `gorm:"column:track_id"`
	IsRendition bool   `gorm:"column:is_rendition;default:false"`
	// CID is the track's content. RecordCID is the record's, empty until it is
	// published, and PublishedCID the content that record names.
	CID          string `gorm:"column:cid;index"`
	RecordCID    string `gorm:"column:record_cid"`
	PublishedCID string `gorm:"column:published_cid"`
	Type         string `gorm:"column:type"`
	// Group is the track's alternate group: the main mix has the lowest.
	Group uint32 `gorm:"column:alternate_group"`
	// Track describes the content, as a vod.recordedTrack.
	Track string `gorm:"column:track"`
	// BaseTicks is the decode time the track's timeline counts from.
	BaseTicks uint64 `gorm:"column:base_ticks"`
	// StartMs and EndMs are the wall-clock time the track covers.
	StartMs   int64      `gorm:"column:start_ms"`
	EndMs     int64      `gorm:"column:end_ms;index:idx_recorded_tracks_repo_end,priority:2"`
	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
	EndedAt   *time.Time `gorm:"column:ended_at;index"`
}

// RecordedTrackPart is what one recording object added to a track. The track's
// content up to and including part Seq has the CID the part holds, so every
// version of a growing track stays readable by its CID.
type RecordedTrackPart struct {
	TrackURI string `gorm:"column:track_uri;primarykey"`
	Seq      int    `gorm:"column:seq;primarykey;autoIncrement:false"`
	CID      string `gorm:"column:cid;index"`
	Size     int64  `gorm:"column:size"` // of the track up to and including this part
	ObjectID string `gorm:"column:object_id;index"`
	// Segments is the part's gzipped []vod.recordedSegment.
	Segments []byte `gorm:"column:segments"`
}

// SaveRecordedTracks stores tracks and the parts added to them.
func (state *StatefulDB) SaveRecordedTracks(ctx context.Context, tracks []*RecordedTrack, parts []RecordedTrackPart) error {
	return state.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, t := range tracks {
			if err := tx.Save(t).Error; err != nil {
				return err
			}
		}
		if len(parts) == 0 {
			return nil
		}
		return tx.Save(&parts).Error
	})
}

// DeleteRecordedTrackParts forgets the parts of a session's tracks.
func (state *StatefulDB) DeleteRecordedTrackParts(ctx context.Context, session string) error {
	db := state.DB.WithContext(ctx)
	uris := db.Model(&RecordedTrack{}).Select("uri").Where("session = ?", session)
	return db.Where("track_uri IN (?)", uris).Delete(&RecordedTrackPart{}).Error
}

// DeleteRecordedTrack forgets a track.
func (state *StatefulDB) DeleteRecordedTrack(ctx context.Context, uri string) error {
	db := state.DB.WithContext(ctx)
	if err := db.Where("track_uri = ?", uri).Delete(&RecordedTrackPart{}).Error; err != nil {
		return err
	}
	return db.Where("uri = ?", uri).Delete(&RecordedTrack{}).Error
}

// RecordedTracksForSession returns one recording's tracks in track ID order.
func (state *StatefulDB) RecordedTracksForSession(ctx context.Context, session string) ([]*RecordedTrack, error) {
	var out []*RecordedTrack
	err := state.DB.WithContext(ctx).Where("session = ?", session).Order("session, is_rendition, track_id").Find(&out).Error
	return out, err
}

// RecordedTracksInRange returns repoDID's tracks that cover any of [from, to).
func (state *StatefulDB) RecordedTracksInRange(ctx context.Context, repoDID string, from, to time.Time) ([]*RecordedTrack, error) {
	var out []*RecordedTrack
	err := state.DB.WithContext(ctx).
		Where("repo_did = ? AND start_ms < ? AND end_ms > ?", repoDID, to.UnixMilli(), from.UnixMilli()).
		Order("session, is_rendition, track_id").Find(&out).Error
	return out, err
}

// RecordedTracksByCID returns the published records of the given contents.
func (state *StatefulDB) RecordedTracksByCID(ctx context.Context, repoDID string, cids []string) ([]*RecordedTrack, error) {
	var out []*RecordedTrack
	err := state.DB.WithContext(ctx).Where("repo_did = ? AND cid IN ? AND published_cid = cid", repoDID, cids).Find(&out).Error
	return out, err
}

// LiveAudioTrack is the published main audio track of the recording being made of
// repoDID's stream, or nil.
func (state *StatefulDB) LiveAudioTrack(ctx context.Context, repoDID string) (*RecordedTrack, error) {
	var out []*RecordedTrack
	err := state.DB.WithContext(ctx).
		Where("repo_did = ? AND type = 'audio' AND ended_at IS NULL AND record_cid <> ''", repoDID).
		Order("session DESC, alternate_group, track_id").Limit(1).Find(&out).Error
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}

// IdleRecordedSessions lists recordings nothing has been added to since before
// that nobody has ended yet, by streamer.
func (state *StatefulDB) IdleRecordedSessions(ctx context.Context, before time.Time) ([]RecordedTrack, error) {
	return state.recordedSessions(ctx, "ended_at IS NULL AND updated_at < ?", before)
}

// EndedRecordedSessions lists recordings that ended before a time and still
// have parts, or objects that were only recorded for DVR.
func (state *StatefulDB) EndedRecordedSessions(ctx context.Context, before time.Time) ([]RecordedTrack, error) {
	return state.recordedSessions(ctx, `ended_at < ? AND (uri IN (SELECT track_uri FROM recorded_track_parts)
		OR session IN (SELECT session FROM s3_segments WHERE dvr_only AND session <> ''))`, before)
}

func (state *StatefulDB) recordedSessions(ctx context.Context, where string, args ...any) ([]RecordedTrack, error) {
	var out []RecordedTrack
	err := state.DB.WithContext(ctx).Model(&RecordedTrack{}).
		Where(where, args...).Distinct("session", "repo_did").Find(&out).Error
	return out, err
}

// RecordedTrackVersion finds the track that has, or while it grew had, the
// content cid, and the parts that content is made of. It returns a nil track
// for any other CID.
func (state *StatefulDB) RecordedTrackVersion(ctx context.Context, cid string) (*RecordedTrack, []RecordedTrackPart, error) {
	db := state.DB.WithContext(ctx)
	var last RecordedTrackPart
	err := db.Where("cid = ?", cid).First(&last).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find track version %s: %w", cid, err)
	}
	var track RecordedTrack
	if err := db.Where("uri = ?", last.TrackURI).First(&track).Error; err != nil {
		return nil, nil, fmt.Errorf("get track %s: %w", last.TrackURI, err)
	}
	var parts []RecordedTrackPart
	if err := db.Where("track_uri = ? AND seq <= ?", last.TrackURI, last.Seq).Order("seq").Find(&parts).Error; err != nil {
		return nil, nil, fmt.Errorf("get parts of track %s: %w", last.TrackURI, err)
	}
	return &track, parts, nil
}

// TagS3SegmentSession records which recording an object belongs to.
func (state *StatefulDB) TagS3SegmentSession(ctx context.Context, id, session string) error {
	return state.DB.WithContext(ctx).Model(&S3Segment{}).Where("id = ?", id).UpdateColumn("session", session).Error
}

// S3SegmentsForSession lists the objects of one recording in order.
func (state *StatefulDB) S3SegmentsForSession(ctx context.Context, session string) ([]S3Segment, error) {
	var out []S3Segment
	err := state.DB.WithContext(ctx).Where("session = ?", session).Order("started_at ASC, is_rendition ASC, track_id ASC").Find(&out).Error
	return out, err
}

// IndexOwnTrack takes a track record this node just wrote into the index.
func (state *StatefulDB) IndexOwnTrack(ctx context.Context, rec *ingdasl.MuxlTrack, uri, cid string, data []byte) error {
	if state.model == nil {
		return nil
	}
	return state.model.UpsertMuxlTrack(ctx, *rec, syntax.ATURI(uri), cid, data)
}

// MediaTrackOwners lists the accounts with an indexed track record that names a
// blob.
func (state *StatefulDB) MediaTrackOwners(ctx context.Context, cid string) ([]string, error) {
	if state.model == nil {
		return nil, nil
	}
	tracks, err := state.model.GetMediaTracksByBlob(ctx, cid)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range tracks {
		if !slices.Contains(out, t.RepoDID) {
			out = append(out, t.RepoDID)
		}
	}
	return out, nil
}
