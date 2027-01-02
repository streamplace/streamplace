package transcode

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/livepeer"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/renditions"
)

// LivepeerEngine adapts Livepeer's HTTP/MPEG-TS gateway behind the unified
// transcode.Engine interface for H.264 video targets.
type LivepeerEngine struct {
	CLI    *config.CLI
	Signer *Signer

	mu       sync.Mutex
	sessions map[string]*livepeer.LivepeerSession
}

func NewLivepeerEngine(cli *config.CLI, signer *Signer) *LivepeerEngine {
	return &LivepeerEngine{
		CLI:      cli,
		Signer:   signer,
		sessions: map[string]*livepeer.LivepeerSession{},
	}
}

func (e *LivepeerEngine) session(ctx context.Context, creator string) (*livepeer.LivepeerSession, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.sessions[creator]; s != nil {
		return s, nil
	}
	s, err := livepeer.NewLivepeerSession(ctx, e.CLI, creator, e.CLI.LivepeerGatewayURL)
	if err != nil {
		return nil, err
	}
	e.sessions[creator] = s
	return s, nil
}

func (e *LivepeerEngine) Transcode(ctx context.Context, spec JobSpec, in <-chan Segment, out chan<- Segment) error {
	if e.CLI == nil || e.CLI.LivepeerGatewayURL == "" {
		return errors.New("livepeer gateway URL is not configured")
	}
	if e.Signer == nil {
		return errors.New("transcode signer is required")
	}

	var h264Targets []Target
	rs := make(renditions.Renditions, 0, len(spec.Targets))
	for _, t := range spec.Targets {
		if t.MediaType != "" && t.MediaType != "video" {
			continue
		}
		if normalizeCodecFamily(t.Codec) != "h264" {
			continue
		}
		h264Targets = append(h264Targets, t)
		rs = append(rs, renditions.Rendition{
			Name:    t.Name,
			Width:   int64(t.Width),
			Height:  int64(t.Height),
			Bitrate: t.Bitrate,
		})
	}
	if len(h264Targets) == 0 {
		for range in {
		}
		return nil
	}

	lp, err := e.session(ctx, spec.SourceDID)
	if err != nil {
		return err
	}

	for seg := range in {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		srcVideo, srcCodec, srcTS, srcW, srcH, err := sourceVideoInfo(ctx, seg.Data)
		if err != nil {
			if spec.Mode == ModeLive {
				log.Warn(ctx, "livepeer transcode: skipping unreadable source segment", "seq", seg.Seq, "error", err)
				continue
			}
			return err
		}
		if normalizeCodecFamily(srcCodec) != "h264" {
			if spec.Mode == ModeLive {
				continue
			}
			return fmt.Errorf("livepeer backend only accepts h264 input, got %q", srcCodec)
		}
		pres, err := media.PresentationWithOpus(ctx, seg.Data)
		if err != nil {
			if spec.Mode == ModeLive {
				continue
			}
			return fmt.Errorf("livepeer presentation: %w", err)
		}
		spseg := &placestream.Segment{
			Creator: spec.SourceDID,
			Video: []placestream.Segment_Video{{
				Codec:  "h264",
				Width:  int64(srcW),
				Height: int64(srcH),
			}},
		}
		mp4s, err := lp.PostSegmentToGateway(ctx, pres, spseg, rs)
		if errors.Is(err, livepeer.ErrBacklog) || errors.Is(err, livepeer.ErrNoKeyframe) {
			if spec.Mode == ModeLive {
				continue
			}
			return err
		}
		if err != nil {
			if spec.Mode == ModeLive {
				log.Warn(ctx, "livepeer transcode: segment failed", "seq", seg.Seq, "error", err)
				continue
			}
			return err
		}
		for i, mp4 := range mp4s {
			if i >= len(h264Targets) || len(mp4) == 0 {
				continue
			}
			signed, err := RetimeAndSign(ctx, srcVideo, srcTS, mp4, h264Targets[i].ID, spec.SourceDID, e.Signer)
			if err != nil {
				if spec.Mode == ModeLive {
					log.Warn(ctx, "livepeer transcode: sign failed", "target", h264Targets[i].Name, "error", err)
					continue
				}
				return err
			}
			select {
			case out <- Segment{TrackID: h264Targets[i].ID, Seq: seg.Seq, Data: signed}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}
