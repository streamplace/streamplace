package transcode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
)

// AutonomousTranscodeBlob pulls a remote source video track from an indexed
// place.stream.media.origin, verifies its BDASL CID into store, runs it through
// engine via TranscodeVODTrack, and commits the resulting derived
// ing.dasl.muxl.track + place.stream.media.origin records into this node's own
// server repo.
func AutonomousTranscodeBlob(
	ctx context.Context,
	cli *config.CLI,
	mod model.Model,
	state *statedb.StatefulDB,
	store blob.Store,
	engine Engine,
	httpClient *http.Client,
	originURL func(ctx context.Context, serverDID string) (string, error),
	in VODTranscodeInput,
) ([]vod.TrackBlob, error) {
	if store == nil || engine == nil {
		return nil, errors.New("autonomous transcode requires store and engine")
	}
	if in.SourceCID == "" {
		return nil, errors.New("autonomous transcode requires sourceCID")
	}
	if httpClient == nil {
		// Use aqhttp's SSRF-protected transport + no-redirect policy for untrusted
		// remote origins, without a fixed 30s timeout that would abort large VODs.
		c := aqhttp.Client
		c.Timeout = 0
		httpClient = &c
	}
	// Pull source blob from any indexed remote origin if not already stored locally.
	if _, err := vod.ReadMetafile(ctx, store, in.SourceCID); err != nil {
		if mod == nil {
			return nil, fmt.Errorf("source blob %s not local and model unavailable", in.SourceCID)
		}
		origins, oerr := mod.GetMediaOriginsByBlob(ctx, in.SourceCID)
		if oerr != nil {
			return nil, fmt.Errorf("lookup origins for %s: %w", in.SourceCID, oerr)
		}
		var pulled bool
		var lastErr error
		for _, o := range origins {
			if cli != nil && cli.ServerHost != "" && o.ServerDID == cli.ServerDID() {
				continue
			}
			baseURL, uerr := resolveOriginHTTPURL(ctx, o.ServerDID, originURL)
			if uerr != nil {
				lastErr = uerr
				continue
			}
			if _, terr := vod.TransferVOD(ctx, cli, store, httpClient, baseURL, in.SourceCID, in.SourceDID); terr != nil {
				lastErr = terr
				continue
			}
			pulled = true
			break
		}
		if !pulled {
			if lastErr != nil {
				return nil, fmt.Errorf("pull source blob %s: %w", in.SourceCID, lastErr)
			}
			return nil, fmt.Errorf("no reachable origin for source blob %s", in.SourceCID)
		}
	}
	produced, err := TranscodeVODTrack(ctx, cli, state, store, engine, in)
	if err != nil {
		return nil, err
	}
	log.Log(ctx, "autonomous transcode complete", "sourceCid", in.SourceCID, "renditions", len(produced))
	return produced, nil
}

func resolveOriginHTTPURL(ctx context.Context, serverDID string, override func(context.Context, string) (string, error)) (string, error) {
	if override != nil {
		return override(ctx, serverDID)
	}
	host, ok := strings.CutPrefix(serverDID, "did:web:")
	if !ok || host == "" {
		return "", fmt.Errorf("unsupported origin DID %q", serverDID)
	}
	decoded, err := url.PathUnescape(host)
	if err != nil || strings.Contains(decoded, "/") {
		return "", fmt.Errorf("invalid did:web host %q", host)
	}
	return "https://" + decoded, nil
}
