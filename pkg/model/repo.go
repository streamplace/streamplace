package model

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
)

// Account lifecycle states a repo row can be parked in. Anything other than
// RepoStatusOK is terminal: the account is gone, hidden, or turned off, so
// retrying its backfill on every boot only burns requests. A live commit on the
// firehose is what proves the account is back and clears it.
const (
	RepoStatusOK          = ""
	RepoStatusDeactivated = "deactivated"
	RepoStatusNotFound    = "notfound"
	RepoStatusTakendown   = "takendown"
	RepoStatusSuspended   = "suspended"
)

type Repo struct {
	DID     string `gorm:"primaryKey;column:did" json:"did"`
	Handle  string `gorm:"index" json:"handle"`
	PDS     string `json:"pds"`
	Version string `json:"version"`
	RootCID string `json:"rootCid"`
	// Status is one of the RepoStatus* constants; empty for a normal account.
	Status string `gorm:"column:status" json:"status,omitempty"`
	// BackfillFloor is a TID watermark for the collections a backfill reads by
	// time window (chat messages, feed posts): their history is contiguously
	// indexed from this TID up to now. Empty means no window has been recorded
	// -- either nothing is synced yet, or the row predates the watermark.
	BackfillFloor string `gorm:"column:backfill_floor" json:"backfillFloor,omitempty"`
	// BackfillDone reports that those windowed collections are indexed all the
	// way back to the start of the repo, so there is no history left to fetch.
	BackfillDone bool `gorm:"column:backfill_done" json:"backfillDone,omitempty"`
	// RepairFrom is the revision this repo was known good at when drift was
	// detected -- a firehose commit that did not follow our rev, or a head
	// check that disagreed with it. Marking a repo for repair clears Version
	// (the wedge every repair path already keys on), which would otherwise
	// throw away the one fact the repair needs: where the missed span starts.
	// Empty for a repo that has never been marked.
	RepairFrom string `gorm:"column:repair_from" json:"repairFrom,omitempty"`
}

// TerminalStatus reports whether this repo is in an account state no amount of
// retrying will get us past.
func (r *Repo) TerminalStatus() bool {
	return r != nil && r.Status != RepoStatusOK
}

// IsUsableHandle reports whether handle names an account. An empty handle is
// one we never learned, and "handle.invalid" is the atproto sentinel for a
// handle that did not verify against its DID: neither identifies anyone, so
// neither may be looked up, shown, or put in a link.
func IsUsableHandle(handle string) bool {
	return handle != "" && !syntax.Handle(handle).IsInvalidHandle()
}

// HandleOrDID is the name to show or link for an account: its handle, or its
// DID when it has no usable one.
func HandleOrDID(handle, did string) string {
	if IsUsableHandle(handle) {
		return handle
	}
	return did
}

func (Repo) TableName() string {
	return "repos"
}

func (m *DBModel) GetRepo(did string) (*Repo, error) {
	var repoModel Repo
	res := m.DB.Where("did = ?", did).First(&repoModel)
	if errors.Is(res.Error, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if res.Error != nil {
		return nil, res.Error
	}
	return &repoModel, nil
}

// CountRepos reports how many repos the index has rows for. Zero means a
// fresh index, whose first sweep is the boot-critical work rather than
// background insurance.
func (m *DBModel) CountRepos() (int64, error) {
	var n int64
	err := m.DB.Model(&Repo{}).Count(&n).Error
	return n, err
}

func (m *DBModel) GetAllRepos() ([]Repo, error) {
	var repos []Repo
	res := m.DB.Find(&repos)
	if res.Error != nil {
		return nil, res.Error
	}
	return repos, nil
}

// ErrAmbiguousHandle is returned when more than one indexed account claims a
// handle. Resolving it is an identity refresh's job, not a lookup's.
var ErrAmbiguousHandle = errors.New("handle is claimed by more than one indexed account")

// GetRepoByHandle finds the account that claims handle. Handles are stored as
// the identity directory reports them, which is normalized (lowercase), so the
// lookup is lowercased to match and still uses the handle index. The empty and
// invalid handles match nobody: many rows share them, so "first match" would
// hand back an arbitrary account. Duplicate claims are an error rather than a
// nil: a nil tells callers to go and index the handle, and the cached
// directory would hand them whichever owner it last saw.
func (m *DBModel) GetRepoByHandle(handle string) (*Repo, error) {
	if !IsUsableHandle(handle) {
		return nil, nil
	}
	var rows [2]Repo
	repos := rows[:0]
	if err := m.DB.Where("handle = ?", strings.ToLower(handle)).Limit(2).Find(&repos).Error; err != nil {
		return nil, err
	}
	switch len(repos) {
	case 0:
		return nil, nil
	case 1:
		return &repos[0], nil
	}
	return nil, fmt.Errorf("%w: %s", ErrAmbiguousHandle, handle)
}

func (m *DBModel) GetRepoBySigningKey(signingKey string) (*Repo, error) {
	var repoDIDs []string
	res := m.DB.Model(&SigningKey{}).Where("did = ? AND repo_did != ''", signingKey).Distinct("repo_did").Pluck("repo_did", &repoDIDs)
	if res.Error != nil {
		return nil, res.Error
	}
	if len(repoDIDs) != 1 {
		return nil, nil
	}
	return m.GetRepo(repoDIDs[0])
}

func (m *DBModel) GetRepoByHandleOrDID(arg string) (*Repo, error) {
	if strings.HasPrefix(arg, "did:") {
		return m.GetRepo(arg)
	}
	return m.GetRepoByHandle(arg)
}

func (m *DBModel) UpdateRepo(repo *Repo) error {
	return m.DB.Save(repo).Error
}

// UpdateRepoIdentity writes just a repo's identity columns. Everything else on
// the row belongs to the sync engine — Version is CAS-advanced by the firehose,
// the backfill columns by the sweep — so a full-row Save here could stomp a
// concurrent advance; a two-column update cannot. A DID with no row is left
// without one: identity refreshes must not index accounts.
//
// A usable handle verified for this DID is not verified for anyone else, so
// any other row still claiming it is stale (a handle that changed hands, or an
// account the sweep no longer visits). Those rows are blanked rather than
// left to compete for the handle; the next sweep re-resolves them. Their DIDs
// are returned so the caller can drop whatever it has cached about them.
func (m *DBModel) UpdateRepoIdentity(did, handle, pds string) ([]string, error) {
	var evicted []string
	err := m.DB.Transaction(func(tx *gorm.DB) error {
		// Rechecking an unchanged identity should not dirty the row. IS NOT
		// compares SQLite's nullable columns as well as ordinary strings.
		if err := tx.Model(&Repo{}).
			Where("did = ? AND (handle IS NOT ? OR pds IS NOT ?)", did, handle, pds).
			Select("Handle", "PDS").Updates(&Repo{Handle: handle, PDS: pds}).Error; err != nil {
			return err
		}
		if !IsUsableHandle(handle) {
			return nil
		}
		if err := tx.Model(&Repo{}).Where("handle = ? AND did <> ?", handle, did).
			Pluck("did", &evicted).Error; err != nil {
			return err
		}
		if len(evicted) == 0 {
			return nil
		}
		return tx.Model(&Repo{}).Where("did IN ?", evicted).
			Select("Handle").Updates(&Repo{Handle: ""}).Error
	})
	return evicted, err
}

// SetRepoStatus parks (or un-parks) a repo's account lifecycle state without
// touching the sync state in the rest of the row.
func (m *DBModel) SetRepoStatus(ctx context.Context, did string, status string) error {
	return m.DB.WithContext(ctx).Model(&Repo{}).Where("did = ?", did).Update("status", status).Error
}

// AdvanceRepoBackfill records the outcome of one deepening window: the repo is
// now indexed from floor forward (empty floor meaning all the way back), at the
// revision that window was read at. It reports whether the record applied.
//
// It writes exactly those four columns rather than the whole row, so a
// concurrent handle change or status update cannot be rolled back by a sweep
// that read the row minutes ago. Select names the fields explicitly, which is
// also what makes the zero values -- an empty floor, a false flag -- get
// written instead of skipped.
//
// A repo whose Version has been blanked is left alone, and the write reports
// false: an empty Version is a repair somebody has evidence for, marked while
// this window was being walked, and writing a Version here would quietly
// cancel it. The wedge wins; the window goes unrecorded and is re-walked
// after the repair.
func (m *DBModel) AdvanceRepoBackfill(ctx context.Context, did, version, rootCID, floor string, done bool) (bool, error) {
	res := m.DB.WithContext(ctx).Model(&Repo{}).Where("did = ? AND version <> ''", did).
		Select("Version", "RootCID", "BackfillFloor", "BackfillDone").
		Updates(Repo{
			Version:       version,
			RootCID:       rootCID,
			BackfillFloor: floor,
			BackfillDone:  done,
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// AdvanceRepoVersion moves a repo's revision from one value to another, and
// only from that value: it is a compare-and-swap, and it reports whether it
// applied.
//
// The firehose hands events to a goroutine each, so nothing orders two commits
// on one repo. A CAS makes that harmless -- the event whose Since matches the
// stored rev is by definition the next one, and every other outcome is decided
// by re-reading the row rather than by whichever write landed last.
//
// An empty from is refused rather than executed: an empty Version is the wedge
// that means "this repo is being backfilled, or needs to be", and quietly
// filling it in from an event would un-wedge a repair nobody has done yet.
func (m *DBModel) AdvanceRepoVersion(ctx context.Context, did, from, to string) (bool, error) {
	if from == "" || to == "" {
		return false, nil
	}
	res := m.DB.WithContext(ctx).Model(&Repo{}).
		Where("did = ? AND version = ?", did, from).
		Select("Version").Updates(Repo{Version: to})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// MarkRepoForRepair records that this repo's index no longer matches its host:
// it clears Version -- the wedge that makes every existing repair path (the
// cached-sync fall-through, the sweep's plan) pick the repo up -- and remembers
// the rev it was last known good at in RepairFrom.
//
// Only Version and RepairFrom are written. The rest of the row is history the
// repair must not lose: the backfill watermark says how far back this repo is
// indexed, and a repair walks a recent window, so blanking it would send a
// completed repo back to the top of the deepening ladder.
//
// It is a compare-and-swap on from, so a repo somebody else has already wedged
// (or has since advanced past) is left alone, and it reports whether it applied.
func (m *DBModel) MarkRepoForRepair(ctx context.Context, did, from string) (bool, error) {
	if from == "" {
		return false, nil
	}
	res := m.DB.WithContext(ctx).Model(&Repo{}).
		Where("did = ? AND version = ?", did, from).
		Select("Version", "RepairFrom").
		Updates(Repo{Version: "", RepairFrom: from})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// TerminalRepoDIDs lists the repos parked in a terminal account state, so the
// boot-time sync sweep can skip them in one query instead of failing on each.
func (m *DBModel) TerminalRepoDIDs(ctx context.Context) ([]string, error) {
	var dids []string
	err := m.DB.WithContext(ctx).Model(&Repo{}).
		Where("status IS NOT NULL AND status != ?", RepoStatusOK).
		Pluck("did", &dids).Error
	if err != nil {
		return nil, err
	}
	return dids, nil
}

var handleSearchEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func (m *DBModel) SearchReposByHandle(query string, limit int) ([]Repo, error) {
	query = strings.TrimPrefix(strings.TrimSpace(query), "@")
	if query == "" {
		return nil, nil
	}
	var repos []Repo
	res := m.DB.
		Where("LOWER(handle) LIKE LOWER(?) ESCAPE '!'", handleSearchEscaper.Replace(query)+"%").
		Where("handle <> ?", syntax.HandleInvalid.String()).
		Where("status = ? OR status IS NULL", RepoStatusOK).
		Order("LOWER(handle), did").
		Limit(limit).Find(&repos)
	if res.Error != nil {
		return nil, res.Error
	}
	return repos, nil
}
