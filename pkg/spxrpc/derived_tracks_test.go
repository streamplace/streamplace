package spxrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/signers"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
	"stream.place/streamplace/test"
)

func putMetafile(t *testing.T, store blob.Store, cid string, meta vod.Metafile) {
	t.Helper()
	ctx := context.Background()
	data, err := json.Marshal(meta)
	require.NoError(t, err)
	w, err := store.NewWriter(ctx, vod.BlobsPrefix+cid+".json", "application/json")
	require.NoError(t, err)
	_, err = w.Write(data)
	require.NoError(t, err)
	require.NoError(t, w.Complete())
}

func upsertMuxlTrack(t *testing.T, m model.Model, uri string, rec ingdasl.MuxlTrack) {
	t.Helper()
	aturi, err := syntax.ParseATURI(uri)
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, rec.MarshalCBOR(&buf))
	require.NoError(t, m.UpsertMuxlTrack(context.Background(), rec, aturi, "bafyreitest", buf.Bytes()))
}

func banAccount(t *testing.T, m model.Model, did string) {
	t.Helper()
	lex := comatproto.LabelDefs_Label{
		Src: "did:web:labeler.example",
		Uri: did,
		Val: "!takedown",
		Cts: "2026-12-22T03:00:00.000Z",
	}
	var buf bytes.Buffer
	require.NoError(t, lex.MarshalCBOR(&buf))
	require.NoError(t, m.CreateLabel(&model.Label{
		Src:    lex.Src,
		Uri:    lex.Uri,
		Val:    lex.Val,
		Record: buf.Bytes(),
	}))
}

func TestDerivedTracksPlaybackDiscoveryAndTrust(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	cli := &config.CLI{
		ServerHost:         "station.example",
		BroadcasterHost:    "station.example",
		TrustedTranscoders: []string{"did:web:node-trusted.example", "did:web:banned-trusted.example"},
		PullDerivedTracks:  false,
	}
	s := &Server{
		cli:           cli,
		model:         m,
		playbackStore: store,
	}

	creator := "did:plc:creator"
	srcTrackURI := "at://" + creator + "/ing.dasl.muxl.track/srcvid"
	srcCID := "bafkrsrc1080"
	videoURI := "at://" + creator + "/place.stream.video/vid1"

	// Source 1080p video with per-streamer trustedTranscoders burned into metafile.
	putMetafile(t, store, srcCID, vod.Metafile{
		BlobCID:            srcCID,
		BlobSize:           10000,
		TrustedTranscoders: []string{"did:web:per-streamer.example"},
		Tracks: map[string]vod.MetafileTrack{
			"1": {
				Type: "video", Codec: "avc1.640028", Timescale: 90000, InitCID: "bafkrinit1",
				BlobCID: srcCID, BlobSize: 10000, Width: 1920, Height: 1080,
				Segments: []vod.MetafileSegment{{Offset: 0, Size: 10000, DurationTicks: 90000}},
			},
		},
	})
	upsertMuxlTrack(t, m, srcTrackURI, ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: srcCID, Size: 10000}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "avc1.640028", CodedWidth: 1920, CodedHeight: 1080}},
		CreatedAt:     "2026-12-22T03:00:00.000Z",
	})
	vidAtURI, err := syntax.ParseATURI(videoURI)
	require.NoError(t, err)
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		LexiconTypeID: "place.stream.video",
		Title:         "ABR Test",
		DurationMs:    1000,
		CreatedAt:     "2026-12-22T03:00:00.000Z",
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        []comatproto.RepoStrongRef{{Uri: srcTrackURI, Cid: "bafyreitest"}},
			},
		},
	}, vidAtURI))

	addDerived := func(repo, rkey, cid, codec string, w, h int64, role *string) {
		putMetafile(t, store, cid, vod.Metafile{
			BlobCID:  cid,
			BlobSize: 5000,
			Tracks: map[string]vod.MetafileTrack{
				"100": {
					Type: "video", Codec: codec, Timescale: 90000, InitCID: "bafkrinit" + rkey,
					BlobCID: cid, BlobSize: 5000, Width: uint32(w), Height: uint32(h),
					Segments: []vod.MetafileSegment{{Offset: 0, Size: 5000, DurationTicks: 90000}},
				},
			},
		})
		upsertMuxlTrack(t, m, "at://"+repo+"/ing.dasl.muxl.track/"+rkey, ingdasl.MuxlTrack{
			LexiconTypeID: constants.MUXL_TRACK,
			Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: cid, Size: 5000}},
			Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: codec, CodedWidth: w, CodedHeight: h}},
			Role:          role,
			DerivedFrom:   []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: &ingdasl.MuxlTrack_TrackSource{Cid: srcCID, Uri: &srcTrackURI}}},
			CreatedAt:     "2026-12-22T03:01:00.000Z",
		})
	}

	// 1. Station's own AV1 720p rendition -> included!
	addDerived("did:web:station.example", "r720", "bafkrstation720", "av01.0.05M.08", 1280, 720, nil)
	// 2. Per-streamer trusted 480p rendition -> included!
	addDerived("did:web:per-streamer.example", "r480", "bafkrper480", "av01.0.04M.08", 854, 480, nil)
	// 3. Duplicate 720p AV1 from lower-ranked node-trusted transcoder -> deduplicated in favor of own station!
	addDerived("did:web:node-trusted.example", "r720dup", "bafkrdup720", "av01.0.05M.08", 1280, 720, nil)
	// 4. Untrusted third-party 360p -> rejected!
	addDerived("did:web:evil.example", "r360", "bafkrevil360", "avc1.4d401e", 640, 360, nil)
	// 5. Banned trusted transcoder 240p -> rejected!
	addDerived("did:web:banned-trusted.example", "r240", "bafkrbanned240", "avc1.4d4015", 426, 240, nil)
	banAccount(t, m, "did:web:banned-trusted.example")
	// 6. Non-empty role ("caption") -> excluded from rendition discovery!
	capRole := "caption"
	addDerived("did:web:station.example", "rcap", "bafkrrolecap", "av01.0.04M.08", 320, 180, &capRole)

	resolved, meta, err := s.resolvePlayable(ctx, videoURI, creator)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{srcCID, "bafkrstation720", "bafkrper480"}, resolved.blobs)
	require.Len(t, meta.Tracks, 3)

	// Master playlist emits all 3 variants (1080p source + 720p AV1 + 480p AV1).
	playlist := masterPlaylist(meta, videoURI, "sid1", nil, nil, nil)
	require.Contains(t, playlist, "RESOLUTION=1920x1080")
	require.Contains(t, playlist, "RESOLUTION=1280x720")
	require.Contains(t, playlist, "RESOLUTION=854x480")
	require.NotContains(t, playlist, "RESOLUTION=640x360")
	require.NotContains(t, playlist, "RESOLUTION=426x240")
}

func TestDerivedTracksLazyPullAndS2PAVerification(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	cli := &config.CLI{
		DataDir:            t.TempDir(),
		DBURL:              ":memory:",
		ServerHost:         "viewer.example",
		BroadcasterHost:    "viewer.example",
		TrustedTranscoders: []string{"did:web:transcoder.example"},
		PullDerivedTracks:  true,
	}
	state, err := statedb.MakeDB(ctx, cli, nil, m)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })

	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)

	// Generate a real trusted transcoder key and an untrusted key.
	trustedPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	trustedPub, err := trustedPriv.PublicKey()
	require.NoError(t, err)
	trustedSigner, err := spkey.KeyToSigner(trustedPriv)
	require.NoError(t, err)
	trustedCert, err := signers.GenerateES256KCert(trustedSigner)
	require.NoError(t, err)
	trustedKeyPEM, err := signers.MarshalES256KPrivateKeyPEM(trustedSigner)
	require.NoError(t, err)

	untrustedPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	untrustedSigner, err := spkey.KeyToSigner(untrustedPriv)
	require.NoError(t, err)
	untrustedCert, err := signers.GenerateES256KCert(untrustedSigner)
	require.NoError(t, err)
	untrustedKeyPEM, err := signers.MarshalES256KPrivateKeyPEM(untrustedSigner)
	require.NoError(t, err)

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: syntax.DID("did:web:transcoder.example"),
		Keys: map[string]identity.VerificationMethod{
			"atproto": {Type: "Multikey", PublicKeyMultibase: trustedPub.Multibase()},
		},
	})

	// Build a single canonical GoP segment from fixture data.
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	events := make(chan *muxl.MuxlEvent, 16)
	unwrapErr := make(chan error, 1)
	go func() {
		unwrapErr <- muxl.RunMuxlUnwrapEvents(ctx, bytes.NewReader(canon), events)
		close(events)
	}()
	var srcVideo []byte
	for ev := range events {
		if (ev.Type == "segment" || ev.Type == "signed-segment") && len(ev.Tracks["1"]) > 0 && len(srcVideo) == 0 {
			srcVideo = append([]byte(nil), ev.Tracks["1"]...)
		}
	}
	require.NoError(t, <-unwrapErr)
	require.NotEmpty(t, srcVideo)

	signDerived := func(cert, keyPEM []byte, action string) ([]byte, string) {
		manifest := []byte(fmt.Sprintf(`{
			"title": "transcoded video",
			"assertions": [
				{"label": "c2pa.actions", "data": {"actions": [
					{"action": "c2pa.opened", "parameters": {"org.cai.ingredientIds": [%q]}},
					{"action": %q, "parameters": {"org.cai.ingredientIds": [%q]}}
				]}},
				{"label": "cawg.metadata", "data": {
					"@context": {"dc": "http://purl.org/dc/elements/1.1/"},
					"dc:creator": "did:plc:creator"
				}}
			]
		}`, muxl.TranscodeIngredientLabel, action, muxl.TranscodeIngredientLabel))
		signed, err := muxl.RunMuxlSignTranscode(ctx, muxl.TranscodeInput{
			Output:   srcVideo,
			Source:   srcVideo,
			CertPEM:  cert,
			KeyPEM:   keyPEM,
			Manifest: manifest,
		})
		require.NoError(t, err)
		h := bdasl.NewWriter()
		_, _ = h.Write(signed)
		return signed, h.CID()
	}

	goodBytes, goodCID := signDerived(trustedCert, trustedKeyPEM, "c2pa.transcoded")
	badKeyBytes, badKeyCID := signDerived(untrustedCert, untrustedKeyPEM, "c2pa.transcoded")
	badActionBytes, badActionCID := signDerived(trustedCert, trustedKeyPEM, "c2pa.created")

	blobsByCID := map[string][]byte{
		goodCID:      goodBytes,
		badKeyCID:    badKeyBytes,
		badActionCID: badActionBytes,
	}
	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cid := r.URL.Query().Get("cid")
		body, ok := blobsByCID[cid]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write(body)
	}))
	defer originSrv.Close()

	s := &Server{
		cli:               cli,
		model:             m,
		statefulDB:        state,
		playbackStore:     store,
		identityDirectory: func() identity.Directory { return dir },
		derivedPullHTTP:   originSrv.Client(),
		derivedOriginURL:  func(context.Context, string) (string, error) { return originSrv.URL, nil },
	}

	registerOrigin := func(cid string, size int64) {
		originURI, err := syntax.ParseATURI("at://did:web:transcoder.example/" + constants.PLACE_STREAM_MEDIA_ORIGIN + "/" + cid)
		require.NoError(t, err)
		require.NoError(t, m.UpsertMediaOrigin(ctx, placestream.MediaOrigin{
			LexiconTypeID: constants.PLACE_STREAM_MEDIA_ORIGIN,
			Blob:          cid,
			Size:          size,
			MimeType:      "video/mp4",
		}, originURI))
	}
	registerOrigin(goodCID, int64(len(goodBytes)))
	registerOrigin(badKeyCID, int64(len(badKeyBytes)))
	registerOrigin(badActionCID, int64(len(badActionBytes)))

	tc := media.TrustContext{SourceDID: "did:plc:creator"}

	// 1. Valid trusted transcoded blob pulls cleanly and writes local metafile + blob.
	err = s.pullDerivedBlob(ctx, &model.MediaTrack{
		URI:     "at://did:web:transcoder.example/ing.dasl.muxl.track/good",
		RepoDID: "did:web:transcoder.example",
		Blob:    goodCID,
	}, tc, []string{"bafkrsrc"})
	require.NoError(t, err)
	require.True(t, s.hasLocalMetafile(ctx, goodCID))

	// 2. Untrusted signing key is rejected before committing to store.
	err = s.pullDerivedBlob(ctx, &model.MediaTrack{
		URI:     "at://did:web:transcoder.example/ing.dasl.muxl.track/badkey",
		RepoDID: "did:web:transcoder.example",
		Blob:    badKeyCID,
	}, tc, []string{"bafkrsrc"})
	require.ErrorContains(t, err, "untrusted")
	require.False(t, s.hasLocalMetafile(ctx, badKeyCID))
	_, openErr := store.Open(ctx, vod.BlobsPrefix+badKeyCID+".mp4")
	require.ErrorIs(t, openErr, blob.ErrNotFound)

	// 3. Missing c2pa.transcoded action from third party is rejected before committing.
	err = s.pullDerivedBlob(ctx, &model.MediaTrack{
		URI:     "at://did:web:transcoder.example/ing.dasl.muxl.track/badact",
		RepoDID: "did:web:transcoder.example",
		Blob:    badActionCID,
	}, tc, []string{"bafkrsrc"})
	require.ErrorContains(t, err, "c2pa.transcoded")
	require.False(t, s.hasLocalMetafile(ctx, badActionCID))
}

func TestGateVideoBlobSpoofHardening(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s := &Server{model: m, playbackStore: store}

	alice := "did:plc:alice"
	mallory := "did:plc:mallory"
	blobCID := "bafkraliceblob"

	// Alice owns the legitimate track; Mallory writes a spoofed track claiming Alice's blob CID.
	upsertMuxlTrack(t, m, "at://"+alice+"/ing.dasl.muxl.track/t1", ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: blobCID, Size: 100}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "avc1.640028", CodedWidth: 640, CodedHeight: 360}},
		CreatedAt:     "2026-12-22T03:00:00.000Z",
	})
	upsertMuxlTrack(t, m, "at://"+mallory+"/ing.dasl.muxl.track/spoof", ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: blobCID, Size: 100}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "avc1.640028", CodedWidth: 640, CodedHeight: 360}},
		CreatedAt:     "2026-12-22T03:00:01.000Z",
	})
	putMetafile(t, store, blobCID, vod.Metafile{
		BlobCID:   blobCID,
		BlobSize:  100,
		SourceDID: alice,
		Tracks: map[string]vod.MetafileTrack{
			"1": {Type: "video", Codec: "avc1.640028", Timescale: 90000, BlobCID: blobCID, BlobSize: 100},
		},
	})

	// Ban Mallory: Alice's blob must stay playable!
	banAccount(t, m, mallory)
	require.NoError(t, s.gateVideoBlobFor(ctx, alice, blobCID))

	// Ban Alice: Alice's blob is now blocked — even when an unbanned bystander
	// publishes a spoofed track claiming Alice's ephemeral-key VOD blob and
	// requests it under their own DID.
	banAccount(t, m, alice)
	bystander := "did:plc:bystander"
	upsertMuxlTrack(t, m, "at://"+bystander+"/ing.dasl.muxl.track/spoof2", ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: blobCID, Size: 100}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "avc1.640028", CodedWidth: 640, CodedHeight: 360}},
		CreatedAt:     "2026-12-22T03:00:02.000Z",
	})
	putMetafile(t, store, blobCID, vod.Metafile{
		BlobCID:          blobCID,
		BlobSize:         100,
		SourceDID:        alice,
		SourceSigningKey: "did:key:zEphemeralUnregisteredUploadKey",
		Tracks: map[string]vod.MetafileTrack{
			"1": {Type: "video", Codec: "avc1.640028", Timescale: 90000, BlobCID: blobCID, BlobSize: 100},
		},
	})
	for _, reqDID := range []string{alice, bystander, ""} {
		err = s.gateVideoBlobFor(ctx, reqDID, blobCID)
		var he *echo.HTTPError
		require.ErrorAs(t, err, &he)
		require.Equal(t, http.StatusForbidden, he.Code)
	}
}

func TestDerivedTracksKeepLocalFallbackWhenHigherRankRemoteUnplayable(t *testing.T) {
	ctx := context.Background()
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	cli := &config.CLI{
		ServerHost:        "station.example",
		BroadcasterHost:   "station.example",
		PullDerivedTracks: false,
	}
	s := &Server{cli: cli, model: m, playbackStore: store}

	creator := "did:plc:creator"
	srcCID := "bafkrsrc"
	remoteOwnerCID := "bafkrremoteowner720"
	localStationCID := "bafkrlocalstation720"

	putMetafile(t, store, srcCID, vod.Metafile{
		BlobCID:   srcCID,
		BlobSize:  1000,
		SourceDID: creator,
		Tracks:    map[string]vod.MetafileTrack{"1": {Type: "video", Codec: "avc1.640028", Width: 1920, Height: 1080, Timescale: 90000, BlobCID: srcCID, BlobSize: 1000}},
	})
	putMetafile(t, store, localStationCID, vod.Metafile{
		BlobCID:   localStationCID,
		BlobSize:  500,
		SourceDID: creator,
		Tracks:    map[string]vod.MetafileTrack{"100": {Type: "video", Codec: "av01.0.05M.08", Width: 1280, Height: 720, Timescale: 90000, BlobCID: localStationCID, BlobSize: 500}},
	})

	// Owner's remote 720p AV1 (rank 0, not stored locally) + station's local 720p AV1 (rank 1, local).
	upsertMuxlTrack(t, m, "at://"+creator+"/ing.dasl.muxl.track/r0", ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: remoteOwnerCID, Size: 500}},
		DerivedFrom:   []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: &ingdasl.MuxlTrack_TrackSource{Cid: srcCID}}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "av01.0.05M.08", CodedWidth: 1280, CodedHeight: 720}},
		CreatedAt:     "2026-12-22T03:00:00.000Z",
	})
	upsertMuxlTrack(t, m, "at://did:web:station.example/ing.dasl.muxl.track/r1", ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: localStationCID, Size: 500}},
		DerivedFrom:   []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: &ingdasl.MuxlTrack_TrackSource{Cid: srcCID}}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "av01.0.05M.08", CodedWidth: 1280, CodedHeight: 720}},
		CreatedAt:     "2026-12-22T03:00:01.000Z",
	})

	// Local station rendition must remain playable even when higher-ranked remote is unavailable.
	got := s.discoverDerivedBlobs(ctx, creator, &resolvedVideo{blobs: []string{srcCID}}, nil)
	require.Equal(t, []string{localStationCID}, got)
}
