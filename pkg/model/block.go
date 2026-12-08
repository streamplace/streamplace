package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	glex "github.com/streamplace/glex/runtime"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/placestream"
)

type Block struct {
	URI        string `gorm:"primaryKey;not null;column:uri"`
	CID        string `gorm:"column:cid"`
	RepoDID    string `json:"repoDID"              gorm:"column:repo_did;index:idx_repo_did_subject_did,priority:1"`
	Repo       *Repo  `json:"repo,omitempty"       gorm:"foreignKey:DID;references:RepoDID"`
	SubjectDID string `gorm:"column:subject_did;index:idx_repo_did_subject_did,priority:2"`
	Record     []byte
	CreatedAt  time.Time
}

func (b *Block) ToStreamplaceBlock() (placestream.Defs_BlockView, error) {
	if b == nil {
		return placestream.Defs_BlockView{}, fmt.Errorf("block is nil")
	}
	if b.Repo == nil {
		return placestream.Defs_BlockView{}, fmt.Errorf("block repo is nil")
	}
	if b.Record == nil {
		return placestream.Defs_BlockView{}, fmt.Errorf("block record is nil")
	}
	var block appbsky.GraphBlock
	if err := glex.DecodeCBOR(b.Record, &block); err != nil {
		return placestream.Defs_BlockView{}, fmt.Errorf("error decoding block record: %w", err)
	}
	return placestream.Defs_BlockView{
		LexiconTypeID: "place.stream.defs#blockView",
		Blocker: appbsky.ActorDefs_ProfileViewBasic{
			Did:    b.RepoDID,
			Handle: b.Repo.Handle,
		},
		Cid:       b.CID,
		IndexedAt: b.CreatedAt.Format(time.RFC3339),
		Record:    block,
		Uri:       b.URI,
	}, nil
}

func (m *DBModel) CreateBlock(ctx context.Context, block *Block) error {
	return createOrVerify(ctx, m, block, map[string]any{"uri": block.URI})
}

func (m *DBModel) DeleteBlock(ctx context.Context, uri string) error {
	return m.DB.Where("uri = ?", uri).Delete(&Block{}).Error
}

func (m *DBModel) GetBlock(ctx context.Context, uri string) (*Block, error) {
	var block Block
	err := m.DB.Preload("Repo").Where("uri = ?", uri).First(&block).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &block, nil
}

func (m *DBModel) GetUserBlock(ctx context.Context, userDID, subjectDID string) (*Block, error) {
	var block Block
	err := m.DB.Where("repo_did = ? AND subject_did = ?", userDID, subjectDID).First(&block).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &block, nil
}
