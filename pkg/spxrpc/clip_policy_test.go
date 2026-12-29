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
	s := &Server{e: echo.New(), model: m, playbackStore: store, cli: &config.CLI{ServerHost: "node.test"}}
	s.e.IPExtractor = echo.ExtractIPDirect()
	s.registerModelHooks()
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
	_, err = playlistReq(clipURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code, "a clip the streamer's policy rules out isn't played, whoever wrote its record")
	parentRec.ClippingPolicy = &everyone
	require.NoError(t, m.UpsertVideo(ctx, parentRec, parse(fixtureURI)))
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
	_, err = s.handlePlaceStreamCaptionListTracks(ctx, "", clipURI)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
	_, err = s.handlePlaceStreamCaptionListTracks(ctx, "", fixtureURI)
	require.NoError(t, err)

	// Parent VOD playlist and shared blob remain playable.
	rec, err = playlistReq(fixtureURI)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)

	// 4. Standalone live clip blob also rejects getVideoBlob when gated.
	require.NoError(t, m.UpdateSigningKey(&model.SigningKey{URI: "at://" + streamerDID + "/place.stream.key/livekey1", DID: "did:key:zLiveKey1", RepoDID: streamerDID, CreatedAt: time.Now()}))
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
	liveMetaBytes, err := json.Marshal(liveMeta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+"bafyliveclip.json", liveMetaBytes)
	put(vod.BlobsPrefix+"bafyliveclip.mp4", []byte("live-clip-bytes"))

	// Publishing the exact same live segment range a second time shares bafyliveclip without sharing fate when one clip is gated.
	const (
		secondTrackURI = "at://" + clipModDID + "/place.stream.media.track/livetrack2"
		secondClipURI  = "at://" + clipModDID + "/place.stream.video/liveclip2"
	)
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyliveclip", TrackId: "1", MediaType: "video"},
		},
	}, parse(secondTrackURI)))
	secondLiveClipRec := placestream.Video{
		Title:          "Mod Live Clip",
		ClippingPolicy: &everyone,
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: secondTrackURI, Cid: "bafyref2"}},
			},
		},
	}
	require.NoError(t, m.UpsertClipVideo(ctx, secondLiveClipRec, parse(secondClipURI), streamerDID))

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

	// Ungated second clip sharing bafyliveclip still plays both playlist and blob.
	rec, err = playlistReq(secondClipURI)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	blobReq2 := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?did="+url.QueryEscape(clipModDID)+"&cid=bafyliveclip.m4s", nil)
	blobRec2 := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoBlob(s.e.NewContext(blobReq2, blobRec2)))
	require.Equal(t, http.StatusOK, blobRec2.Code)

	// Redacting the stream reaches clips of it in other people's repos.
	touched, err := (&redaction{s: s, Redaction: &vod.Redaction{DID: streamerDID}}).videos(ctx)
	require.NoError(t, err)
	byURI := map[string][]string{}
	for _, v := range touched {
		byURI[v.uri] = v.blobs
	}
	require.Equal(t, []string{"bafyliveclip"}, byURI[liveClipURI])

	// The tracks of a clip can be asked for by their owner, the streamer, who has no
	// video of them, for as long as one clip of them isn't gated.
	const ownedTrackURI, ownedClipURI = "at://" + streamerDID + "/place.stream.media.track/clip3", "at://" + viewerDID + "/place.stream.video/liveclip3"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyownedclip", TrackId: "1", MediaType: "video"},
		},
	}, parse(ownedTrackURI)))
	isClip := true
	require.NoError(t, m.UpsertClipVideo(ctx, placestream.Video{Title: "Clip of owned tracks", IsClip: &isClip, Source: placestream.Video_Source{
		MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{{Uri: ownedTrackURI, Cid: "bafyref3"}}},
	}}, parse(ownedClipURI), streamerDID))
	require.NoError(t, s.gateDirectClipBlob(ctx, "bafyownedclip", streamerDID))
	require.NoError(t, m.CreateClipGate(ctx, &model.ClipGate{
		URI: "at://" + streamerDID + "/place.stream.clip.gate/3lgate3", RKey: "3lgate3", CID: "bafygate3", RepoDID: streamerDID, HiddenClip: ownedClipURI, CreatedAt: time.Now().UTC(),
	}))
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.gateDirectClipBlob(ctx, "bafyownedclip", streamerDID)).Code)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.gateDirectClipBlob(ctx, "bafyownedclip", viewerDID)).Code)

	// 5. Re-clipping a mod-owned live clip checks the original streamer's policy and mods, ignoring mod's clippingPolicy="everyone".
	liveMeta.ClippingPolicy = constants.ClippingPolicyMods
	s.evictVideoParts("bafyliveclip")
	liveMetaBytes, err = json.Marshal(liveMeta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+"bafyliveclip.json", liveMetaBytes)
	reclipOfModLive := placestream.Video{
		Title:          "Reclip of Mod Live Clip",
		ClippingPolicy: &everyone,
		Source: placestream.Video_Source{
			MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{Video: secondClipURI, Start: 0, End: 1000},
		},
	}
	reclipURI := "at://" + viewerDID + "/place.stream.video/reclipmod1"
	require.NoError(t, m.UpsertVideo(ctx, reclipOfModLive, parse(reclipURI)))
	owner, pol = s.effectiveVideoClippingPolicy(ctx, viewerDID, &reclipOfModLive, liveMeta)
	require.Equal(t, streamerDID, owner)
	require.Equal(t, constants.ClippingPolicyMods, pol)
	srcDID, indexed, err := s.resolveClipSourceStreamer(ctx, reclipURI)
	require.NoError(t, err)
	require.True(t, indexed)
	require.Equal(t, streamerDID, srcDID)

	// 6. Mid-stream policy tightening on later segments blocks clipping/exporting the restricted range while allowing earlier segments.
	mixedMeta := fixtureMetafile()
	for tid, tr := range mixedMeta.Tracks {
		for i := range tr.Segments {
			if i == 0 {
				tr.Segments[i].ClippingPolicy = constants.ClippingPolicyEveryone
			} else {
				tr.Segments[i].ClippingPolicy = constants.ClippingPolicyOff
			}
		}
		mixedMeta.Tracks[tid] = tr
	}
	mixedMeta.ClippingPolicy = constants.ClippingPolicyEveryone
	unoverriddenParent := placestream.Video{
		Title: "Mixed Policy VOD",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: trackURI, Cid: "bafyref"}},
			},
		},
	}
	var earlyStart, earlyEnd int64 = 0, 500
	_, pol = s.effectiveVideoRangeClippingPolicy(ctx, streamerDID, &unoverriddenParent, mixedMeta, &earlyStart, &earlyEnd, true)
	require.Equal(t, constants.ClippingPolicyEveryone, pol)
	// Footage from before policies were declared has the default, not the summary of the rest.
	for _, tr := range mixedMeta.Tracks {
		tr.Segments[0].ClippingPolicy = ""
	}
	mixedMeta.ClippingPolicy = constants.ClippingPolicyOff
	_, pol = s.effectiveVideoRangeClippingPolicy(ctx, streamerDID, &unoverriddenParent, mixedMeta, &earlyStart, &earlyEnd, true)
	require.Equal(t, constants.DefaultClippingPolicy, pol)
	var lateStart, lateEnd int64 = 0, 4000
	_, pol = s.effectiveVideoRangeClippingPolicy(ctx, streamerDID, &unoverriddenParent, mixedMeta, &lateStart, &lateEnd, true)
	require.Equal(t, constants.ClippingPolicyOff, pol)

	// 7. Transferred clip blobs and same-author live clips indexed via UpsertVideo
	// (no local sourceStreamerDID hint) still enforce deletion without treating full livestream VODs as clips.
	const (
		transferredTrackURI = "at://" + streamerDID + "/place.stream.media.track/selfclip1tr"
		selfClipURI         = "at://" + streamerDID + "/place.stream.video/selfclip1"
		fullLiveVodURI      = "at://" + streamerDID + "/place.stream.video/fulllivevod1"
		livestreamURI       = "at://" + streamerDID + "/place.stream.livestream/3lls1"
	)
	sk := "did:key:zLiveKey1"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafytransferredclip", TrackId: "1", MediaType: "video", SigningKey: &sk},
		},
	}, parse(transferredTrackURI)))
	isClipTrue := true
	lsConn := []placestream.Video_Connections_Elem{{
		Video_Connection: &placestream.Video_Connection{
			LexiconTypeID: "place.stream.video#connection",
			Ref:           &comatproto.RepoStrongRef{Uri: livestreamURI, Cid: "bafyls1"},
		},
	}}
	// Indexed via UpsertVideo (as on a remote firehose node) without UpsertClipVideo's hint.
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:       "Streamer Own Live Clip",
		IsClip:      &isClipTrue,
		Connections: lsConn,
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: transferredTrackURI, Cid: "bafytrself"}},
			},
		},
	}, parse(selfClipURI)))
	// Full finalized livestream VOD shares the same livestream connection but IsClip is nil.
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:       "Full Finalized Livestream VOD",
		Connections: lsConn,
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: trackURI, Cid: "bafyref"}},
			},
		},
	}, parse(fullLiveVodURI)))
	fullRow, err := m.GetVideoRowByURI(ctx, fullLiveVodURI)
	require.NoError(t, err)
	require.Empty(t, fullRow.SourceStreamerDID)

	transferredMeta := fixtureMetafile()
	transferredMeta.BlobCID = "bafytransferredclip"
	transferredMeta.SourceDID = streamerDID
	transferredMeta.SourceSigningKey = sk
	transferredMetaBytes, err := json.Marshal(transferredMeta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+"bafytransferredclip.json", transferredMetaBytes)
	put(vod.BlobsPrefix+"bafytransferredclip.mp4", []byte("transferred-clip-bytes"))

	require.NoError(t, m.CreateClipGate(ctx, &model.ClipGate{
		URI:        "at://" + streamerDID + "/place.stream.clip.gate/3lgateself",
		RKey:       "3lgateself",
		CID:        "bafygateself",
		RepoDID:    streamerDID,
		HiddenClip: selfClipURI,
		CreatedAt:  time.Now().UTC(),
	}))

	// Same-author gated clip is hidden from GetLatestVideosForRepo while full livestream VOD stays listed.
	listed, err := m.GetLatestVideosForRepo(ctx, streamerDID, 25)
	require.NoError(t, err)
	var listedURIs []string
	for _, row := range listed {
		listedURIs = append(listedURIs, row.URI)
	}
	require.NotContains(t, listedURIs, selfClipURI)
	require.Contains(t, listedURIs, fullLiveVodURI)

	// Direct getVideoBlob against the transferred clip blob returns 403 for both author and third-party DIDs.
	tReq1 := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?did="+url.QueryEscape(streamerDID)+"&cid=bafytransferredclip.m4s", nil)
	tRec1 := httptest.NewRecorder()
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoBlob(s.e.NewContext(tReq1, tRec1))).Code)
	tReq2 := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?did="+url.QueryEscape(chatModDID)+"&cid=bafytransferredclip.m4s", nil)
	tRec2 := httptest.NewRecorder()
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoBlob(s.e.NewContext(tReq2, tRec2))).Code)

	// 8. A clip author editing connections (and even forging media.track signingKey) to point at a decoy streamer
	// cannot bypass the original streamer's deletion in listings or playback, nor truncate pagination ahead of older videos.
	const (
		spoofClipperDID = "did:plc:spoofclipper"
		decoyDID        = "did:plc:decoystreamer"
		olderTrackURI   = "at://" + spoofClipperDID + "/place.stream.media.track/oldertr1"
		olderVisibleURI = "at://" + spoofClipperDID + "/place.stream.video/oldervod1"
		spoofTrackURI   = "at://" + spoofClipperDID + "/place.stream.media.track/spooftr1"
		spoofClipURI    = "at://" + spoofClipperDID + "/place.stream.video/spoofclip1"
		decoyLSURI      = "at://" + decoyDID + "/place.stream.livestream/3ldecoy1"
	)
	require.NoError(t, m.UpdateRepo(&model.Repo{DID: spoofClipperDID, Handle: "spoof.test"}))
	require.NoError(t, m.UpdateRepo(&model.Repo{DID: decoyDID, Handle: "decoy.test"}))
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyblob", TrackId: "1", MediaType: "video"},
		},
	}, parse(olderTrackURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title: "Older Visible Video",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: olderTrackURI, Cid: "bafyoldertr"}},
			},
		},
	}, parse(olderVisibleURI)))
	require.NoError(t, m.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), "bafyblob", 16, "video/mp4"))
	time.Sleep(2 * time.Millisecond)

	decoySK := "did:key:zDecoyKey1"
	require.NoError(t, m.UpdateSigningKey(&model.SigningKey{
		URI:       "at://" + decoyDID + "/place.stream.key/3lkdecoy",
		DID:       decoySK,
		RepoDID:   decoyDID,
		CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafytransferredclip", TrackId: "1", MediaType: "video", SigningKey: &decoySK},
		},
	}, parse(spoofTrackURI)))
	decoyConn := []placestream.Video_Connections_Elem{{
		Video_Connection: &placestream.Video_Connection{
			LexiconTypeID: "place.stream.video#connection",
			Ref:           &comatproto.RepoStrongRef{Uri: decoyLSURI, Cid: "bafylsdecoy"},
		},
	}}
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:       "Spoofed Connections Clip",
		IsClip:      &isClipTrue,
		Connections: decoyConn,
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: spoofTrackURI, Cid: "bafyspooftr"}},
			},
		},
	}, parse(spoofClipURI)))
	require.NoError(t, m.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), "bafytransferredclip", 22, "video/mp4"))
	require.NoError(t, m.CreateClipGate(ctx, &model.ClipGate{
		URI:        "at://" + streamerDID + "/place.stream.clip.gate/3lgatespoof",
		RKey:       "3lgatespoof",
		CID:        "bafygatespoof",
		RepoDID:    streamerDID,
		HiddenClip: spoofClipURI,
		CreatedAt:  time.Now().UTC(),
	}))

	spoofListed, err := m.GetLatestVideosForRepo(ctx, spoofClipperDID, 1)
	require.NoError(t, err)
	require.Len(t, spoofListed, 1)
	require.Equal(t, olderVisibleURI, spoofListed[0].URI)

	spoofPlayReq := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(spoofClipURI), nil)
	spoofPlayRec := httptest.NewRecorder()
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoPlaylist(s.e.NewContext(spoofPlayReq, spoofPlayRec))).Code)

	// limit=1 skips the newer gated forged-track clip while filling page 1 and returns olderVisibleURI directly.
	spoofListOut, err := s.handlePlaceStreamMediaGetVideoList(ctx, "", 1, spoofClipperDID)
	require.NoError(t, err)
	require.Len(t, spoofListOut.Videos, 1)
	require.Equal(t, olderVisibleURI, spoofListOut.Videos[0].Uri)
	require.Nil(t, spoofListOut.Cursor)

	// 9. An unrelated account claiming an uploaded VOD's ephemeral track signing key cannot become SourceStreamerDID
	// or hide the victim's VOD with a clip gate.
	const (
		victimDID          = "did:plc:uploadvictim"
		attackerDID        = "did:plc:keyclaimant"
		ephemeralUploadKey = "did:key:zEphemeralUploadKey1"
		victimBlobCID      = "bafyvictimupload"
		victimTrackURI     = "at://" + victimDID + "/place.stream.media.track/victimtr1"
		victimVodURI       = "at://" + victimDID + "/place.stream.video/victimvod1"
	)
	require.NoError(t, m.UpdateRepo(&model.Repo{DID: victimDID, Handle: "victim.test"}))
	require.NoError(t, m.UpdateRepo(&model.Repo{DID: attackerDID, Handle: "attacker.test"}))
	ephemSK := ephemeralUploadKey
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: victimBlobCID, TrackId: "1", MediaType: "video", SigningKey: &ephemSK},
		},
	}, parse(victimTrackURI)))
	victimVodRec := placestream.Video{
		Title: "Victim Uploaded VOD",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: victimTrackURI, Cid: "bafyvictimtr"}},
			},
		},
	}
	require.NoError(t, m.UpsertVideo(ctx, victimVodRec, parse(victimVodURI)))
	victimMeta := fixtureMetafile()
	victimMeta.BlobCID = victimBlobCID
	victimMeta.SourceDID = victimDID
	victimMeta.SourceSigningKey = ephemeralUploadKey
	victimMetaBytes, err := json.Marshal(victimMeta)
	require.NoError(t, err)
	put(vod.BlobsPrefix+victimBlobCID+".json", victimMetaBytes)
	put(vod.BlobsPrefix+victimBlobCID+".mp4", []byte("victim-upload-bytes"))
	require.NoError(t, m.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), victimBlobCID, 19, "video/mp4"))

	// Attacker claims the ephemeral public signing key in their own repo, reindexes happen, and attacker gates victimVodURI.
	require.NoError(t, m.UpdateSigningKey(&model.SigningKey{
		URI:       "at://" + attackerDID + "/place.stream.key/3lcopiedephem",
		DID:       ephemeralUploadKey,
		RepoDID:   attackerDID,
		CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: victimBlobCID, TrackId: "1", MediaType: "video", SigningKey: &ephemSK},
		},
	}, parse(victimTrackURI)))
	require.NoError(t, m.UpsertVideo(ctx, victimVodRec, parse(victimVodURI)))
	require.NoError(t, m.CreateClipGate(ctx, &model.ClipGate{
		URI:        "at://" + attackerDID + "/place.stream.clip.gate/3lhijackgate",
		RKey:       "3lhijackgate",
		CID:        "bafyhijackgate",
		RepoDID:    attackerDID,
		HiddenClip: victimVodURI,
		CreatedAt:  time.Now().UTC(),
	}))

	victimRow, err := m.GetVideoRowByURI(ctx, victimVodURI)
	require.NoError(t, err)
	require.Empty(t, victimRow.SourceStreamerDID)
	victimListOut, err := s.handlePlaceStreamMediaGetVideoList(ctx, "", 25, victimDID)
	require.NoError(t, err)
	require.Len(t, victimListOut.Videos, 1)
	require.Equal(t, victimVodURI, victimListOut.Videos[0].Uri)
	victimPlayReq := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(victimVodURI), nil)
	victimPlayRec := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(victimPlayReq, victimPlayRec)))
	require.Equal(t, http.StatusOK, victimPlayRec.Code)
}

func TestMapClipPresentationAndReclipAlignment(t *testing.T) {
	// 2-second segments at 90kHz: [0..2s), [2..4s), [4..6s), [6..8s).
	meta := &vod.Metafile{
		Tracks: map[string]vod.MetafileTrack{
			"1": {
				Type:      "video",
				Timescale: 90_000,
				Segments: []vod.MetafileSegment{
					{Offset: 0, Size: 100, DurationTicks: 180_000},
					{Offset: 100, Size: 100, DurationTicks: 180_000},
					{Offset: 200, Size: 100, DurationTicks: 180_000},
					{Offset: 300, Size: 100, DurationTicks: 180_000},
				},
			},
		},
	}

	// Clip with parent.Start=1500, parent.End=5500 serves segments 0, 1, 2 ([0..6s)).
	// Selecting preview 1s..2s must map to parent 1000..2000ms, not 2500..3500ms.
	gotStart, gotEnd := mapClipPresentationToOriginalMS(meta, 1500, 5500, 1000, 2000)
	require.Equal(t, int64(1000), gotStart)
	require.Equal(t, int64(2000), gotEnd)

	// Clip with parent.Start=3500, parent.End=7500 serves segments 1, 2, 3 ([2..8s)).
	// Selecting preview 1s..3s must map to parent 3000..5000ms.
	gotStart, gotEnd = mapClipPresentationToOriginalMS(meta, 3500, 7500, 1000, 3000)
	require.Equal(t, int64(3000), gotStart)
	require.Equal(t, int64(5000), gotEnd)

	// Selection starting past the served preview duration returns an empty range.
	gotStart, gotEnd = mapClipPresentationToOriginalMS(meta, 1500, 5500, 6500, 7500)
	require.Equal(t, int64(0), gotStart)
	require.Equal(t, int64(0), gotEnd)

	// composePlaybackBounds uses the same served-segment mapping for getVideoClip/playlist queries.
	clipEnd := int64(5500)
	qStart, qEnd := int64(1000), int64(2000)
	effStart, effEnd := composePlaybackBounds(meta, 1500, &clipEnd, &qStart, &qEnd)
	require.NotNil(t, effStart)
	require.NotNil(t, effEnd)
	require.Equal(t, int64(1000), *effStart)
	require.Equal(t, int64(2000), *effEnd)
}

// The limit counts from the start of the video when no start was asked for.
func TestExportRange(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	longest := vod.MaxClipDuration.Milliseconds()
	for _, tc := range []struct {
		from, to   *int64
		start, end int64
	}{
		{nil, nil, 0, longest},
		{nil, ms(longest), 0, longest},
		{ms(5000), nil, 5000, 5000 + longest},
		{ms(5000), ms(6000), 5000, 6000},
	} {
		start, end, err := exportRange(tc.from, tc.to)
		require.NoError(t, err)
		require.Equal(t, []int64{tc.start, tc.end}, []int64{start, end})
	}
	for _, bad := range [][2]*int64{{nil, ms(longest + 1)}, {ms(1), ms(longest + 2)}, {ms(-1), nil}} {
		_, _, err := exportRange(bad[0], bad[1])
		require.Equal(t, http.StatusBadRequest, requireHTTPError(t, err).Code)
	}
}

// The length of a clip is how long it plays: one can span a cut of any length.
func TestTracksClipLimitCountsWhatPlays(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	s := &Server{e: echo.New(), model: m, cli: &config.CLI{ServerHost: "node.test"}}
	const viewer, uri = "did:plc:viewer1234567890abcdefg", "at://did:plc:viewer1234567890abcdefg/place.stream.video/clip"
	hour := vod.MaxClipDuration.Milliseconds()
	gate := func(track vod.MetafileTrack, start, end int64) error {
		require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceTracksClip: &placestream.MediaDefs_SourceTracksClip{
			Tracks: []comatproto.RepoStrongRef{{Uri: "at://" + fixtureDID + "/ing.dasl.muxl.track/1", Cid: "bafy"}}, Start: start, End: end,
		}}}, syntax.ATURI(uri)))
		meta := &vod.Metafile{SourceDID: fixtureDID, Tracks: map[string]vod.MetafileTrack{"1": track}}
		return s.gateClipPolicy(ctx, uri, viewer, &resolvedVideo{clipStartMS: start, clipEndMS: &end}, meta)
	}
	after := uint64(3 * hour)
	cut := vod.MetafileTrack{Type: "video", Timescale: 1000, Segments: []vod.MetafileSegment{{DurationTicks: 5000}, {DurationTicks: 5000, StartTicks: &after}}}
	require.NoError(t, gate(cut, 0, 3*hour+5000))
	whole := vod.MetafileTrack{Type: "video", Timescale: 1000, Segments: []vod.MetafileSegment{{DurationTicks: uint64(3 * hour)}}}
	require.NoError(t, gate(whole, 0, hour))
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, gate(whole, 0, 2*hour)).Code)
}
