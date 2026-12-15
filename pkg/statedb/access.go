package statedb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

// AccessGrant is a place.stream.access.grant record held in statedb until
// real atproto spaces ship. Indexed columns are denormalised from Data so
// the controller loads a snapshot in one query.
type AccessGrant struct {
	// URI is the at:space URI of the record (access.GrantURI).
	URI          string `gorm:"column:uri;primaryKey"`
	AuthorityDID string `gorm:"column:authority_did;index:idx_access_grant_lookup,priority:1"`
	SubjectDID   string `gorm:"column:subject_did;index:idx_access_grant_lookup,priority:2"`
	Role         string `gorm:"column:role;index:idx_access_grant_lookup,priority:3"`
	// AuthorDID is the admin that created the grant (the record's author).
	AuthorDID string `gorm:"column:author_did"`
	// Data is the CBOR-encoded place.stream.access.grant record body.
	Data []byte `gorm:"column:data;type:bytes"`
	// CID is the sha256-of-CBOR CIDv1 of Data.
	CID       string    `gorm:"column:cid"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (AccessGrant) TableName() string {
	return "access_grants"
}

// Record decodes the CBOR body.
func (g *AccessGrant) Record() (*placestream.AccessGrant, error) {
	var rec placestream.AccessGrant
	if err := rec.UnmarshalCBOR(bytes.NewReader(g.Data)); err != nil {
		return nil, fmt.Errorf("unmarshal access grant: %w", err)
	}
	return &rec, nil
}

// ListAccessGrants returns every grant in authority's space, oldest first.
func (state *StatefulDB) ListAccessGrants(ctx context.Context, authority string) ([]AccessGrant, error) {
	var grants []AccessGrant
	err := state.DB.WithContext(ctx).
		Where("authority_did = ?", authority).
		Order("created_at ASC, uri ASC").
		Find(&grants).Error
	if err != nil {
		return nil, fmt.Errorf("list access grants: %w", err)
	}
	return grants, nil
}

// FindAccessGrant returns the grant of role to subject, or nil when none.
func (state *StatefulDB) FindAccessGrant(ctx context.Context, authority, subject, role string) (*AccessGrant, error) {
	var g AccessGrant
	err := state.DB.WithContext(ctx).
		Where("authority_did = ? AND subject_did = ? AND role = ?", authority, subject, role).
		Order("created_at ASC").
		First(&g).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find access grant: %w", err)
	}
	return &g, nil
}

// GetAccessGrant returns the grant at uri, or gorm.ErrRecordNotFound.
func (state *StatefulDB) GetAccessGrant(ctx context.Context, uri string) (*AccessGrant, error) {
	var g AccessGrant
	if err := state.DB.WithContext(ctx).Where("uri = ?", uri).First(&g).Error; err != nil {
		return nil, err
	}
	return &g, nil
}

// EnsureAccessGrant idempotently writes a grant record for (authority, subject, role)
// under a distributed lock and unique DB constraint, returning the existing row if
// another request or node created it first.
func (state *StatefulDB) EnsureAccessGrant(ctx context.Context, authority, author string, rec *placestream.AccessGrant) (*AccessGrant, error) {
	lockName := fmt.Sprintf("access-grant:%s:%s:%s", authority, rec.Subject, rec.Role)
	unlock, err := state.WaitForNamedLock(ctx, lockName)
	if err != nil {
		return nil, fmt.Errorf("lock access grant: %w", err)
	}
	defer unlock()

	buf := bytes.NewBuffer(nil)
	if err := rec.MarshalCBOR(buf); err != nil {
		return nil, fmt.Errorf("marshal access grant: %w", err)
	}
	c, err := spid.GetCIDFromBytes(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("compute access grant CID: %w", err)
	}
	createdAt, err := time.Parse(time.RFC3339, rec.CreatedAt)
	if err != nil {
		createdAt = time.Now()
	}

	var result *AccessGrant
	err = state.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing AccessGrant
		err := tx.Where("authority_did = ? AND subject_did = ? AND role = ?", authority, rec.Subject, rec.Role).
			Order("created_at ASC, uri ASC").
			First(&existing).Error
		if err == nil {
			result = &existing
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("find access grant: %w", err)
		}
		g := &AccessGrant{
			URI:          access.GrantURI(authority, author, spid.TIDClock.Next().String()),
			AuthorityDID: authority,
			SubjectDID:   rec.Subject,
			Role:         rec.Role,
			AuthorDID:    author,
			Data:         buf.Bytes(),
			CID:          c.String(),
			CreatedAt:    createdAt,
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(g)
		if res.Error != nil {
			return fmt.Errorf("create access grant: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			if err := tx.Where("authority_did = ? AND subject_did = ? AND role = ?", authority, rec.Subject, rec.Role).
				Order("created_at ASC, uri ASC").
				First(&existing).Error; err != nil {
				return fmt.Errorf("refetch access grant after conflict: %w", err)
			}
			result = &existing
			return nil
		}
		result = g
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// DeleteAccessGrant removes the grant at uri. Returns gorm.ErrRecordNotFound
// when nothing matched.
func (state *StatefulDB) DeleteAccessGrant(ctx context.Context, uri string) error {
	res := state.DB.WithContext(ctx).Where("uri = ?", uri).Delete(&AccessGrant{})
	if res.Error != nil {
		return fmt.Errorf("delete access grant: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func accessPolicyKey(authority string) string {
	return "access-policy:" + authority
}

// GetAccessPolicy returns authority's place.stream.access.policy record, or
// nil when the node has never written one.
func (state *StatefulDB) GetAccessPolicy(ctx context.Context, authority string) (*placestream.AccessPolicy, error) {
	conf, err := state.GetConfig(accessPolicyKey(authority))
	if err != nil {
		return nil, fmt.Errorf("get access policy: %w", err)
	}
	if conf == nil {
		return nil, nil
	}
	var rec placestream.AccessPolicy
	if err := rec.UnmarshalCBOR(bytes.NewReader(conf.Value)); err != nil {
		return nil, fmt.Errorf("unmarshal access policy: %w", err)
	}
	return &rec, nil
}

// PutAccessPolicy stores authority's policy record.
func (state *StatefulDB) PutAccessPolicy(ctx context.Context, authority string, rec *placestream.AccessPolicy) error {
	buf := bytes.NewBuffer(nil)
	if err := rec.MarshalCBOR(buf); err != nil {
		return fmt.Errorf("marshal access policy: %w", err)
	}
	if err := state.PutConfig(accessPolicyKey(authority), buf.Bytes()); err != nil {
		return fmt.Errorf("put access policy: %w", err)
	}
	return nil
}

// UpdateAccessPolicy atomically reads, mutates, and writes authority's policy
// record under a cross-node named lock and database transaction.
func (state *StatefulDB) UpdateAccessPolicy(ctx context.Context, authority string, mutate func(current *placestream.AccessPolicy) (*placestream.AccessPolicy, error)) error {
	key := accessPolicyKey(authority)
	unlock, err := state.WaitForNamedLock(ctx, key)
	if err != nil {
		return fmt.Errorf("lock access policy: %w", err)
	}
	defer unlock()

	return state.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var conf Config
		var current *placestream.AccessPolicy
		q := tx
		if state.Type == DBTypePostgres {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		err := q.Where("key = ?", key).First(&conf).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("get access policy: %w", err)
		}
		if err == nil {
			var rec placestream.AccessPolicy
			if err := rec.UnmarshalCBOR(bytes.NewReader(conf.Value)); err != nil {
				return fmt.Errorf("unmarshal access policy: %w", err)
			}
			current = &rec
		}
		next, err := mutate(current)
		if err != nil || next == nil {
			return err
		}
		buf := bytes.NewBuffer(nil)
		if err := next.MarshalCBOR(buf); err != nil {
			return fmt.Errorf("marshal access policy: %w", err)
		}
		now := time.Now()
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&Config{
			Key:       key,
			Value:     buf.Bytes(),
			CreatedAt: now,
			UpdatedAt: now,
		}).Error
	})
}

// withWriteTx runs fn inside a transaction that takes SQLite's write lock up
// front (BEGIN IMMEDIATE) so concurrent writers wait on busy_timeout instead of
// failing with SQLITE_BUSY on a deferred read->write upgrade.
func withWriteTx(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	if db.Name() == "sqlite" {
		return db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
			tx := conn.Session(&gorm.Session{SkipDefaultTransaction: true})
			if err := tx.Exec("BEGIN IMMEDIATE").Error; err != nil {
				return err
			}
			committed := false
			defer func() {
				if !committed {
					_ = tx.Exec("ROLLBACK").Error
				}
			}()
			if err := fn(tx); err != nil {
				return err
			}
			if err := tx.Exec("COMMIT").Error; err != nil {
				return err
			}
			committed = true
			return nil
		})
	}
	return db.WithContext(ctx).Transaction(fn)
}

// ImportSyndicatedRepos atomically imports pre-upgrade Repo.Syndicated flags into
// syndicate access grants on first startup and records a one-time marker. If the
// node already has stored access policy, stored grants, or explicit flag policy,
// it records the marker without importing so previously revoked grants cannot
// return. All writes happen in one transaction so an interrupted startup never
// leaves a partial import.
func (state *StatefulDB) ImportSyndicatedRepos(ctx context.Context, authority string, hasExplicitPolicy, allowPromotePolicy bool) (int, error) {
	markerKey := fmt.Sprintf("access-syndicated-repos-imported:%s", authority)
	unlock, err := state.WaitForNamedLock(ctx, markerKey)
	if err != nil {
		return 0, fmt.Errorf("lock syndicated-repo import: %w", err)
	}
	defer unlock()

	imported := 0
	err = withWriteTx(ctx, state.DB, func(tx *gorm.DB) error {
		var marker Config
		err := tx.Where("key = ?", markerKey).First(&marker).Error
		if err == nil {
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("check syndicated-repo import marker: %w", err)
		}

		now := time.Now().UTC()
		nowStr := now.Format(time.RFC3339)
		writeMarker := func() error {
			return tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "key"}},
				DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
			}).Create(&Config{
				Key:       markerKey,
				Value:     []byte(nowStr),
				CreatedAt: now,
				UpdatedAt: now,
			}).Error
		}

		if hasExplicitPolicy {
			return writeMarker()
		}
		var policyCount int64
		if err := tx.Model(&Config{}).Where("key = ?", accessPolicyKey(authority)).Count(&policyCount).Error; err != nil {
			return fmt.Errorf("check existing access policy: %w", err)
		}
		var grantCount int64
		if err := tx.Model(&AccessGrant{}).Where("authority_did = ?", authority).Count(&grantCount).Error; err != nil {
			return fmt.Errorf("check existing access grants: %w", err)
		}
		if policyCount > 0 || grantCount > 0 {
			return writeMarker()
		}

		var dids []string
		if err := tx.Model(&Repo{}).
			Where("syndicated = ?", true).
			Order("did ASC").
			Pluck("did", &dids).Error; err != nil {
			return fmt.Errorf("list syndicated repos: %w", err)
		}

		note := "imported from syndicated repos"
		for _, did := range dids {
			if !strings.HasPrefix(did, "did:") {
				continue
			}
			rec := &placestream.AccessGrant{
				Subject:   did,
				Role:      access.RoleSyndicate,
				Note:      &note,
				CreatedAt: nowStr,
			}
			buf := bytes.NewBuffer(nil)
			if err := rec.MarshalCBOR(buf); err != nil {
				return fmt.Errorf("marshal imported syndicate grant: %w", err)
			}
			c, err := spid.GetCIDFromBytes(buf.Bytes())
			if err != nil {
				return fmt.Errorf("compute imported syndicate grant CID: %w", err)
			}
			g := &AccessGrant{
				URI:          access.GrantURI(authority, authority, spid.TIDClock.Next().String()),
				AuthorityDID: authority,
				SubjectDID:   did,
				Role:         access.RoleSyndicate,
				AuthorDID:    authority,
				Data:         buf.Bytes(),
				CID:          c.String(),
				CreatedAt:    now,
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(g).Error; err != nil {
				return fmt.Errorf("insert imported syndicate grant for %s: %w", did, err)
			}
			imported++
		}

		if imported > 0 && allowPromotePolicy {
			pol := &placestream.AccessPolicy{
				Roles:     []placestream.AccessDefs_RoleMode{{Role: access.RoleSyndicate, Mode: access.ModeAllowlist}},
				UpdatedAt: nowStr,
			}
			buf := bytes.NewBuffer(nil)
			if err := pol.MarshalCBOR(buf); err != nil {
				return fmt.Errorf("marshal imported syndicate policy: %w", err)
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&Config{
				Key:       accessPolicyKey(authority),
				Value:     buf.Bytes(),
				CreatedAt: now,
				UpdatedAt: now,
			}).Error; err != nil {
				return fmt.Errorf("store imported syndicate policy: %w", err)
			}
		}

		return writeMarker()
	})
	if err != nil {
		return 0, err
	}
	return imported, nil
}

// migrateAccessGrantURIs rewrites legacy at://{A}/space/{T}/{S}/{AUTHOR}/{COLL}/{RKEY}
// URIs from nodes that ran the pre-upstream access-control branch to the
// at:space/... grammar, in one idempotent transaction safe under concurrent startup.
func migrateAccessGrantURIs(ctx context.Context, db *gorm.DB) error {
	var rewritten int64
	err := withWriteTx(ctx, db, func(tx *gorm.DB) error {
		if db.Name() == "postgres" {
			if err := tx.Exec("LOCK TABLE access_grants IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
				return err
			}
		}
		var legacy []string
		if err := tx.Model(&AccessGrant{}).
			Where("uri LIKE ?", "at://%").
			Order("uri ASC").
			Pluck("uri", &legacy).Error; err != nil {
			return err
		}
		for _, oldURI := range legacy {
			newURI, changed, err := access.RewriteLegacySpaceURI(oldURI)
			if err != nil {
				log.Warn(ctx, "skipping unparseable legacy access_grants URI", "uri", oldURI, "error", err)
				continue
			}
			if !changed {
				continue
			}
			res := tx.Exec(
				"UPDATE access_grants SET uri = ? WHERE uri = ? AND NOT EXISTS (SELECT 1 FROM access_grants existing WHERE existing.uri = ?)",
				newURI, oldURI, newURI,
			)
			if res.Error != nil {
				return res.Error
			}
			rewritten += res.RowsAffected
		}
		// Deduplicate any pre-existing duplicate (authority_did, subject_did, role)
		// rows, keeping the oldest, before enforcing uniqueness in the database.
		var rows []AccessGrant
		if err := tx.Select("uri", "authority_did", "subject_did", "role", "created_at").
			Order("created_at ASC, uri ASC").
			Find(&rows).Error; err != nil {
			return err
		}
		type grantKey struct{ authority, subject, role string }
		seen := make(map[grantKey]struct{}, len(rows))
		for _, r := range rows {
			k := grantKey{r.AuthorityDID, r.SubjectDID, r.Role}
			if _, dup := seen[k]; dup {
				if err := tx.Where("uri = ?", r.URI).Delete(&AccessGrant{}).Error; err != nil {
					return err
				}
				continue
			}
			seen[k] = struct{}{}
		}
		if err := tx.Exec(
			"CREATE UNIQUE INDEX IF NOT EXISTS idx_access_grant_unique ON access_grants (authority_did, subject_did, role)",
		).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if rewritten > 0 {
		log.Log(ctx, "rewrote legacy access_grants URIs to at:space format", "rows", rewritten)
	}
	return nil
}
