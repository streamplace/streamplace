package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	glex "github.com/streamplace/glex/runtime"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/moderation"
	"stream.place/streamplace/pkg/placestream"
)

type Livestream struct {
	URI        string    `json:"uri" gorm:"primaryKey;column:uri"`
	CID        string    `json:"cid" gorm:"column:cid"`
	CreatedAt  time.Time `json:"createdAt" gorm:"column:created_at;index:idx_repo_created,priority:2;index:idx_livestreams_created"`
	Livestream *[]byte   `json:"livestream"`
	RepoDID    string    `json:"repoDID" gorm:"column:repo_did;index:idx_repo_created,priority:1"`
	Repo       *Repo     `json:"repo,omitempty" gorm:"foreignKey:DID;references:RepoDID"`
	Post       *FeedPost `json:"post,omitempty" gorm:"foreignKey:CID;references:PostCID"`
	PostCID    string    `json:"postCID" gorm:"column:post_cid"`
	PostURI    string    `json:"postURI" gorm:"column:post_uri;index:idx_post_uri"`
}

func (ls *Livestream) ToLivestreamView() (*placestream.Livestream_LivestreamView, error) {
	if ls == nil || ls.Livestream == nil {
		return nil, fmt.Errorf("livestream record is nil")
	}
	var rec placestream.Livestream
	if err := glex.DecodeCBOR(*ls.Livestream, &rec); err != nil {
		return nil, fmt.Errorf("error decoding livestream record: %w", err)
	}
	rec.Tags = moderation.FilterTags(rec.Tags)
	postView := placestream.Livestream_LivestreamView{
		LexiconTypeID: "place.stream.livestream#livestreamView",
		Cid:           ls.CID,
		Uri:           ls.URI,
		Author: appbsky.ActorDefs_ProfileViewBasic{
			Did:    ls.RepoDID,
			Handle: ls.Repo.Handle,
		},
		Record:    &glex.LexiconTypeDecoder{Val: &rec},
		IndexedAt: time.Now().Format(time.RFC3339),
	}
	return &postView, nil
}

// CreateLivestream upserts a livestream record. It used to overwrite the row on
// every conflict, which meant a redelivered record -- the same bytes, the same
// CID -- rewrote the row and re-announced the stream on the bus. Now an
// unchanged record is a no-op and only a genuinely new version is stored.
func (m *DBModel) CreateLivestream(ctx context.Context, ls *Livestream) error {
	return createOrVerify(ctx, m, ls, map[string]any{"uri": ls.URI})
}

func (m *DBModel) GetLivestream(uri string) (*Livestream, error) {
	var livestream Livestream
	err := m.DB.
		Preload("Repo").
		Preload("Post").
		Where("uri = ?", uri).
		First(&livestream).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("error retrieving livestream by uri: %w", err)
	}
	return &livestream, nil
}

// GetLatestLivestreamForRepo returns the most recent livestream for a given repo DID
func (m *DBModel) GetLatestLivestreamForRepo(repoDID string) (*Livestream, error) {
	var livestream Livestream
	err := m.DB.
		Preload("Repo").
		Preload("Post").
		Where("repo_did = ?", repoDID).
		Order("created_at DESC").
		First(&livestream).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("error retrieving latest livestream: %w", err)
	}
	return &livestream, nil
}

// GetLivestreamsForRepoInRange returns all livestream records for repoDID whose active
// interval [created_at, min(ended_at, next.created_at)] overlaps [from, to], ordered chronologically.
func (m *DBModel) GetLivestreamsForRepoInRange(repoDID string, from, to time.Time) ([]Livestream, error) {
	var rows []Livestream
	err := m.DB.
		Preload("Repo").
		Preload("Post").
		Where("repo_did = ? AND created_at <= ?", repoDID, to.Add(5*time.Second)).
		Order("created_at DESC").
		Limit(50).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("error retrieving livestreams in range: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	// Reverse to chronological (ASC) order.
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	var out []Livestream
	for i := range rows {
		ls := &rows[i]
		start := ls.CreatedAt
		var end *time.Time
		if i+1 < len(rows) {
			nextStart := rows[i+1].CreatedAt
			end = &nextStart
		}
		if ls.Livestream != nil {
			var rec placestream.Livestream
			if derr := glex.DecodeCBOR(*ls.Livestream, &rec); derr == nil {
				if rec.CreatedAt != "" {
					if parsed, perr := time.Parse(time.RFC3339, rec.CreatedAt); perr == nil {
						start = parsed
					}
				}
				if rec.EndedAt != nil && *rec.EndedAt != "" {
					if parsed, perr := time.Parse(time.RFC3339, *rec.EndedAt); perr == nil {
						if end == nil || parsed.Before(*end) {
							end = &parsed
						}
					}
				}
			}
		}
		if start.After(to) {
			continue
		}
		if end != nil && end.Before(from) {
			continue
		}
		out = append(out, *ls)
	}
	if len(out) == 0 {
		out = append(out, rows[len(rows)-1])
	}
	return out, nil
}

func (m *DBModel) GetLivestreamByPostURI(postURI string) (*Livestream, error) {
	var livestream Livestream
	err := m.DB.
		Preload("Repo").
		Preload("Post").
		Where("post_uri = ?", postURI).
		First(&livestream).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("error retrieving livestream by postURI: %w", err)
	}
	return &livestream, nil
}

// Get the latest livestreams for a given list of repo DIDs
func (m *DBModel) GetLatestLivestreams(limit int, before *time.Time, dids []string) ([]Livestream, error) {
	var recentLivestreams []Livestream
	now := time.Now().UTC()

	if len(dids) == 0 {
		return []Livestream{}, nil
	}

	// Subquery to get the most recent livestream for each repo_did
	subQuery := m.DB.
		Table("livestreams").
		Select("MAX(created_at) as max_created_at, repo_did").
		Where("repo_did IN ?", dids).
		Group("repo_did")

	mainQuery := m.DB.
		Table("livestreams").
		Select("livestreams.*").
		Joins("JOIN (?) as sq ON livestreams.repo_did = sq.repo_did AND livestreams.created_at = sq.max_created_at", subQuery).
		Where("livestreams.repo_did IN ?", dids).
		Where("NOT EXISTS (?)", m.activeLabels(now).Select("1").
			Where("labels.uri IN (livestreams.uri, livestreams.repo_did) AND labels.val = ?", "!hide"))

	if before != nil {
		mainQuery = mainQuery.Where("livestreams.created_at < ?", *before)
	}

	mainQuery = mainQuery.
		Order("livestreams.created_at DESC").
		Limit(limit).
		Preload("Repo")

	err := mainQuery.Find(&recentLivestreams).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("error fetching recent livestreams: %w", err)
	}

	if len(recentLivestreams) == 0 {
		return nil, nil
	}

	return recentLivestreams, nil
}

type AnnouncedLivestreamsQuery struct {
	Limit int
	// Before and BeforePostCID are where the previous page ended.
	Before        time.Time
	BeforePostCID string
	// HiddenLabels on the account, livestream, or post leave it out.
	HiddenLabels []string
	// LatestOf, when non-nil, keeps only the latest livestream of each of these repos.
	LatestOf []string
}

// ListAnnouncedLivestreams returns livestreams announced by a Bluesky post of
// the streamer's own, newest first and at most one per post.
func (m *DBModel) ListAnnouncedLivestreams(ctx context.Context, q AnnouncedLivestreamsQuery) ([]Livestream, error) {
	newer := m.DB.Table("livestreams AS newer").Select("1").
		Where("newer.repo_did = livestreams.repo_did").
		Where("(newer.created_at, newer.uri) > (livestreams.created_at, livestreams.uri)")
	query := m.DB.WithContext(ctx).
		Where("(livestreams.created_at, livestreams.post_cid) < (?, ?)", q.Before.UTC(), q.BeforePostCID).
		Where("livestreams.post_uri LIKE 'at://' || livestreams.repo_did || '/app.bsky.feed.post/%'").
		Where("NOT EXISTS (?)", m.activeLabels(time.Now()).Select("1").
			Where("labels.uri IN (livestreams.repo_did, livestreams.uri, livestreams.post_uri) AND labels.val IN ?", q.HiddenLabels))
	if q.LatestOf != nil {
		query = query.Where("livestreams.repo_did IN ?", q.LatestOf)
	} else {
		newer = newer.Where("newer.post_uri = livestreams.post_uri")
		// exclude scumb.ag for now (so my dev streams don't show up)
		query = query.Where("livestreams.repo_did != ?", "did:plc:dkh4rwafdcda4ko7lewe43ml")
	}
	var livestreams []Livestream
	err := query.Where("NOT EXISTS (?)", newer).
		Order("livestreams.created_at DESC, livestreams.post_cid DESC").
		Limit(q.Limit).
		Find(&livestreams).Error
	if err != nil {
		return nil, fmt.Errorf("error listing announced livestreams: %w", err)
	}
	return livestreams, nil
}
