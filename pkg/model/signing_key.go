package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SigningKey is one place.stream.key record. A signing DID may be authorized
// by several records in a repo; it stays valid until the last one is deleted.
type SigningKey struct {
	URI       string     `gorm:"primaryKey;not null;column:uri" json:"uri"`
	DID       string     `gorm:"column:did;index:idx_signing_keys_grant,priority:2" json:"did"`
	RepoDID   string     `gorm:"column:repo_did;index:idx_signing_keys_grant,priority:1" json:"repoDID"`
	RepoRev   string     `gorm:"column:repo_rev" json:"-"`
	Repo      *Repo      `json:"repo,omitempty" gorm:"foreignKey:RepoDID;references:DID"`
	CreatedAt time.Time  `json:"createdAt"`
	RevokedAt *time.Time `json:"revokedAt"`
}

func (SigningKey) TableName() string {
	return "signing_keys"
}

// UpdateSigningKey activates a record only at a newer repo revision. The
// desktop's immediate write has no revision and can only insert a new URI.
func (m *DBModel) UpdateSigningKey(key *SigningKey) error {
	return m.DB.Omit("RevokedAt").Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "uri"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"did", "repo_did", "repo_rev", "created_at", "revoked_at",
		}),
		Where: clause.Where{Exprs: []clause.Expression{
			gorm.Expr("excluded.repo_rev > signing_keys.repo_rev"),
		}},
	}).Create(key).Error
}

// RevokeSigningKey records the deletion of the record at uri, even when its
// creation was never observed. It returns the revoked row only when its signing
// DID lost its last active authorization in that repo.
func (m *DBModel) RevokeSigningKey(ctx context.Context, uri, repoRev string, revokedAt time.Time) (*SigningKey, error) {
	var revoked *SigningKey
	err := m.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var key SigningKey
		err := tx.Take(&key, "uri = ?", uri).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Create(&SigningKey{URI: uri, RepoRev: repoRev, RevokedAt: &revokedAt}).Error
		}
		if err != nil {
			return err
		}
		if repoRev <= key.RepoRev {
			return nil
		}
		if key.RevokedAt != nil {
			return tx.Model(&SigningKey{}).Where("uri = ?", uri).Update("repo_rev", repoRev).Error
		}
		if err := tx.Model(&SigningKey{}).Where("uri = ?", uri).
			Updates(map[string]any{"repo_rev": repoRev, "revoked_at": revokedAt}).Error; err != nil {
			return err
		}
		var active int64
		if err := tx.Model(&SigningKey{}).
			Where("repo_did = ? AND did = ? AND revoked_at IS NULL", key.RepoDID, key.DID).
			Count(&active).Error; err != nil {
			return err
		}
		if active == 0 {
			key.RepoRev, key.RevokedAt = repoRev, &revokedAt
			revoked = &key
		}
		return nil
	})
	return revoked, err
}

// GetSigningKey returns an active grant of did in repoDID: nil if none was ever
// indexed, an error if every grant is revoked.
func (m *DBModel) GetSigningKey(ctx context.Context, did, repoDID string) (*SigningKey, error) {
	_, span := otel.Tracer("signer").Start(ctx, "GetSigningKey")
	defer span.End()
	var key SigningKey
	res := m.DB.Model(SigningKey{}).Where("did = ? AND repo_did = ?", did, repoDID).
		Order("revoked_at IS NOT NULL").Take(&key)
	if errors.Is(res.Error, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if res.Error != nil {
		return nil, res.Error
	}
	if key.RevokedAt != nil {
		return nil, fmt.Errorf("signing key revoked")
	}
	return &key, nil
}

func (m *DBModel) HasRepoSigningKey(did, repoDID string) (bool, error) {
	var count int64
	res := m.DB.Model(SigningKey{}).Where("did = ?", did).Where("repo_did = ?", repoDID).Count(&count)
	if res.Error != nil {
		return false, res.Error
	}
	return count > 0, nil
}

// GetSigningKeysForRepo returns every indexed grant for the repo, revoked ones
// included. Deletion tombstones with no known repo are never returned.
func (m *DBModel) GetSigningKeysForRepo(repoDID string) ([]SigningKey, error) {
	var keys []SigningKey
	res := m.DB.Model(SigningKey{}).Where("repo_did = ?", repoDID).Find(&keys)
	if res.Error != nil {
		return nil, res.Error
	}
	return keys, nil
}
