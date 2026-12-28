package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/signers"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/muxl"
)

// RedactionSigner returns a (certPEM, keyPEM) pair for signing synthesized silent/black
// redacted tracks, preferring this node's station transcode signer and falling back to
// an ephemeral ES256K keypair in offline/test harnesses.
func (mm *MediaManager) RedactionSigner() ([]byte, []byte, error) {
	if mm != nil {
		if cert, keyPEM, err := mm.transcodeSigner(); err == nil && len(cert) > 0 && len(keyPEM) > 0 {
			return cert, keyPEM, nil
		}
	}
	return EphemeralRedactionSigner()
}

// EphemeralRedactionSigner generates a one-shot ES256K certificate and private key PEM
// for signing redacted replacement tracks when no node station signer is configured.
func EphemeralRedactionSigner() ([]byte, []byte, error) {
	priv, _, err := spkey.GenerateStreamKey()
	if err != nil {
		return nil, nil, err
	}
	signer, err := spkey.KeyToSigner(priv)
	if err != nil {
		return nil, nil, err
	}
	cert, err := signers.GenerateES256KCert(signer)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := signers.MarshalES256KPrivateKeyPEM(signer)
	if err != nil {
		return nil, nil, err
	}
	return cert, keyPEM, nil
}

func redactionManifest(creator, mode string, metadataCfg any) []byte {
	now := time.Now().UTC().Format(time.RFC3339)
	if creator == "" {
		creator = "streamplace"
	}
	assertions := []map[string]any{
		{
			"label": "c2pa.actions",
			"data": map[string]any{
				"actions": []map[string]any{
					{
						"action":            "c2pa.redacted",
						"when":              now,
						"softwareAgent":     "streamplace",
						"digitalSourceType": "http://cv.iptc.org/newscodes/digitalsourcetype/algorithmicallyEnhanced",
					},
				},
			},
		},
		{
			"label": StreamplaceMetadata,
			"data": map[string]any{
				"@context":   map[string]any{"dc": "http://purl.org/dc/elements/1.1/"},
				"dc:creator": creator,
				"dc:title":   fmt.Sprintf("redacted-%s", mode),
				"dc:date":    now,
			},
		},
	}
	if metadataCfg != nil {
		assertions = append(assertions, map[string]any{
			"label": "place.stream.metadata.configuration",
			"data":  metadataCfg,
		})
	}
	doc := map[string]any{
		"title":      fmt.Sprintf("redacted %s track", mode),
		"assertions": assertions,
	}
	bs, _ := json.Marshal(doc)
	return bs
}

// RedactCanonicalSegment strips and replaces either all audio tracks (mode == "audio",
// replaced with silence) or all video tracks (mode == "video", replaced with black frames)
// in a bare canonical MUXL segment, preserving the unredacted tracks and their original
// C2PA signatures verbatim. Captions say what the audio does, so they go with it. The
// result is empty for a segment of nothing else.
func RedactCanonicalSegment(ctx context.Context, srcSeg []byte, mode, creator string, cert, keyPEM []byte) ([]byte, error) {
	if mode != constants.RedactModeAudio && mode != constants.RedactModeVideo {
		return nil, fmt.Errorf("unsupported track redaction mode %q", mode)
	}
	if len(cert) == 0 || len(keyPEM) == 0 {
		var err error
		cert, keyPEM, err = EphemeralRedactionSigner()
		if err != nil {
			return nil, fmt.Errorf("generate redaction signer: %w", err)
		}
	}

	events, err := unwrapMuxlEvents(ctx, srcSeg)
	if err != nil {
		return nil, fmt.Errorf("unwrap segment for redaction: %w", err)
	}
	cat, _ := catalogAndTracks(events)
	if cat == nil {
		return nil, fmt.Errorf("segment has no MUXL catalog")
	}

	videoConfigs := map[string]muxl.MuxlVideoConfig{}
	if cat.Video != nil {
		for _, vc := range cat.Video.Renditions {
			videoConfigs[strconv.FormatUint(uint64(vc.TrackID()), 10)] = vc
		}
	}
	audioConfigs := map[string]muxl.MuxlAudioConfig{}
	var minAudioGroup uint32
	firstAudio := true
	if cat.Audio != nil {
		for _, ac := range cat.Audio.Renditions {
			audioConfigs[strconv.FormatUint(uint64(ac.TrackID()), 10)] = ac
			if firstAudio || ac.AlternateGroup < minAudioGroup {
				minAudioGroup = ac.AlternateGroup
				firstAudio = false
			}
		}
	}

	textTracks := map[string]bool{}
	if cat.Text != nil {
		for _, tc := range cat.Text.Renditions {
			textTracks[strconv.FormatUint(uint64(tc.TrackID()), 10)] = true
		}
	}

	manifest := redactionManifest(creator, mode, ExtractSegmentMetadataConfiguration(ctx, srcSeg))
	var out []byte

	for _, ev := range events {
		if ev.Type != "segment" && ev.Type != "signed-segment" {
			continue
		}
		tids := make([]string, 0, len(ev.Tracks))
		for tid := range ev.Tracks {
			tids = append(tids, tid)
		}
		sort.Slice(tids, func(i, j int) bool {
			if len(tids[i]) != len(tids[j]) {
				return len(tids[i]) < len(tids[j])
			}
			return tids[i] < tids[j]
		})

		for _, tid := range tids {
			origChunk := ev.Tracks[tid]
			if textTracks[tid] {
				if mode == constants.RedactModeVideo {
					out = append(out, origChunk...)
				}
				continue
			}
			durTicks := ev.Durations[tid]
			sampleCount := ev.SampleCounts[tid]

			if vc, isVideo := videoConfigs[tid]; isVideo {
				if mode == constants.RedactModeAudio {
					// Preserve video track verbatim (original streamer C2PA signature intact).
					out = append(out, origChunk...)
					continue
				}
				replaced, rerr := synthesizeSignedBlackVideoTrack(ctx, vc, origChunk, durTicks, sampleCount, cert, keyPEM, manifest)
				if rerr != nil {
					return nil, fmt.Errorf("redact video track %s: %w", tid, rerr)
				}
				out = append(out, replaced...)
				continue
			}

			if ac, isAudio := audioConfigs[tid]; isAudio {
				if mode == constants.RedactModeVideo {
					// Preserve audio track verbatim (original streamer C2PA signature intact).
					out = append(out, origChunk...)
					continue
				}
				// Drop extra isolated audio stem groups during audio redaction; replace main mix tracks with silence.
				if ac.AlternateGroup > minAudioGroup {
					continue
				}
				replaced, rerr := synthesizeSignedSilentAudioTrack(ctx, ac, origChunk, durTicks, cert, keyPEM, manifest)
				if rerr != nil {
					return nil, fmt.Errorf("redact audio track %s: %w", tid, rerr)
				}
				out = append(out, replaced...)
				continue
			}
		}
	}

	return out, nil
}

func synthesizeSignedSilentAudioTrack(ctx context.Context, ac muxl.MuxlAudioConfig, origChunk []byte, durTicks uint64, cert, keyPEM, manifest []byte) ([]byte, error) {
	timescale := ac.Timescale()
	if timescale == 0 {
		timescale = ac.SampleRate
	}
	if timescale == 0 {
		timescale = 48000
	}
	rate := ac.SampleRate
	if rate == 0 {
		rate = 48000
	}
	channels := ac.NumberOfChannels
	if channels == 0 {
		channels = 2
	}
	durSec := float64(durTicks) / float64(timescale)
	if durSec <= 0 {
		durSec = 1.0
	}

	isOpus := strings.Contains(strings.ToLower(ac.Codec), "opus")
	var pipelineDesc string
	if isOpus {
		samplesPerBuf := 960
		numBuffers := int(math.Max(1, math.Round(durSec*float64(rate)/float64(samplesPerBuf))))
		pipelineDesc = fmt.Sprintf(
			"audiotestsrc wave=silence num-buffers=%d samplesperbuffer=%d ! audio/x-raw,rate=%d,channels=%d ! audioconvert ! opusenc ! opusparse ! mp4mux fragment-duration=%d ! appsink name=sink sync=false",
			numBuffers, samplesPerBuf, rate, channels, int(math.Max(500, math.Ceil(durSec*1000)+500)),
		)
	} else {
		samplesPerBuf := 1024
		numBuffers := int(math.Max(1, math.Round(durSec*float64(rate)/float64(samplesPerBuf))))
		pipelineDesc = fmt.Sprintf(
			"audiotestsrc wave=silence num-buffers=%d samplesperbuffer=%d ! audio/x-raw,rate=%d,channels=%d ! audioconvert ! fdkaacenc ! aacparse ! mp4mux fragment-duration=%d ! appsink name=sink sync=false",
			numBuffers, samplesPerBuf, rate, channels, int(math.Max(500, math.Ceil(durSec*1000)+500)),
		)
	}

	mp4Bytes, err := runOneShotSinkPipeline(ctx, pipelineDesc)
	if err != nil {
		return nil, err
	}
	var opts []muxl.CanonicalizeOption
	if ac.AlternateGroup != 0 || ac.Label != "" {
		opts = append(opts, muxl.WithTrackMeta(map[uint32]muxl.TrackMeta{
			ac.TrackID(): {AlternateGroup: ac.AlternateGroup, Label: ac.Label},
		}))
	}
	pieces, outTimescale, err := canonicalizeSingleTrack(ctx, mp4Bytes, ac.TrackID(), false, opts...)
	if err != nil {
		return nil, err
	}
	return retimeAndSignPieces(ctx, origChunk, timescale, 0, pieces, outTimescale, cert, keyPEM, manifest)
}

func synthesizeSignedBlackVideoTrack(ctx context.Context, vc muxl.MuxlVideoConfig, origChunk []byte, durTicks uint64, sampleCount uint32, cert, keyPEM, manifest []byte) ([]byte, error) {
	timescale := vc.Timescale()
	if timescale == 0 {
		timescale = 90000
	}
	width := vc.CodedWidth
	if width == 0 {
		width = 640
	}
	height := vc.CodedHeight
	if height == 0 {
		height = 360
	}
	// x264 I420 requires even dimensions.
	if width%2 != 0 {
		width++
	}
	if height%2 != 0 {
		height++
	}
	durSec := float64(durTicks) / float64(timescale)
	if durSec <= 0 {
		durSec = 1.0
	}
	frames := int(sampleCount)
	if frames <= 0 {
		frames = int(math.Max(1, math.Round(durSec*30)))
	}
	fpsNum, fpsDen := rationalFramerate(frames, timescale, durTicks)
	fragMs := int(math.Max(500, math.Ceil(durSec*1000)+1000))

	codecLower := strings.ToLower(vc.Codec)
	var encoderChain string
	switch {
	case strings.HasPrefix(codecLower, "av01"):
		encoderChain = "svtav1enc preset=12 ! av1parse"
	case strings.HasPrefix(codecLower, "hev1") || strings.HasPrefix(codecLower, "hvc1"):
		encoderChain = fmt.Sprintf("x265enc speed-preset=ultrafast tune=zerolatency key-int-max=%d ! h265parse config-interval=-1", frames+30)
	default:
		profileCap := ""
		if strings.HasPrefix(codecLower, "avc1.42") {
			profileCap = " ! video/x-h264,profile=constrained-baseline"
		} else if strings.HasPrefix(codecLower, "avc1.4d") {
			profileCap = " ! video/x-h264,profile=main"
		} else if strings.HasPrefix(codecLower, "avc1.64") {
			profileCap = " ! video/x-h264,profile=high"
		}
		encoderChain = fmt.Sprintf(
			"x264enc speed-preset=ultrafast tune=zerolatency bframes=0 key-int-max=%d%s ! h264parse config-interval=-1",
			frames+30, profileCap,
		)
	}

	pipelineDesc := fmt.Sprintf(
		"videotestsrc pattern=black num-buffers=%d ! video/x-raw,format=I420,width=%d,height=%d,framerate=%d/%d ! %s ! mp4mux fragment-duration=%d movie-timescale=%d trak-timescale=%d ! appsink name=sink sync=false",
		frames, width, height, fpsNum, fpsDen, encoderChain, fragMs, timescale, timescale,
	)

	mp4Bytes, err := runOneShotSinkPipeline(ctx, pipelineDesc)
	if err != nil {
		return nil, err
	}
	pieces, outTimescale, err := canonicalizeSingleTrack(ctx, mp4Bytes, vc.TrackID(), true)
	if err != nil {
		return nil, err
	}
	return retimeAndSignPieces(ctx, origChunk, timescale, durTicks, pieces, outTimescale, cert, keyPEM, manifest)
}

func runOneShotSinkPipeline(ctx context.Context, desc string) ([]byte, error) {
	gstinit.InitGST()
	launched, err := gst.ParseLaunch(desc)
	if err != nil {
		return nil, fmt.Errorf("parse gst pipeline: %w", err)
	}
	pipeline, ok := launched.(gst.Pipeline)
	if !ok {
		return nil, fmt.Errorf("gst element is not a pipeline")
	}
	sinkEle := pipeline.GetByName("sink")
	if sinkEle == nil {
		return nil, fmt.Errorf("missing sink element")
	}
	var out bytes.Buffer
	sinkEle.(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
		NewSample: WriterNewSample(ctx, &out),
	})
	busErr := make(chan error, 1)
	go func() { busErr <- HandleBusMessages(ctx, pipeline) }()
	if pipeline.SetState(gst.StatePlaying) == gst.StateChangeFailure {
		return nil, fmt.Errorf("failed to set gst pipeline playing")
	}
	defer func() { _ = pipeline.SetState(gst.StateNull) }()
	if err := <-busErr; err != nil {
		return nil, fmt.Errorf("gst pipeline error: %w", err)
	}
	if out.Len() == 0 {
		return nil, fmt.Errorf("gst pipeline produced 0 bytes")
	}
	return out.Bytes(), nil
}

func canonicalizeSingleTrack(ctx context.Context, mp4Bytes []byte, wantTID uint32, isVideo bool, opts ...muxl.CanonicalizeOption) ([][]byte, uint32, error) {
	remap := map[uint32]uint32{1: wantTID}
	canon, err := muxl.RunMuxlCanonicalize(ctx, mp4Bytes, remap, opts...)
	if err != nil {
		return nil, 0, fmt.Errorf("canonicalize: %w", err)
	}
	events, err := unwrapMuxlEvents(ctx, canon)
	if err != nil {
		return nil, 0, fmt.Errorf("unwrap canonical: %w", err)
	}
	cat, _ := catalogAndTracks(events)
	if cat == nil {
		return nil, 0, fmt.Errorf("missing canonical catalog")
	}

	var gotTID uint32
	var timescale uint32
	if isVideo && cat.Video != nil {
		for _, v := range cat.Video.Renditions {
			gotTID = v.TrackID()
			timescale = v.Timescale()
			break
		}
	} else if !isVideo && cat.Audio != nil {
		for _, a := range cat.Audio.Renditions {
			gotTID = a.TrackID()
			timescale = a.Timescale()
			break
		}
	}
	if gotTID != 0 && gotTID != wantTID {
		canon, err = muxl.RunMuxlCanonicalize(ctx, mp4Bytes, map[uint32]uint32{gotTID: wantTID}, opts...)
		if err != nil {
			return nil, 0, fmt.Errorf("canonicalize relabel: %w", err)
		}
		events, err = unwrapMuxlEvents(ctx, canon)
		if err != nil {
			return nil, 0, fmt.Errorf("unwrap relabel: %w", err)
		}
		cat, _ = catalogAndTracks(events)
		if isVideo && cat.Video != nil {
			for _, v := range cat.Video.Renditions {
				if v.TrackID() == wantTID {
					timescale = v.Timescale()
				}
			}
		} else if !isVideo && cat.Audio != nil {
			for _, a := range cat.Audio.Renditions {
				if a.TrackID() == wantTID {
					timescale = a.Timescale()
				}
			}
		}
	}

	key := strconv.FormatUint(uint64(wantTID), 10)
	var pieces [][]byte
	for _, ev := range events {
		if (ev.Type == "segment" || ev.Type == "signed-segment") && len(ev.Tracks[key]) > 0 {
			pieces = append(pieces, ev.Tracks[key])
		}
	}
	if len(pieces) == 0 {
		return nil, 0, fmt.Errorf("canonicalized track %d missing", wantTID)
	}
	return pieces, timescale, nil
}

func retimeAndSignPieces(ctx context.Context, origChunk []byte, origTimescale uint32, wantOrigDurTicks uint64, pieces [][]byte, outTimescale uint32, cert, keyPEM, manifest []byte) ([]byte, error) {
	if delta, ok := retimeDelta(origChunk, origTimescale, pieces[0], outTimescale); ok {
		for i := range pieces {
			pieces[i] = shiftTfdt(pieces[i], delta)
		}
	}
	if wantOrigDurTicks > 0 {
		wantOutTicks := wantOrigDurTicks
		if origTimescale > 0 && outTimescale > 0 && outTimescale != origTimescale {
			wantOutTicks = uint64(math.Round(float64(wantOrigDurTicks) * float64(outTimescale) / float64(origTimescale)))
		}
		matchPiecesDuration(pieces, wantOutTicks)
	}
	var signedAll []byte
	for _, piece := range pieces {
		signed, err := muxl.RunMuxlSignTranscode(ctx, muxl.TranscodeInput{
			Output:   piece,
			Source:   origChunk,
			CertPEM:  cert,
			KeyPEM:   keyPEM,
			Manifest: manifest,
		})
		if err != nil {
			return nil, fmt.Errorf("sign redacted track: %w", err)
		}
		signedAll = append(signedAll, signed...)
	}
	return signedAll, nil
}

func rationalFramerate(frames int, timescale uint32, durTicks uint64) (int, int) {
	if frames <= 0 || timescale == 0 || durTicks == 0 {
		return 30, 1
	}
	num := uint64(frames) * uint64(timescale)
	den := durTicks
	g := gcdUint64(num, den)
	num /= g
	den /= g
	if num > math.MaxInt32 || den > math.MaxInt32 {
		scale := max(num, den)/math.MaxInt32 + 1
		num = max(1, num/scale)
		den = max(1, den/scale)
	}
	return int(num), int(den)
}

func gcdUint64(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

// matchPiecesDuration adjusts the final sample's duration in-place so the
// synthesized track matches wantTicks to the single tick before C2PA signing.
func matchPiecesDuration(pieces [][]byte, wantTicks uint64) {
	if wantTicks == 0 || len(pieces) == 0 {
		return
	}
	var totalTicks uint64
	lastPieceIdx := -1
	lastDurOff := -1
	var lastDurVal uint32

	for pIdx, b := range pieces {
		walkBoxesOffsets(b, 0, func(typ string, start, end int) bool {
			if typ != "moof" {
				return true
			}
			walkBoxesOffsets(b[:end], start+8, func(t2 string, s2, e2 int) bool {
				if t2 != "traf" {
					return true
				}
				var defaultSampleDur uint32
				defaultSampleDurOff := -1
				walkBoxesOffsets(b[:e2], s2+8, func(t3 string, s3, e3 int) bool {
					if t3 != "tfhd" || e3-s3 < 16 {
						return true
					}
					body := b[s3+8 : e3]
					tfFlags := uint32(body[1])<<16 | uint32(body[2])<<8 | uint32(body[3])
					pos := 8
					if tfFlags&0x000001 != 0 {
						pos += 8
					}
					if tfFlags&0x000002 != 0 {
						pos += 4
					}
					if tfFlags&0x000008 != 0 && pos+4 <= len(body) {
						defaultSampleDurOff = s3 + 8 + pos
						defaultSampleDur = binary.BigEndian.Uint32(body[pos : pos+4])
					}
					return true
				})
				walkBoxesOffsets(b[:e2], s2+8, func(t3 string, s3, e3 int) bool {
					if t3 != "trun" || e3-s3 < 16 {
						return true
					}
					body := b[s3+8 : e3]
					trFlags := uint32(body[1])<<16 | uint32(body[2])<<8 | uint32(body[3])
					sampleCount := binary.BigEndian.Uint32(body[4:8])
					pos := 8
					if trFlags&0x000001 != 0 {
						pos += 4
					}
					if trFlags&0x000004 != 0 {
						pos += 4
					}
					hasDur := (trFlags & 0x000100) != 0
					stride := 0
					if hasDur {
						stride += 4
					}
					if trFlags&0x000200 != 0 {
						stride += 4
					}
					if trFlags&0x000400 != 0 {
						stride += 4
					}
					if trFlags&0x000800 != 0 {
						stride += 4
					}
					if hasDur && stride > 0 {
						for k := uint32(0); k < sampleCount; k++ {
							if pos+stride > len(body) {
								break
							}
							durOff := s3 + 8 + pos
							d := binary.BigEndian.Uint32(b[durOff : durOff+4])
							totalTicks += uint64(d)
							lastPieceIdx = pIdx
							lastDurOff = durOff
							lastDurVal = d
							pos += stride
						}
					} else if !hasDur && defaultSampleDur > 0 {
						totalTicks += uint64(sampleCount) * uint64(defaultSampleDur)
						if sampleCount == 1 && defaultSampleDurOff >= 0 {
							lastPieceIdx = pIdx
							lastDurOff = defaultSampleDurOff
							lastDurVal = defaultSampleDur
						}
					}
					return true
				})
				return true
			})
			return true
		})
	}

	if totalTicks == 0 || totalTicks == wantTicks || lastPieceIdx < 0 || lastDurOff < 0 {
		return
	}
	adjusted := int64(lastDurVal) + (int64(wantTicks) - int64(totalTicks))
	if adjusted > 0 && adjusted <= math.MaxUint32 {
		binary.BigEndian.PutUint32(pieces[lastPieceIdx][lastDurOff:lastDurOff+4], uint32(adjusted))
	}
}
