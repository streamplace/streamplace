package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	glex "github.com/streamplace/glex/runtime"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/placestream"
)

type VodComment struct {
	CID            string      `json:"cid"              gorm:"column:cid"`
	URI            string      `json:"uri"              gorm:"primaryKey;not null;column:uri"`
	RepoRev        string      `json:"-"                gorm:"column:repo_rev"`
	CreatedAt      time.Time   `json:"createdAt"        gorm:"column:created_at;index:idx_vod_comments_video,priority:2"`
	Comment        *[]byte     `json:"comment"          gorm:"column:comment"`
	RepoDID        string      `json:"repoDID"          gorm:"column:repo_did"`
	Repo           *Repo       `json:"repo,omitempty"   gorm:"foreignKey:DID;references:RepoDID"`
	IndexedAt      *time.Time  `json:"indexedAt"        gorm:"column:indexed_at"`
	VideoURI       string      `json:"videoURI"         gorm:"column:video_uri;index:idx_vod_comments_video,priority:1"`
	VideoAuthorDID string      `json:"videoAuthorDID"   gorm:"column:video_author_did"`
	ReplyToURI     *string     `json:"replyToURI"       gorm:"column:reply_to_uri"`
	ReplyToCID     *string     `json:"replyToCID"       gorm:"column:reply_to_cid"`
	ReplyTo        *VodComment `json:"replyTo,omitempty" gorm:"foreignKey:ReplyToURI;references:URI"`
	DeletedAt      *time.Time  `json:"deletedAt"        gorm:"column:deleted_at"`
}

// decodeRecord decodes the stored comment CBOR, truncating overly long text
// to the same 300-grapheme cap the views enforce.
func (c *VodComment) decodeRecord() (*glex.LexiconTypeDecoder, error) {
	var msg placestream.VodComment
	if err := glex.DecodeCBOR(*c.Comment, &msg); err != nil {
		return nil, fmt.Errorf("error decoding comment: %w", err)
	}
	if uniseg.GraphemeClusterCount(msg.Text) > 300 {
		gr := uniseg.NewGraphemes(msg.Text)
		var result strings.Builder
		for count := 0; count < 300 && gr.Next(); count++ {
			result.WriteString(gr.Str())
		}
		msg.Text = result.String()
	}
	return &glex.LexiconTypeDecoder{Val: &msg}, nil
}

func (c *VodComment) author() appbsky.ActorDefs_ProfileViewBasic {
	author := appbsky.ActorDefs_ProfileViewBasic{Did: c.RepoDID}
	if c.Repo != nil {
		author.Handle = c.Repo.Handle
	}
	return author
}

// ToStreamplaceCommentViewBasic builds the non-recursive parent view used for
// a comment's replyTo. It deliberately carries no replyTo of its own, which is
// what keeps the thread flattened to a single hop (and keeps the lexicon — and
// the OpenAPI schema generated from it — free of a self-referential cycle).
func (c *VodComment) ToStreamplaceCommentViewBasic() (placestream.VodDefs_CommentViewBasic, error) {
	record, err := c.decodeRecord()
	if err != nil {
		return placestream.VodDefs_CommentViewBasic{}, err
	}
	return placestream.VodDefs_CommentViewBasic{
		LexiconTypeID: "place.stream.vod.defs#commentViewBasic",
		Uri:           c.URI,
		Cid:           c.CID,
		Author:        c.author(),
		Record:        record,
		IndexedAt:     c.IndexedAt.UTC().Format(time.RFC3339Nano),
		LikeCount:     0,
	}, nil
}

func (c *VodComment) ToStreamplaceCommentView() (placestream.VodDefs_CommentView, error) {
	record, err := c.decodeRecord()
	if err != nil {
		return placestream.VodDefs_CommentView{}, err
	}
	commentView := placestream.VodDefs_CommentView{
		Uri:       c.URI,
		Cid:       c.CID,
		Author:    c.author(),
		Record:    record,
		IndexedAt: c.IndexedAt.UTC().Format(time.RFC3339Nano),
		LikeCount: 0,
	}
	if c.ReplyTo != nil && c.ReplyToCID != nil && c.ReplyTo.CID == *c.ReplyToCID {
		replyTo, err := c.ReplyTo.ToStreamplaceCommentViewBasic()
		if err != nil {
			return placestream.VodDefs_CommentView{}, fmt.Errorf("error converting reply to comment view: %w", err)
		}
		commentView.ReplyTo = &placestream.VodDefs_CommentView_ReplyTo{
			VodDefs_CommentViewBasic: &replyTo,
		}
	}
	return commentView, nil
}

func (c *VodComment) revision() (string, bool) {
	return c.RepoRev, c.DeletedAt != nil
}

func (m *DBModel) CreateVodComment(ctx context.Context, comment *VodComment) error {
	return createVersionedRecord(m.DB.WithContext(ctx), comment)
}

func (m *DBModel) DeleteVodComment(ctx context.Context, uri, repoRev string, deletedAt time.Time) error {
	_, err := deleteVersionedRecord[VodComment](m.DB.WithContext(ctx), uri, repoRev, deletedAt, func(db *gorm.DB) *gorm.DB {
		return db.Select("uri", "repo_rev", "deleted_at")
	})
	return err
}

func vodCommentDetails(db *gorm.DB) *gorm.DB {
	return db.Preload("Repo").
		Preload("ReplyTo", "deleted_at IS NULL").
		Preload("ReplyTo.Repo")
}

func (m *DBModel) GetVodComment(uri string) (*VodComment, error) {
	var comment VodComment
	err := vodCommentDetails(m.DB).
		Where("uri = ?", uri).
		Where("deleted_at IS NULL").
		First(&comment).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("error retrieving VOD comment: %w", err)
	}
	return &comment, nil
}

func (m *DBModel) GetCommentsForVideo(ctx context.Context, videoURI string, limit int, cursor *time.Time) ([]placestream.VodDefs_CommentView, *time.Time, error) {
	dbcomments := []VodComment{}
	query := vodCommentDetails(m.DB).
		Where("video_uri = ?", videoURI).
		Where("vod_comments.deleted_at IS NULL").
		Joins("LEFT JOIN blocks ON blocks.repo_did = vod_comments.video_author_did AND blocks.subject_did = vod_comments.repo_did").
		Where("blocks.uri IS NULL").
		Joins("LEFT JOIN vod_gates ON vod_gates.repo_did = vod_comments.video_author_did AND vod_gates.hidden_comment = vod_comments.uri").
		Where("vod_gates.uri IS NULL")
	if cursor != nil {
		query = query.Where("vod_comments.created_at < ?", *cursor)
	}
	err := query.
		Limit(limit + 1).
		Order("vod_comments.created_at DESC").
		Find(&dbcomments).Error
	if err != nil {
		return nil, nil, fmt.Errorf("error retrieving comments: %w", err)
	}
	var nextCursor *time.Time
	if len(dbcomments) > limit {
		nextCursor = &dbcomments[limit-1].CreatedAt
		dbcomments = dbcomments[:limit]
	}
	spcomments := []placestream.VodDefs_CommentView{}
	for _, c := range dbcomments {
		spcomment, err := c.ToStreamplaceCommentView()
		if err != nil {
			return nil, nil, fmt.Errorf("error converting comment to view: %w", err)
		}
		spcomments = append(spcomments, spcomment)
	}
	return spcomments, nextCursor, nil
}
