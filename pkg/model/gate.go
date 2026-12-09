package model

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"stream.place/streamplace/pkg/placestream"
)

type Gate struct {
	URI           string    `gorm:"primaryKey;not null;column:uri"`
	CID           string    `gorm:"column:cid"`
	RepoDID       string    `json:"repoDID"              gorm:"column:repo_did"`
	Repo          *Repo     `json:"repo,omitempty"       gorm:"foreignKey:DID;references:RepoDID"`
	HiddenMessage string    `gorm:"column:hidden_message" json:"hiddenMessage"`
	CreatedAt     time.Time `gorm:"column:created_at"`
}

func (g *Gate) ToStreamplaceGate() (placestream.ChatGate, error) {
	return placestream.ChatGate{
		LexiconTypeID: "place.stream.chat.gate",
		HiddenMessage: g.HiddenMessage,
	}, nil
}

func (m *DBModel) CreateGate(ctx context.Context, gate *Gate) error {
	return createOrVerify(ctx, m, gate, map[string]any{"uri": gate.URI})
}

func (m *DBModel) GetGate(ctx context.Context, uri string) (*Gate, error) {
	var gate Gate
	err := m.DB.Preload("Repo").Where("uri = ?", uri).First(&gate).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &gate, nil
}

func (m *DBModel) DeleteGate(ctx context.Context, uri string) error {
	return m.DB.Where("uri = ?", uri).Delete(&Gate{}).Error
}

func (m *DBModel) GetUserGates(ctx context.Context, userDID string) ([]*Gate, error) {
	var gates []*Gate
	err := m.DB.Where("repo_did = ?", userDID).Find(&gates).Error
	if err != nil {
		return nil, err
	}
	return gates, nil
}
