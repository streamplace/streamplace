package spxrpc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/vod"
)

const (
	maxDerivedTracks     = 16
	maxDerivedPulls      = 4
	derivedPullTimeout   = 2 * time.Minute
	c2paActionTranscoded = "c2pa.transcoded"
)

// transcodeTrust returns the node's loosely coupled TranscodeTrust evaluator.
func (s *Server) transcodeTrust() media.TranscodeTrust {
	if s.TranscodeTrust != nil {
		return s.TranscodeTrust
	}
	var ownKey func() (string, error)
	if s.mm != nil {
		ownKey = s.mm.OwnTranscodeSignerKey
	}
	return &media.DefaultTranscodeTrust{
		CLI:          s.cli,
		Model:        s.model,
		ATSync:       s.ATSync,
		Directory:    s.identityDirectory,
		OwnSignerKey: ownKey,
	}
}

type derivedCandidate struct {
	track     *model.MediaTrack
	rank      int // 0=owner, 1=own station, 2=per-streamer trusted, 3=node trusted
	dedupKey  string
	mediaType string
}

// discoverDerivedBlobs finds trusted alternate encodings (ing.dasl.muxl.track
// with derivedFrom and empty role) for a resolved video's source tracks.
// Already-local blobs are appended to the returned blob list; remote blobs
// from trusted transcoders with an indexed media.origin are lazily pulled and
// verified in the background when --pull-derived-tracks is enabled.
func (s *Server) discoverDerivedBlobs(ctx context.Context, ownerDID string, resolved *resolvedVideo, sourceMeta *vod.Metafile) []string {
	if s.model == nil || s.playbackStore == nil || resolved == nil || len(resolved.blobs) == 0 {
		return nil
	}
	sourceCIDs := slices.Clone(resolved.blobs)
	if resolved.repoBlob != "" && !slices.Contains(sourceCIDs, resolved.repoBlob) {
		sourceCIDs = append(sourceCIDs, resolved.repoBlob)
	}
	cands, err := s.model.GetDerivedTracks(ctx, sourceCIDs, resolved.sourceTrackURIs, "")
	if err != nil {
		log.Warn(ctx, "playback: GetDerivedTracks failed", "error", err)
		return nil
	}
	if len(cands) == 0 {
		return nil
	}

	sourceDID := ownerDID
	if verified, err := s.verifiedMetaSourceDID(ctx, sourceMeta); err == nil && verified != "" {
		sourceDID = verified
	}
	var sourceTrusted []string
	if sourceMeta != nil {
		sourceTrusted = sourceMeta.TrustedTranscoders
	}
	tc := media.TrustContext{SourceDID: sourceDID, SourceTrustedDIDs: sourceTrusted}
	trust := s.transcodeTrust()

	have := make(map[string]bool, len(resolved.blobs))
	for _, b := range resolved.blobs {
		have[b] = true
	}

	var eligible []derivedCandidate
	for _, cand := range cands {
		if cand == nil || cand.Blob == "" || have[cand.Blob] {
			continue
		}
		trusted, err := trust.IsTrustedDID(ctx, cand.RepoDID, tc)
		if err != nil || !trusted {
			continue
		}
		if banned, err := s.accountBanned(cand.RepoDID); err != nil || banned {
			continue
		}
		if labeled, err := s.recordLabeled(cand.URI); err != nil || labeled {
			continue
		}
		rec, err := cand.ToRecord()
		if err != nil {
			continue
		}
		mt, ok := rec.(*ingdasl.MuxlTrack)
		if !ok || (mt.Role != nil && *mt.Role != "") {
			continue
		}
		mediaType, dedupKey := derivedDedupKey(mt)
		if dedupKey == "" {
			continue
		}
		eligible = append(eligible, derivedCandidate{
			track:     cand,
			rank:      s.derivedRank(cand.RepoDID, tc),
			dedupKey:  dedupKey,
			mediaType: mediaType,
		})
	}
	if len(eligible) == 0 {
		return nil
	}

	// Prefer higher trust rank (owner > own station > per-streamer > node),
	// preserving newest-first order within a rank.
	slices.SortStableFunc(eligible, func(a, b derivedCandidate) int {
		return cmp.Compare(a.rank, b.rank)
	})

	// Per dedupKey, always serve the highest-ranked locally playable fallback
	// immediately, while asynchronously pulling a higher-ranked remote candidate
	// if enabled and reachable from an indexed origin.
	chosenKeys := make(map[string]bool, maxDerivedTracks)
	localForKey := make(map[string]bool, maxDerivedTracks)
	pullForKey := make(map[string]bool, maxDerivedTracks)
	var localBlobs []string
	for _, e := range eligible {
		if have[e.track.Blob] || localForKey[e.dedupKey] {
			continue
		}
		if !chosenKeys[e.dedupKey] && len(chosenKeys) >= maxDerivedTracks {
			continue
		}
		if s.hasLocalMetafile(ctx, e.track.Blob) {
			if err := s.gateVideoBlob(ctx, e.track.Blob); err != nil {
				continue
			}
			chosenKeys[e.dedupKey] = true
			localForKey[e.dedupKey] = true
			have[e.track.Blob] = true
			localBlobs = append(localBlobs, e.track.Blob)
			continue
		}
		if !pullForKey[e.dedupKey] && s.cli != nil && s.cli.PullDerivedTracks {
			if origins, err := s.model.GetMediaOriginsByBlob(ctx, e.track.Blob); err == nil && len(origins) > 0 {
				chosenKeys[e.dedupKey] = true
				pullForKey[e.dedupKey] = true
				s.scheduleDerivedPull(e.track, tc, resolved.blobs)
			}
		}
	}
	return localBlobs
}

func (s *Server) derivedRank(repoDID string, tc media.TrustContext) int {
	if tc.SourceDID != "" && repoDID == tc.SourceDID {
		return 0
	}
	if s.cli != nil && ((s.cli.ServerHost != "" && repoDID == s.cli.ServerDID()) || (s.cli.BroadcasterHost != "" && repoDID == s.cli.BroadcasterDID())) {
		return 1
	}
	if slices.Contains(tc.SourceTrustedDIDs, repoDID) {
		return 2
	}
	return 3
}

func derivedDedupKey(mt *ingdasl.MuxlTrack) (mediaType, key string) {
	switch {
	case mt.Media.MuxlTrack_Video != nil:
		v := mt.Media.MuxlTrack_Video
		return "video", fmt.Sprintf("v:%s:%dx%d", v.Codec, v.CodedWidth, v.CodedHeight)
	case mt.Media.MuxlTrack_Audio != nil:
		a := mt.Media.MuxlTrack_Audio
		return "audio", fmt.Sprintf("a:%s:%d:%d", a.Codec, a.SampleRate, a.NumberOfChannels)
	default:
		return "", ""
	}
}

func (s *Server) hasLocalMetafile(ctx context.Context, cid string) bool {
	r, err := s.playbackStore.Open(ctx, vod.BlobsPrefix+cid+".json")
	if err != nil {
		return false
	}
	_ = r.Close()
	return true
}

func (s *Server) scheduleDerivedPull(track *model.MediaTrack, tc media.TrustContext, sourceCIDs []string) {
	if track == nil || track.Blob == "" {
		return
	}
	cid := track.Blob
	srcCopy := slices.Clone(sourceCIDs)
	go func() {
		_, _, _ = s.derivedPulls.Do(cid, func() (any, error) {
			if s.derivedPullSlots != nil {
				if !s.derivedPullSlots.TryAcquire(1) {
					return nil, nil
				}
				defer s.derivedPullSlots.Release(1)
			}
			ctx, cancel := context.WithTimeout(context.Background(), derivedPullTimeout)
			defer cancel()
			if err := s.pullDerivedBlob(ctx, track, tc, srcCopy); err != nil {
				log.Warn(ctx, "playback: lazy derived track pull failed", "cid", cid, "repo", track.RepoDID, "error", err)
			}
			return nil, nil
		})
	}()
}

// pullDerivedBlob downloads and cryptographically verifies a remote trusted
// derived track blob into this node's playback store, then evicts cached source
// metafiles so subsequent playback requests include the new rendition.
func (s *Server) pullDerivedBlob(ctx context.Context, track *model.MediaTrack, tc media.TrustContext, sourceCIDs []string) error {
	if s.model == nil || s.playbackStore == nil || track == nil || track.Blob == "" {
		return nil
	}
	origins, err := s.model.GetMediaOriginsByBlob(ctx, track.Blob)
	if err != nil {
		return fmt.Errorf("list origins for derived blob %s: %w", track.Blob, err)
	}
	if len(origins) == 0 {
		return fmt.Errorf("no media origins indexed for derived blob %s", track.Blob)
	}

	httpClient := s.derivedPullHTTP
	if httpClient == nil {
		httpClient = &aqhttp.Client
	}
	verifier := s.derivedSegmentVerifier(track.RepoDID, tc)

	var lastErr error
	for _, origin := range origins {
		if s.cli != nil && s.cli.ServerHost != "" && origin.ServerDID == s.cli.ServerDID() {
			continue
		}
		baseURL, err := s.originBaseURL(ctx, origin.ServerDID)
		if err != nil {
			lastErr = err
			continue
		}
		res, err := vod.TransferVODVerified(ctx, s.cli, s.playbackStore, httpClient, baseURL, track.Blob, track.RepoDID, verifier)
		if err != nil {
			lastErr = err
			continue
		}
		if s.statefulDB != nil {
			if err := s.statefulDB.IndexOwnMediaOrigin(ctx, res.ContentCID, res.Size, "video/mp4"); err != nil {
				log.Warn(ctx, "playback: index pulled derived media.origin failed", "cid", res.ContentCID, "error", err)
			}
		}
		for _, srcCID := range sourceCIDs {
			s.evictVideoParts(srcCID)
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("no remote media origins available")
}

// derivedSegmentVerifier checks each canonical segment of a pulled derived track:
// valid S2PA signature, signer key trusted under tc, c2pa.transcoded action for
// third-party transcoders, and consistent dc:creator when present.
func (s *Server) derivedSegmentVerifier(repoDID string, tc media.TrustContext) vod.SegmentVerifier {
	trust := s.transcodeTrust()
	return func(ctx context.Context, seg []byte) error {
		verified, err := media.VerifySegmentC2PA(ctx, seg)
		if err != nil {
			return fmt.Errorf("verify derived segment S2PA: %w", err)
		}
		for _, vs := range verified {
			if vs.SigningKey == "" {
				return errors.New("derived segment missing S2PA signing key")
			}
			if err := trust.VerifyKey(ctx, vs.SigningKey, tc); err != nil {
				return fmt.Errorf("derived segment signer untrusted: %w", err)
			}
			if tc.SourceDID != "" && repoDID != tc.SourceDID {
				if !media.HasC2PAAction(vs.Manifest, c2paActionTranscoded) {
					return errors.New("third-party derived segment missing c2pa.transcoded action")
				}
				if vs.Creator != "" && vs.Creator != tc.SourceDID && vs.Creator != repoDID {
					return fmt.Errorf("derived segment creator %s does not match source %s", vs.Creator, tc.SourceDID)
				}
			}
		}
		return nil
	}
}

func (s *Server) originBaseURL(ctx context.Context, serverDID string) (string, error) {
	if s.derivedOriginURL != nil {
		return s.derivedOriginURL(ctx, serverDID)
	}
	host, ok := strings.CutPrefix(serverDID, "did:web:")
	if !ok || host == "" {
		return "", fmt.Errorf("unsupported origin server DID %q", serverDID)
	}
	decoded, err := url.PathUnescape(host)
	if err != nil {
		return "", fmt.Errorf("invalid did:web host %q: %w", host, err)
	}
	if strings.Contains(decoded, "/") {
		return "", fmt.Errorf("invalid did:web host %q", host)
	}
	return "https://" + decoded, nil
}
