package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	glex "github.com/streamplace/glex/runtime"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

// MediaTrack is the indexed view of an ing.dasl.muxl.track or
// place.stream.media.track record. Only fields used to query — Blob
// (for "list tracks in this container") and RepoDID (for ownership
// checks on those query results) — sit beside the URI/CID identity.
// Everything else lives in the CBOR Record blob and is reached via
// ToRecord or Info.
type MediaTrack struct {
	URI       string    `gorm:"primaryKey;column:uri"`
	CID       string    `gorm:"column:cid"`
	RepoDID   string    `gorm:"column:repo_did"`
	Blob      string    `gorm:"column:blob;index"`
	Record    []byte    `gorm:"column:record"`
	IndexedAt time.Time `gorm:"column:indexed_at"`
}

// ToRecord decodes the stored CBOR into a *ingdasl.MuxlTrack or a
// *placestream.MediaTrack.
func (t *MediaTrack) ToRecord() (glex.Record, error) {
	rec, err := glex.CborDecodeValue(t.Record)
	if err != nil {
		return nil, fmt.Errorf("decode media track record: %w", err)
	}
	return rec, nil
}

// JSON is the record as it was signed, for a response. The typed structs can't
// write JSON for a union variant they decoded from CBOR without knowing it.
func (t *MediaTrack) JSON() (*glex.RawRecord, error) {
	rec, err := atdata.UnmarshalCBOR(t.Record)
	if err != nil {
		return nil, fmt.Errorf("decode media track record: %w", err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("encode media track record: %w", err)
	}
	return &glex.RawRecord{Encoding: "json", Bytes: data}, nil
}

// TrackInfo is what a track record of either type says about where its media is.
type TrackInfo struct {
	TrackID   string // the track's ID in a blob shared by several tracks; "" when the blob is this track alone
	MediaType string // video, audio or text
}

func (t *MediaTrack) Info() (TrackInfo, error) {
	rec, err := t.ToRecord()
	if err != nil {
		return TrackInfo{}, err
	}
	switch rec := rec.(type) {
	case *ingdasl.MuxlTrack:
		switch {
		case rec.Media.MuxlTrack_Video != nil:
			return TrackInfo{MediaType: "video"}, nil
		case rec.Media.MuxlTrack_Audio != nil:
			return TrackInfo{MediaType: "audio"}, nil
		case rec.Media.MuxlTrack_Text != nil:
			return TrackInfo{MediaType: "text"}, nil
		}
	case *placestream.MediaTrack:
		if mt := rec.Track.MediaDefs_MuxlTrack; mt != nil {
			return TrackInfo{TrackID: mt.TrackId, MediaType: mt.MediaType}, nil
		}
	}
	return TrackInfo{}, nil
}

// trackBlob pulls the MUXL container's blob CID off a typed track
// record. Tracks not backed by a muxlTrack (no other shape defined
// yet) return an empty string, leaving it to the caller to decide
// whether that's worth indexing.
func trackBlob(rec placestream.MediaTrack) string {
	if rec.Track.MediaDefs_MuxlTrack == nil {
		return ""
	}
	return rec.Track.MediaDefs_MuxlTrack.Blob
}

func (m *DBModel) UpsertMediaTrack(ctx context.Context, rec placestream.MediaTrack, aturi syntax.ATURI) error {
	repoDID, err := aturi.Authority().AsDID()
	if err != nil {
		return fmt.Errorf("invalid ATURI authority: %w", err)
	}
	cid, err := spid.GetCID(&rec)
	if err != nil {
		return fmt.Errorf("get media track CID: %w", err)
	}
	var buf bytes.Buffer
	if err := rec.MarshalCBOR(&buf); err != nil {
		return fmt.Errorf("marshal media track record: %w", err)
	}
	t := &MediaTrack{
		URI:       aturi.String(),
		CID:       cid.String(),
		RepoDID:   repoDID.String(),
		Blob:      trackBlob(rec),
		Record:    buf.Bytes(),
		IndexedAt: aqtime.FromTime(time.Now().UTC()).Time().UTC(),
	}
	return m.DB.WithContext(ctx).Save(t).Error
}

// UpsertMuxlTrack indexes a record as it was signed: cid and data are the
// record's own, since re-encoding it would lose fields added to the lexicon
// after this node was built.
func (m *DBModel) UpsertMuxlTrack(ctx context.Context, rec ingdasl.MuxlTrack, aturi syntax.ATURI, cid string, data []byte) error {
	repoDID, err := aturi.Authority().AsDID()
	if err != nil {
		return fmt.Errorf("invalid ATURI authority: %w", err)
	}
	t := &MediaTrack{
		URI:       aturi.String(),
		CID:       cid,
		RepoDID:   repoDID.String(),
		Record:    data,
		IndexedAt: aqtime.FromTime(time.Now().UTC()).Time().UTC(),
	}
	if c := rec.Content.MuxlTrack_BdaslContent; c != nil {
		t.Blob = c.Cid
	}
	return m.DB.WithContext(ctx).Save(t).Error
}

func (m *DBModel) DeleteMediaTrack(ctx context.Context, uri string) error {
	return m.DB.WithContext(ctx).Where("uri = ?", uri).Delete(&MediaTrack{}).Error
}

func (m *DBModel) GetMediaTrackByURI(ctx context.Context, uri string) (*MediaTrack, error) {
	var t MediaTrack
	err := m.DB.WithContext(ctx).Where("uri = ?", uri).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get media track by uri: %w", err)
	}
	return &t, nil
}

// TrackBlobs returns the CIDs of the distinct blobs holding a video's source
// tracks, in track order, or none if this node hasn't indexed all of the tracks.
func (m *DBModel) TrackBlobs(ctx context.Context, tracks []comatproto.RepoStrongRef) ([]string, error) {
	var blobs []string
	for _, ref := range tracks {
		t, err := m.GetMediaTrackByURI(ctx, ref.Uri)
		if err != nil {
			return nil, err
		}
		if t == nil || t.Blob == "" {
			return nil, nil
		}
		if !slices.Contains(blobs, t.Blob) {
			blobs = append(blobs, t.Blob)
		}
	}
	return blobs, nil
}

// GetMediaTracksByBlob returns every track row that claims to live
// inside the given MUXL container, across all repos. Returns model
// rows (not decoded records) so callers have RepoDID for ownership
// checks without paying for a CBOR decode per track.
func (m *DBModel) GetMediaTracksByBlob(ctx context.Context, blob string) ([]*MediaTrack, error) {
	var out []*MediaTrack
	err := m.DB.WithContext(ctx).
		Where("blob = ?", blob).
		Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list tracks for blob: %w", err)
	}
	return out, nil
}
