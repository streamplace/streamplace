package spxrpc

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/model"
)

const feedURI = "at://did:plc:feedowner/app.bsky.feed.generator/"

func newFeedServer(t *testing.T) *Server {
	t.Helper()
	ldb, err := localdb.MakeDB(":memory:")
	require.NoError(t, err)
	return &Server{model: newTestModel(t), localDB: ldb}
}

// announce indexes a livestream by did, started minutesAgo and announced by
// post, and returns its URI.
func announce(t *testing.T, s *Server, did, rkey, post string, minutesAgo int) string {
	t.Helper()
	uri := fmt.Sprintf("at://%s/place.stream.livestream/%s", did, rkey)
	require.NoError(t, s.model.CreateLivestream(t.Context(), &model.Livestream{
		URI: uri, CID: rkey, RepoDID: did, PostURI: post, PostCID: "cid-" + rkey,
		CreatedAt: time.Now().UTC().Add(-time.Duration(minutesAgo) * time.Minute),
	}))
	return uri
}

func goLive(t *testing.T, s *Server, did string) {
	t.Helper()
	require.NoError(t, s.localDB.CreateSegment(&localdb.Segment{
		ID: did, RepoDID: did, StartTime: time.Now().UTC(), Published: true,
	}))
}

func postOf(did, rkey string) string {
	return fmt.Sprintf("at://%s/app.bsky.feed.post/%s", did, rkey)
}

func getFeed(t *testing.T, s *Server, name, cursor string, limit int) ([]string, string) {
	t.Helper()
	out, err := s.handleAppBskyFeedGetFeedSkeleton(t.Context(), cursor, feedURI+name, limit)
	require.NoError(t, err)
	posts := []string{}
	for _, item := range out.Feed {
		posts = append(posts, item.Post)
	}
	if out.Cursor == nil {
		return posts, ""
	}
	return posts, *out.Cursor
}

func TestAllStreamsFeed(t *testing.T) {
	s := newFeedServer(t)
	a, b := postOf(testOwner, "a"), postOf(testOtherUser, "b")
	announce(t, s, testOwner, "1", a, 40)
	announce(t, s, testOwner, "2", a, 30) // same announcement, newer record
	announce(t, s, testOtherUser, "3", b, 20)
	announce(t, s, testOwner, "4", "", 10)                        // never announced
	announce(t, s, testOwner, "5", postOf(testOtherUser, "x"), 5) // someone else's post

	posts, _ := getFeed(t, s, FeedAllStreams, "", 0)
	require.Equal(t, []string{b, a}, posts)

	posts, cursor := getFeed(t, s, FeedAllStreams, "", 1)
	require.Equal(t, []string{b}, posts)
	posts, cursor = getFeed(t, s, FeedAllStreams, cursor, 1)
	require.Equal(t, []string{a}, posts)
	posts, cursor = getFeed(t, s, FeedAllStreams, cursor, 1)
	require.Empty(t, posts, "the older record must not repeat its post on a later page")
	require.Empty(t, cursor)
}

func TestFeedPaginationTies(t *testing.T) {
	s := newFeedServer(t)
	at := time.Now().UTC().Truncate(time.Second)
	want := []string{}
	for i, did := range []string{testOwner, testOtherUser, "did:plc:third"} {
		require.NoError(t, s.model.CreateLivestream(t.Context(), &model.Livestream{
			URI: "at://" + did + "/place.stream.livestream/1", CID: did, RepoDID: did,
			PostURI: postOf(did, "a"), PostCID: fmt.Sprintf("cid-%d", i),
			CreatedAt: at.Add(time.Duration(i/2) * time.Microsecond), // two tie; the third is under a millisecond later
		}))
		goLive(t, s, did)
		want = append(want, postOf(did, "a"))
	}
	for _, feed := range []string{FeedAllStreams, FeedLiveStreams} {
		got, cursor := []string{}, ""
		for range want {
			var posts []string
			posts, cursor = getFeed(t, s, feed, cursor, 1)
			got = append(got, posts...)
		}
		require.ElementsMatch(t, want, got, feed)
	}
}

func TestLiveStreamsFeed(t *testing.T) {
	const offline = "did:plc:offline"
	s := newFeedServer(t)
	announce(t, s, testOwner, "1", postOf(testOwner, "old"), 40)
	announce(t, s, testOwner, "2", postOf(testOwner, "new"), 20)
	announce(t, s, offline, "3", postOf(offline, "a"), 10)
	announce(t, s, testOtherUser, "4", postOf(testOtherUser, "old"), 40)
	announce(t, s, testOtherUser, "5", "", 5)

	posts, _ := getFeed(t, s, FeedLiveStreams, "", 0)
	require.Empty(t, posts)

	goLive(t, s, testOwner)
	goLive(t, s, testOtherUser)
	posts, _ = getFeed(t, s, FeedLiveStreams, "", 0)
	require.Equal(t, []string{postOf(testOwner, "new")}, posts, "an unannounced stream must not surface an older announcement")
}

func TestFeedsRespectLabels(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target func(livestream, post string) string
		val    string
		hidden bool
	}{
		{"banned account", func(_, _ string) string { return testOwner }, "sexual", true},
		{"hidden account", func(_, _ string) string { return testOwner }, "!hide", true},
		{"unpromoted account", func(_, _ string) string { return testOwner }, "!no-promote", true},
		{"dmca account", func(_, _ string) string { return testOwner }, "dmca", true},
		{"labeled livestream", func(ls, _ string) string { return ls }, "spam", true},
		{"labeled post", func(_, post string) string { return post }, "porn", true},
		{"harmless label", func(_, _ string) string { return testOwner }, "verified", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFeedServer(t)
			post, other := postOf(testOwner, "a"), postOf(testOtherUser, "b")
			ls := announce(t, s, testOwner, "1", post, 1)
			announce(t, s, testOtherUser, "2", other, 2)
			goLive(t, s, testOwner)
			goLive(t, s, testOtherUser)
			putLabel(t, s.model, tc.target(ls, post), tc.val)
			want := []string{post}
			if tc.hidden {
				want = []string{other}
			}
			for _, feed := range []string{FeedAllStreams, FeedLiveStreams} {
				// limit 1: a hidden stream must not use up the page
				posts, _ := getFeed(t, s, feed, "", 1)
				require.Equal(t, want, posts, feed)
			}
		})
	}
}

func TestFeedSkeletonRE(t *testing.T) {
	tests := []struct {
		feed string
		name string
		did  string
		want bool
	}{
		{
			feed: "at://did:plc:oio4hkxaop4ao4wz2pp3f4cr/app.bsky.feed.generator/atproto",
			did:  "did:plc:oio4hkxaop4ao4wz2pp3f4cr",
			name: "atproto",
			want: true,
		},
		{
			feed: "at://did:web:iame.li/app.bsky.feed.generator/feedwithnumbers123",
			did:  "did:web:iame.li",
			name: "feedwithnumbers123",
			want: true,
		},
		{
			feed: "at://did:web:iame.li/app.bsky.feed.generator/feed-with-dashes",
			did:  "did:web:iame.li",
			name: "feed-with-dashes",
			want: true,
		},
		{
			feed: "foo",
			want: false,
		},
		{
			feed: "at:///app.bsky.feed.generator/feedwithnumbers123",
			want: false,
		},
		{
			feed: "at://did:web:iame.li/app.bsky.feed.generator/",
			want: false,
		},
		{
			feed: "at://did:web:iame.li/app.bsky.feed.generator/feedwithnumbers123/errantsuffix",
			want: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			did, name, err := parseFeedSkeleton(test.feed)
			if !test.want {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.did, did)
			require.Equal(t, test.name, name)
		})
	}
}
