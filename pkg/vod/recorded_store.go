package vod

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/statedb"
)

// recordedTrack describes the content of a statedb.RecordedTrack: its blob, and
// its metafile without the segments.
type recordedTrack struct {
	Blob TrackBlob `json:"blob"`
	Meta Metafile  `json:"meta"`
}

// recordedSegment is one segment of a recorded track, at Offset in the track
// and ObjectOffset in the recording object that holds it.
type recordedSegment struct {
	MetafileSegment
	ObjectOffset int64 `json:"objectOffset"`
}

func encodeSegments(segs []recordedSegment) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(segs); err != nil {
		return nil, err
	}
	err := zw.Close()
	return buf.Bytes(), err
}

func decodeSegments(data []byte) ([]recordedSegment, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var segs []recordedSegment
	err = json.NewDecoder(zr).Decode(&segs)
	return segs, err
}

// recordedStore reads the tracks of a recording that is still being made as if
// each version of them were a blob with a metafile, like a finished track's.
// Their bytes stay interleaved in the recording's objects until it ends.
type recordedStore struct {
	blob.Store
	state *statedb.StatefulDB
}

// WithRecordedTracks returns store with the tracks of unfinished recordings
// readable through it by content CID.
func WithRecordedTracks(store blob.Store, state *statedb.StatefulDB) blob.Store {
	return &recordedStore{Store: store, state: state}
}

func (s *recordedStore) Open(ctx context.Context, key string) (blob.Reader, error) {
	r, err := s.Store.Open(ctx, key)
	name, isBlob := strings.CutPrefix(key, BlobsPrefix)
	if err == nil || !isBlob || !errors.Is(err, blob.ErrNotFound) {
		return r, err
	}
	cid, wantMeta := strings.CutSuffix(name, ".json")
	cid = strings.TrimSuffix(cid, ".mp4")
	meta, clip, verr := s.version(ctx, cid)
	if verr != nil {
		return nil, verr
	}
	if meta == nil {
		return nil, err
	}
	if !wantMeta {
		return clip.OpenReader(ctx)
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	return memoryReader{bytes.NewReader(data)}, nil
}

// version rebuilds the metafile of a recorded track's content, and finds its
// bytes. Both are nil for a CID no recording has.
func (s *recordedStore) version(ctx context.Context, cid string) (*Metafile, *Clip, error) {
	track, parts, err := s.state.RecordedTrackVersion(ctx, cid)
	if err != nil || track == nil {
		return nil, nil, err
	}
	var rt recordedTrack
	if err := json.Unmarshal([]byte(track.Track), &rt); err != nil {
		return nil, nil, fmt.Errorf("decode recorded track %s: %w", track.URI, err)
	}
	objs, err := s.state.S3SegmentsForSession(ctx, track.Session)
	if err != nil {
		return nil, nil, err
	}
	keys := make(map[string]string, len(objs))
	for _, obj := range objs {
		keys[obj.ID] = obj.Key
	}
	clip := &Clip{store: s.Store}
	var segments []MetafileSegment
	for _, part := range parts {
		key, ok := keys[part.ObjectID]
		if !ok {
			return nil, nil, fmt.Errorf("recording object %s of track %s: %w", part.ObjectID, track.URI, blob.ErrNotFound)
		}
		segs, err := decodeSegments(part.Segments)
		if err != nil {
			return nil, nil, fmt.Errorf("decode segments of track %s: %w", track.URI, err)
		}
		for _, seg := range segs {
			segments = append(segments, seg.MetafileSegment)
			clip.parts = append(clip.parts, clipPart{key: key, off: seg.ObjectOffset, size: seg.Size})
		}
	}
	meta := rt.Meta
	meta.Recording = true
	meta.BlobCID, meta.BlobSize = cid, parts[len(parts)-1].Size
	id := trackIDString(rt.Blob.ID)
	t := meta.Tracks[id]
	t.BlobCID, t.BlobSize, t.Segments = meta.BlobCID, meta.BlobSize, segments
	meta.Tracks = map[string]MetafileTrack{id: t}
	return &meta, clip, nil
}

type memoryReader struct{ *bytes.Reader }

func (memoryReader) Close() error { return nil }
