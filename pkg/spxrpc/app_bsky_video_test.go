package spxrpc

import (
	"context"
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
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

const bskyTestPDSAud = "did:web:pds.example%3A2583"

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

func bskyTrack(t *testing.T, m model.Model, uri string, repoBlob *glex.Blob) {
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
	trackURI := "at://" + testOwner + "/place.stream.media.track/1"
	bskyTrack(t, m, trackURI, repoBlob)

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
	repoBlob := bskyRepoBlob(t, "mp4 bytes")
	trackURI := "at://" + testOwner + "/place.stream.media.track/1"
	bskyTrack(t, m, trackURI, repoBlob)

	watch := func(did, file string) error {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		c.SetParamNames("did", "cid", "file")
		c.SetParamValues(did, repoBlob.Ref.String(), file)
		return s.HandleBskyWatch(c)
	}

	// Another account can't claim the same blob.
	require.Equal(t, http.StatusNotFound, requireHTTPError(t, watch(testOtherUser, "playlist.m3u8")).Code)
	// The playlist plays the track record, so the track's labels gate it. The
	// DID arrives URL-encoded, as an AppView builds the URL.
	putLabel(t, m, trackURI, atproto.LabelWarn)
	require.Equal(t, http.StatusForbidden, requireHTTPError(t, watch(url.PathEscape(testOwner), "playlist.m3u8")).Code)
}
