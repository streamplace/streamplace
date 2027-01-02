package vod

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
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
	"stream.place/streamplace/pkg/s3"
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
	// TrustedTranscoders caches per-streamer trusted transcoder DIDs from the
	// S2PA-burned distributionPolicy so holders can evaluate trust offline.
	TrustedTranscoders []string `json:"trustedTranscoders,omitempty"`
	// Recording is set on the metafile of a track whose recording isn't finished:
	// its bytes can only be read through this node.
	Recording bool `json:"recording,omitempty"`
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
	// SignerKey is the did:key that S2PA-signed this track's segments, if known.
	SignerKey string `json:"signerKey,omitempty"`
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
	// CaptionOffsetNanos is where CaptionReferenceTicks is on the original timeline.
	CaptionOffsetNanos int64 `json:"captionOffsetNanos,omitempty"`
	// Discontinuity marks a segment that begins a new continuous timeline —
	// its decode time jumped backward relative to the previous segment of the
	// same track. This happens when a recording concatenates multiple ingest
	// sessions (the streamer disconnected/reconnected or stopped and restarted),
	// each restarting its tfdt near zero. The HLS playlist generator emits an
	// EXT-X-DISCONTINUITY before such a segment so players re-anchor the
	// timeline instead of choking on the backward jump. Omitted (false) for the
	// common single-session case.
	Discontinuity bool `json:"discontinuity,omitempty"`
	// StartTicks is where the segment is on the track's original timeline, when
	// that isn't the sum of the durations before it: media was cut out, or never
	// arrived. Times that name a moment of the track keep meaning that moment.
	StartTicks *uint64 `json:"startTicks,omitempty"`
	// WallStartMs is when the segment was streamed, in Unix milliseconds.
	WallStartMs int64 `json:"wallStartMs,omitempty"`
	// ClippingPolicy records this segment's S2PA-burned clipping policy ("everyone", "mods", "off").
	ClippingPolicy string `json:"clippingPolicy,omitempty"`
	// InitCID is the segment's init blob, when it isn't the track's.
	InitCID string `json:"initCid,omitempty"`
}

// Init is the CID of the init blob that seg, one of the track's, decodes with.
func (t MetafileTrack) Init(seg MetafileSegment) string {
	return cmp.Or(seg.InitCID, t.InitCID)
}

// PlayedMS is how long the track plays before atMS of its original timeline.
// The two differ once media was cut out.
func (t MetafileTrack) PlayedMS(atMS int64) int64 {
	var played uint64
	for _, seg := range t.Segments {
		start := played
		if seg.StartTicks != nil {
			start = *seg.StartTicks
		}
		if startMS := ticksMS(start, t.Timescale); atMS <= startMS {
			break
		} else if atMS < ticksMS(start+seg.DurationTicks, t.Timescale) {
			return ticksMS(played, t.Timescale) + atMS - startMS
		}
		played += seg.DurationTicks
	}
	return ticksMS(played, t.Timescale)
}

type captionRefClock struct {
	ticks  uint64
	scale  uint32
	offset time.Duration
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
	trackInitCIDs map[string]string // trackID -> initCID of its first segment
	latestInits   map[string]string // trackID -> latest initCID
	trackSegments map[string][]MetafileSegment

	runningOffset int64 // bytes written to the concatenated output so far

	// wallStart, when set, tells when the segment at an offset of the stream was
	// streamed. Offsets only go up.
	wallStart func(offset int64) int64

	// placed, when set, says where segments are on their tracks' timelines, by
	// track ID and the time they were streamed.
	placed map[string]map[int64]uint64

	// trackOffsets, when set, counts bytes per track instead: each track is
	// going into a blob of its own.
	trackOffsets map[string]int64

	// clocks follow each track's decode time, to flag discontinuities and place
	// segments on the original timeline.
	clocks             map[string]*trackClock
	summaryPolicy      string
	sourceDID          string
	sourceKey          string
	trustedTranscoders []string
	trackSigners       map[string]string
	textConfigs        map[string]muxl.TextTrack
	// end is how far along the original timeline the segments are, by the
	// reference track, whose timescale was referenceScale.
	end               time.Duration
	referenceScale    uint32
	streamStartWallMs int64                     // earliest wall-clock start across per-track objects
	timelineByWall    map[int64]time.Duration   // shared wall-clock -> stream timeline offset across per-track builders
	refClockByWall    map[int64]captionRefClock // shared wall-clock -> AV reference clock for per-track captions
}

// newMetafileBuilder builds a metafile whose segment offsets count from the
// first canonical segment, whatever header a blob stores ahead of it.
func newMetafileBuilder(ctx context.Context, store blob.Store) *metafileBuilder {
	return &metafileBuilder{
		ctx:           ctx,
		store:         store,
		trackInitCIDs: map[string]string{},
		latestInits:   map[string]string{},
		trackSegments: map[string][]MetafileSegment{},
		clocks:        map[string]*trackClock{},
		trackSigners:  map[string]string{},
		textConfigs:   map[string]muxl.TextTrack{},
	}
}

// recordedAt returns when the segment at an offset of a recording was streamed.
// Offsets have to go up from call to call.
func recordedAt(segs []s3.RecordedSegment) func(offset int64) int64 {
	var end int64
	i := -1
	return func(offset int64) int64 {
		for offset >= end && i+1 < len(segs) {
			i++
			end += segs[i].Size
		}
		if i < 0 {
			return 0
		}
		return segs[i].StartMs
	}
}

// trackClock follows a track's decode time from segment to segment.
type trackClock struct {
	seen     bool
	decode   uint64 // decode time of the latest segment
	duration uint64
	start    uint64 // where it starts on the original timeline
	played   uint64 // the durations of every segment so far
	wall     int64  // when it was streamed
}

func (b *metafileBuilder) clock(id string) *trackClock {
	c := b.clocks[id]
	if c == nil {
		c = &trackClock{}
		b.clocks[id] = c
	}
	return c
}

// startTimeline makes a track's timeline count from a decode time, rather than
// from its first segment.
func (b *metafileBuilder) startTimeline(id string, decode uint64) {
	b.clocks[id] = &trackClock{seen: true, decode: decode}
}

// advance moves on to the next segment, whose place on the original timeline is
// placed if that is known. It returns the place when it isn't just after the
// segments before it, and whether playback jumps there: the decode time went
// back (a concatenated reconnect or restart), or left a gap (media cut out, or
// lost).
func (c *trackClock) advance(decode uint64, known bool, duration uint64, placed *uint64) (start *uint64, jump bool) {
	at := c.start + c.duration
	if known && c.seen {
		next := c.decode + c.duration
		switch {
		case decode < c.decode:
			jump = true
		case decode > next+c.duration/4+1:
			at, jump = c.start+decode-c.decode, true
		}
	}
	if placed != nil {
		jump = jump || (c.played > 0 && *placed > c.start+c.duration+c.duration/4+1)
		at = *placed
	}
	c.seen, c.decode, c.duration, c.start = c.seen || known, decode, duration, at
	if at != c.played {
		start = &at
	}
	c.played += duration
	return start, jump
}

type placedSegment struct {
	start *uint64
	jump  bool
}

// place moves every track's clock on to its segment of a GoP. A track that first
// appears partway through starts where the reference track is by then.
func (b *metafileBuilder) place(ev *muxl.MuxlEvent, ids []string, refID string, refScale uint32, wall int64) map[string]placedSegment {
	out := make(map[string]placedSegment, len(ids))
	at := b.end
	put := func(tid string, rescaled bool) {
		clock := b.clock(tid)
		var start *uint64
		if known, ok := b.placed[tid][wall]; ok && wall != clock.wall {
			start = &known
		} else if scale := catalogTimescale(b.catalog, tid); scale != 0 && (rescaled || (!clock.seen && clock.played == 0)) {
			effAt := at
			if effAt == 0 && !clock.seen && clock.played == 0 && wall > 0 {
				if shared, ok := b.timelineByWall[wall]; ok && shared > 0 {
					effAt = shared
				} else if b.streamStartWallMs > 0 && wall > b.streamStartWallMs {
					effAt = time.Duration(wall-b.streamStartWallMs) * time.Millisecond
				}
			}
			if effAt > 0 {
				ticks := uint64(math.Round(effAt.Seconds() * float64(scale)))
				start = &ticks
			}
		}
		clock.wall = wall
		tfdt, known := muxl.FirstTFDT(ev.Tracks[tid])
		p := &placedSegment{}
		p.start, p.jump = clock.advance(tfdt, known, ev.Durations[tid], start)
		out[tid] = *p
	}
	if refScale != 0 {
		put(refID, b.referenceScale != 0 && b.referenceScale != refScale)
		b.referenceScale = refScale
		at = captionTicks(b.clock(refID).start, refScale)
		if b.timelineByWall != nil && wall > 0 {
			if _, exists := b.timelineByWall[wall]; !exists {
				b.timelineByWall[wall] = at
			}
		}
		b.end = captionTicks(b.clock(refID).start+ev.Durations[refID], refScale)
	}
	for _, tid := range ids {
		if tid != refID {
			put(tid, false)
		}
	}
	return out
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
			if b.store == nil {
				break // only the segments are wanted
			}
			cid, err := writeInitBlob(b.ctx, b.store, initBytes)
			if err != nil {
				return fmt.Errorf("write init blob for track %s: %w", tid, err)
			}
			b.latestInits[tid] = cid
		}
	case "segment", "signed-segment":
		var wall int64
		if b.wallStart != nil {
			wall = b.wallStart(b.runningOffset)
		}
		segPolicy := ""
		for _, tid := range ids {
			if b.sourceDID == "" || b.trackSigners[tid] == "" {
				did, key, trusted := segmentProvenance(b.ctx, ev.Tracks[tid])
				if b.sourceDID == "" && did != "" {
					b.sourceDID, b.sourceKey = did, key
				}
				if len(b.trustedTranscoders) == 0 && len(trusted) > 0 {
					b.trustedTranscoders = trusted
				}
				if b.trackSigners[tid] == "" && key != "" {
					b.trackSigners[tid] = key
				}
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
		places := b.place(ev, ids, refID, scale, wall)
		var captionOffset time.Duration
		if scale != 0 {
			captionOffset = captionTicks(b.clock(refID).start, scale)
			if referenceKnown && b.refClockByWall != nil && wall > 0 {
				if _, exists := b.refClockByWall[wall]; !exists {
					b.refClockByWall[wall] = captionRefClock{ticks: refTicks, scale: scale, offset: captionOffset}
				}
			}
		}
		for _, tid := range ids {
			chunk := ev.Tracks[tid]
			tfdt, known := muxl.FirstTFDT(chunk)
			start, disc := places[tid].start, places[tid].jump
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
				StartTicks:       start,
				WallStartMs:      wall,
				FirstDecodeTicks: tfdt,
				DecodeTimeKnown:  known,
				ClippingPolicy:   segPolicy,
			}
			if init := b.latestInits[tid]; b.trackInitCIDs[tid] == "" {
				b.trackInitCIDs[tid] = init
			} else if init != b.trackInitCIDs[tid] {
				entry.InitCID = init
			}
			if config, ok := b.textConfigs[tid]; ok {
				entry.CaptionLanguage = config.Language
				entry.CaptionLabel = config.Label
				cRefTicks, cRefScale, cOffset, cOK := refTicks, scale, captionOffset, referenceKnown && scale != 0
				if !cOK && b.refClockByWall != nil && wall > 0 {
					if shared, ok := b.refClockByWall[wall]; ok && shared.scale != 0 {
						cRefTicks, cRefScale, cOffset, cOK = shared.ticks, shared.scale, shared.offset, true
					}
				}
				if !cOK {
					if ts := catalogTimescale(b.catalog, tid); known && ts != 0 {
						cRefTicks, cRefScale, cOffset, cOK = tfdt, ts, captionTicks(b.clock(tid).start, ts), true
					}
				}
				if !cOK {
					return fmt.Errorf("caption reference AV clock missing")
				}
				entry.CaptionReferenceTicks = cRefTicks
				entry.CaptionReferenceScale = cRefScale
				entry.CaptionOffsetNanos = int64(cOffset)
			}
			b.trackSegments[tid] = append(b.trackSegments[tid], entry)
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
			Type:      "unknown",
			InitCID:   b.trackInitCIDs[tid],
			BlobCID:   cid,
			BlobSize:  size,
			Segments:  segments,
			SignerKey: b.trackSigners[tid],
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
		BlobCID:            cid,
		BlobSize:           size,
		Tracks:             tracks,
		ClippingPolicy:     b.summaryPolicy,
		SourceDID:          b.sourceDID,
		SourceSigningKey:   b.sourceKey,
		TrustedTranscoders: b.trustedTranscoders,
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
		out.Recording = out.Recording || m.Recording
		if out.SourceDID == "" {
			out.SourceDID, out.SourceSigningKey = m.SourceDID, m.SourceSigningKey
		}
		if len(out.TrustedTranscoders) == 0 && len(m.TrustedTranscoders) > 0 {
			out.TrustedTranscoders = m.TrustedTranscoders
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
		segStart := cursor
		if seg.StartTicks != nil {
			segStart = int64(*seg.StartTicks)
		}
		if segStart+int64(seg.DurationTicks) > startTicks && segStart < endTicks {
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
		cursor += int64(seg.DurationTicks)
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
