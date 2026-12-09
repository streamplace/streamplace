package vod

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
)

// firstTFDT walks the ISO-BMFF boxes of a segment chunk (per-track moof+mdat,
// possibly prefixed by c2pa/muxl uuid boxes) and returns the
// baseMediaDecodeTime from the first tfdt box it finds. Minimal walker:
// recurses into moof/traf containers and skips everything else. ok=false if no
// tfdt is present or a box uses 64-bit/extends-to-EOF sizing (not expected in
// canonical MUXL segments).
func firstTFDT(box []byte) (uint64, bool) {
	for len(box) >= 8 {
		size := int(binary.BigEndian.Uint32(box[0:4]))
		typ := string(box[4:8])
		if size < 8 || size > len(box) {
			return 0, false
		}
		payload := box[8:size]
		switch typ {
		case "moof", "traf":
			if v, ok := firstTFDT(payload); ok {
				return v, true
			}
		case "tfdt":
			if len(payload) >= 1 {
				switch payload[0] { // version
				case 0:
					if len(payload) >= 8 {
						return uint64(binary.BigEndian.Uint32(payload[4:8])), true
					}
				case 1:
					if len(payload) >= 12 {
						return binary.BigEndian.Uint64(payload[4:12]), true
					}
				}
			}
		}
		box = box[size:]
	}
	return 0, false
}

// Metafile is the per-blob HLS playback index emitted alongside a
// processed VOD blob. JSON shape mirrors what `muxl hls` produces (see
// /home/iameli/code/muxl/src/hls.rs:write_metadata_json) — the playback
// worker and Streamplace's own playback handlers both consume it.
//
// blobCid identifies the primary content-addressed fMP4 in the
// blob.Store; tracks is keyed by stringified track ID. Each track's
// segments give absolute byte ranges within the primary blob, suitable
// for HLS EXT-X-BYTERANGE.
type Metafile struct {
	BlobCID  string                   `json:"blobCid"`
	BlobSize int64                    `json:"blobSize"`
	Tracks   map[string]MetafileTrack `json:"tracks"`
	// FlatHeaderSize is the byte length of the synthesized flat-MP4 header that
	// the canonical fragments are stored behind in the blob ([flat-header][
	// fragments]). Segment Offsets are fragment-relative (from 0), so HLS adds
	// this to reach the right byte range in the blob; the flat-MP4 path serves
	// the whole blob directly. Zero for legacy [init][segments] blobs whose
	// offsets are already absolute.
	FlatHeaderSize int64 `json:"flatHeaderSize,omitempty"`
	// SourceDID identifies the verified origin streamer account for clips materialized from a livestream.
	SourceDID        string `json:"sourceDid,omitempty"`
	SourceSigningKey string `json:"sourceSigningKey,omitempty"`
	// ClippingPolicy caches the S2PA-burned clipping policy ("everyone", "mods", "off") of the signed segments.
	ClippingPolicy string `json:"clippingPolicy,omitempty"`
	// IsClip marks a standalone content blob materialized for a clip.
	IsClip bool `json:"isClip,omitempty"`
}

// HasSegmentClippingPolicies reports whether any track segment carries a per-segment S2PA clippingPolicy.
func (m *Metafile) HasSegmentClippingPolicies() bool {
	if m == nil {
		return false
	}
	for _, tr := range m.Tracks {
		for _, seg := range tr.Segments {
			if seg.ClippingPolicy != "" {
				return true
			}
		}
	}
	return false
}

// MetafileTrack describes one track within a MUXL container.
type MetafileTrack struct {
	Type      string            `json:"type"`
	Codec     string            `json:"codec"`
	Timescale uint32            `json:"timescale"`
	InitCID   string            `json:"initCid"`
	BlobCID   string            `json:"blobCid"`
	BlobSize  int64             `json:"blobSize"`
	Segments  []MetafileSegment `json:"segments"`
	// Video-only — omitempty matches muxl's "present on video tracks,
	// absent on audio" output shape.
	Width  uint32 `json:"width,omitempty"`
	Height uint32 `json:"height,omitempty"`
	// Audio-only.
	Channels   uint32 `json:"channels,omitempty"`
	SampleRate uint32 `json:"sampleRate,omitempty"`
	// Group is the track's alternateGroup: the lowest is the full mix,
	// higher ones are stems (absent on older metafiles: all one group).
	Group uint32 `json:"group,omitempty"`
}

// MetafileSegment is one GOP-sized byte range within the blob.
type MetafileSegment struct {
	Offset        int64  `json:"offset"`
	Size          int64  `json:"size"`
	DurationTicks uint64 `json:"durationTicks"`
	SampleCount   uint32 `json:"sampleCount"`
	// StartTicks records this segment's original pre-redaction timeline offset
	// (in the track's timescale) when earlier segments were excised via redaction,
	// so existing timestamp-referenced clips do not shift across jump-cuts.
	StartTicks *uint64 `json:"startTicks,omitempty"`
	// WallStartMs records the original livestream wall-clock start timestamp (Unix ms)
	// for segments finalized from live-rec/ objects so VOD and live-rec/ redactions stay linked.
	WallStartMs *int64 `json:"wallStartMs,omitempty"`
	// Discontinuity marks a segment that begins a new continuous timeline —
	// its decode time jumped backward or forward across an excised gap.
	Discontinuity bool `json:"discontinuity,omitempty"`
	// ClippingPolicy records this segment's S2PA-burned clipping policy ("everyone", "mods", "off").
	ClippingPolicy string `json:"clippingPolicy,omitempty"`
}

// metafileBuilder consumes the rich event stream from the muxl
// concatenator and incrementally assembles a Metafile. It also writes
// each per-track init segment to the blob.Store eagerly, since they're
// content-addressed (`blobs/<initCid>.mp4`) and idempotent on retry.
//
// The builder doesn't know the primary blob's CID until the whole
// stream has been hashed by the upstream bdasl.Writer; the caller
// passes it in via Finalize.
type metafileBuilder struct {
	ctx   context.Context
	store blob.Store

	catalog       *muxl.MuxlCatalog
	trackInitCIDs map[string]string // trackID -> initCID
	trackSegments map[string][]MetafileSegment

	runningOffset int64 // bytes written to the concatenated output so far
	seenInit      bool

	// leadingInitInBlob is true when the blob being measured physically begins
	// with the init segment ([init][segments], the legacy/transfer shape), so
	// segment offsets start after it. False for the flat-MP4 shape, where the
	// stored blob is [flat-header][bare fragments]: segment offsets are
	// fragment-relative (from 0) and HLS adds the flat-header size at serve time.
	leadingInitInBlob bool

	// lastTFDT / lastDur / tfdtSeen track each track's previous baseMediaDecodeTime
	// and duration so backward resets or forward jump-cut gaps can be flagged as discontinuities.
	lastTFDT      map[string]uint64
	lastDur       map[string]uint64
	tfdtSeen      map[string]bool
	summaryPolicy string
}

func newMetafileBuilder(ctx context.Context, store blob.Store) *metafileBuilder {
	return &metafileBuilder{
		ctx:               ctx,
		store:             store,
		trackInitCIDs:     map[string]string{},
		trackSegments:     map[string][]MetafileSegment{},
		leadingInitInBlob: true,
		lastTFDT:          map[string]uint64{},
		lastDur:           map[string]uint64{},
		tfdtSeen:          map[string]bool{},
	}
}

// newFragmentMetafileBuilder builds a metafile whose segment offsets are
// relative to the bare canonical fragments (from 0), for the flat-MP4 blob
// shape [flat-header][fragments] where the fragments don't start at byte 0.
func newFragmentMetafileBuilder(ctx context.Context, store blob.Store) *metafileBuilder {
	b := newMetafileBuilder(ctx, store)
	b.leadingInitInBlob = false
	return b
}

// The flat MP4 sample tables address signed chunks in numeric MP4 track ID order.
func sortedTrackIDs(ev *muxl.MuxlEvent) []string {
	ids := make([]string, 0, len(ev.Tracks))
	for id := range ev.Tracks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if len(ids[i]) != len(ids[j]) {
			return len(ids[i]) < len(ids[j])
		}
		return ids[i] < ids[j]
	})
	return ids
}

// Observe processes one MuxlEvent. Order matters — events must arrive
// in the same order they're written to the output stream, since that's
// how byte offsets get computed.
func (b *metafileBuilder) Observe(ev *muxl.MuxlEvent, ids []string) error {
	switch ev.Type {
	case "init":
		if b.seenInit {
			// Mid-stream init swap (catalog change). Doesn't happen in
			// today's single-input VOD pipeline; if it ever does we'd
			// need a richer schema (sub-archives per init). Warn loudly
			// rather than silently produce a wrong metafile.
			log.Warn(b.ctx, "metafile: mid-stream init swap; offsets after this point may be wrong")
		}
		b.seenInit = true
		b.catalog = ev.Catalog
		// Write per-track init bytes to the blob.Store keyed by their
		// own BDASL CID. The primary blob's init occupies bytes
		// [0, len(ev.Data)) in the output; advance runningOffset by
		// that amount so the first segment's offset is correct.
		for tid, initBytes := range ev.TrackInits {
			if b.store == nil {
				continue
			}
			cid, err := writeInitBlob(b.ctx, b.store, initBytes)
			if err != nil {
				return fmt.Errorf("write init blob for track %s: %w", tid, err)
			}
			b.trackInitCIDs[tid] = cid
		}
		// Advance past the leading init only when it physically prefixes the
		// blob. For the flat-MP4 shape the fragments start at 0 (the flat-header
		// is added at serve/store time, not measured here).
		if b.leadingInitInBlob {
			b.runningOffset = int64(len(ev.Data))
		} else {
			b.runningOffset = 0
		}
	case "segment", "signed-segment":
		segPolicy := ""
		for _, tid := range ids {
			if cp := media.ExtractSegmentClippingPolicy(b.ctx, ev.Tracks[tid]); cp != "" {
				segPolicy = cp
				break
			}
		}
		if segPolicy != "" {
			if b.summaryPolicy == "" {
				b.summaryPolicy = segPolicy
			} else {
				b.summaryPolicy = PermissiveClippingPolicy(b.summaryPolicy, segPolicy)
			}
		}
		for _, tid := range ids {
			chunk := ev.Tracks[tid]
			// Flag a discontinuity when this track's decode time jumps backward
			// vs its previous segment — the signature of a concatenated
			// reconnect/restart. A normal stream's tfdt is strictly increasing
			// (tfdt[n] = tfdt[n-1] + duration[n-1]), so this never fires for a
			// clean single-session recording.
			disc := false
			if tfdt, ok := firstTFDT(chunk); ok {
				if b.tfdtSeen[tid] {
					expected := b.lastTFDT[tid] + b.lastDur[tid]
					tolerance := max(b.lastDur[tid]/4, uint64(1))
					if tfdt < b.lastTFDT[tid] || (b.lastDur[tid] > 0 && (tfdt+tolerance < expected || tfdt > expected+tolerance)) {
						disc = true
					}
				}
				b.lastTFDT[tid] = tfdt
				b.lastDur[tid] = ev.Durations[tid]
				b.tfdtSeen[tid] = true
			}
			b.trackSegments[tid] = append(b.trackSegments[tid], MetafileSegment{
				Offset:         b.runningOffset,
				Size:           int64(len(chunk)),
				DurationTicks:  ev.Durations[tid],
				SampleCount:    ev.SampleCounts[tid],
				Discontinuity:  disc,
				ClippingPolicy: segPolicy,
			})
			b.runningOffset += int64(len(chunk))
		}
	default:
		log.Warn(b.ctx, "metafile: unexpected event type; skipping", "type", ev.Type)
	}
	return nil
}

// Finalize assembles and returns the Metafile. cid is the primary
// blob's BDASL CID (from the upstream hasher); size is the total
// blob size in bytes.
func (b *metafileBuilder) Finalize(cid string, size int64) *Metafile {
	tracks := map[string]MetafileTrack{}
	for tid, segments := range b.trackSegments {
		track := MetafileTrack{
			Type:     "unknown",
			InitCID:  b.trackInitCIDs[tid],
			BlobCID:  cid,
			BlobSize: size,
			Segments: segments,
		}
		// Look up the per-track config in the catalog. Track keys are
		// stringified u32; the catalog stores them in CMAF Container
		// metadata.
		if b.catalog != nil {
			tidUint, err := strconv.ParseUint(tid, 10, 32)
			if err == nil {
				targetTID := uint32(tidUint)
				if b.catalog.Video != nil {
					for _, c := range b.catalog.Video.Renditions {
						if c.TrackID() == targetTID {
							track.Type = "video"
							track.Codec = c.Codec
							track.Timescale = c.Timescale()
							track.Width = c.CodedWidth
							track.Height = c.CodedHeight
							break
						}
					}
				}
				if track.Type == "unknown" && b.catalog.Audio != nil {
					for _, c := range b.catalog.Audio.Renditions {
						if c.TrackID() == targetTID {
							track.Type = "audio"
							track.Codec = c.Codec
							track.Timescale = c.Timescale()
							track.Channels = c.NumberOfChannels
							track.SampleRate = c.SampleRate
							track.Group = c.AlternateGroup
							break
						}
					}
				}
			}
		}
		tracks[tid] = track
	}
	return &Metafile{
		BlobCID:        cid,
		BlobSize:       size,
		Tracks:         tracks,
		ClippingPolicy: b.summaryPolicy,
	}
}

// writeMetafile JSON-encodes m and writes it to the store at
// blobs/<cid>.json. Wraps the upload in a span so the cost is visible.
func writeMetafile(ctx context.Context, store blob.Store, cid string, m *Metafile) error {
	ctx, span := vodTracer.Start(ctx, "vod.writeMetafile", trace.WithAttributes(
		attribute.String("cid", cid),
		attribute.Int("track_count", len(m.Tracks)),
	))
	defer span.End()

	body, err := json.Marshal(m)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("marshal metafile: %w", err)
	}
	key := BlobsPrefix + cid + ".json"
	w, err := store.NewWriter(ctx, key, "application/json")
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("open metafile writer: %w", err)
	}
	defer w.Close()
	if _, err := w.Write(body); err != nil {
		span.RecordError(err)
		return fmt.Errorf("write metafile: %w", err)
	}
	if err := w.Complete(); err != nil {
		span.RecordError(err)
		return fmt.Errorf("complete metafile: %w", err)
	}
	span.SetAttributes(attribute.Int("metafile_bytes", len(body)))
	log.Log(ctx, "wrote VOD metafile",
		"key", key,
		"bytes", len(body),
		"tracks", len(m.Tracks),
	)
	return nil
}

// readMetafile loads and decodes the metafile written by writeMetafile
// (blobs/<cid>.json). Used by server-side thumbnail backfill, which needs
// the per-track segment table to pick a frame to render.
func readMetafile(ctx context.Context, store blob.Store, cid string) (*Metafile, error) {
	data, err := readWholeBlob(ctx, store, BlobsPrefix+cid+".json")
	if err != nil {
		return nil, fmt.Errorf("open metafile: %w", err)
	}
	var m Metafile
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode metafile: %w", err)
	}
	return &m, nil
}

// writeInitBlob writes per-track init bytes to the blob.Store keyed by
// their BDASL CID. Content-addressed and idempotent: if a previous run
// (or another VOD with the same init bytes) already wrote this blob,
// the Move is a no-op overwrite.
func writeInitBlob(ctx context.Context, store blob.Store, initBytes []byte) (string, error) {
	hasher := bdasl.NewWriter()
	if _, err := hasher.Write(initBytes); err != nil {
		return "", fmt.Errorf("hash init bytes: %w", err)
	}
	cid := hasher.CID()
	key := BlobsPrefix + cid + ".mp4"
	w, err := store.NewWriter(ctx, key, "video/mp4")
	if err != nil {
		return "", fmt.Errorf("open init writer: %w", err)
	}
	defer w.Close()
	if _, err := w.Write(initBytes); err != nil {
		return "", fmt.Errorf("write init bytes: %w", err)
	}
	if err := w.Complete(); err != nil {
		return "", fmt.Errorf("complete init upload: %w", err)
	}
	log.Debug(ctx, "wrote init blob", "cid", cid, "size", len(initBytes))
	return cid, nil
}
