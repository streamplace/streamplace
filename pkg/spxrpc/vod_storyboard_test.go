package spxrpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/vod"
)

func TestVideoStoryboard(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s := &Server{e: echo.New(), model: m, playbackStore: store}
	key := []byte("01234567890123456789012345678901")
	s.sessionKeyCache.Store(&key)
	upsert := func(uri string, video placestream.Video) {
		parsed, err := syntax.ParseATURI(uri)
		require.NoError(t, err)
		require.NoError(t, m.UpsertVideo(ctx, video, parsed))
	}
	const trackURI = "at://did:plc:abc/place.stream.media.track/track"
	parsedTrack, err := syntax.ParseATURI(trackURI)
	require.NoError(t, err)
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{Track: placestream.MediaTrack_Track{MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyblob", TrackId: "1", MediaType: "video"}}}, parsedTrack))
	upsert(fixtureURI, placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{{Uri: trackURI, Cid: "bafyref"}}}}})
	const clipURI = "at://did:plc:abc/place.stream.video/clip"
	upsert(clipURI, placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{Video: fixtureURI, Start: 1500, End: 2000}}})
	put := func(key string, v any) {
		data, err := json.Marshal(v)
		require.NoError(t, err)
		w, err := store.NewWriter(ctx, key, "application/json")
		require.NoError(t, err)
		_, err = w.Write(data)
		require.NoError(t, err)
		require.NoError(t, w.Complete())
	}
	put(vod.BlobsPrefix+"bafyblob.json", fixtureMetafile())
	get := func(uri string) (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoStoryboard?uri="+url.QueryEscape(uri), nil)
		rec := httptest.NewRecorder()
		return rec, s.HandleGetVideoStoryboard(s.e.NewContext(req, rec))
	}

	_, err = get(fixtureURI)
	require.Equal(t, http.StatusNotFound, requireHTTPError(t, err).Code)

	put(vod.StoryboardPrefix+"bafyblob/storyboard.json", vod.Storyboard{Interval: 2, Width: 160, Height: 90, Cols: 10, Rows: 10, Count: 101, Sheets: 2})
	rec, err := get(fixtureURI)
	require.NoError(t, err)
	var out placestream.PlaybackGetVideoStoryboard_Output
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Equal(t, int64(0), out.OffsetMs)
	require.Equal(t, int64(101), out.Count)
	require.Equal(t, []string{
		"/xrpc/place.stream.playback.getVideoStoryboardSheet?cid=bafyblob&sheet=0",
		"/xrpc/place.stream.playback.getVideoStoryboardSheet?cid=bafyblob&sheet=1",
	}, out.Sheets)

	// The clip plays from its first served segment, the blob's second, at 1s.
	rec, err = get(clipURI)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Equal(t, int64(1000), out.OffsetMs)
}
