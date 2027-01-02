package spxrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/labstack/echo/v4"
	"github.com/multiformats/go-multihash"
	glex "github.com/streamplace/glex/runtime"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
)

const (
	bskyTestPDSAud   = "did:web:pds.example%3A2583"
	testAudioBlobCID = "bafkraudioblob"
)

func newBskyTestServer(t *testing.T) (*Server, model.Model, *statedb.StatefulDB, identity.Directory) {
	t.Helper()
	m := newTestModel(t)
	state, err := statedb.MakeDB(context.Background(), &config.CLI{DataDir: t.TempDir(), DBURL: ":memory:"}, nil, m)
	require.NoError(t, err)
	dir := identity.NewMockDirectory()
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return &Server{
		cli:               &config.CLI{BroadcasterHost: pdsAuthTestHost, ServerHost: pdsAuthTestHost},
		model:             m,
		statefulDB:        state,
		playbackStore:     store,
		identityDirectory: func() identity.Directory { return dir },
		identityRefreshes: newIdentityRefreshCache(),
	}, m, state, dir
}

func bskyRepoBlob(t *testing.T, data string) *glex.Blob {
	t.Helper()
	h, err := multihash.Sum([]byte(data), multihash.SHA2_256, -1)
	require.NoError(t, err)
	return &glex.Blob{Ref: glex.Link(cid.NewCidV1(cid.Raw, h)), MimeType: "video/mp4", Size: int64(len(data))}
}

func bskyMuxlTrack(t *testing.T, m model.Model, uri, blobCID, mediaType string, repoBlob *glex.Blob) {
	t.Helper()
	aturi, err := syntax.ParseATURI(uri)
	require.NoError(t, err)
	rec := ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content: ingdasl.MuxlTrack_Content{
			MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: blobCID, Size: 100},
		},
		DerivedFrom: []ingdasl.MuxlTrack_DerivedFrom_Elem{{
			MuxlTrack_BlobSource: &ingdasl.MuxlTrack_BlobSource{Blob: *repoBlob},
		}},
		CreatedAt: "2026-12-22T03:22:00.000Z",
	}
	switch mediaType {
	case "video":
		rec.Media.MuxlTrack_Video = &ingdasl.MuxlTrack_Video{Codec: "avc1.640028", CodedWidth: 1280, CodedHeight: 720}
	case "audio":
		rec.Media.MuxlTrack_Audio = &ingdasl.MuxlTrack_Audio{Codec: "mp4a.40.2", SampleRate: 48000, NumberOfChannels: 2}
	}
	var buf bytes.Buffer
	require.NoError(t, rec.MarshalCBOR(&buf))
	require.NoError(t, m.UpsertMuxlTrack(context.Background(), rec, aturi, "bafyreitest"+mediaType, buf.Bytes()))
}

func bskyLegacyTrack(t *testing.T, m model.Model, uri string, repoBlob *glex.Blob) {
	t.Helper()
	aturi, err := syntax.ParseATURI(uri)
	require.NoError(t, err)
	require.NoError(t, m.UpsertMediaTrack(context.Background(), placestream.MediaTrack{
		LexiconTypeID: "place.stream.media.track",
		Track: placestream.MediaTrack_Track{MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{
			LexiconTypeID: "place.stream.media.defs#muxlTrack",
			Blob:          testContentCID,
			TrackId:       "1",
			MediaType:     "video",
		}},
		RepoBlob: repoBlob,
	}, aturi))
}

func TestBskyUploadVideoAuth(t *testing.T) {
	s, _, _, dir := newBskyTestServer(t)
	priv := newPDSAuthTestKey(t)
	ident := pdsAuthTestIdentity(t, priv)
	ident.Services = map[string]identity.ServiceEndpoint{
		"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: "https://pds.example:2583"},
	}
	dir.(*identity.MockDirectory).Insert(ident)

	upload := func(did, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/xrpc/app.bsky.video.uploadVideo?did="+did+"&name=a.mp4", nil)
		req.Header.Set("Content-Type", "video/mp4")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		require.NoError(t, s.HandleBskyUploadVideo(echo.New().NewContext(req, rec)))
		return rec
	}
	flat := func(msg string) string {
		return fmt.Sprintf(`{"jobId":"","did":"","state":"","error":%q}`, msg)
	}
	user := pdsAuthTestUser.String()

	rec := upload(user, "")
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.JSONEq(t, flat("missing token"), rec.Body.String())

	// Addressed to this node rather than to the user's PDS.
	rec = upload(user, signPDSAuthTestToken(t, priv, "did:web:"+pdsAuthTestHost, bskyUploadBlobLXM, time.Minute))
	require.JSONEq(t, flat("invalid token"), rec.Body.String())

	rec = upload(user, signPDSAuthTestToken(t, priv, bskyTestPDSAud, "app.bsky.video.uploadVideo", time.Minute))
	require.JSONEq(t, flat("invalid token"), rec.Body.String())

	// A valid token only uploads as its own issuer.
	other := identity.Identity{DID: "did:plc:someoneelse", Services: ident.Services, Keys: ident.Keys}
	dir.(*identity.MockDirectory).Insert(other)
	rec = upload(other.DID.String(), signPDSAuthTestToken(t, priv, bskyTestPDSAud, bskyUploadBlobLXM, time.Minute))
	require.JSONEq(t, flat("invalid token"), rec.Body.String())

	// Accepted, but this node holds no session to publish with.
	rec = upload(user, signPDSAuthTestToken(t, priv, bskyTestPDSAud, bskyUploadBlobLXM, time.Minute))
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.JSONEq(t, flat(bskyUploadNotAllowed), rec.Body.String())
}

func TestBskyGetJobStatus(t *testing.T) {
	s, m, state, _ := newBskyTestServer(t)
	ctx := context.Background()
	repoBlob := bskyRepoBlob(t, "mp4 bytes")
	trackURI := "at://" + testOwner + "/" + constants.MUXL_TRACK + "/1"
	bskyMuxlTrack(t, m, trackURI, testContentCID, "video", repoBlob)

	status := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.video.getJobStatus?jobId="+id, nil)
		rec := httptest.NewRecorder()
		require.NoError(t, s.HandleBskyGetJobStatus(echo.New().NewContext(req, rec)))
		return rec
	}
	invalid := `{"jobId":"","did":"","state":"","error":"invalid jobId"}`

	rec := status("missing")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, invalid, rec.Body.String())

	// Ordinary Streamplace uploads aren't jobs.
	require.NoError(t, state.CreateUpload(ctx, &statedb.Upload{ID: "vod", RepoDID: testOwner}))
	require.JSONEq(t, invalid, status("vod").Body.String())

	require.NoError(t, state.CreateUpload(ctx, &statedb.Upload{ID: "job", RepoDID: testOwner, BskyVideo: true}))
	job := func(body string) string {
		return fmt.Sprintf(`{"jobStatus":{"jobId":"job","did":%q,%s}}`, testOwner, body)
	}
	require.JSONEq(t, job(`"state":"JOB_STATE_CREATED"`), status("job").Body.String())

	require.NoError(t, state.SetUploadProcessing(ctx, "job"))
	require.NoError(t, state.SetUploadProgress(ctx, "job", 40))
	require.JSONEq(t, job(`"state":"JOB_STATE_ENCODING","progress":40`), status("job").Body.String())

	// Processed but not yet in the repo is still in progress.
	require.NoError(t, state.SetUploadProcessed(ctx, "job", 1000, testContentCID, "did:key:z", "{}", 9))
	require.JSONEq(t, job(`"state":"JOB_STATE_ENCODING","progress":100`), status("job").Body.String())

	require.NoError(t, state.SetUploadTrackURIs(ctx, "job", fmt.Sprintf(`[{"uri":%q,"cid":"x"}]`, trackURI)))
	require.JSONEq(t, job(fmt.Sprintf(`"state":"JOB_STATE_COMPLETED","blob":{"$type":"blob","ref":{"$link":%q},"mimeType":"video/mp4","size":9}`, repoBlob.Ref.String())), status("job").Body.String())

	require.NoError(t, state.SetUploadFailed(ctx, "job", "unsupported codec"))
	require.JSONEq(t, job(`"state":"JOB_STATE_FAILED","error":"unsupported codec"`), status("job").Body.String())
}

func TestBskyWatchResolvesRepoBlob(t *testing.T) {
	s, m, _, _ := newBskyTestServer(t)
	ctx := context.Background()
	repoBlob := bskyRepoBlob(t, "mp4 bytes")
	audioURI := "at://" + testOwner + "/" + constants.MUXL_TRACK + "/1"
	videoURI := "at://" + testOwner + "/" + constants.MUXL_TRACK + "/2"
	// Audio sorts first by URI; video must still be selected as primary and both blobs resolved.
	bskyMuxlTrack(t, m, audioURI, testAudioBlobCID, "audio", repoBlob)
	bskyMuxlTrack(t, m, videoURI, testContentCID, "video", repoBlob)

	resolved, err := s.resolveVideoBlobs(ctx, videoURI)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{testAudioBlobCID, testContentCID}, resolved.blobs)

	watch := func(did, cidStr, file string) error {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		c.SetParamNames("did", "cid", "file")
		c.SetParamValues(did, cidStr, file)
		return s.HandleBskyWatch(c)
	}

	// Another account can't claim the same blob.
	require.Equal(t, http.StatusNotFound, requireHTTPError(t, watch(testOtherUser, repoBlob.Ref.String(), "playlist.m3u8")).Code)
	// A label on any sibling track gates the video. The DID arrives URL-encoded,
	// as an AppView builds the URL.
	putLabel(t, m, audioURI, atproto.LabelWarn)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, watch(url.PathEscape(testOwner), repoBlob.Ref.String(), "playlist.m3u8")).Code)

	// Legacy place.stream.media.track records with repoBlob still resolve and gate.
	legacyBlob := bskyRepoBlob(t, "legacy mp4 bytes")
	legacyURI := "at://" + testOwner + "/place.stream.media.track/1"
	bskyLegacyTrack(t, m, legacyURI, legacyBlob)
	putLabel(t, m, legacyURI, atproto.LabelWarn)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, watch(url.PathEscape(testOwner), legacyBlob.Ref.String(), "playlist.m3u8")).Code)
}

func TestBareTrackEnforcesSourceClippingPolicy(t *testing.T) {
	s, m, _, _ := newBskyTestServer(t)
	ctx := context.Background()

	// Write a metafile for testOwner's blob with clipping disabled.
	meta := vod.Metafile{
		BlobCID:        testContentCID,
		BlobSize:       100,
		SourceDID:      testOwner,
		ClippingPolicy: constants.ClippingPolicyOff,
		Tracks: map[string]vod.MetafileTrack{
			"1": {
				Type:      "video",
				Codec:     "avc1.640028",
				Timescale: 90000,
				InitCID:   "bafkrinit",
				BlobCID:   testContentCID,
				BlobSize:  100,
				Segments:  []vod.MetafileSegment{{Offset: 0, Size: 100, DurationTicks: 90000}},
			},
		},
	}
	metaBytes, err := json.Marshal(meta)
	require.NoError(t, err)
	w, err := s.playbackStore.NewWriter(ctx, vod.BlobsPrefix+testContentCID+".json", "application/json")
	require.NoError(t, err)
	_, err = w.Write(metaBytes)
	require.NoError(t, err)
	require.NoError(t, w.Complete())

	// A foreign account publishing a bare track referencing testOwner's blob
	// must be refused by the source streamer's clipping policy.
	foreignBlob := bskyRepoBlob(t, "foreign mp4")
	foreignURI := "at://" + testOtherUser + "/" + constants.MUXL_TRACK + "/1"
	bskyMuxlTrack(t, m, foreignURI, testContentCID, "video", foreignBlob)

	_, _, err = s.resolvePlayable(ctx, foreignURI, testOtherUser)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, err).Code)

	// The owner's own bare track for the same blob is allowed.
	ownerBlob := bskyRepoBlob(t, "owner mp4")
	ownerURI := "at://" + testOwner + "/" + constants.MUXL_TRACK + "/1"
	bskyMuxlTrack(t, m, ownerURI, testContentCID, "video", ownerBlob)

	_, _, err = s.resolvePlayable(ctx, ownerURI, testOwner)
	require.NoError(t, err)
}
