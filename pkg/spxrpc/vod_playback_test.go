package spxrpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/psession"
	"stream.place/streamplace/pkg/vod"
)

func TestVideoManifestPlayback(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s := &Server{e: echo.New(), model: m, playbackStore: store, cli: &config.CLI{VODMoQ: true}, MoqURL: func() string { return "moqt://example.com:443?certhash=abcd" }}
	s.e.IPExtractor = echo.ExtractIPDirect()
	key := []byte("01234567890123456789012345678901")
	s.sessionKeyCache.Store(&key)
	parse := func(uri string) syntax.ATURI {
		parsed, err := syntax.ParseATURI(uri)
		require.NoError(t, err)
		return parsed
	}
	const trackURI = "at://did:plc:abc/place.stream.media.track/track"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{Track: placestream.MediaTrack_Track{MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyblob", TrackId: "1", MediaType: "video"}}}, parse(trackURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Title: "test", Source: placestream.Video_Source{MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{{Uri: trackURI, Cid: "bafyref"}}}}}, parse(fixtureURI)))
	put := func(key string, data []byte) {
		writer, err := store.NewWriter(ctx, key, "application/octet-stream")
		require.NoError(t, err)
		_, err = writer.Write(data)
		require.NoError(t, err)
		require.NoError(t, writer.Complete())
	}
	meta := fixtureMetafile()
	meta.FlatHeaderSize = 42
	data, err := json.Marshal(meta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+"bafyblob.json", data)
	put(vod.BlobsPrefix+"bafyvideoinit.mp4", []byte("video-init"))
	put(vod.BlobsPrefix+"bafyaudioinit.mp4", []byte("audio-init"))
	request := func(uri string) (*httptest.ResponseRecorder, echo.Context) {
		req := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoManifest?uri="+url.QueryEscape(uri), nil)
		rec := httptest.NewRecorder()
		return rec, s.e.NewContext(req, rec)
	}
	rec, c := request(fixtureURI)
	require.NoError(t, s.HandleGetVideoManifest(c))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	var manifest placestream.PlaybackGetVideoManifest_Output
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &manifest))
	require.NotEmpty(t, manifest.Sid)
	require.Equal(t, "dmlkZW8taW5pdA==", manifest.Tracks[0].Init)
	require.Equal(t, "moq", manifest.Sources[0].Type)
	served, err := s.ResolveServableVideo(ctx, fixtureDID, "rkey1", manifest.Sid)
	require.NoError(t, err)
	require.Equal(t, vod.ServableTrack{BlobCID: "bafyblob", Segments: []vod.ByteRange{{Offset: 142, Size: 2000}, {Offset: 2142, Size: 1800}}}, served.Tracks["1"])
	_, err = s.ResolveServableVideo(ctx, fixtureDID, "rkey1", "forged")
	require.Error(t, err)
	_, wrongOwner := psession.Mint(key, "did:plc:other", "", psession.ScopePublic, time.Hour, time.Now())
	_, err = s.ResolveServableVideo(ctx, fixtureDID, "rkey1", wrongOwner)
	require.Error(t, err)

	_, ownerSID := psession.Mint(key, fixtureDID, s.sessionClient(c), psession.ScopeOwner, time.Hour, time.Now())
	_, c = request(fixtureURI)
	c.Request().URL.RawQuery += "&sid=" + url.QueryEscape(ownerSID)
	require.NoError(t, s.HandleGetVideoManifest(c))
	c.Request().Header.Set("X-Forwarded-For", "198.51.100.2")
	require.NoError(t, s.HandleGetVideoManifest(c))
	c.Request().RemoteAddr = "198.51.100.2:1234"
	require.Equal(t, http.StatusBadRequest, requireHTTPError(t, s.HandleGetVideoManifest(c)).Code)

	const clipURI = "at://did:plc:abc/place.stream.video/clip"
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{Video: fixtureURI, Start: 1000, End: 2000}}}, parse(clipURI)))
	served, err = s.ResolveServableVideo(ctx, fixtureDID, "clip", manifest.Sid)
	require.NoError(t, err)
	require.Equal(t, "bafyblob", served.Tracks["1"].BlobCID)
	rec, c = request(clipURI)
	require.NoError(t, s.HandleGetVideoManifest(c))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &manifest))
	require.Equal(t, int64(1), manifest.Tracks[0].First)
	require.Equal(t, []int64{2142}, manifest.Tracks[0].Offsets)
	boot, err := s.VideoBootPayload(httptest.NewRequest(http.MethodGet, "/video?t=", nil), clipURI, true)
	require.NoError(t, err)
	require.Nil(t, boot.Starter)

	putLabel(t, m, fixtureURI, atproto.LabelWarn)
	_, c = request(fixtureURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoManifest(c)).Code)
	// A labeled parent VOD also gates clips pointing at it even before the owner account is banned.
	_, c = request(clipURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoManifest(c)).Code)
	boot, err = s.VideoBootPayload(httptest.NewRequest(http.MethodGet, "/video", nil), fixtureURI, false)
	require.Error(t, err)
	require.Nil(t, boot)
	_, err = s.ResolveServableVideo(ctx, fixtureDID, "rkey1", manifest.Sid)
	require.Error(t, err)
	putLabel(t, m, fixtureDID, atproto.LabelTakedown)
	_, c = request(clipURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoManifest(c)).Code)

	t.Run("clip of banned content owner", func(t *testing.T) {
		const clipperDID = "did:plc:other"
		const otherClipURI = "at://" + clipperDID + "/place.stream.video/clip"
		require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{Video: fixtureURI, Start: 0, End: 2000}}}, parse(otherClipURI)))
		banned, err := s.accountBanned(clipperDID)
		require.NoError(t, err)
		require.False(t, banned)
		_, sid := psession.Mint(key, clipperDID, "", psession.ScopePublic, time.Hour, time.Now())
		served, err := s.ResolveServableVideo(ctx, clipperDID, "clip", sid)
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
		require.Nil(t, served)
		_, c := request(otherClipURI)
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoManifest(c)).Code)
		boot, err := s.VideoBootPayload(httptest.NewRequest(http.MethodGet, "/video", nil), otherClipURI, false)
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
		require.Nil(t, boot)
	})

	t.Run("live clip signed by banned streamer", func(t *testing.T) {
		const clipperDID = "did:plc:clipper"
		const signerDID = "did:key:zQ3shLiveSignerTest"
		const liveBlobCID = "bafyliveclipblob"
		const liveTrackURI = "at://" + clipperDID + "/place.stream.media.track/livetrack"
		const liveClipURI = "at://" + clipperDID + "/place.stream.video/liveclip"

		require.NoError(t, m.UpdateSigningKey(&model.SigningKey{
			URI:       "at://" + fixtureDID + "/place.stream.key/key1",
			DID:       signerDID,
			RepoDID:   fixtureDID,
			CreatedAt: time.Now(),
		}))
		signingKey := signerDID
		require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
			Track: placestream.MediaTrack_Track{
				MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{
					Blob:       liveBlobCID,
					TrackId:    "1",
					MediaType:  "video",
					SigningKey: &signingKey,
				},
			},
		}, parse(liveTrackURI)))
		require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
			Title: "live clip",
			Source: placestream.Video_Source{
				MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
					Tracks: []comatproto.RepoStrongRef{{Uri: liveTrackURI, Cid: "bafyref"}},
				},
			},
		}, parse(liveClipURI)))
		liveMeta := fixtureMetafile()
		liveMeta.BlobCID = liveBlobCID
		liveMeta.SourceDID = fixtureDID
		liveMeta.SourceSigningKey = signerDID
		liveMetaBytes, err := json.Marshal(liveMeta)
		require.NoError(t, err)
		put(vod.BlobsPrefix+liveBlobCID+".json", liveMetaBytes)
		put(vod.BlobsPrefix+liveBlobCID+".mp4", make([]byte, 8192))

		_, c := request(liveClipURI)
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoManifest(c)).Code)
		blobReq := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?cid="+liveBlobCID+"&did="+url.QueryEscape(clipperDID), nil)
		blobRec := httptest.NewRecorder()
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoBlob(s.e.NewContext(blobReq, blobRec))).Code)
	})

	t.Run("copied signing key from banned impostor does not block honest streamer", func(t *testing.T) {
		const honestDID = "did:plc:honest"
		const bannedImpostorDID = "did:plc:impostor"
		const honestKeyDID = "did:key:zQ3shHonestStreamerKey"
		const honestBlobCID = "bafyhonestblob"
		const honestTrackURI = "at://" + honestDID + "/place.stream.media.track/track1"
		const honestVideoURI = "at://" + honestDID + "/place.stream.video/vid1"

		require.NoError(t, m.UpdateSigningKey(&model.SigningKey{
			URI:       "at://" + honestDID + "/place.stream.key/key1",
			DID:       honestKeyDID,
			RepoDID:   honestDID,
			CreatedAt: time.Now(),
		}))
		require.NoError(t, m.UpdateSigningKey(&model.SigningKey{
			URI:       "at://" + bannedImpostorDID + "/place.stream.key/copiedkey",
			DID:       honestKeyDID,
			RepoDID:   bannedImpostorDID,
			CreatedAt: time.Now(),
		}))
		putLabel(t, m, bannedImpostorDID, atproto.LabelTakedown)

		signingKey := honestKeyDID
		require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
			Track: placestream.MediaTrack_Track{
				MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{
					Blob:       honestBlobCID,
					TrackId:    "1",
					MediaType:  "video",
					SigningKey: &signingKey,
				},
			},
		}, parse(honestTrackURI)))
		require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
			Title: "honest video",
			Source: placestream.Video_Source{
				MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
					Tracks: []comatproto.RepoStrongRef{{Uri: honestTrackURI, Cid: "bafyref"}},
				},
			},
		}, parse(honestVideoURI)))
		honestMeta := fixtureMetafile()
		honestMeta.BlobCID = honestBlobCID
		honestMeta.SourceDID = honestDID
		honestMeta.SourceSigningKey = honestKeyDID
		honestMetaBytes, err := json.Marshal(honestMeta)
		require.NoError(t, err)
		put(vod.BlobsPrefix+honestBlobCID+".json", honestMetaBytes)
		put(vod.BlobsPrefix+honestBlobCID+".mp4", make([]byte, 8192))

		rec, c := request(honestVideoURI)
		require.NoError(t, s.HandleGetVideoManifest(c))
		require.Equal(t, http.StatusOK, rec.Code)
	})
}

// A video whose tracks have a blob each plays like one that keeps them
// together, and is unavailable when any track's owner is banned.
func TestPlaybackAcrossTrackBlobs(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s := &Server{e: echo.New(), model: m, playbackStore: store, cli: &config.CLI{}}
	key := []byte("01234567890123456789012345678901")
	s.sessionKeyCache.Store(&key)
	parse := func(uri string) syntax.ATURI {
		parsed, err := syntax.ParseATURI(uri)
		require.NoError(t, err)
		return parsed
	}
	whole := fixtureMetafile()
	var refs []comatproto.RepoStrongRef
	for _, tr := range []struct{ id, blob, owner string }{{"1", "bafyvideo", fixtureDID}, {"2", "bafydub", testOtherUser}} {
		track := whole.Tracks[tr.id]
		track.BlobCID = tr.blob
		data, err := json.Marshal(vod.Metafile{BlobCID: tr.blob, Tracks: map[string]vod.MetafileTrack{tr.id: track}})
		require.NoError(t, err)
		w, err := store.NewWriter(ctx, vod.BlobsPrefix+tr.blob+".json", "application/json")
		require.NoError(t, err)
		_, err = w.Write(data)
		require.NoError(t, err)
		require.NoError(t, w.Complete())
		rec := ingdasl.MuxlTrack{Content: ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: tr.blob}}}
		uri := "at://" + tr.owner + "/ing.dasl.muxl.track/" + tr.id
		require.NoError(t, m.UpsertMuxlTrack(ctx, rec, parse(uri), "bafyrecord", nil))
		refs = append(refs, comatproto.RepoStrongRef{Uri: uri, Cid: "bafyrecord"})
	}
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: refs}}}, parse(fixtureURI)))
	get := func(path string) (string, error) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		err := s.HandleGetVideoPlaylist(s.e.NewContext(req, rec))
		return rec.Body.String(), err
	}

	masterPath := "/xrpc/place.stream.playback.getVideoPlaylist?uri=" + url.QueryEscape(fixtureURI)
	master, err := get(masterPath)
	require.NoError(t, err)
	require.Contains(t, master, "#EXT-X-MEDIA:TYPE=AUDIO")
	paths := regexp.MustCompile(`/xrpc/[^"\s]+`).FindAllString(master, -1)
	require.Len(t, paths, 2)
	for i, cid := range []string{"bafydub", "bafyvideo"} {
		playlist, err := get(paths[i])
		require.NoError(t, err)
		require.Contains(t, playlist, "cid="+cid)
	}

	putLabel(t, m, testOtherUser, atproto.LabelTakedown)
	_, err = get(masterPath)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
}
