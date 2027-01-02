package media

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"sync"

	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/log"
)

// sourceAudioKeep is how many recent source segments' Opus tracks a node
// keeps per streamer, to pair with the rendition addenda that follow them
// a transcoder round trip later.
const sourceAudioKeep = 8

var ErrAudioSourceMissing = errors.New("rendition source audio is not ready")

type sourceAudio struct {
	tfdt uint64            // the source video track's first decode time
	opus map[string][]byte // the main group's Opus track and each stem's, canonical bytes by track id
}

// sourceOpus returns a source segment's Opus tracks, the main group's and
// each stem's, so a rendition viewer gets the stems too, with its video
// track's first decode time, which the renditions transcoded from it share.
func sourceOpus(ctx context.Context, seg []byte) (uint64, map[string][]byte, bool) {
	events, err := unwrapMuxlEvents(ctx, seg)
	if err != nil {
		log.Debug(ctx, "rendition playback: could not read source segment", "error", err)
		return 0, nil, false
	}
	cat, tracks := catalogAndTracks(events)
	if cat == nil || cat.Video == nil || cat.Audio == nil || tracks == nil {
		return 0, nil, false
	}
	// The renditions are transcoded from, and retimed onto, the source's
	// primary video track (lowest track ID, whether H.264, AV1, etc.).
	var videoID string
	if v, _, ok := pickVideoTrack(cat, nil); ok {
		videoID = strconv.FormatUint(uint64(v.TrackID()), 10)
	}
	all := audioTracks(cat)
	var opusIDs []uint32
	for _, a := range mainAudioTracks(all) {
		if isOpusCodec(a.Codec) {
			opusIDs = append(opusIDs, a.TrackID())
			break
		}
	}
	if videoID == "" || len(opusIDs) == 0 {
		return 0, nil, false
	}
	for _, a := range stemOpusTracks(all) {
		opusIDs = append(opusIDs, a.TrackID())
	}
	opus := map[string][]byte{}
	for _, id := range opusIDs {
		key := strconv.FormatUint(uint64(id), 10)
		if len(tracks[key]) > 0 {
			opus[key] = tracks[key]
		}
	}
	if len(opus) == 0 {
		return 0, nil, false
	}
	tfdt, ok := firstTfdt(tracks[videoID])
	return tfdt, opus, ok
}

// rememberSourceAudio keeps a replicated source segment's Opus tracks (see
// sourceOpus), keyed by its video's first decode time, for
// PublishRenditionsForPlayback.
func (mm *MediaManager) rememberSourceAudio(ctx context.Context, did string, seg []byte) {
	tfdt, opus, ok := sourceOpus(ctx, seg)
	if !ok {
		return
	}
	mm.sourceAudioMu.Lock()
	defer mm.sourceAudioMu.Unlock()
	if mm.sourceAudios == nil {
		mm.sourceAudios = map[string][]sourceAudio{}
	}
	list := mm.sourceAudios[did]
	// A publisher reconnect starts a fresh media timeline, so early tfdt
	// values repeat while the previous session's entries are still cached:
	// the newest audio at a tfdt is the one that goes with the renditions
	// arriving now, so it replaces an older entry rather than sitting
	// behind it.
	replaced := false
	for i := range list {
		if list[i].tfdt == tfdt {
			list[i].opus = opus
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, sourceAudio{tfdt: tfdt, opus: opus})
	}
	if len(list) > sourceAudioKeep {
		list = list[len(list)-sourceAudioKeep:]
	}
	mm.sourceAudios[did] = list
}

func (mm *MediaManager) sourceAudioAt(did string, tfdt uint64) map[string][]byte {
	mm.sourceAudioMu.Lock()
	defer mm.sourceAudioMu.Unlock()
	list := mm.sourceAudios[did]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].tfdt == tfdt {
			return list[i].opus
		}
	}
	return nil
}

// PublishRenditionsForPlayback makes an addendum of rendition tracks (see
// MintVideoRenditions) playable over WebRTC on this node: each rendition,
// paired with the Opus audio of the source segment it was transcoded from
// (the renditions are re-timed onto the source video's decode time, which
// is the pairing key), is packetized and published on the bus under the
// rendition's name ("720p"), as the transcoding node publishes its own. A
// node that only syndicates the stream received the renditions for HLS but
// had nothing on its bus, so a WebRTC viewer who picked one got no video.
func (mm *MediaManager) PublishRenditionsForPlayback(ctx context.Context, did string, addendum []byte, published bool) error {
	if mm.bus == nil {
		return nil
	}
	missingSource := false
	packets := mm.renditionPackets(ctx, addendum, func(tfdt uint64) map[string][]byte {
		opus := mm.sourceAudioAt(did, tfdt)
		missingSource = missingSource || opus == nil
		return opus
	})
	if missingSource && len(packets) == 0 {
		return ErrAudioSourceMissing
	}
	for _, p := range packets {
		mm.bus.PublishSegment(ctx, did, p.Name, &bus.Seg{PacketizedData: p.Packet, Published: published})
	}
	return nil
}

// RenditionPacket is one playback quality of an addendum, packetized under its
// dimension-based playback name (e.g. "720p", "360p"). When an addendum carries
// multiple codecs at the same dimensions (e.g. 720p AV1 + 720p H.264), their
// video tracks are combined into a single Packet with one copy of audio.
type RenditionPacket struct {
	TrackID  uint32
	TrackIDs []uint32
	Name     string
	Packet   *bus.PacketizedSegment
}

// PacketizeRenditionsNamed packetizes each rendition quality of an addendum this
// node minted from source, paired with source's own Opus tracks, preserving each
// quality's dimension-based playback name.
func (mm *MediaManager) PacketizeRenditionsNamed(ctx context.Context, source, addendum []byte) []RenditionPacket {
	_, opus, ok := sourceOpus(ctx, source)
	if !ok {
		return nil
	}
	return mm.renditionPackets(ctx, addendum, func(uint64) map[string][]byte { return opus })
}

// PacketizeRenditions packetizes each rendition of an addendum this node
// minted from source, paired with source's own Opus tracks: the mix and
// the stems, which the transcoder's output lacks. The result is keyed by
// track id (see RenditionTrackID); a rendition that can't be paired is
// missing from it.
func (mm *MediaManager) PacketizeRenditions(ctx context.Context, source, addendum []byte) map[uint32]*bus.PacketizedSegment {
	packets := mm.PacketizeRenditionsNamed(ctx, source, addendum)
	if len(packets) == 0 {
		return nil
	}
	out := make(map[uint32]*bus.PacketizedSegment, len(packets))
	for _, p := range packets {
		for _, tid := range p.TrackIDs {
			out[tid] = p.Packet
		}
	}
	return out
}

// renditionPackets groups rendition tracks in an addendum by playback name
// (combining multiple codecs at the same dimensions into one packet with a
// single copy of source Opus audio) and packetizes each group concurrently.
func (mm *MediaManager) renditionPackets(ctx context.Context, addendum []byte, opusAt func(tfdt uint64) map[string][]byte) []RenditionPacket {
	if len(addendum) == 0 {
		return nil
	}
	events, err := unwrapMuxlEvents(ctx, addendum)
	if err != nil {
		log.Warn(ctx, "rendition playback: could not read addendum", "error", err)
		return nil
	}
	cat, tracks := catalogAndTracks(events)
	if cat == nil || cat.Video == nil || tracks == nil {
		return nil
	}

	type qualityGroup struct {
		name     string
		trackIDs []uint32
		m4s      map[string][]byte
	}
	groupsByName := map[string]*qualityGroup{}
	var groups []*qualityGroup
	for _, v := range videoTracks(cat) {
		id := strconv.FormatUint(uint64(v.TrackID()), 10)
		video := tracks[id]
		if v.CodedHeight == 0 || len(video) == 0 {
			continue
		}
		tfdt, ok := firstTfdt(video)
		if !ok {
			continue
		}
		opus := opusAt(tfdt)
		if opus == nil {
			log.Debug(ctx, "rendition playback: no source audio for this rendition segment", "tfdt", tfdt)
			continue
		}
		name := RenditionName(v.CodedWidth, v.CodedHeight)
		g := groupsByName[name]
		if g == nil {
			m4s := make(map[string][]byte, len(opus)+2)
			for key, track := range opus {
				m4s[key] = track
			}
			g = &qualityGroup{name: name, m4s: m4s}
			groupsByName[name] = g
			groups = append(groups, g)
		}
		g.trackIDs = append(g.trackIDs, v.TrackID())
		g.m4s[id] = video
	}

	// One Packetize per playback name, concurrently.
	var mu sync.Mutex
	var wg sync.WaitGroup
	var packets []RenditionPacket
	for _, g := range groups {
		wg.Go(func() {
			packet, err := Packetize(ctx, mm.cli, &bus.Seg{Muxl: concatTracksByID(g.m4s)})
			if err != nil {
				log.Warn(ctx, "rendition playback: could not packetize rendition", "rendition", g.name, "error", err)
				return
			}
			mu.Lock()
			packets = append(packets, RenditionPacket{
				TrackID:  g.trackIDs[0],
				TrackIDs: g.trackIDs,
				Name:     g.name,
				Packet:   packet,
			})
			mu.Unlock()
		})
	}
	wg.Wait()
	sort.Slice(packets, func(i, j int) bool { return packets[i].TrackID < packets[j].TrackID })
	return packets
}
