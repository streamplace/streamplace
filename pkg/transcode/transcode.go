// Package transcode provides a unified transcoding engine for both live
// streams and bounded VOD/clip jobs, producing S2PA-signed canonical MUXL
// tracks across local GStreamer, Livepeer, and remote MoQ backends.
package transcode

import (
	"bytes"
	"context"
	"crypto"
	"fmt"
	"time"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/crypto/signers"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
)

// Mode distinguishes real-time live streaming from bounded lossless VOD jobs.
type Mode string

const (
	ModeLive Mode = "live" // unbounded; real-time pacing; drop stale GoPs on overload
	ModeVOD  Mode = "vod"  // bounded; lossless; backpressure + parallel GoP workers
)

// Target describes one desired output track produced by an Engine.
type Target struct {
	ID         uint32 `json:"id"`
	Name       string `json:"name,omitempty"`
	MediaType  string `json:"mediaType"` // "video" | "audio"
	Codec      string `json:"codec"`     // "av1" | "h264" | "aac" | "opus"
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Bitrate    int    `json:"bitrate,omitempty"` // bps
	FPSNum     int    `json:"fpsNum,omitempty"`
	FPSDen     int    `json:"fpsDen,omitempty"`
	Preset     *int   `json:"preset,omitempty"` // SVT-AV1 preset (0-13)
	CRF        *int   `json:"crf,omitempty"`    // SVT-AV1 CRF (0-63)
	Profile    string `json:"profile,omitempty"`
	SampleRate int    `json:"sampleRate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
}

// JobSpec configures one live or VOD transcode session.
type JobSpec struct {
	JobID          string   `json:"jobId"`
	Mode           Mode     `json:"mode"`
	SourceDID      string   `json:"sourceDid"`
	SourceTrackCID string   `json:"sourceTrackCid,omitempty"`
	SourceTrackURI string   `json:"sourceTrackUri,omitempty"`
	Targets        []Target `json:"targets"`
}

// Segment is one canonical MUXL GoP segment entering or leaving an Engine.
type Segment struct {
	TrackID uint32 // source or target MP4 track ID
	Seq     uint64 // monotonic GoP sequence number
	Data    []byte // bare canonical MUXL bytes
}

// Engine transcodes a stream of canonical MUXL segments into one or more
// target tracks, emitting signed canonical MUXL segments onto out.
type Engine interface {
	Transcode(ctx context.Context, spec JobSpec, in <-chan Segment, out chan<- Segment) error
}

// Signer supplies the ES256K cert + key PEM used to S2PA-sign transcoded tracks.
type Signer struct {
	CertPEM []byte
	KeyPEM  []byte
}

// SignerFromCrypto builds a Signer from any ES256K crypto.Signer.
func SignerFromCrypto(s crypto.Signer) (*Signer, error) {
	cert, err := signers.GenerateES256KCert(s)
	if err != nil {
		return nil, fmt.Errorf("generate transcode cert: %w", err)
	}
	keyPEM, err := signers.MarshalES256KPrivateKeyPEM(s)
	if err != nil {
		return nil, fmt.Errorf("marshal transcode key: %w", err)
	}
	return &Signer{CertPEM: cert, KeyPEM: keyPEM}, nil
}

// StationSigner returns a Signer backed by this station's did:web key.
func StationSigner(cli *config.CLI) (*Signer, error) {
	s, err := atproto.StationCryptoSigner(cli)
	if err != nil {
		return nil, err
	}
	return SignerFromCrypto(s)
}

// DIDKey returns the signer's did:key identifier.
func (s *Signer) DIDKey() (string, error) {
	if s == nil || len(s.CertPEM) == 0 {
		return "", nil
	}
	pub, err := signers.ParseES256KCert(s.CertPEM)
	if err != nil {
		return "", err
	}
	return pub.DIDKey(), nil
}

type videoTrackInfo struct {
	Bytes      []byte
	Codec      string
	Timescale  uint32
	Width      uint32
	Height     uint32
	DurationNS int64
}

// sourceVideoInfo extracts the primary video track's raw canonical bytes,
// codec string, timescale, dimensions, and duration from a canonical MUXL segment.
func sourceVideoInfo(ctx context.Context, seg []byte) (videoTrackInfo, error) {
	events := make(chan *muxl.MuxlEvent, 16)
	unwrapErr := make(chan error, 1)
	go func() {
		unwrapErr <- muxl.RunMuxlUnwrapEvents(ctx, bytes.NewReader(seg), events)
		close(events)
	}()
	var cat *muxl.MuxlCatalog
	tracks := map[string][]byte{}
	durations := map[string]uint64{}
	for ev := range events {
		if ev.Type == "init" && ev.Catalog != nil {
			cat = ev.Catalog
		}
		if ev.Type == "segment" || ev.Type == "signed-segment" {
			for tid, chunk := range ev.Tracks {
				tracks[tid] = append(tracks[tid], chunk...)
			}
			for tid, dur := range ev.Durations {
				durations[tid] += dur
			}
		}
	}
	if err := <-unwrapErr; err != nil {
		return videoTrackInfo{}, fmt.Errorf("unwrap source segment: %w", err)
	}
	if cat == nil || cat.Video == nil || len(cat.Video.Renditions) == 0 {
		return videoTrackInfo{}, fmt.Errorf("source segment has no video track")
	}
	var chosen muxl.MuxlVideoConfig
	var chosenTID uint32
	for _, v := range cat.Video.Renditions {
		if chosenTID == 0 || v.TrackID() < chosenTID {
			chosen = v
			chosenTID = v.TrackID()
		}
	}
	key := fmt.Sprintf("%d", chosenTID)
	raw := tracks[key]
	if len(raw) == 0 {
		return videoTrackInfo{}, fmt.Errorf("source video track %d bytes missing", chosenTID)
	}
	ts := chosen.Timescale()
	var durNS int64
	if durations[key] > 0 && ts > 0 {
		durNS = int64(float64(durations[key]) / float64(ts) * float64(time.Second))
	}
	if durNS <= 0 {
		durNS = int64(time.Second)
	}
	return videoTrackInfo{
		Bytes:      raw,
		Codec:      chosen.Codec,
		Timescale:  ts,
		Width:      chosen.CodedWidth,
		Height:     chosen.CodedHeight,
		DurationNS: durNS,
	}, nil
}

// WrapFMP4 wraps bare canonical MUXL bytes as a fragmented MP4 suitable for qtdemux.
func WrapFMP4(ctx context.Context, canonical []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := muxl.RunMuxlWrap(ctx, bytes.NewReader(canonical), "fmp4", &buf); err != nil {
		return nil, fmt.Errorf("wrap fmp4: %w", err)
	}
	return buf.Bytes(), nil
}

// RetimeAndSign canonicalizes encodedMP4 under targetID, aligns its tfdt to
// sourceVideo, and S2PA-signs it with c2pa.transcoded referencing sourceVideo.
func RetimeAndSign(ctx context.Context, sourceVideo []byte, srcTimescale uint32, encodedMP4 []byte, targetID uint32, creatorDID string, signer *Signer) ([]byte, error) {
	if signer == nil || len(signer.CertPEM) == 0 || len(signer.KeyPEM) == 0 {
		return nil, fmt.Errorf("transcode signer is required")
	}
	return media.RetimeAndSignCanonicalTrack(ctx, sourceVideo, srcTimescale, encodedMP4, targetID, creatorDID, signer.CertPEM, signer.KeyPEM)
}
