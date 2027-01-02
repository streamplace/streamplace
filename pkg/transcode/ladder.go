package transcode

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/renditions"
	"stream.place/streamplace/pkg/statedb"
)

// BrandingLadderKey is the branding key storing the runtime-tweakable JSON
// transcoding ladder in shared statedb (propagates across nodes without restart).
const BrandingLadderKey = "transcodeLadder"

func intPtr(v int) *int { return &v }

// DefaultLadder returns Streamplace's default high-quality AV1 transcoding ladder.
// Operators can override this at runtime via the transcodeLadder branding key.
func DefaultLadder() []Target {
	return []Target{
		{Name: "1080p-av1", MediaType: "video", Codec: "av1", Width: 1920, Height: 1080, Bitrate: 4_500_000, Preset: intPtr(8), CRF: intPtr(26)},
		{Name: "720p-av1", MediaType: "video", Codec: "av1", Width: 1280, Height: 720, Bitrate: 2_500_000, Preset: intPtr(8), CRF: intPtr(28)},
		{Name: "480p-av1", MediaType: "video", Codec: "av1", Width: 854, Height: 480, Bitrate: 1_200_000, Preset: intPtr(9), CRF: intPtr(30)},
		{Name: "360p-av1", MediaType: "video", Codec: "av1", Width: 640, Height: 360, Bitrate: 650_000, Preset: intPtr(9), CRF: intPtr(32)},
	}
}

// ParseLadderJSON decodes a JSON array of transcode targets (as stored in the
// transcodeLadder branding key).
func ParseLadderJSON(data []byte) ([]Target, error) {
	var rungs []Target
	if err := json.Unmarshal(data, &rungs); err != nil {
		return nil, fmt.Errorf("parse transcode ladder: %w", err)
	}
	for i := range rungs {
		if rungs[i].MediaType == "" {
			rungs[i].MediaType = "video"
		}
		rungs[i].Codec = strings.ToLower(strings.TrimSpace(rungs[i].Codec))
	}
	return rungs, nil
}

// DefaultH264Ladder returns Streamplace's standard H.264 ladder, used as the
// default for H.264-only backends such as Livepeer when no runtime override is set.
func DefaultH264Ladder() []Target {
	out := make([]Target, 0, len(renditions.DesiredRenditions))
	for _, r := range renditions.DesiredRenditions {
		out = append(out, Target{
			Name:      r.Name,
			MediaType: "video",
			Codec:     "h264",
			Width:     int(r.Width),
			Height:    int(r.Height),
			Bitrate:   r.Bitrate,
		})
	}
	return out
}

// ResolveLadder loads the active runtime transcoding ladder for broadcasterDID
// from shared statedb's transcodeLadder branding key. When unset, it falls back
// to legacy --transcode-renditions (if provided) or DefaultLadder (high-quality AV1).
func ResolveLadder(state *statedb.StatefulDB, broadcasterDID, legacyRenditions string) []Target {
	return ResolveLadderForEngine(state, broadcasterDID, legacyRenditions, nil)
}

// ResolveLadderForEngine behaves like ResolveLadder, falling back to
// DefaultH264Ladder for H.264-only engines (e.g. Livepeer) when no explicit
// runtime branding ladder or legacy flag is configured.
func ResolveLadderForEngine(state *statedb.StatefulDB, broadcasterDID, legacyRenditions string, eng Engine) []Target {
	if state != nil && broadcasterDID != "" {
		if b, err := state.GetBrandingBlob(broadcasterDID, BrandingLadderKey); err == nil && b != nil && len(b.Data) > 0 {
			if parsed, perr := ParseLadderJSON(b.Data); perr == nil {
				return parsed
			}
		}
	}
	if strings.TrimSpace(legacyRenditions) != "" {
		if rs, err := renditions.Ladder(legacyRenditions); err == nil && len(rs) > 0 {
			out := make([]Target, 0, len(rs))
			for _, r := range rs {
				out = append(out, Target{
					Name:      r.Name,
					MediaType: "video",
					Codec:     "h264",
					Width:     int(r.Width),
					Height:    int(r.Height),
					Bitrate:   r.Bitrate,
				})
			}
			return out
		}
	}
	if _, isLivepeer := eng.(*LivepeerEngine); isLivepeer {
		return DefaultH264Ladder()
	}
	return DefaultLadder()
}

// normalizeCodecFamily maps a WebCodecs / GStreamer codec string to "av1" or "h264".
func normalizeCodecFamily(codec string) string {
	c := strings.ToLower(strings.TrimSpace(codec))
	switch {
	case strings.HasPrefix(c, "av01"), strings.Contains(c, "av1"):
		return "av1"
	case strings.HasPrefix(c, "avc"), strings.Contains(c, "h264"):
		return "h264"
	default:
		return c
	}
}

// TargetsForSource filters and scales ladder for a source video of dimensions
// srcWidth x srcHeight and codec srcCodec:
//   - never upscales above source dimensions (preserving aspect ratio, rounded to even pixels);
//   - skips rungs that duplicate the source's exact codec family at >= source dimensions;
//   - assigns deterministic rendition MP4 track IDs starting at media.RenditionTrackBase.
func TargetsForSource(ladder []Target, srcWidth, srcHeight int, srcCodec string) []Target {
	if srcWidth <= 0 || srcHeight <= 0 || len(ladder) == 0 {
		return nil
	}
	srcFamily := normalizeCodecFamily(srcCodec)
	srcLong := max(srcWidth, srcHeight)
	srcShort := min(srcWidth, srcHeight)
	portrait := srcHeight > srcWidth

	out := make([]Target, 0, len(ladder))
	seen := map[string]bool{}
	for i, rung := range ladder {
		if rung.MediaType != "" && rung.MediaType != "video" {
			continue
		}
		targetLong := max(rung.Width, rung.Height)
		targetShort := min(rung.Width, rung.Height)
		if targetLong <= 0 || targetShort <= 0 {
			continue
		}

		// Fit within the rung's bounding box without upscaling.
		scale := 1.0
		if srcLong > targetLong {
			scale = min(scale, float64(targetLong)/float64(srcLong))
		}
		if srcShort > targetShort {
			scale = min(scale, float64(targetShort)/float64(srcShort))
		}
		// Skip rungs larger than the source unless this is the highest rung for a different codec.
		if scale == 1.0 && (targetLong > srcLong || targetShort > srcShort) {
			if normalizeCodecFamily(rung.Codec) == srcFamily {
				continue
			}
			// Clamp to source dimensions so a 720p H.264 source gets one 720p AV1 rung, not 1080p.
		}

		w := evenDim(int(math.Round(float64(srcWidth) * scale)))
		h := evenDim(int(math.Round(float64(srcHeight) * scale)))
		if portrait && w > h {
			w, h = h, w
		}
		// Skip exact same-codec same-resolution duplicates of the source itself.
		if normalizeCodecFamily(rung.Codec) == srcFamily && w >= srcWidth && h >= srcHeight {
			continue
		}

		dedup := fmt.Sprintf("%s:%dx%d", normalizeCodecFamily(rung.Codec), w, h)
		if seen[dedup] {
			continue
		}
		seen[dedup] = true

		t := rung
		t.ID = media.RenditionTrackID(i)
		t.MediaType = "video"
		t.Codec = normalizeCodecFamily(rung.Codec)
		t.Width = w
		t.Height = h
		out = append(out, t)
	}
	return out
}

func evenDim(n int) int {
	if n < 2 {
		return 2
	}
	return n &^ 1
}
