package spxrpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/vod"
)

func TestClippingPolicyAndClipGatePlayback(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s := &Server{e: echo.New(), model: m, playbackStore: store, cli: &config.CLI{}}
	s.e.IPExtractor = echo.ExtractIPDirect()
	key := []byte("01234567890123456789012345678901")
	s.sessionKeyCache.Store(&key)

	parse := func(uri string) syntax.ATURI {
		parsed, err := syntax.ParseATURI(uri)
		require.NoError(t, err)
		return parsed
	}
	put := func(k string, data []byte) {
		w, err := store.NewWriter(ctx, k, "application/octet-stream")
		require.NoError(t, err)
		_, err = w.Write(data)
		require.NoError(t, err)
		require.NoError(t, w.Complete())
	}

	const (
		streamerDID  = fixtureDID
		clipModDID   = "did:plc:clipmod1234567890abcdef"
		chatModDID   = "did:plc:chatmod1234567890abcdef"
		viewerDID    = "did:plc:viewer1234567890abcdefg"
		trackURI     = "at://" + streamerDID + "/place.stream.media.track/track1"
		clipURI      = "at://" + viewerDID + "/place.stream.video/clip1"
		liveTrackURI = "at://" + viewerDID + "/place.stream.media.track/livetrack1"
		liveClipURI  = "at://" + viewerDID + "/place.stream.video/liveclip1"
	)

	require.NoError(t, m.CreateModerationDelegation(ctx, placestream.ModerationPermission{
		Moderator:   clipModDID,
		Permissions: []string{"clip"},
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}, parse("at://"+streamerDID+"/place.stream.moderation.permission/3lperm1")))
	require.NoError(t, m.CreateModerationDelegation(ctx, placestream.ModerationPermission{
		Moderator:   chatModDID,
		Permissions: []string{"hide"},
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}, parse("at://"+streamerDID+"/place.stream.moderation.permission/3lperm2")))

	// 1. Permission checks for everyone / mods / off.
	require.NoError(t, s.checkClipAllowed(ctx, viewerDID, streamerDID, constants.ClippingPolicyEveryone))
	require.NoError(t, s.checkClipAllowed(ctx, streamerDID, streamerDID, constants.ClippingPolicyMods))
	require.NoError(t, s.checkClipAllowed(ctx, clipModDID, streamerDID, constants.ClippingPolicyMods))
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.checkClipAllowed(ctx, chatModDID, streamerDID, constants.ClippingPolicyMods)).Code)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.checkClipAllowed(ctx, viewerDID, streamerDID, constants.ClippingPolicyMods)).Code)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.checkClipAllowed(ctx, streamerDID, streamerDID, constants.ClippingPolicyOff)).Code)

	// 2. S2PA metafile policy + post-facto place.stream.video override, immune to clipper tampering.
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyblob", TrackId: "1", MediaType: "video"},
		},
	}, parse(trackURI)))
	parentRec := placestream.Video{
		Title: "Parent VOD",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: trackURI, Cid: "bafyref"}},
			},
		},
	}
	require.NoError(t, m.UpsertVideo(ctx, parentRec, parse(fixtureURI)))

	meta := fixtureMetafile()
	meta.ClippingPolicy = constants.ClippingPolicyMods
	metaBytes, err := json.Marshal(meta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+"bafyblob.json", metaBytes)
	put(vod.BlobsPrefix+"bafyblob.mp4", []byte("parent-vod-bytes"))
	put(vod.BlobsPrefix+"bafyvideoinit.mp4", []byte("video-init"))
	put(vod.BlobsPrefix+"bafyaudioinit.mp4", []byte("audio-init"))

	owner, pol := s.effectiveVideoClippingPolicy(ctx, streamerDID, &parentRec, meta)
	require.Equal(t, streamerDID, owner)
	require.Equal(t, constants.ClippingPolicyMods, pol)

	// Clipper forging clippingPolicy="everyone" on their own clip record cannot override parent policy.
	everyone := constants.ClippingPolicyEveryone
	forgedClip := placestream.Video{
		Title:          "Viewer Clip",
		ClippingPolicy: &everyone,
		Source: placestream.Video_Source{
			MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{Video: fixtureURI, Start: 0, End: 2000},
		},
	}
	require.NoError(t, m.UpsertVideo(ctx, forgedClip, parse(clipURI)))
	owner, pol = s.effectiveVideoClippingPolicy(ctx, viewerDID, &forgedClip, meta)
	require.Equal(t, streamerDID, owner)
	require.Equal(t, constants.ClippingPolicyMods, pol)

	// Streamer updating root VOD's clippingPolicy="off" overrides S2PA policy for both VOD and sub-clips.
	off := constants.ClippingPolicyOff
	parentRec.ClippingPolicy = &off
	require.NoError(t, m.UpsertVideo(ctx, parentRec, parse(fixtureURI)))
	owner, pol = s.effectiveVideoClippingPolicy(ctx, viewerDID, &forgedClip, meta)
	require.Equal(t, streamerDID, owner)
	require.Equal(t, constants.ClippingPolicyOff, pol)

	// 3. HLS playback succeeds before gating and fails after place.stream.clip.gate, without breaking parent VOD.
	playlistReq := func(targetURI string) (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(targetURI), nil)
		rec := httptest.NewRecorder()
		err := s.HandleGetVideoPlaylist(s.e.NewContext(req, rec))
		return rec, err
	}
	rec, err := playlistReq(clipURI)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)

	gateURI := "at://" + streamerDID + "/place.stream.clip.gate/3lgate1"
	require.NoError(t, m.CreateClipGate(ctx, &model.ClipGate{
		URI:        gateURI,
		RKey:       "3lgate1",
		CID:        "bafygate1",
		RepoDID:    streamerDID,
		HiddenClip: clipURI,
		CreatedAt:  time.Now().UTC(),
	}))

	_, err = playlistReq(clipURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
	_, err = s.handlePlaceStreamMediaGetVideo(ctx, clipURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)

	// Parent VOD playlist and shared blob remain playable.
	rec, err = playlistReq(fixtureURI)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)

	// 4. Standalone live clip blob (meta.IsClip == true) also rejects getVideoBlob when gated.
	require.NoError(t, m.UpdateSigningKey(&model.SigningKey{DID: "did:key:zLiveKey1", RepoDID: streamerDID, CreatedAt: time.Now()}))
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyliveclip", TrackId: "1", MediaType: "video"},
		},
	}, parse(liveTrackURI)))
	liveClipRec := placestream.Video{
		Title: "Live Clip",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: liveTrackURI, Cid: "bafyref"}},
			},
		},
	}
	require.NoError(t, m.UpsertClipVideo(ctx, liveClipRec, parse(liveClipURI), streamerDID))

	liveMeta := fixtureMetafile()
	liveMeta.BlobCID = "bafyliveclip"
	liveMeta.SourceDID = streamerDID
	liveMeta.SourceSigningKey = "did:key:zLiveKey1"
	liveMeta.IsClip = true
	liveMeta.ClipURI = liveClipURI
	liveMetaBytes, err := json.Marshal(liveMeta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+"bafyliveclip.json", liveMetaBytes)
	put(vod.BlobsPrefix+"bafyliveclip.mp4", []byte("live-clip-bytes"))

	require.NoError(t, m.CreateClipGate(ctx, &model.ClipGate{
		URI:        "at://" + streamerDID + "/place.stream.clip.gate/3lgate2",
		RKey:       "3lgate2",
		CID:        "bafygate2",
		RepoDID:    streamerDID,
		HiddenClip: liveClipURI,
		CreatedAt:  time.Now().UTC(),
	}))

	blobReq := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?did="+url.QueryEscape(viewerDID)+"&cid=bafyliveclip.m4s", nil)
	blobRec := httptest.NewRecorder()
	err = s.HandleGetVideoBlob(s.e.NewContext(blobReq, blobRec))
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
}
