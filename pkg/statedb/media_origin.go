package statedb

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"stream.place/streamplace/pkg/placestream"
)

// IndexOwnMediaOrigin records in the local index that this node holds the given
// blob, so a freshly published VOD is listable immediately.
//
// pkg/vod publishes the place.stream.media.origin record to the server repo and
// would otherwise wait for it to federate back over the firehose before the
// index learns about it — a round-trip that has silently failed for extended
// stretches (it is down entirely on a --secure node whose self-subscription
// can't dial its own listener). getVideoList hides any video without an origin
// row, so a dropped event means a permanently unlistable-but-playable video.
//
// This lives on StatefulDB because pkg/vod deliberately doesn't import
// pkg/model (it can then run as a standalone microservice), but it already
// holds a *StatefulDB — so this is the seam that reaches the index without
// widening that dependency.
func (state *StatefulDB) IndexOwnMediaOrigin(ctx context.Context, blobCID string, size int64, mimeType string) error {
	if state.model == nil {
		// Standalone/microservice deployments run without an index; the
		// firehose path on the indexing node is then the only writer.
		return nil
	}
	if err := state.model.UpsertOwnMediaOrigin(ctx, state.CLI.ServerDID(), blobCID, size, mimeType); err != nil {
		return fmt.Errorf("index own media origin: %w", err)
	}
	return nil
}

// IndexMediaTrack indexes a track record this node just published for a user,
// for the same reason as IndexOwnMediaOrigin: playback must not wait on the firehose.
func (state *StatefulDB) IndexMediaTrack(ctx context.Context, rec placestream.MediaTrack, uri syntax.ATURI) error {
	if state.model == nil {
		return nil
	}
	if err := state.model.UpsertMediaTrack(ctx, rec, uri); err != nil {
		return fmt.Errorf("index media track: %w", err)
	}
	return nil
}
