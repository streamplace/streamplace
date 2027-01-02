package model

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"stream.place/streamplace/pkg/placestream"
)

type ClipGate struct {
	URI        string    `gorm:"primaryKey;column:uri" json:"uri"`
	RKey       string    `gorm:"column:rkey" json:"rkey"`
	CID        string    `gorm:"column:cid" json:"cid"`
	RepoDID    string    `gorm:"column:repo_did;index:idx_clip_gates_clip_repo,priority:2" json:"repoDID"`
	Repo       *Repo     `gorm:"foreignKey:DID;references:RepoDID" json:"repo,omitempty"`
	HiddenClip string    `gorm:"column:hidden_clip;index:idx_clip_gates_clip_repo,priority:1" json:"hiddenClip"`
	CreatedAt  time.Time `gorm:"column:created_at" json:"createdAt"`
}

func (g *ClipGate) ToStreamplaceClipGate() (placestream.ClipGate, error) {
	return placestream.ClipGate{
		LexiconTypeID: "place.stream.clip.gate",
		HiddenClip:    g.HiddenClip,
	}, nil
}

func (m *DBModel) CreateClipGate(ctx context.Context, gate *ClipGate) error {
	return createOrVerify(ctx, m, gate, map[string]any{"uri": gate.URI})
}

func (m *DBModel) GetClipGate(ctx context.Context, uri string) (*ClipGate, error) {
	var gate ClipGate
	err := m.DB.WithContext(ctx).Preload("Repo").Where("uri = ?", uri).First(&gate).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &gate, nil
}

func (m *DBModel) DeleteClipGate(ctx context.Context, uri string) error {
	return m.DB.WithContext(ctx).Where("uri = ?", uri).Delete(&ClipGate{}).Error
}

func (m *DBModel) GetUserClipGates(ctx context.Context, userDID string) ([]*ClipGate, error) {
	var gates []*ClipGate
	if err := m.DB.WithContext(ctx).Where("repo_did = ?", userDID).Find(&gates).Error; err != nil {
		return nil, err
	}
	return gates, nil
}

// HasClipGates reports whether any of the accounts has hidden a clip.
func (m *DBModel) HasClipGates(ctx context.Context, repoDIDs []string) (bool, error) {
	var count int64
	err := m.DB.WithContext(ctx).Model(&ClipGate{}).Where("repo_did IN ?", repoDIDs).Limit(1).Count(&count).Error
	return count > 0, err
}

// HasClipGateForURI reports whether any place.stream.clip.gate record targets clipURI.
func (m *DBModel) HasClipGateForURI(ctx context.Context, clipURI string) (bool, error) {
	if clipURI == "" {
		return false, nil
	}
	var count int64
	err := m.DB.WithContext(ctx).
		Model(&ClipGate{}).
		Where("hidden_clip = ?", clipURI).
		Limit(1).
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// IsClipGated reports whether sourceStreamerDID has gated clipURI in their repository.
func (m *DBModel) IsClipGated(ctx context.Context, clipURI, sourceStreamerDID string) (bool, error) {
	if clipURI == "" || sourceStreamerDID == "" {
		return false, nil
	}
	var count int64
	err := m.DB.WithContext(ctx).
		Model(&ClipGate{}).
		Where("hidden_clip = ? AND repo_did = ?", clipURI, sourceStreamerDID).
		Limit(1).
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}
