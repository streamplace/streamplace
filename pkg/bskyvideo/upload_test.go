package bskyvideo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/ipfs/go-cid"
	mh "github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/statedb"
)

func TestReopenedJobChargesOnlyCurrentDay(t *testing.T) {
	ctx := t.Context()
	db, err := statedb.MakeDB(ctx, &config.CLI{DataDir: t.TempDir(), DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	s := &Service{db: db, cfg: Config{DailyVideos: 2, DailyBytes: 20}}
	digest := "repeat"
	j := statedb.BskyVideoJob{ID: "existing", DID: accountDID, Digest: &digest, State: completed, InputBytes: 10, ChargedAt: time.Now().Add(-24 * time.Hour), Attempts: 2}
	require.NoError(t, db.DB.Create(&j).Error)
	for range 2 {
		job, work, code, _ := s.admit(ctx, accountDID, digest, 10)
		require.Equal(t, 200, code)
		require.True(t, work)
		require.Equal(t, j.ID, job.ID)
		require.NoError(t, db.DB.Model(&j).Update("state", completed).Error)
	}
	_, work, code, msg := s.admit(ctx, accountDID, digest, 10)
	require.False(t, work)
	require.Equal(t, 429, code)
	require.Equal(t, videoLimit, msg)
}

func TestUploadAdmissionAndPolling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	db, err := statedb.MakeDB(ctx, &config.CLI{DataDir: t.TempDir(), DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	s := &Service{ctx: ctx, db: db, dir: testIdentity(t, key), cfg: Config{DID: originDID, Queue: 2, Workers: 1, DailyBytes: 5, DailyVideos: 1, MaxBytes: 6}}
	require.NoError(t, s.initUploads(ctx))
	// Occupy the sole processing slot to exercise queued jobs without media dependencies.
	s.uploads.workers <- struct{}{}
	t.Cleanup(func() {
		cancel()
		require.Eventually(t, func() bool { return len(s.uploads.slots) == 0 }, 2*time.Second, 5*time.Millisecond)
		sql, err := db.DB.DB()
		require.NoError(t, err)
		require.NoError(t, sql.Close())
	})
	call := func(handler http.HandlerFunc, path, token, data string) (int, string) {
		req := httptest.NewRequest("POST", path, strings.NewReader(data))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "video/mp4")
		w := httptest.NewRecorder()
		handler(w, req)
		return w.Code, w.Body.String()
	}
	golden := func(code int, body string, wantCode int, wantBody string) {
		t.Helper()
		require.Equal(t, wantCode, code)
		require.JSONEq(t, wantBody, body)
	}
	path := "/?did=" + accountDID
	future := time.Now().Add(time.Hour)
	tok := testJWT(t, key, pdsDID, blobMethod, future)
	lt := testJWT(t, key, originDID, limitsMethod, future)
	code, b := call(s.upload, path, "", "abc")
	golden(code, b, 401, `{"did":"","state":"","jobId":"","error":"missing token"}`)
	code, b = call(s.status, "/?jobId=nope", "", "")
	golden(code, b, 400, `{"did":"","state":"","jobId":"","error":"invalid jobId"}`)
	code, b = call(s.limits, "/", "", "")
	golden(code, b, 401, `{"error":"missing token"}`)
	s.cfg.PDSHosts = []string{"other.example"}
	code, b = call(s.limits, "/", lt, "")
	golden(code, b, 200, `{"canUpload":false,"remainingDailyVideos":0,"remainingDailyBytes":0,"message":"Uploads are not enabled for this account"}`)
	code, b = call(s.upload, path, tok, "abc")
	golden(code, b, 403, `{"did":"","state":"","jobId":"","error":"Uploads are not enabled for this account"}`)
	s.cfg.PDSHosts = []string{"PDS.EXAMPLE"}
	code, b = call(s.limits, "/", lt, "")
	golden(code, b, 200, `{"canUpload":true,"remainingDailyVideos":1,"remainingDailyBytes":5}`)
	code, b = call(s.upload, path, tok, "")
	golden(code, b, 400, `{"did":"","state":"","jobId":"","error":"empty video"}`)
	req := httptest.NewRequest("POST", path, strings.NewReader("1234567"))
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "video/mp4")
	w := httptest.NewRecorder()
	s.upload(w, req)
	golden(w.Code, w.Body.String(), 429, `{"did":"","state":"","jobId":"","error":"User has exceeded daily upload bytes limit"}`)
	req.Header.Set("Content-Type", "text/plain")
	w = httptest.NewRecorder()
	s.upload(w, req)
	golden(w.Code, w.Body.String(), 415, `{"did":"","state":"","jobId":"","error":"unsupported video type"}`)
	code, b = call(s.upload, path, tok, "1234567")
	golden(code, b, 413, `{"did":"","state":"","jobId":"","error":"video is too large"}`)
	code, b = call(s.upload, path, tok, "123456")
	golden(code, b, 429, `{"did":"","state":"","jobId":"","error":"User has exceeded daily upload bytes limit"}`)
	for range cap(s.uploads.slots) {
		s.uploads.slots <- struct{}{}
	}
	code, b = call(s.upload, path, tok, "abc")
	golden(code, b, 503, `{"did":"","state":"","jobId":"","error":"video upload queue is full"}`)
	for range cap(s.uploads.slots) {
		<-s.uploads.slots
	}
	code, b = call(s.upload, path, tok, "abc")
	var job jobStatus
	require.NoError(t, json.Unmarshal([]byte(b), &job))
	require.NotEmpty(t, job.ID)
	queuedJSON := fmt.Sprintf(`{"did":%q,"state":"JOB_STATE_QUEUED","progress":0,"jobId":%q}`, accountDID, job.ID)
	golden(code, b, 200, queuedJSON)
	code, b = call(s.upload, path, tok, "abc")
	golden(code, b, 429, `{"did":"","state":"","jobId":"","error":"User has exceeded daily upload videos limit"}`)
	code, b = call(s.status, "/?jobId="+job.ID, "", "")
	golden(code, b, 200, `{"jobStatus":`+queuedJSON+`}`)
	code, b = call(s.upload, path, tok, "def")
	golden(code, b, 429, `{"did":"","state":"","jobId":"","error":"User has exceeded daily upload videos limit"}`)
	code, b = call(s.limits, "/", lt, "")
	golden(code, b, 200, `{"canUpload":false,"remainingDailyVideos":0,"remainingDailyBytes":2,"message":"User has exceeded daily upload videos limit"}`)
	s.cfg.DailyVideos, s.cfg.DailyBytes = 3, 20
	code, b = call(s.upload, path, tok, "abc")
	golden(code, b, 429, `{"did":"","state":"","jobId":"","error":"too many unfinished uploads for account"}`)
}

func TestInterruptedVideoFailsAtBoot(t *testing.T) {
	ctx := context.Background()
	db, err := statedb.MakeDB(ctx, &config.CLI{DataDir: t.TempDir(), DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	sql, err := db.DB.DB()
	require.NoError(t, err)
	defer sql.Close()
	digest := "digest"
	j := statedb.BskyVideoJob{ID: "interrupted", DID: accountDID, Digest: &digest, State: processing, Progress: 45}
	require.NoError(t, db.DB.Create(&j).Error)
	blob := `{"$type":"blob","ref":{"$link":"bafkreiaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"mimeType":"video/mp4","size":15}`
	require.NoError(t, db.DB.Create(&statedb.BskyVideoJob{ID: "done", DID: accountDID, State: completed, Progress: 100, Blob: blob}).Error)
	s := Service{db: db, cfg: Config{Workers: 1}}
	require.NoError(t, s.initUploads(ctx))
	w := httptest.NewRecorder()
	s.status(w, httptest.NewRequest("GET", "/?jobId=interrupted", nil))
	require.JSONEq(t, fmt.Sprintf(`{"jobStatus":{"did":%q,"jobId":"interrupted","state":"JOB_STATE_FAILED","progress":45,"error":"Video service restarted; upload interrupted"}}`, accountDID), w.Body.String())
	w = httptest.NewRecorder()
	s.status(w, httptest.NewRequest("GET", "/?jobId=done", nil))
	require.JSONEq(t, fmt.Sprintf(`{"jobStatus":{"did":%q,"jobId":"done","state":"JOB_STATE_COMPLETED","progress":100,"blob":%s}}`, accountDID, blob), w.Body.String())
}

func TestPDSBlobBinding(t *testing.T) {
	const content = "canonical bytes"
	raw, err := (cid.Prefix{Version: 1, Codec: cid.Raw, MhType: mh.SHA2_256, MhLength: -1}).Sum([]byte(content))
	require.NoError(t, err)
	key, n, err := canonicalCID(strings.NewReader(content))
	require.NoError(t, err)
	require.Equal(t, raw.String(), key)
	for _, valid := range []bool{true, false} {
		link := key
		if !valid {
			link = "different CID"
		}
		blob := fmt.Sprintf(`{"$type":"blob","ref":{"$link":%q},"size":%d,"mimeType":"video/mp4"}`, link, n)
		pds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/xrpc/com.atproto.repo.uploadBlob" || r.Header.Get("Authorization") != "Bearer delegated" || r.Header.Get("Content-Type") != "video/mp4" {
				http.Error(w, "bad request", 400)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != content {
				http.Error(w, "wrong blob", 400)
				return
			}
			fmt.Fprintf(w, `{"blob":%s}`, blob)
		}))
		defer pds.Close()
		s := Service{client: pds.Client()}
		got, err := s.postBlob(context.Background(), uploadAuth{endpoint: pds.URL, token: "delegated"}, key, n, strings.NewReader(content))
		if valid {
			require.NoError(t, err)
			require.JSONEq(t, blob, got)
		} else {
			require.Error(t, err)
		}
	}
}
