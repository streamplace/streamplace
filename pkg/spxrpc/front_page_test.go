package spxrpc

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
)

func newFrontPageServer(t *testing.T) *Server {
	t.Helper()
	return &Server{
		cli:            &config.CLI{FrontPageMinAge: 24 * time.Hour, Labelers: []string{"did:plc:another", testLabeler}},
		model:          newTestModel(t),
		bus:            bus.NewBus(),
		accountSlots:   semaphore.NewWeighted(maxAccountLookups),
		accountDates:   cache.New(time.Hour, 0),
		ScoreCache:     cache.New(time.Minute, 0),
		LiveUsersCache: cache.New(time.Minute, 0),
	}
}

func TestFrontPageAccountAge(t *testing.T) {
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	var calls atomic.Int32
	plc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/"+testOwner+"/log/audit" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `[{"did":%q,"createdAt":%q},{"did":%q,"createdAt":%q}]`, testOwner, cutoff.Format(time.RFC3339Nano), testOwner, time.Now().Format(time.RFC3339))
	}))
	defer plc.Close()
	s := newFrontPageServer(t)
	s.cli.PLCURL = plc.URL
	filter := func(at time.Time) []string {
		got, err := s.frontPageDIDs(t.Context(), []string{testOwner, testOtherUser, "did:web:unknown.test"}, at)
		require.NoError(t, err)
		return got
	}
	require.Empty(t, filter(cutoff.Add(-time.Nanosecond)))
	require.Equal(t, []string{testOwner}, filter(cutoff))
	require.EqualValues(t, 2, calls.Load(), "cache creation dates and back off failed lookups")
}

func TestFrontPageCanceledViewer(t *testing.T) {
	s := newFrontPageServer(t)
	s.ScoreCache.SetDefault("_anon", map[string]float64{testOwner: 1})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	release := make(chan struct{})
	plc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		cancel()
		<-release
		_, _ = fmt.Fprintf(w, `[{"did":%q,"createdAt":"2020-01-01T00:00:00Z"}]`, testOwner)
	}))
	defer plc.Close()
	s.cli.PLCURL = plc.URL

	_, err := s.getLiveUsersRanked(ctx, 1, "", "feed")
	close(release)
	require.ErrorIs(t, err, context.Canceled)
	_, cached := s.LiveUsersCache.Get("feed")
	require.False(t, cached)

	got, err := s.frontPageDIDs(t.Context(), []string{testOwner}, time.Now())
	require.NoError(t, err)
	require.Equal(t, []string{testOwner}, got)
	require.EqualValues(t, 1, calls.Load(), "another viewer can use the shared lookup")
}

func TestFrontPageSharedLookupLimit(t *testing.T) {
	s := newFrontPageServer(t)
	s.accountSlots = semaphore.NewWeighted(1)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	plc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		http.NotFound(w, r)
	}))
	defer plc.Close()
	s.cli.PLCURL = plc.URL

	go s.accountCreatedAt(t.Context(), testOwner)
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	s.accountCreatedAt(ctx, testOtherUser)
	beforeRelease := calls.Load()
	close(release)
	require.EqualValues(t, 1, beforeRelease, "another feed must wait for the station's slot")
	s.accountCreatedAt(t.Context(), testOtherUser)
	require.EqualValues(t, 2, calls.Load())
}

func TestRankedStreamVerification(t *testing.T) {
	const fresh, other = "did:web:fresh.test", "did:web:other.test"
	s := newFrontPageServer(t)
	s.ScoreCache.SetDefault("_anon", map[string]float64{fresh: 100, other: 1})
	now := time.Now().UTC()
	for _, did := range []string{fresh, other} {
		require.NoError(t, s.model.UpdateRepo(&model.Repo{DID: did, Handle: "stream.test"}))
		var buf bytes.Buffer
		rec := placestream.Livestream{Title: did, CreatedAt: now.Format(time.RFC3339)}
		require.NoError(t, rec.MarshalCBOR(&buf))
		data := buf.Bytes()
		require.NoError(t, s.model.CreateLivestream(t.Context(), &model.Livestream{
			RepoDID: did, URI: "at://" + did + "/place.stream.livestream/live",
			CID: did, CreatedAt: now, Livestream: &data,
		}))
	}
	top := func() string {
		out, err := s.getLiveUsersRanked(t.Context(), 1, "", "test")
		require.NoError(t, err)
		if len(out.Streams) == 0 {
			return ""
		}
		require.Len(t, out.Streams, 1)
		return out.Streams[0].Author.Did
	}
	require.Empty(t, top())
	putLabel(t, s.model, other, "verified")
	putLabel(t, s.model, "at://"+fresh+"/place.stream.livestream/live", "verified")
	require.NoError(t, s.model.CreateLabel(&model.Label{Src: testOtherUser, Uri: fresh, Val: "verified", Cts: now}))
	require.Equal(t, other, top(), "a hidden top scorer must not displace an eligible stream")
	label := model.Label{Src: testLabeler, Uri: fresh, Val: "verified", Cts: now, Exp: now.Add(-time.Minute)}
	require.NoError(t, s.model.CreateLabel(&label))
	require.Equal(t, other, top())
	label.Exp = now.Add(time.Hour)
	require.NoError(t, s.model.CreateLabel(&label))
	require.Equal(t, fresh, top())
	revoked := label
	revoked.Cts = now.Add(time.Second)
	revoked.Neg = true
	require.NoError(t, s.model.CreateLabel(&revoked))
	require.NoError(t, s.model.CreateLabel(&label))
	require.Equal(t, other, top(), "replaying an older label must not undo revocation")
	putLabel(t, s.model, other, "!hide")
	require.Empty(t, top(), "verification cannot override moderation")
	s.cli.FrontPageMinAge = 0
	require.Equal(t, fresh, top())
}
