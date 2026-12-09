package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	glex "github.com/streamplace/glex/runtime"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

// Video is the indexed view of a place.stream.video record. Every
// non-identity field — title, duration, source, etc — lives inside
// the CBOR Record blob; callers decode it via ToRecord (or rely on
// the getters that return placestream.Video directly). Only
// indexed fields and the URI/CID identity earn their own column.
type Video struct {
	URI               string    `gorm:"primaryKey;column:uri"`
	CID               string    `gorm:"column:cid"`
	RepoDID           string    `gorm:"column:repo_did;index:idx_videos_repo_indexed,priority:1"`
	SourceStreamerDID string    `gorm:"column:source_streamer_did;index:idx_videos_source_streamer"`
	Record            []byte    `gorm:"column:record"`
	IndexedAt         time.Time `gorm:"column:indexed_at;index:idx_videos_repo_indexed,priority:2"`
}

// ToRecord decodes the stored CBOR into the typed lexicon struct.
func (v *Video) ToRecord() (placestream.Video, error) {
	var video placestream.Video
	if err := glex.DecodeCBOR(v.Record, &video); err != nil {
		return placestream.Video{}, fmt.Errorf("decode video record: %w", err)
	}
	return video, nil
}

func (m *DBModel) signingKeyOwnerDID(signingKey string) string {
	var repoDIDs []string
	if err := m.DB.Model(&SigningKey{}).Where("did = ? AND repo_did != ''", signingKey).Distinct("repo_did").Pluck("repo_did", &repoDIDs).Error; err != nil || len(repoDIDs) != 1 {
		return ""
	}
	return repoDIDs[0]
}

func (m *DBModel) deriveTrackSigningStreamerDID(rec placestream.Video, repoDID string) string {
	if rec.Source.MediaDefs_SourceTracks == nil {
		return ""
	}
	isClip := rec.IsClip != nil && *rec.IsClip
	for _, trackRef := range rec.Source.MediaDefs_SourceTracks.Tracks {
		tr, terr := m.GetMediaTrackByURI(context.Background(), trackRef.Uri)
		if terr != nil || tr == nil || tr.Track.MediaDefs_MuxlTrack == nil {
			continue
		}
		sk := tr.Track.MediaDefs_MuxlTrack.SigningKey
		if sk == nil || *sk == "" {
			continue
		}
		if ownerDID := m.signingKeyOwnerDID(*sk); ownerDID != "" && (ownerDID != repoDID || isClip) {
			return ownerDID
		}
		if isClip {
			if ok, _ := m.HasRepoSigningKey(*sk, repoDID); ok {
				return repoDID
			}
		}
	}
	return ""
}

func (m *DBModel) deriveClipSourceStreamerDID(rec placestream.Video, repoDID string) string {
	if rec.Source.MediaDefs_SourceClip != nil {
		parentURI, err := syntax.ParseATURI(rec.Source.MediaDefs_SourceClip.Video)
		if err == nil {
			var parentRow Video
			if perr := m.DB.Select("source_streamer_did").Where("uri = ?", parentURI.String()).First(&parentRow).Error; perr == nil && parentRow.SourceStreamerDID != "" {
				return parentRow.SourceStreamerDID
			}
			if did, derr := parentURI.Authority().AsDID(); derr == nil {
				return did.String()
			}
			if repo, rerr := m.GetRepoByHandleOrDID(parentURI.Authority().String()); rerr == nil && repo != nil {
				return repo.DID
			}
		}
	}
	if rec.Source.MediaDefs_SourceTracks != nil {
		if signedDID := m.deriveTrackSigningStreamerDID(rec, repoDID); signedDID != "" {
			return signedDID
		}
		isClip := rec.IsClip != nil && *rec.IsClip
		for _, c := range rec.Connections {
			if c.Video_Connection == nil || c.Video_Connection.Ref == nil {
				continue
			}
			connURI, err := syntax.ParseATURI(c.Video_Connection.Ref.Uri)
			if err != nil || connURI.Collection().String() != "place.stream.livestream" {
				continue
			}
			if did, derr := connURI.Authority().AsDID(); derr == nil && (did.String() != repoDID || isClip) {
				return did.String()
			}
		}
	}
	return ""
}

func (m *DBModel) UpsertVideo(ctx context.Context, rec placestream.Video, aturi syntax.ATURI) error {
	return m.UpsertClipVideo(ctx, rec, aturi, "")
}

func (m *DBModel) UpsertClipVideo(ctx context.Context, rec placestream.Video, aturi syntax.ATURI, sourceStreamerDID string) error {
	repoDID, err := aturi.Authority().AsDID()
	if err != nil {
		return fmt.Errorf("invalid ATURI authority: %w", err)
	}
	cid, err := spid.GetCID(&rec)
	if err != nil {
		return fmt.Errorf("get video CID: %w", err)
	}
	var buf bytes.Buffer
	if err := rec.MarshalCBOR(&buf); err != nil {
		return fmt.Errorf("marshal video record: %w", err)
	}
	if sourceStreamerDID == "" && rec.Source.MediaDefs_SourceTracks != nil {
		sourceStreamerDID = m.deriveTrackSigningStreamerDID(rec, repoDID.String())
		if sourceStreamerDID == "" {
			var existing Video
			if eerr := m.DB.WithContext(ctx).Select("source_streamer_did").Where("uri = ?", aturi.String()).First(&existing).Error; eerr == nil {
				sourceStreamerDID = existing.SourceStreamerDID
			}
		}
	}
	if sourceStreamerDID == "" {
		sourceStreamerDID = m.deriveClipSourceStreamerDID(rec, repoDID.String())
	}
	if sourceStreamerDID == "" {
		var existing Video
		if eerr := m.DB.WithContext(ctx).Select("source_streamer_did").Where("uri = ?", aturi.String()).First(&existing).Error; eerr == nil {
			sourceStreamerDID = existing.SourceStreamerDID
		}
	}
	v := &Video{
		URI:               aturi.String(),
		CID:               cid.String(),
		RepoDID:           repoDID.String(),
		SourceStreamerDID: sourceStreamerDID,
		Record:            buf.Bytes(),
		IndexedAt:         aqtime.FromTime(time.Now().UTC()).Time().UTC(),
	}
	return m.DB.WithContext(ctx).Save(v).Error
}

func (m *DBModel) DeleteVideo(ctx context.Context, uri string) error {
	return m.DB.WithContext(ctx).Where("uri = ?", uri).Delete(&Video{}).Error
}

func (m *DBModel) GetVideoRowByURI(ctx context.Context, uri string) (*Video, error) {
	var v Video
	err := m.DB.WithContext(ctx).Where("uri = ?", uri).First(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get video row by uri: %w", err)
	}
	return &v, nil
}

func (m *DBModel) GetVideosForRepos(ctx context.Context, repoDIDs []string) ([]*Video, error) {
	if len(repoDIDs) == 0 {
		return nil, nil
	}
	var out []*Video
	if err := m.DB.WithContext(ctx).Where("repo_did IN ?", repoDIDs).Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list videos for repos: %w", err)
	}
	return out, nil
}

func (m *DBModel) GetVideoByURI(ctx context.Context, uri string) (*placestream.Video, error) {
	var v Video
	err := m.DB.WithContext(ctx).Where("uri = ?", uri).First(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get video by uri: %w", err)
	}
	rec, err := v.ToRecord()
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// GetVideoView is the hydrated read path for place.stream.media.getVideo:
// the video record, its author (DID + handle), and a summary of every
// indexed place.stream.media.viewCount record for the video. Returns
// (nil, nil) when no video matches the URI so callers can surface a
// 404 without inspecting any model types.
func (m *DBModel) GetVideoView(ctx context.Context, uri string) (*placestream.MediaGetVideo_VideoView, error) {
	var row Video
	err := m.DB.WithContext(ctx).Where("uri = ?", uri).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get video by uri: %w", err)
	}
	rec, err := row.ToRecord()
	if err != nil {
		return nil, err
	}

	author := appbsky.ActorDefs_ProfileViewBasic{Did: row.RepoDID}
	repo, err := m.GetRepo(row.RepoDID)
	if err != nil {
		return nil, fmt.Errorf("hydrate author repo: %w", err)
	}
	if repo != nil {
		author.Handle = repo.Handle
	}

	summary, err := m.viewCountSummary(ctx, uri)
	if err != nil {
		return nil, err
	}

	likeCount, err := m.GetLikeCount(ctx, uri)
	if err != nil {
		return nil, fmt.Errorf("get like count: %w", err)
	}

	tracks := []placestream.MediaTrack_TrackView{}
	sourceTracks := rec.Source.MediaDefs_SourceTracks
	trackAuthor := author
	if sourceTracks == nil && rec.Source.MediaDefs_SourceClip != nil {
		if parentRec, err := m.GetVideoByURI(ctx, rec.Source.MediaDefs_SourceClip.Video); err == nil && parentRec != nil {
			sourceTracks = parentRec.Source.MediaDefs_SourceTracks
			if parentURI, perr := syntax.ParseATURI(rec.Source.MediaDefs_SourceClip.Video); perr == nil {
				parentDID := parentURI.Authority().String()
				trackAuthor = appbsky.ActorDefs_ProfileViewBasic{Did: parentDID}
				if parentRepo, rerr := m.GetRepo(parentDID); rerr == nil && parentRepo != nil {
					trackAuthor.Handle = parentRepo.Handle
				}
			}
		}
	}
	if sourceTracks != nil {
		for _, track := range sourceTracks.Tracks {
			t, err := m.GetMediaTrackByURI(ctx, track.Uri)
			if err != nil {
				return nil, fmt.Errorf("get media track by uri: %w", err)
			}
			if t == nil {
				continue
			}
			cid, err := spid.GetCID(t)
			if err != nil {
				return nil, fmt.Errorf("get cid: %w", err)
			}
			tracks = append(tracks, placestream.MediaTrack_TrackView{
				Record: &glex.LexiconTypeDecoder{Val: t},
				Uri:    track.Uri,
				Cid:    cid.String(),
				Author: trackAuthor,
			})
		}
	}

	sourceStreamer := row.SourceStreamerDID
	if sourceStreamer == "" {
		sourceStreamer = m.deriveClipSourceStreamerDID(rec, row.RepoDID)
	}
	var sourceStreamerPtr *string
	if sourceStreamer != "" {
		sourceStreamerPtr = &sourceStreamer
	}

	return &placestream.MediaGetVideo_VideoView{
		Uri:               row.URI,
		Cid:               row.CID,
		Author:            author,
		Record:            &glex.LexiconTypeDecoder{Val: &rec},
		ViewCounts:        summary,
		LikeCount:         likeCount,
		Tracks:            tracks,
		SourceStreamerDid: sourceStreamerPtr,
	}, nil
}

// GetLatestVideosForRepo returns the most recent N video rows by a
// given repo. Model rows (not decoded records) so the caller has
// URI/CID identity for each entry; call ToRecord on a row to decode.
func (m *DBModel) GetLatestVideosForRepo(ctx context.Context, repoDID string, limit int) ([]*Video, error) {
	if limit <= 0 {
		limit = 25
	}
	var out []*Video
	err := m.DB.WithContext(ctx).
		Where("repo_did = ?", repoDID).
		Where("NOT EXISTS (SELECT 1 FROM clip_gates WHERE clip_gates.hidden_clip = videos.uri AND clip_gates.repo_did = videos.source_streamer_did)").
		Order("indexed_at DESC").
		Limit(limit).
		Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list videos for repo: %w", err)
	}
	return out, nil
}

func backfillVideoSourceStreamers(ctx context.Context, m *DBModel) error {
	var rows []Video
	if err := m.DB.WithContext(ctx).Where("source_streamer_did = '' OR source_streamer_did IS NULL").Find(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		rec, err := rows[i].ToRecord()
		if err != nil {
			continue
		}
		if src := m.deriveClipSourceStreamerDID(rec, rows[i].RepoDID); src != "" {
			if err := m.DB.WithContext(ctx).Model(&Video{}).Where("uri = ?", rows[i].URI).Update("source_streamer_did", src).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
