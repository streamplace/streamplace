package vod

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
)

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
	// SourceDID and SourceSigningKey are the account and key the segments' S2PA
	// manifests name. The key's owner still has to be checked before trusting them.
	SourceDID        string `json:"sourceDid,omitempty"`
	SourceSigningKey string `json:"sourceSigningKey,omitempty"`
	// ClippingPolicy caches the S2PA-burned clipping policy ("everyone", "mods", "off") of the signed segments.
	ClippingPolicy string `json:"clippingPolicy,omitempty"`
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
	// Text-track encoding: language is BCP 47, label is captions.Source.
	Language string `json:"language,omitempty"`
	Label    string `json:"label,omitempty"`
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
	// DecodeTimeKnown distinguishes a genuine zero tfdt from legacy indexes
	// that lack decode times. Caption placement uses the reference AV clock.
	FirstDecodeTicks uint64 `json:"firstDecodeTicks,omitempty"`
	DecodeTimeKnown  bool   `json:"decodeTimeKnown,omitempty"`
	// Text identity and reference clock belong to this GoP, not to the final
	// merged catalog or the physical ordering of neighboring byte ranges.
	CaptionLanguage       string `json:"captionLanguage,omitempty"`
	CaptionLabel          string `json:"captionLabel,omitempty"`
	CaptionReferenceTicks uint64 `json:"captionReferenceTicks,omitempty"`
	CaptionReferenceScale uint32 `json:"captionReferenceScale,omitempty"`
	CaptionOffsetNanos    int64  `json:"captionOffsetNanos,omitempty"`
	// Discontinuity marks a segment that begins a new continuous timeline —
	// its decode time jumped backward relative to the previous segment of the
	// same track. This happens when a recording concatenates multiple ingest
	// sessions (the streamer disconnected/reconnected or stopped and restarted),
	// each restarting its tfdt near zero. The HLS playlist generator emits an
	// EXT-X-DISCONTINUITY before such a segment so players re-anchor the
	// timeline instead of choking on the backward jump. Omitted (false) for the
	// common single-session case.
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

	// trackOffsets, when set, counts bytes per track instead: each track is
	// going into a blob of its own.
	trackOffsets map[string]int64

	// lastTFDT / tfdtSeen track each track's previous baseMediaDecodeTime so a
	// backward jump (a concatenated reconnect/restart) can be flagged as a
	// discontinuity. See MetafileSegment.Discontinuity.
	lastTFDT        map[string]uint64
	tfdtSeen        map[string]bool
	summaryPolicy   string
	sourceDID       string
	sourceKey       string
	textConfigs     map[string]muxl.TextTrack
	referenceScale  uint32
	referenceTicks  uint64
	referenceOffset time.Duration
}

// newMetafileBuilder builds a metafile whose segment offsets count from the
// first canonical segment, whatever header a blob stores ahead of it.
func newMetafileBuilder(ctx context.Context, store blob.Store) *metafileBuilder {
	return &metafileBuilder{
		ctx:           ctx,
		store:         store,
		trackInitCIDs: map[string]string{},
		trackSegments: map[string][]MetafileSegment{},
		lastTFDT:      map[string]uint64{},
		tfdtSeen:      map[string]bool{},
		textConfigs:   map[string]muxl.TextTrack{},
	}
}

// The flat MP4 sample tables address signed chunks in numeric MP4 track ID order.
func sortedTrackIDs(ev *muxl.MuxlEvent) []string {
	ids := make([]string, 0, len(ev.Tracks))
	for id := range ev.Tracks {
		ids = append(ids, id)
	}
	return sortTrackIDs(ids)
}

func sortTrackIDs(ids []string) []string {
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
		if ev.Catalog != nil && ev.Catalog.Text != nil {
			for _, c := range ev.Catalog.Text.Renditions {
				id := strconv.FormatUint(uint64(c.TrackID()), 10)
				b.textConfigs[id] = muxl.TextTrack{TrackID: c.TrackID(), Language: c.Language, Label: c.Label}
			}
		}
		b.catalog = mergeCatalog(b.catalog, ev.Catalog)
		// Write per-track init bytes to the blob.Store keyed by their
		// own BDASL CID.
		for tid, initBytes := range ev.TrackInits {
			cid, err := writeInitBlob(b.ctx, b.store, initBytes)
			if err != nil {
				return fmt.Errorf("write init blob for track %s: %w", tid, err)
			}
			b.trackInitCIDs[tid] = cid
		}
	case "segment", "signed-segment":
		segPolicy := ""
		for _, tid := range ids {
			if b.sourceDID == "" {
				b.sourceDID, b.sourceKey = segmentSource(b.ctx, ev.Tracks[tid])
			}
			if segPolicy == "" {
				segPolicy = media.ExtractSegmentClippingPolicy(b.ctx, ev.Tracks[tid])
			}
		}
		if segPolicy != "" {
			b.summaryPolicy = PermissiveClippingPolicy(cmp.Or(b.summaryPolicy, segPolicy), segPolicy)
		}
		refID, scale := catalogCaptionReference(b.catalog, ev.Tracks)
		refTicks, referenceKnown := muxl.FirstTFDT(ev.Tracks[refID])
		if b.referenceScale != scale {
			if b.referenceScale != 0 {
				b.referenceOffset += captionTicks(b.referenceTicks, b.referenceScale)
			}
			b.referenceScale = scale
			b.referenceTicks = 0
		}
		var captionOffset time.Duration
		if scale != 0 {
			captionOffset = b.referenceOffset + captionTicks(b.referenceTicks, scale)
		}
		for _, tid := range ids {
			chunk := ev.Tracks[tid]
			// Flag a discontinuity when this track's decode time jumps backward
			// vs its previous segment — the signature of a concatenated
			// reconnect/restart. A normal stream's tfdt is strictly increasing
			// (tfdt[n] = tfdt[n-1] + duration[n-1]), so this never fires for a
			// clean single-session recording.
			disc := false
			tfdt, known := muxl.FirstTFDT(chunk)
			if known {
				if b.tfdtSeen[tid] && tfdt < b.lastTFDT[tid] {
					disc = true
				}
				b.lastTFDT[tid] = tfdt
				b.tfdtSeen[tid] = true
			}
			offset := b.runningOffset
			b.runningOffset += int64(len(chunk))
			if b.trackOffsets != nil {
				offset = b.trackOffsets[tid]
				b.trackOffsets[tid] += int64(len(chunk))
			}
			entry := MetafileSegment{
				Offset:           offset,
				Size:             int64(len(chunk)),
				DurationTicks:    ev.Durations[tid],
				SampleCount:      ev.SampleCounts[tid],
				Discontinuity:    disc,
				FirstDecodeTicks: tfdt,
				DecodeTimeKnown:  known,
				ClippingPolicy:   segPolicy,
			}
			if config, ok := b.textConfigs[tid]; ok {
				entry.CaptionLanguage = config.Language
				entry.CaptionLabel = config.Label
				if !referenceKnown || scale == 0 {
					return fmt.Errorf("caption reference AV clock missing")
				}
				entry.CaptionReferenceTicks = refTicks
				entry.CaptionReferenceScale = scale
				entry.CaptionOffsetNanos = int64(captionOffset)
			}
			b.trackSegments[tid] = append(b.trackSegments[tid], entry)
		}
		b.referenceTicks += ev.Durations[refID]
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
				if track.Type == "unknown" && b.catalog.Text != nil {
					for _, c := range b.catalog.Text.Renditions {
						if c.TrackID() == targetTID {
							track.Type = "text"
							track.Codec = c.Codec
							track.Timescale = c.Timescale()
							track.Language = c.Language
							track.Label = c.Label
							break
						}
					}
				}
			}
		}
		if track.Type == "text" {
			first := true
			for _, seg := range segments {
				if first {
					track.Language = seg.CaptionLanguage
					track.Label = seg.CaptionLabel
					first = false
					continue
				}
				if track.Language != seg.CaptionLanguage {
					track.Language = "und"
				}
				if track.Label != seg.CaptionLabel {
					track.Label = ""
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
		SourceDID:      b.sourceDID, SourceSigningKey: b.sourceKey,
	}
}

// finalizeTrack is the metafile of one track's own blob.
func (b *metafileBuilder) finalizeTrack(id, cid string, size int64) *Metafile {
	meta := b.Finalize(cid, size)
	meta.Tracks = map[string]MetafileTrack{id: meta.Tracks[id]}
	return meta
}

// MergeMetafiles is the metafile of a video whose tracks are spread over
// several blobs. Each track keeps its own BlobCID, and offsets become absolute
// within that blob. A track whose ID is already taken gets a new one.
func MergeMetafiles(metas []*Metafile) *Metafile {
	if len(metas) == 1 {
		return metas[0]
	}
	out := &Metafile{Tracks: map[string]MetafileTrack{}}
	var last uint64
	for _, m := range metas {
		if out.BlobCID == "" {
			out.BlobCID = m.BlobCID
		}
		out.BlobSize += m.BlobSize
		if out.SourceDID == "" {
			out.SourceDID, out.SourceSigningKey = m.SourceDID, m.SourceSigningKey
		}
		if m.ClippingPolicy != "" {
			out.ClippingPolicy = RestrictiveClippingPolicy(out.ClippingPolicy, m.ClippingPolicy)
		}
		for _, id := range sortTrackIDs(slices.Collect(maps.Keys(m.Tracks))) {
			t := m.Tracks[id]
			if m.FlatHeaderSize != 0 {
				t.Segments = slices.Clone(t.Segments)
				for i := range t.Segments {
					t.Segments[i].Offset += m.FlatHeaderSize
				}
			}
			if _, taken := out.Tracks[id]; taken {
				id = strconv.FormatUint(last+1, 10)
			}
			if n, err := strconv.ParseUint(id, 10, 32); err == nil {
				last = max(last, n)
			}
			out.Tracks[id] = t
		}
	}
	return out
}

// FilterSegments returns the subset of segments that overlap
// [startMS, endMS). Segments are GOP-aligned, so any segment whose
// time span intersects the requested range is included in full —
// no sub-segment splitting. Bounds are in the parent video's
// timeline; clip-record local times must be composed by the caller
// before they get here.
// It also returns the discontinuity sequence: the number of discontinuity
// boundaries at or before the first returned segment (i.e. trimmed off the
// front), which the caller emits as EXT-X-DISCONTINUITY-SEQUENCE so a clipped
// playlist's timeline stays correct.
func FilterSegments(segments []MetafileSegment, timescale uint32, startMS, endMS *int64) ([]MetafileSegment, int) {
	if startMS == nil && endMS == nil {
		return segments, 0
	}
	tsf := float64(timescale)
	startTicks := int64(0)
	endTicks := int64(1 << 62)
	if startMS != nil {
		startTicks = int64(float64(*startMS) / 1e3 * tsf)
	}
	if endMS != nil {
		endTicks = int64(float64(*endMS) / 1e3 * tsf)
	}

	out := segments[:0:0]
	cursor := int64(0)
	discontinuitySeq := 0
	started := false
	for _, seg := range segments {
		segEnd := cursor + int64(seg.DurationTicks)
		if segEnd > startTicks && cursor < endTicks {
			// The first served segment being itself a boundary is reflected in
			// the discontinuity sequence rather than an inline tag.
			if !started && seg.Discontinuity {
				discontinuitySeq++
			}
			started = true
			out = append(out, seg)
		} else if !started && seg.Discontinuity {
			discontinuitySeq++
		}
		cursor = segEnd
	}
	return out, discontinuitySeq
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
