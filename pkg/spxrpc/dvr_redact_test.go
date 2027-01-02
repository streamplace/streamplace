package spxrpc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/signers"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
	"stream.place/streamplace/test"
)

func mintFixtureSegmentsWithPolicy(t *testing.T, streamerDID string, dvrEnabled bool, clipPolicy string) ([][]byte, string) {
	t.Helper()
	ctx := context.Background()
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)

	priv, pub, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	signer, err := spkey.KeyToSigner(priv)
	require.NoError(t, err)
	cert, err := signers.GenerateES256KCert(signer)
	require.NoError(t, err)
	keyPEM, err := signers.MarshalES256KPrivateKeyPEM(signer)
	require.NoError(t, err)

	now := time.Now().UTC().Format(time.RFC3339)
	manifestDoc := map[string]any{
		"title": "dvr test stream",
		"assertions": []map[string]any{
			{
				"label": "c2pa.actions.v2",
				"data": map[string]any{
					"actions": []map[string]any{{"action": "c2pa.published", "when": now}},
				},
			},
			{
				"label": media.StreamplaceMetadata,
				"data": map[string]any{
					"@context":   map[string]any{"dc": "http://purl.org/dc/elements/1.1/"},
					"dc:creator": streamerDID,
					"dc:title":   "dvr test",
					"dc:date":    now,
				},
			},
			{
				"label": "place.stream.metadata.configuration",
				"data": map[string]any{
					"$type": "place.stream.metadata.configuration",
					"distributionPolicy": map[string]any{
						"dvrEnabled":     dvrEnabled,
						"clippingPolicy": clipPolicy,
					},
				},
			},
		},
	}
	manifestBytes, err := json.Marshal(manifestDoc)
	require.NoError(t, err)

	segCh := make(chan []byte, 16)
	errCh := make(chan error, 1)
	go func() {
		errCh <- muxl.RunMuxlSignSegment(ctx, bytes.NewReader(frag), muxl.SignerInput{
			CertPEM:         cert,
			KeyPEM:          keyPEM,
			TrackManifest:   manifestBytes,
			WrapperManifest: manifestBytes,
			Alg:             "es256k",
		}, nil, segCh, nil)
		close(segCh)
	}()
	var segs [][]byte
	for seg := range segCh {
		segs = append(segs, append([]byte(nil), seg...))
	}
	require.NoError(t, <-errCh)
	require.Len(t, segs, 2)
	return segs, pub.DIDKey()
}

func storeLiveRecording(t *testing.T, state *statedb.StatefulDB, store blob.Store, did, key string, segs [][]byte, starts []time.Time) {
	t.Helper()
	ctx := context.Background()
	body := bytes.Join(segs, nil)
	w, err := store.NewWriter(ctx, key, "video/iso.segment")
	require.NoError(t, err)
	_, err = w.Write(body)
	require.NoError(t, err)
	require.NoError(t, w.Complete())

	id, err := state.RecordStart(ctx, did, "local", key, "", starts[0])
	require.NoError(t, err)
	var index []s3.RecordedSegment
	for i, seg := range segs {
		index = append(index, s3.RecordedSegment{StartMs: starts[i].UnixMilli(), Size: int64(len(seg))})
	}
	require.NoError(t, state.RecordComplete(ctx, id, 1, int64(len(body)), index))
}

func buildStoredVODFromSegments(t *testing.T, store blob.Store, segs [][]byte) (string, *vod.Metafile) {
	t.Helper()
	ctx := context.Background()
	rawFrags := bytes.Join(segs, nil)

	hasher := bdasl.NewWriter()
	_, err := hasher.Write(rawFrags)
	require.NoError(t, err)
	cid := hasher.CID()

	var flatBuf bytes.Buffer
	require.NoError(t, muxl.RunMuxlWrap(ctx, bytes.NewReader(rawFrags), "flat", &flatBuf))
	flatBytes := flatBuf.Bytes()
	headerSize := int64(len(flatBytes) - len(rawFrags))
	require.Greater(t, headerSize, int64(0))

	w, err := store.NewWriter(ctx, vod.BlobsPrefix+cid+".mp4", "video/mp4")
	require.NoError(t, err)
	_, err = w.Write(flatBytes)
	require.NoError(t, err)
	require.NoError(t, w.Complete())

	eventCh := make(chan *muxl.MuxlEvent, 16)
	errCh := make(chan error, 1)
	go func() {
		errCh <- muxl.RunMuxlUnwrapEvents(ctx, bytes.NewReader(rawFrags), eventCh)
		close(eventCh)
	}()

	tracks := map[string]vod.MetafileTrack{}
	var runningOff int64
	var catalog *muxl.MuxlCatalog
	initCIDs := map[string]string{}
	for ev := range eventCh {
		switch ev.Type {
		case "init":
			catalog = ev.Catalog
			for tid, initBytes := range ev.TrackInits {
				ih := bdasl.NewWriter()
				_, _ = ih.Write(initBytes)
				icid := ih.CID()
				iw, ierr := store.NewWriter(ctx, vod.BlobsPrefix+icid+".mp4", "video/mp4")
				require.NoError(t, ierr)
				_, ierr = iw.Write(initBytes)
				require.NoError(t, ierr)
				require.NoError(t, iw.Complete())
				initCIDs[tid] = icid
			}
		case "segment", "signed-segment":
			ids := make([]string, 0, len(ev.Tracks))
			for id := range ev.Tracks {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			cp := ""
			for _, id := range ids {
				if p := media.ExtractSegmentClippingPolicy(ctx, ev.Tracks[id]); p != "" {
					cp = p
					break
				}
			}
			for _, id := range ids {
				chunk := ev.Tracks[id]
				tr := tracks[id]
				tr.InitCID = initCIDs[id]
				tr.BlobCID = cid
				tr.BlobSize = int64(len(rawFrags))
				tr.Segments = append(tr.Segments, vod.MetafileSegment{
					Offset:         runningOff,
					Size:           int64(len(chunk)),
					DurationTicks:  ev.Durations[id],
					SampleCount:    ev.SampleCounts[id],
					ClippingPolicy: cp,
				})
				tracks[id] = tr
				runningOff += int64(len(chunk))
			}
		}
	}
	require.NoError(t, <-errCh)
	require.NotNil(t, catalog)

	for tid, tr := range tracks {
		tidNum, _ := strconv.ParseUint(tid, 10, 32)
		if catalog.Video != nil {
			for _, c := range catalog.Video.Renditions {
				if c.TrackID() == uint32(tidNum) {
					tr.Type = "video"
					tr.Codec = c.Codec
					tr.Timescale = c.Timescale()
					tr.Width = c.CodedWidth
					tr.Height = c.CodedHeight
				}
			}
		}
		if tr.Type == "" && catalog.Audio != nil {
			for _, c := range catalog.Audio.Renditions {
				if c.TrackID() == uint32(tidNum) {
					tr.Type = "audio"
					tr.Codec = c.Codec
					tr.Timescale = c.Timescale()
					tr.Channels = c.NumberOfChannels
					tr.SampleRate = c.SampleRate
					tr.Group = c.AlternateGroup
				}
			}
		}
		tracks[tid] = tr
	}

	meta := &vod.Metafile{
		BlobCID:        cid,
		BlobSize:       int64(len(rawFrags)),
		FlatHeaderSize: headerSize,
		Tracks:         tracks,
		ClippingPolicy: constants.ClippingPolicyEveryone,
	}
	metaJSON, err := json.Marshal(meta)
	require.NoError(t, err)
	mw, err := store.NewWriter(ctx, vod.BlobsPrefix+cid+".json", "application/json")
	require.NoError(t, err)
	_, err = mw.Write(metaJSON)
	require.NoError(t, err)
	require.NoError(t, mw.Complete())
	return cid, meta
}

func TestLiveDVRClipsAndMediaRedaction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	const (
		streamerDID = "did:plc:streamer1234567890abcd"
		clipModDID  = "did:plc:clipmod1234567890abcde"
		viewerDID   = "did:plc:viewer1234567890abcdef"
	)

	var pdsMu sync.Mutex
	var putCollections []string
	pds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/xrpc/com.atproto.repo.uploadBlob":
			body, _ := io.ReadAll(r.Body)
			_, _ = io.WriteString(w, `{"blob":{"$type":"blob","ref":{"$link":"bafkreithumb"},"mimeType":"image/jpeg","size":`+strconv.Itoa(len(body))+`}}`)
		case "/xrpc/com.atproto.repo.applyWrites":
			var payload struct {
				Writes []struct{ Collection string }
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			pdsMu.Lock()
			for _, w := range payload.Writes {
				putCollections = append(putCollections, w.Collection)
			}
			pdsMu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		case "/xrpc/com.atproto.repo.deleteRecord":
			_, _ = io.WriteString(w, `{}`)
		case "/xrpc/com.atproto.repo.putRecord", "/xrpc/com.atproto.repo.createRecord":
			var payload map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			repo, _ := payload["repo"].(string)
			col, _ := payload["collection"].(string)
			rkey, _ := payload["rkey"].(string)
			if rkey == "" {
				rkey = spid.TIDClock.Next().String()
			}
			pdsMu.Lock()
			putCollections = append(putCollections, col)
			pdsMu.Unlock()
			uri := "at://" + repo + "/" + col + "/" + rkey
			_, _ = io.WriteString(w, `{"uri":`+strconv.Quote(uri)+`,"cid":"bafyreipdsrecord"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(pds.Close)

	m := newTestModel(t)
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "example.com", ServerHost: "node.example.com", DataDir: t.TempDir()}
	state, err := statedb.MakeDB(ctx, cli, nil, m)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	op := oatproxy.New(&oatproxy.Config{
		Host:               "stream.example",
		CreateOAuthSession: state.CreateOAuthSession,
		UpdateOAuthSession: state.UpdateOAuthSession,
		GetOAuthSession:    state.LoadOAuthSession,
		Lock:               state.GetNamedLock,
	})
	state.OATProxy = op

	dpopKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	jwkKey, err := jwk.FromRaw(dpopKey)
	require.NoError(t, err)
	keyJSON, err := json.Marshal(jwkKey)
	require.NoError(t, err)

	makeSession := func(did string) *oatproxy.OAuthSession {
		exp := time.Now().Add(time.Hour)
		sess := &oatproxy.OAuthSession{
			DID:                    did,
			PDSUrl:                 pds.URL,
			DownstreamDPoPJKT:      "jkt-" + did,
			DownstreamAccessToken:  "tok-" + did,
			UpstreamAccessToken:    "up-" + did,
			UpstreamAccessTokenExp: &exp,
			UpstreamDPoPPrivateJWK: string(keyJSON),
			CreatedAt:              time.Now(),
			UpdatedAt:              time.Now(),
		}
		require.NoError(t, state.CreateOAuthSession(sess.DownstreamDPoPJKT, sess))
		return sess
	}
	streamerSess := makeSession(streamerDID)
	modSess := makeSession(clipModDID)
	viewerSess := makeSession(viewerDID)
	authCtx := func(sess *oatproxy.OAuthSession) context.Context {
		c := context.WithValue(ctx, oatproxy.OATProxyContextKey, op)
		return context.WithValue(c, oatproxy.OAuthSessionContextKey, sess)
	}

	files, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := vod.WithRecordedTracks(files, state)
	mm := media.NewOffline(cli)
	signingKeyDID := ""
	recordings := &vod.Recordings{CLI: cli, State: state, Store: store, SigningKey: func(string) string { return signingKeyDID }}
	s := &Server{
		e:             echo.New(),
		model:         m,
		statefulDB:    state,
		op:            op,
		mm:            mm,
		playbackStore: store,
		cli:           cli,
		Recordings:    recordings,
	}
	s.e.IPExtractor = echo.ExtractIPDirect()
	sessKey := []byte("01234567890123456789012345678901")
	s.sessionKeyCache.Store(&sessKey)
	m.SetClipPlayableChecker(s.isClipPlayable)

	parse := func(uri string) syntax.ATURI {
		u, uerr := syntax.ParseATURI(uri)
		require.NoError(t, uerr)
		return u
	}

	require.NoError(t, m.UpdateRepo(&model.Repo{DID: streamerDID, Handle: "streamer.test", PDS: pds.URL}))
	require.NoError(t, m.UpdateRepo(&model.Repo{DID: clipModDID, Handle: "mod.test", PDS: pds.URL}))
	require.NoError(t, m.UpdateRepo(&model.Repo{DID: viewerDID, Handle: "viewer.test", PDS: pds.URL}))
	require.NoError(t, m.CreateModerationDelegation(ctx, placestream.ModerationPermission{
		Moderator:   clipModDID,
		Permissions: []string{"clip"},
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}, parse("at://"+streamerDID+"/place.stream.moderation.permission/3lclipmod")))

	segs, signingKey := mintFixtureSegmentsWithPolicy(t, streamerDID, true, constants.ClippingPolicyEveryone)
	signingKeyDID = signingKey
	require.NoError(t, m.UpdateSigningKey(&model.SigningKey{URI: "at://" + streamerDID + "/place.stream.key/3ldvrkey", DID: signingKeyDID, RepoDID: streamerDID, CreatedAt: time.Now()}))

	t0 := time.UnixMilli(1_760_100_000_000).UTC()
	threeSegs := [][]byte{segs[0], segs[1], segs[0]}
	threeStarts := []time.Time{t0, t0.Add(2 * time.Second), t0.Add(4 * time.Second)}
	storeLiveRecording(t, state, store, streamerDID, "live-rec/"+streamerDID+"/session-1.m4s", threeSegs, threeStarts)

	// 1. Mid-clip place.stream.livestream chapter change + in-place update.
	ls1URI := "at://" + streamerDID + "/place.stream.livestream/3lls1"
	ls2URI := "at://" + streamerDID + "/place.stream.livestream/3lls2"
	indexLivestream := func(uri, title string, createdAt time.Time) {
		rec := placestream.Livestream{
			LexiconTypeID: "place.stream.livestream",
			Title:         title,
			CreatedAt:     createdAt.Format(time.RFC3339),
		}
		var cborBuf bytes.Buffer
		require.NoError(t, rec.MarshalCBOR(&cborBuf))
		cborBytes := cborBuf.Bytes()
		require.NoError(t, m.(*model.DBModel).DB.Save(&model.Livestream{
			URI:        uri,
			CID:        "bafyreils",
			RepoDID:    streamerDID,
			CreatedAt:  createdAt,
			Livestream: &cborBytes,
		}).Error)
	}
	indexLivestream(ls1URI, "Playing Game A", t0.Add(-10*time.Second))
	indexLivestream(ls2URI, "Switched to Game B", t0.Add(3*time.Second))

	pdsMu.Lock()
	putCollections = nil
	pdsMu.Unlock()

	streamerStr := streamerDID
	spanStart := t0.Format(time.RFC3339Nano)
	spanEnd := t0.Add(5 * time.Second).Format(time.RFC3339Nano)
	clipTitle := "Multi-chapter Live Clip"
	spanClipOut, err := s.handlePlaceStreamMediaCreateClip(authCtx(viewerSess), &placestream.MediaCreateClip_Input{
		Streamer: &streamerStr,
		Start:    &spanStart,
		End:      &spanEnd,
		Title:    &clipTitle,
	})
	require.NoError(t, err)
	require.NotEmpty(t, spanClipOut.Uri)

	// Nobody keeps records of this stream, so the clip has tracks of its own, in the streamer's repo.
	pdsMu.Lock()
	require.Equal(t, []string{constants.MUXL_TRACK, constants.MUXL_TRACK, constants.PLACE_STREAM_VIDEO}, putCollections)
	pdsMu.Unlock()

	savedLiveClip, err := m.GetVideoByURI(ctx, spanClipOut.Uri)
	require.NoError(t, err)
	require.NotNil(t, savedLiveClip.Source.MediaDefs_SourceTracks)
	for _, ref := range savedLiveClip.Source.MediaDefs_SourceTracks.Tracks {
		require.Contains(t, ref.Uri, "at://"+streamerDID+"/ing.dasl.muxl.track/")
	}
	require.Len(t, savedLiveClip.Connections, 2)
	require.Equal(t, []string{ls1URI, ls2URI}, []string{savedLiveClip.Connections[0].Video_Connection.Ref.Uri, savedLiveClip.Connections[1].Video_Connection.Ref.Uri})

	// Update ls2 in-place (changing game/title again) and verify HLS, MSE manifest, and MP4 export all succeed.
	indexLivestream(ls2URI, "Switched to Game C", t0.Add(3*time.Second))

	reqMaster := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(spanClipOut.Uri), nil)
	recMaster := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqMaster, recMaster)))
	require.Equal(t, http.StatusOK, recMaster.Code)
	require.Contains(t, recMaster.Body.String(), "#EXTM3U")

	reqMedia := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(spanClipOut.Uri)+"&track=1", nil)
	recMedia := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqMedia, recMedia)))
	if recMedia.Code == http.StatusFound {
		loc := recMedia.Header().Get("Location")
		reqMedia = httptest.NewRequest(http.MethodGet, loc, nil)
		recMedia = httptest.NewRecorder()
		require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqMedia, recMedia)))
	}
	require.Equal(t, http.StatusOK, recMedia.Code)
	require.Equal(t, 3, strings.Count(recMedia.Body.String(), "#EXTINF:"))

	reqManifest := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoManifest?uri="+url.QueryEscape(spanClipOut.Uri), nil)
	recManifest := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoManifest(s.e.NewContext(reqManifest, recManifest)))
	require.Equal(t, http.StatusOK, recManifest.Code)

	reqExport := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoClip?uri="+url.QueryEscape(spanClipOut.Uri), nil)
	reqExport = reqExport.WithContext(authCtx(viewerSess))
	recExport := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoClip(s.e.NewContext(reqExport, recExport)))
	require.Equal(t, http.StatusOK, recExport.Code)
	require.Greater(t, recExport.Body.Len(), 1000)

	// 2. Archived live DVR segment fallback when segment has been evicted from RAM.
	archivedFrag, err := s.loadArchivedLiveTrackSegment(ctx, streamerDID, "1", []int64{t0.Add(2 * time.Second).UnixMilli()})
	require.NoError(t, err)
	require.NotEmpty(t, archivedFrag)

	// 3. The clipping policy blocks live clipping & preview, while ?redact=1 still lets streamer & clip-mod load redaction preview.
	dvrOffSegs, _ := mintFixtureSegmentsWithPolicy(t, streamerDID, true, constants.ClippingPolicyOff)
	tOff := t0.Add(10 * time.Minute)
	storeLiveRecording(t, state, store, streamerDID, "live-rec/"+streamerDID+"/dvr-off.m4s", dvrOffSegs[:1], []time.Time{tOff})

	offStart := tOff.Format(time.RFC3339Nano)
	offEnd := tOff.Add(2 * time.Second).Format(time.RFC3339Nano)
	_, err = s.handlePlaceStreamMediaCreateClip(authCtx(streamerSess), &placestream.MediaCreateClip_Input{
		Streamer: &streamerStr,
		Start:    &offStart,
		End:      &offEnd,
	})
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)

	livePreviewReq := func(sess *oatproxy.OAuthSession, redact bool) error {
		q := "/xrpc/place.stream.live.getClip?streamer=" + url.QueryEscape(streamerDID) + "&start=" + url.QueryEscape(offStart) + "&end=" + url.QueryEscape(offEnd)
		if redact {
			q += "&redact=1"
		}
		req := httptest.NewRequest(http.MethodGet, q, nil).WithContext(authCtx(sess))
		rec := httptest.NewRecorder()
		return s.HandleGetClip(s.e.NewContext(req, rec))
	}
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, livePreviewReq(streamerSess, false)).Code)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, livePreviewReq(viewerSess, true)).Code)
	require.NoError(t, livePreviewReq(clipModDIDSession(modSess), true))

	// Nor is a record someone wrote themselves of a stream that is on the
	// protocol, but not for clipping: the whole of its tracks, or a range.
	offTracks := recordings.NewLiveTracks(streamerDID)
	offObjs, err := state.ListCompletedS3SegmentsForRepo(ctx, streamerDID)
	require.NoError(t, err)
	require.NoError(t, offTracks.Add(ctx, offObjs[len(offObjs)-1].ID))
	offRows, err := state.RecordedTracksInRange(ctx, streamerDID, tOff, tOff.Add(time.Second))
	require.NoError(t, err)
	require.Len(t, offRows, 2)
	var offRefs []comatproto.RepoStrongRef
	for _, row := range offRows {
		offRefs = append(offRefs, comatproto.RepoStrongRef{Uri: row.URI, Cid: row.RecordCID})
	}
	isClipTrue := true
	forged := map[string]placestream.Video_Source{
		"3lforgedwhole": {MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: offRefs}},
		"3lforgedrange": {MediaDefs_SourceTracksClip: &placestream.MediaDefs_SourceTracksClip{Tracks: offRefs, Start: 0, End: 1000}},
	}
	for rkey, source := range forged {
		uri := "at://" + viewerDID + "/place.stream.video/" + rkey
		require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Title: rkey, DurationMs: 1000, CreatedAt: offStart, IsClip: &isClipTrue, Source: source}, parse(uri)))
		req := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(uri), nil)
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, s.HandleGetVideoPlaylist(s.e.NewContext(req, httptest.NewRecorder()))).Code)
	}
	listBefore, err := m.GetVideoList(ctx, viewerDID, 25, "", "")
	require.NoError(t, err)
	for _, v := range listBefore.Videos {
		require.NotContains(t, v.Uri, "3lforged")
	}
	// The streamer can still play their own.
	ownURI := "at://" + streamerDID + "/place.stream.video/3lown"
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Title: "own", DurationMs: 1000, CreatedAt: offStart, Source: forged["3lforgedwhole"]}, parse(ownURI)))
	ownReq := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(ownURI), nil)
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(ownReq, httptest.NewRecorder())))

	// With records of the whole stream, a clip of it is a range of them.
	dvrTracks := recordings.NewLiveTracks(streamerDID)
	require.NoError(t, dvrTracks.Add(ctx, offObjs[0].ID))
	pdsMu.Lock()
	putCollections = nil
	pdsMu.Unlock()

	// 4. Live "both" redaction ripples out: clip wholly inside redacted segment fails playback & drops from list; wider clip survives.
	midOnlyStart := t0.Add(2 * time.Second).Format(time.RFC3339Nano)
	midOnlyEnd := t0.Add(3 * time.Second).Format(time.RFC3339Nano)
	midLiveClip, err := s.handlePlaceStreamMediaCreateClip(authCtx(viewerSess), &placestream.MediaCreateClip_Input{
		Streamer: &streamerStr,
		Start:    &midOnlyStart,
		End:      &midOnlyEnd,
	})
	require.NoError(t, err)
	pdsMu.Lock()
	require.Equal(t, []string{constants.PLACE_STREAM_VIDEO}, putCollections)
	pdsMu.Unlock()
	midRec, err := m.GetVideoByURI(ctx, midLiveClip.Uri)
	require.NoError(t, err)
	require.NotNil(t, midRec.Source.MediaDefs_SourceTracksClip)
	require.Greater(t, midRec.Source.MediaDefs_SourceTracksClip.Start, int64(0))

	// Non-mod viewer is forbidden from redacting.
	redactStart := t0.Add(2100 * time.Millisecond).Format(time.RFC3339Nano)
	redactEnd := t0.Add(3900 * time.Millisecond).Format(time.RFC3339Nano)
	_, err = s.handlePlaceStreamModerationRedactMedia(authCtx(viewerSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		Start:    &redactStart,
		End:      &redactEnd,
		Mode:     constants.RedactModeBoth,
	})
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)

	// Clip moderator redacts the middle segment ("both").
	liveRedactOut, err := s.handlePlaceStreamModerationRedactMedia(authCtx(modSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		Start:    &redactStart,
		End:      &redactEnd,
		Mode:     constants.RedactModeBoth,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), liveRedactOut.RedactedSegments)

	reqMidAfter := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(midLiveClip.Uri), nil)
	recMidAfter := httptest.NewRecorder()
	err = s.HandleGetVideoPlaylist(s.e.NewContext(reqMidAfter, recMidAfter))
	require.Equal(t, http.StatusNotFound, requireHTTPError(t, err).Code)

	listOut, err := m.GetVideoList(ctx, viewerDID, 25, "", "")
	require.NoError(t, err)
	for _, v := range listOut.Videos {
		require.NotEqual(t, midLiveClip.Uri, v.Uri, "wholly excised clip must drop out of video list")
	}

	reqSpanAfter := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(spanClipOut.Uri)+"&track=1", nil)
	recSpanAfter := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqSpanAfter, recSpanAfter)))
	if recSpanAfter.Code == http.StatusFound {
		reqSpanAfter = httptest.NewRequest(http.MethodGet, recSpanAfter.Header().Get("Location"), nil)
		recSpanAfter = httptest.NewRecorder()
		require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqSpanAfter, recSpanAfter)))
	}
	require.Equal(t, http.StatusOK, recSpanAfter.Code, "partially overlapping clip must still play remaining segments")
	require.Contains(t, recSpanAfter.Body.String(), "#EXT-X-DISCONTINUITY", "single excised live segment must emit HLS discontinuity marker")

	// Live getClip preview after an earlier jump-cut must emit X-Clip-Segments listing only surviving segments.
	postCutGetClipReq := httptest.NewRequest(http.MethodGet,
		"/xrpc/place.stream.live.getClip?streamer="+url.QueryEscape(streamerDID)+
			"&start="+url.QueryEscape(t0.Add(-1*time.Second).Format(time.RFC3339Nano))+
			"&end="+url.QueryEscape(t0.Add(6*time.Second).Format(time.RFC3339Nano))+"&redact=1",
		nil).WithContext(authCtx(modSess))
	postCutGetClipRec := httptest.NewRecorder()
	require.NoError(t, s.HandleGetClip(s.e.NewContext(postCutGetClipReq, postCutGetClipRec)))
	require.Equal(t, http.StatusOK, postCutGetClipRec.Code)
	require.Contains(t, postCutGetClipRec.Header().Get("Access-Control-Expose-Headers"), "X-Clip-Segments")
	segHeader := postCutGetClipRec.Header().Get("X-Clip-Segments")
	segEntries := strings.Split(segHeader, ",")
	require.Len(t, segEntries, 2, "X-Clip-Segments must list only the 2 surviving segments, got %q", segHeader)
	require.True(t, strings.HasPrefix(segEntries[0], strconv.FormatInt(t0.UnixMilli(), 10)+":"))
	require.True(t, strings.HasPrefix(segEntries[1], strconv.FormatInt(t0.Add(4*time.Second).UnixMilli(), 10)+":"))

	// 5. VOD redaction ("audio" and "both") ripples out to #sourceClip child clips while preserving post-cut clip timestamps.
	vodCID, vodMeta := buildStoredVODFromSegments(t, store, threeSegs)
	refTrack := vodMeta.Tracks["1"]
	require.Len(t, refTrack.Segments, 3)
	seg0MS := int64(refTrack.Segments[0].DurationTicks * 1000 / uint64(refTrack.Timescale))
	seg1MS := int64(refTrack.Segments[1].DurationTicks * 1000 / uint64(refTrack.Timescale))
	seg2MS := int64(refTrack.Segments[2].DurationTicks * 1000 / uint64(refTrack.Timescale))
	totalMS := seg0MS + seg1MS + seg2MS

	vodTrackURI := "at://" + streamerDID + "/place.stream.media.track/3lvodtr1"
	vodURI := "at://" + streamerDID + "/place.stream.video/3lvodroot1"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: vodCID, TrackId: "1", MediaType: "video"},
		},
	}, parse(vodTrackURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:      "Root VOD",
		DurationMs: totalMS,
		CreatedAt:  t0.Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        []comatproto.RepoStrongRef{{Uri: vodTrackURI, Cid: "bafytr1"}},
			},
		},
	}, parse(vodURI)))

	// Create two VOD clips before redaction: one wholly inside middle GOP 1, and one on final GOP 2 after the cut.
	vodMidClipURI := "at://" + viewerDID + "/place.stream.video/3lvodclipmid"
	vodLateClipURI := "at://" + viewerDID + "/place.stream.video/3lvodcliplate"
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:      "Middle VOD Clip",
		DurationMs: seg1MS - 100,
		CreatedAt:  t0.Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{
				LexiconTypeID: "place.stream.media.defs#sourceClip",
				Video:         vodURI,
				Start:         seg0MS + 50,
				End:           seg0MS + seg1MS - 50,
			},
		},
	}, parse(vodMidClipURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:      "Post-Cut VOD Clip",
		DurationMs: seg2MS - 100,
		CreatedAt:  t0.Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{
				LexiconTypeID: "place.stream.media.defs#sourceClip",
				Video:         vodURI,
				Start:         seg0MS + seg1MS + 50,
				End:           totalMS - 50,
			},
		},
	}, parse(vodLateClipURI)))

	// Another upload of the streamer's, which has nothing to do with it.
	otherCID, _ := buildStoredVODFromSegments(t, store, threeSegs[:2])
	otherTrackURI := "at://" + streamerDID + "/place.stream.media.track/3lothertr1"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: otherCID, TrackId: "1", MediaType: "video"},
		},
	}, parse(otherTrackURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:     "Another VOD",
		CreatedAt: t0.Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        []comatproto.RepoStrongRef{{Uri: otherTrackURI, Cid: "bafyothertr1"}},
			},
		},
	}, parse("at://"+streamerDID+"/place.stream.video/3lothervod1")))

	// And one that only another node has.
	remoteTrackURI := "at://" + streamerDID + "/place.stream.media.track/3lremotetr1"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyelsewhere", TrackId: "1", MediaType: "video"},
		},
	}, parse(remoteTrackURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:     "VOD on another node",
		CreatedAt: t0.Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        []comatproto.RepoStrongRef{{Uri: remoteTrackURI, Cid: "bafyremotetr1"}},
			},
		},
	}, parse("at://"+streamerDID+"/place.stream.video/3lremotevod1")))

	// Someone else's video of the same media, by the streamer's record or one of
	// their own naming the blob, doesn't let them redact it.
	thiefTrackURI := "at://" + viewerDID + "/place.stream.media.track/3lthieftr1"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: vodCID, TrackId: "1", MediaType: "video"},
		},
	}, parse(thiefTrackURI)))
	for rkey, track := range map[string]string{"3lthiefvod1": vodTrackURI, "3lthiefvod2": thiefTrackURI} {
		uri := "at://" + viewerDID + "/place.stream.video/" + rkey
		require.NoError(t, m.UpsertVideo(ctx, placestream.Video{Title: "Mine now", CreatedAt: t0.Format(time.RFC3339), Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{{Uri: track, Cid: "bafytr1"}}},
		}}, parse(uri)))
		from, to := int64(0), int64(1000)
		_, err := s.handlePlaceStreamModerationRedactMedia(authCtx(viewerSess), &placestream.ModerationRedactMedia_Input{
			Streamer: viewerDID, VideoUri: &uri, StartMs: &from, EndMs: &to, Mode: constants.RedactModeBoth,
		})
		require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)
		untouched, err := store.Open(ctx, vod.BlobsPrefix+vodCID+".mp4")
		require.NoError(t, err)
		require.NoError(t, untouched.Close())
	}

	// 5a. Audio redaction on GOP 0 rewrites blob, purges unredacted blob, and ripples out to VOD + clips.
	audioStartMS, audioEndMS := int64(0), seg0MS-50
	audioRedactOut, err := s.handlePlaceStreamModerationRedactMedia(authCtx(modSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		VideoUri: &vodURI,
		StartMs:  &audioStartMS,
		EndMs:    &audioEndMS,
		Mode:     constants.RedactModeAudio,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), audioRedactOut.RedactedSegments)
	_, err = store.Open(ctx, vod.BlobsPrefix+vodCID+".mp4")
	require.ErrorIs(t, err, blob.ErrNotFound, "original unredacted VOD blob must be deleted from storage")
	other, err := store.Open(ctx, vod.BlobsPrefix+otherCID+".mp4")
	require.NoError(t, err, "a range of one video must not be cut out of another")
	require.NoError(t, other.Close())
	reqOldBlob := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?did="+url.QueryEscape(streamerDID)+"&cid="+url.QueryEscape(vodCID)+".m4s", nil)
	recOldBlob := httptest.NewRecorder()
	require.Equal(t, http.StatusNotFound, requireHTTPError(t, s.HandleGetVideoBlob(s.e.NewContext(reqOldBlob, recOldBlob))).Code)

	// 5b. "both" redaction excising middle GOP 1: middle clip 404s, post-cut clip still plays GOP 2 without shifting!
	midStartMS, midEndMS := seg0MS+50, seg0MS+seg1MS-50
	bothRedactOut, err := s.handlePlaceStreamModerationRedactMedia(authCtx(streamerSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		VideoUri: &vodURI,
		StartMs:  &midStartMS,
		EndMs:    &midEndMS,
		Mode:     constants.RedactModeBoth,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), bothRedactOut.RedactedSegments)

	// Middle clip wholly inside excised GOP 1 now returns 404 ClipRedacted.
	reqVodMid := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(vodMidClipURI), nil)
	recVodMid := httptest.NewRecorder()
	err = s.HandleGetVideoPlaylist(s.e.NewContext(reqVodMid, recVodMid))
	require.Equal(t, http.StatusNotFound, requireHTTPError(t, err).Code)

	// Post-cut clip on GOP 2 still plays exactly 1 GOP without shifting timestamps!
	reqVodLate := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(vodLateClipURI)+"&track=1", nil)
	recVodLate := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqVodLate, recVodLate)))
	if recVodLate.Code == http.StatusFound {
		reqVodLate = httptest.NewRequest(http.MethodGet, recVodLate.Header().Get("Location"), nil)
		recVodLate = httptest.NewRecorder()
		require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqVodLate, recVodLate)))
	}
	require.Equal(t, http.StatusOK, recVodLate.Code)
	require.Equal(t, 1, strings.Count(recVodLate.Body.String(), "#EXTINF:"), "post-cut clip must still resolve its exact post-cut GOP")

	// Root VOD media playlist contains 2 surviving GOPs separated by #EXT-X-DISCONTINUITY.
	reqVodRoot := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(vodURI)+"&track=1", nil)
	recVodRoot := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqVodRoot, recVodRoot)))
	if recVodRoot.Code == http.StatusFound {
		reqVodRoot = httptest.NewRequest(http.MethodGet, recVodRoot.Header().Get("Location"), nil)
		recVodRoot = httptest.NewRecorder()
		require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqVodRoot, recVodRoot)))
	}
	require.Equal(t, http.StatusOK, recVodRoot.Code)
	require.Equal(t, 2, strings.Count(recVodRoot.Body.String(), "#EXTINF:"))
	require.Contains(t, recVodRoot.Body.String(), "#EXT-X-DISCONTINUITY")

	// Wholly excised VOD #sourceClip is hidden from GetVideoList while post-cut #sourceClip remains listed.
	viewerListAfter, err := m.GetVideoList(ctx, viewerDID, 25, "", "")
	require.NoError(t, err)
	foundLateClip := false
	for _, v := range viewerListAfter.Videos {
		require.NotEqual(t, vodMidClipURI, v.Uri, "wholly excised VOD #sourceClip must be omitted from GetVideoList")
		if v.Uri == vodLateClipURI {
			foundLateClip = true
		}
	}
	require.True(t, foundLateClip, "surviving post-cut VOD #sourceClip must remain in GetVideoList")

	// Direct getVideoClip download on the jump-cut root VOD maps playback presentation times
	// (selecting the 2nd surviving GOP at presentation [seg0MS+100, seg0MS+seg2MS-100]) to original GOP 2 instead of 404ing on excised GOP 1.
	dlStart := strconv.FormatInt(seg0MS+100, 10)
	dlEnd := strconv.FormatInt(seg0MS+seg2MS-100, 10)
	reqVodDl := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoClip?uri="+url.QueryEscape(vodURI)+"&start="+dlStart+"&end="+dlEnd, nil)
	reqVodDl = reqVodDl.WithContext(authCtx(viewerSess))
	recVodDl := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoClip(s.e.NewContext(reqVodDl, recVodDl)))
	require.Equal(t, http.StatusOK, recVodDl.Code)
	require.Greater(t, recVodDl.Body.Len(), 100)

	// 6. Bilateral cross-copy propagation between a finalized livestream VOD and live-rec/ recordings.
	tSync := t0.Add(30 * time.Minute)
	syncStarts := []time.Time{tSync, tSync.Add(2 * time.Second), tSync.Add(4 * time.Second)}
	lsSyncURI := "at://" + streamerDID + "/place.stream.livestream/3llssync"
	indexLivestream(lsSyncURI, "Synced Stream", tSync)

	syncRecBody := bytes.Join(threeSegs, nil)
	syncRecKey := "live-rec/" + streamerDID + "/session-sync.m4s"
	sw, err := store.NewWriter(ctx, syncRecKey, "video/iso.segment")
	require.NoError(t, err)
	_, err = sw.Write(syncRecBody)
	require.NoError(t, err)
	require.NoError(t, sw.Complete())
	syncRecID, err := state.RecordStart(ctx, streamerDID, "local", syncRecKey, lsSyncURI, syncStarts[0])
	require.NoError(t, err)
	var syncRecSegs []s3.RecordedSegment
	for i, seg := range threeSegs {
		syncRecSegs = append(syncRecSegs, s3.RecordedSegment{StartMs: syncStarts[i].UnixMilli(), Size: int64(len(seg))})
	}
	require.NoError(t, state.RecordComplete(ctx, syncRecID, 1, int64(len(syncRecBody)), syncRecSegs))

	syncVodCID, syncVodMeta := buildStoredVODFromSegments(t, store, threeSegs)
	for tid, tr := range syncVodMeta.Tracks {
		for i := range tr.Segments {
			tr.Segments[i].WallStartMs = syncStarts[i].UnixMilli()
		}
		syncVodMeta.Tracks[tid] = tr
	}
	syncMetaJSON, err := json.Marshal(syncVodMeta)
	require.NoError(t, err)
	smw, err := store.NewWriter(ctx, vod.BlobsPrefix+syncVodCID+".json", "application/json")
	require.NoError(t, err)
	_, err = smw.Write(syncMetaJSON)
	require.NoError(t, err)
	require.NoError(t, smw.Complete())

	syncTrackURI := "at://" + streamerDID + "/place.stream.media.track/3lsynctr1"
	syncVodURI := "at://" + streamerDID + "/place.stream.video/3lsyncvod1"
	require.NoError(t, m.UpsertMediaTrack(ctx, placestream.MediaTrack{
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: syncVodCID, TrackId: "1", MediaType: "video"},
		},
	}, parse(syncTrackURI)))
	require.NoError(t, m.UpsertVideo(ctx, placestream.Video{
		Title:      "Synced Replay VOD",
		DurationMs: totalMS,
		CreatedAt:  tSync.Format(time.RFC3339),
		Connections: []placestream.Video_Connections_Elem{
			{Video_Connection: &placestream.Video_Connection{
				LexiconTypeID: "place.stream.video#connection",
				Ref:           &comatproto.RepoStrongRef{Uri: lsSyncURI, Cid: "bafyreils"},
			}},
		},
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				LexiconTypeID: "place.stream.media.defs#sourceTracks",
				Tracks:        []comatproto.RepoStrongRef{{Uri: syncTrackURI, Cid: "bafysynctr1"}},
			},
		},
	}, parse(syncVodURI)))

	// 6a. Redacting GOP 0 via VOD videoUri also excises GOP 0 from live-rec/.
	syncSeg0Start, syncSeg0End := int64(0), seg0MS-100
	_, err = s.handlePlaceStreamModerationRedactMedia(authCtx(streamerSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		VideoUri: &syncVodURI,
		StartMs:  &syncSeg0Start,
		EndMs:    &syncSeg0End,
		Mode:     constants.RedactModeBoth,
	})
	require.NoError(t, err)
	_, err = vod.FindClip(ctx, state, store, mm, streamerDID, tSync, tSync.Add(1500*time.Millisecond), false)
	require.ErrorIs(t, err, vod.ErrClipNotFound, "VOD redaction must propagate to connected live-rec/ segments")

	// 6b. Redacting GOP 1 via live wall-clock [start, end] also excises GOP 1 from the finalized VOD.
	syncLiveStart := tSync.Add(2100 * time.Millisecond).Format(time.RFC3339Nano)
	syncLiveEnd := tSync.Add(3900 * time.Millisecond).Format(time.RFC3339Nano)
	_, err = s.handlePlaceStreamModerationRedactMedia(authCtx(streamerSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		Start:    &syncLiveStart,
		End:      &syncLiveEnd,
		Mode:     constants.RedactModeBoth,
	})
	require.NoError(t, err)

	reqSyncVod := httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri="+url.QueryEscape(syncVodURI)+"&track=1", nil)
	recSyncVod := httptest.NewRecorder()
	require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqSyncVod, recSyncVod)))
	if recSyncVod.Code == http.StatusFound {
		reqSyncVod = httptest.NewRequest(http.MethodGet, recSyncVod.Header().Get("Location"), nil)
		recSyncVod = httptest.NewRecorder()
		require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(reqSyncVod, recSyncVod)))
	}
	require.Equal(t, http.StatusOK, recSyncVod.Code)
	require.Equal(t, 1, strings.Count(recSyncVod.Body.String(), "#EXTINF:"), "live wall-clock redaction must propagate to connected finalized VOD")

	// 7. Live redaction also propagates to an already-finalized but unpublished livestream VOD draft Upload,
	// so publishing the draft afterwards cannot resurrect removed segments.
	tDraft := t0.Add(45 * time.Minute)
	draftStarts := []time.Time{tDraft, tDraft.Add(2 * time.Second), tDraft.Add(4 * time.Second)}
	draftVodCID, draftVodMeta := buildStoredVODFromSegments(t, store, threeSegs)
	for tid, tr := range draftVodMeta.Tracks {
		for i := range tr.Segments {
			tr.Segments[i].WallStartMs = draftStarts[i].UnixMilli()
		}
		draftVodMeta.Tracks[tid] = tr
	}
	draftMetaJSON, err := json.Marshal(draftVodMeta)
	require.NoError(t, err)
	dmw, err := store.NewWriter(ctx, vod.BlobsPrefix+draftVodCID+".json", "application/json")
	require.NoError(t, err)
	_, err = dmw.Write(draftMetaJSON)
	require.NoError(t, err)
	require.NoError(t, dmw.Complete())

	draftUploadID := "draft-live-upload-1"
	siblingUploadID := "draft-live-upload-2"
	for _, id := range []string{draftUploadID, siblingUploadID} {
		require.NoError(t, state.CreateUpload(ctx, &statedb.Upload{ID: id, RepoDID: streamerDID}))
		require.NoError(t, state.SetUploadProcessed(ctx, id, totalMS, draftVodCID, signingKeyDID, "{}", draftVodMeta.BlobSize))
	}

	draftCutStart := draftStarts[1].Add(100 * time.Millisecond).Format(time.RFC3339Nano)
	draftCutEnd := draftStarts[1].Add(1800 * time.Millisecond).Format(time.RFC3339Nano)
	draftRedactOut, err := s.handlePlaceStreamModerationRedactMedia(authCtx(streamerSess), &placestream.ModerationRedactMedia_Input{
		Streamer: streamerDID,
		Start:    &draftCutStart,
		End:      &draftCutEnd,
		Mode:     constants.RedactModeBoth,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), draftRedactOut.RedactedSegments)

	updatedUpload, err := state.GetUpload(ctx, draftUploadID)
	require.NoError(t, err)
	require.NotEqual(t, draftVodCID, updatedUpload.ContentCID, "unpublished finalized draft upload must point to redacted CID")
	_, err = store.Open(ctx, vod.BlobsPrefix+draftVodCID+".mp4")
	require.ErrorIs(t, err, blob.ErrNotFound)
	// A second draft sharing the same recording must be repointed too, not left on the deleted blob.
	siblingUpload, err := state.GetUpload(ctx, siblingUploadID)
	require.NoError(t, err)
	require.Equal(t, updatedUpload.ContentCID, siblingUpload.ContentCID)
}

func clipModDIDSession(s *oatproxy.OAuthSession) *oatproxy.OAuthSession { return s }
