package statedb

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Very, very basic stateful repo representation. The complex stuff
// is handled by the indexer in model. This is literally just a set
// of DIDs that we care about so that new nodes know what to index.
type Repo struct {
	DID       string    `gorm:"primaryKey;column:did"`
	IndexedAt time.Time `gorm:"column:indexed_at;index:idx_recent_repos"`
	// Depth is the fewest hops from a root account (logged in, syndicated or
	// the node's own) this repo has been reached at; nil when no path is known.
	Depth *int `gorm:"column:depth"`
	// Syndicated marks a repo an admin asked this node to carry in full.
	Syndicated bool `gorm:"column:syndicated;default:false"`
}

func (r *Repo) TableName() string {
	return "repos"
}

func (state *StatefulDB) ListRepos(limit int, offset int) ([]Repo, error) {
	var repos []Repo
	err := state.DB.
		Order("indexed_at ASC").
		Limit(limit).
		Offset(offset).
		Find(&repos).
		Error
	if err != nil {
		return nil, err
	}
	return repos, nil
}

// GetRepo returns the repo's row, or nil when this node does not track it.
func (state *StatefulDB) GetRepo(did string) (*Repo, error) {
	var repo Repo
	err := state.DB.Where("did = ?", did).First(&repo).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &repo, nil
}

// AddRepo tracks did, lowering its recorded depth when depth is closer than
// what is stored. A nil depth records nothing about distance.
func (state *StatefulDB) AddRepo(did string, depth *int) error {
	err := state.DB.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&Repo{DID: did, IndexedAt: time.Now(), Depth: depth}).Error
	if err != nil || depth == nil {
		return err
	}
	return state.DB.Model(&Repo{}).
		Where("did = ? AND (depth IS NULL OR depth > ?)", did, *depth).
		Update("depth", *depth).Error
}

// SyndicateRepo marks did as syndicated, which makes it a root.
func (state *StatefulDB) SyndicateRepo(did string) error {
	return state.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "did"}},
		DoUpdates: clause.Assignments(map[string]any{"syndicated": true}),
	}).Create(&Repo{DID: did, IndexedAt: time.Now(), Syndicated: true}).Error
}

// UnsyndicateRepo clears the syndicated flag for did.
func (state *StatefulDB) UnsyndicateRepo(did string) error {
	return state.DB.Model(&Repo{}).Where("did = ?", did).Update("syndicated", false).Error
}

// ListSyndicatedRepos returns every repo DID marked syndicated in statedb.
func (state *StatefulDB) ListSyndicatedRepos() ([]string, error) {
	var dids []string
	if err := state.DB.Model(&Repo{}).
		Where("syndicated = ?", true).
		Order("did ASC").
		Pluck("did", &dids).Error; err != nil {
		return nil, err
	}
	return dids, nil
}
