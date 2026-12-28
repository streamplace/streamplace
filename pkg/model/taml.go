package model

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	glex "github.com/streamplace/glex/runtime"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/spid"
)

// TamlTranscript is the indexed view of an ing.dasl.taml.transcript record:
// one version of a transcript of the hosted media at MediaURI.
type TamlTranscript struct {
	URI       string    `gorm:"primaryKey;column:uri"`
	CID       string    `gorm:"column:cid"`
	RepoDID   string    `gorm:"column:repo_did"`
	RKey      string    `gorm:"column:rkey"`
	MediaURI  string    `gorm:"column:media_uri;index:idx_taml_transcripts_media"`
	Language  string    `gorm:"column:language"`
	Record    []byte    `gorm:"column:record"`
	IndexedAt time.Time `gorm:"column:indexed_at"`
}

// TamlChunk is the indexed view of an ing.dasl.taml.chunk record.
type TamlChunk struct {
	URI       string    `gorm:"primaryKey;column:uri"`
	CID       string    `gorm:"column:cid"`
	RepoDID   string    `gorm:"column:repo_did"`
	Record    []byte    `gorm:"column:record"`
	IndexedAt time.Time `gorm:"column:indexed_at"`
}

func (t *TamlTranscript) ToRecord() (ingdasl.TamlTranscript, error) {
	var rec ingdasl.TamlTranscript
	if err := glex.DecodeCBOR(t.Record, &rec); err != nil {
		return rec, fmt.Errorf("decode taml transcript: %w", err)
	}
	return rec, nil
}

func (c *TamlChunk) ToRecord() (ingdasl.TamlChunk, error) {
	var rec ingdasl.TamlChunk
	if err := glex.DecodeCBOR(c.Record, &rec); err != nil {
		return rec, fmt.Errorf("decode taml chunk: %w", err)
	}
	return rec, nil
}

func encodeRecord(marshal func(*bytes.Buffer) error) ([]byte, string, error) {
	var buf bytes.Buffer
	if err := marshal(&buf); err != nil {
		return nil, "", err
	}
	cid, err := spid.GetCIDFromBytes(buf.Bytes())
	if err != nil {
		return nil, "", err
	}
	return buf.Bytes(), cid.String(), nil
}

func (m *DBModel) UpsertTamlTranscript(ctx context.Context, rec ingdasl.TamlTranscript, aturi syntax.ATURI) error {
	repo, err := aturi.Authority().AsDID()
	if err != nil {
		return fmt.Errorf("invalid ATURI authority: %w", err)
	}
	data, cid, err := encodeRecord(func(b *bytes.Buffer) error { return rec.MarshalCBOR(b) })
	if err != nil {
		return fmt.Errorf("encode taml transcript: %w", err)
	}
	row := &TamlTranscript{
		URI: aturi.String(), CID: cid, RepoDID: repo.String(), RKey: aturi.RecordKey().String(),
		Language: rec.Language, Record: data, IndexedAt: time.Now().UTC(),
	}
	if h := rec.Media.TamlTranscript_HostedMedia; h != nil {
		row.MediaURI = h.Record
	}
	return m.DB.WithContext(ctx).Save(row).Error
}

func (m *DBModel) UpsertTamlChunk(ctx context.Context, rec ingdasl.TamlChunk, aturi syntax.ATURI) error {
	repo, err := aturi.Authority().AsDID()
	if err != nil {
		return fmt.Errorf("invalid ATURI authority: %w", err)
	}
	data, cid, err := encodeRecord(func(b *bytes.Buffer) error { return rec.MarshalCBOR(b) })
	if err != nil {
		return fmt.Errorf("encode taml chunk: %w", err)
	}
	return m.DB.WithContext(ctx).Save(&TamlChunk{
		URI: aturi.String(), CID: cid, RepoDID: repo.String(), Record: data, IndexedAt: time.Now().UTC(),
	}).Error
}

// DeleteTamlRecord drops a transcript or chunk from the index.
func (m *DBModel) DeleteTamlRecord(ctx context.Context, uri string) error {
	db := m.DB.WithContext(ctx)
	if err := db.Where("uri = ?", uri).Delete(&TamlTranscript{}).Error; err != nil {
		return err
	}
	return db.Where("uri = ?", uri).Delete(&TamlChunk{}).Error
}

// GetTamlTranscriptsByMedia returns every indexed transcript version of the
// hosted media, from all repos, oldest record key first within each repo.
func (m *DBModel) GetTamlTranscriptsByMedia(ctx context.Context, mediaURI string) ([]*TamlTranscript, error) {
	var rows []*TamlTranscript
	err := m.DB.WithContext(ctx).Where("media_uri = ?", mediaURI).Order("repo_did ASC, rkey ASC").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list taml transcripts for media: %w", err)
	}
	return rows, nil
}

// GetTamlChunks returns the indexed chunks among uris, in no particular order.
func (m *DBModel) GetTamlChunks(ctx context.Context, uris []string) ([]*TamlChunk, error) {
	var rows []*TamlChunk
	if len(uris) == 0 {
		return rows, nil
	}
	if err := m.DB.WithContext(ctx).Where("uri IN ?", uris).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("get taml chunks: %w", err)
	}
	return rows, nil
}
