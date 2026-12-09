package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"stream.place/streamplace/pkg/log"
)

// ErrAlreadyIndexed reports that a delivered record did not change the index:
// it already holds the same version or a newer one.
//
// Records reach us at least once, never exactly once: the firehose replays from
// a cursor after a restart, a backfill walk that loses a race restarts against a
// new head and re-emits everything in range, and the same commit can arrive from
// several relays. All of that is by design, so a redelivery is not an error --
// but it is not a fresh record either, and callers that fan a new record out to
// the bus or to a notification queue must not do it twice. Hence a distinct
// error rather than a plain nil: it says "nothing changed, stop here" loudly
// enough that a caller cannot forget to check, while `err != nil` handling that
// checks for it first stays quiet in the logs.
var ErrAlreadyIndexed = errors.New("record already indexed")

// indexedRow is one row holding one atproto record, which knows which version of
// that record (its CID) it holds and what it is called.
type indexedRow interface {
	recordCID() string
	recordURI() string
}

func (b *Block) recordCID() string { return b.CID }
func (b *Block) recordURI() string { return b.URI }

func (fp *FeedPost) recordCID() string { return fp.CID }
func (fp *FeedPost) recordURI() string { return fp.URI }

func (g *Gate) recordCID() string { return g.CID }
func (g *Gate) recordURI() string { return g.URI }

func (ls *Livestream) recordCID() string { return ls.CID }
func (ls *Livestream) recordURI() string { return ls.URI }

func (md *ModerationDelegation) recordCID() string { return md.CID }
func (md *ModerationDelegation) recordURI() string {
	return fmt.Sprintf("at://%s/place.stream.moderation.permission/%s", md.RepoDID, md.RKey)
}

func (p *PinnedRecord) recordCID() string { return p.CID }
func (p *PinnedRecord) recordURI() string { return p.Uri }

func (tp *Teleport) recordCID() string { return tp.CID }
func (tp *Teleport) recordURI() string { return tp.URI }

func (c *VodComment) recordCID() string { return c.CID }
func (c *VodComment) recordURI() string { return c.URI }

func (g *VodGate) recordCID() string { return g.CID }
func (g *VodGate) recordURI() string { return g.URI }

func (g *ClipGate) recordCID() string { return g.CID }
func (g *ClipGate) recordURI() string { return g.URI }

// createOrVerify writes one indexed record, idempotently.
//
// The insert is an ON CONFLICT DO NOTHING, so a redelivery costs one statement
// and -- unlike the failing INSERT it replaces -- never reaches GORM's SQL error
// logger. Only an actual conflict pays for the SELECT that decides which of the
// two things just happened:
//
//   - the stored CID matches: the same record arrived twice. Nothing to write,
//     ErrAlreadyIndexed to the caller so it skips its side effects.
//   - the stored CID differs: an update to the record slipped past us (or a
//     walk re-emitted a path whose record has since changed). Overwrite the row
//     with what we were given, and let the caller treat it as news.
//
// key must select the conflicting row -- in practice the row's primary key.
func createOrVerify[T any, PT interface {
	*T
	indexedRow
}](ctx context.Context, m *DBModel, row PT, key map[string]any) error {
	res := m.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(row)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		return nil
	}

	var existing T
	err := m.DB.WithContext(ctx).Where(key).Take(PT(&existing)).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// The insert was refused but nothing is there to have refused it:
			// the conflict was on some other constraint, or the row was deleted
			// underneath us. Either way this is not the benign case.
			return fmt.Errorf("insert of %s conflicted but no existing row matched %v", row.recordURI(), key)
		}
		return fmt.Errorf("failed to read conflicting row for %s: %w", row.recordURI(), err)
	}

	if PT(&existing).recordCID() == row.recordCID() {
		return ErrAlreadyIndexed
	}

	// Debug: an updated record arriving again with a new CID is routine --
	// every place.stream.livestream heartbeat does it -- not an anomaly worth
	// a line per occurrence.
	log.Debug(ctx, "record changed on redelivery, updated",
		"uri", row.recordURI(), "oldCid", PT(&existing).recordCID(), "newCid", row.recordCID())
	return m.DB.WithContext(ctx).Save(row).Error
}

type versionedRow interface {
	indexedRow
	revision() (repoRev string, deleted bool)
}

// Store the current version without letting an older relay event or snapshot
// replace it. Unchanged snapshots advance the revision without publishing.
func createVersionedRecord[T any, PT interface {
	*T
	versionedRow
}](db *gorm.DB, row PT) error {
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
	if res.Error != nil || res.RowsAffected != 0 {
		return res.Error
	}

	repoRev, _ := row.revision()
	var unchanged bool
	err := db.Transaction(func(tx *gorm.DB) error {
		var current T
		if err := tx.Select("cid", "repo_rev", "deleted_at").Take(&current, "uri = ?", row.recordURI()).Error; err != nil {
			return err
		}
		currentRev, deleted := PT(&current).revision()
		if repoRev <= currentRev {
			return ErrAlreadyIndexed
		}
		if !deleted && PT(&current).recordCID() == row.recordCID() {
			unchanged = true
			return tx.Model(row).Update("repo_rev", repoRev).Error
		}
		return tx.Save(row).Error
	})
	if err == nil && unchanged {
		return ErrAlreadyIndexed
	}
	return err
}

// Keep a tombstone even if the create has not arrived. Return the previous
// live row, if any, so callers can publish a deletion event once.
func deleteVersionedRecord[T any, PT interface {
	*T
	versionedRow
}](db *gorm.DB, uri, repoRev string, deletedAt time.Time, query func(*gorm.DB) *gorm.DB) (PT, error) {
	var previous PT
	err := db.Transaction(func(tx *gorm.DB) error {
		var current T
		err := query(tx).Take(&current, "uri = ?", uri).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Model(&current).Create(map[string]any{
				"uri": uri, "repo_rev": repoRev, "deleted_at": deletedAt,
			}).Error
		}
		if err != nil {
			return err
		}
		currentRev, deleted := PT(&current).revision()
		if repoRev <= currentRev {
			return nil
		}
		if !deleted {
			previous = PT(&current)
		}
		return tx.Model(&current).Updates(map[string]any{"repo_rev": repoRev, "deleted_at": deletedAt}).Error
	})
	return previous, err
}
