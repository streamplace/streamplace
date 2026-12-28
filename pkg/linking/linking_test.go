package linking

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/ipfs/go-cid"
	glex "github.com/streamplace/glex/runtime"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/js/app"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

func IndexHTML(t *testing.T) []byte {
	allFiles, err := app.Files()
	require.NoError(t, err)
	require.NotNil(t, allFiles)
	index, err := allFiles.Open("index.html")
	require.NoError(t, err)
	indexBs, err := io.ReadAll(index)
	require.NoError(t, err)
	require.NotNil(t, indexBs)
	return indexBs
}

func TestNewLinker(t *testing.T) {
	index := IndexHTML(t)
	linker, err := NewLinker(context.Background(), index, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, linker)
	require.Contains(t, string(index), HeadStartMarker)
	require.Contains(t, string(index), HeadEndMarker)
}

func TestNewLinkerRequiresHeadMarkers(t *testing.T) {
	_, err := NewLinker(context.Background(), []byte("<html><head></head></html>"), nil, nil)
	require.Error(t, err)
}

func TestGenerateLinkCard(t *testing.T) {
	index := IndexHTML(t)
	linker, err := NewLinker(context.Background(), index, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, linker)

	u, err := url.Parse("https://stream.place/iame.li")
	require.NoError(t, err)
	sp := "https://stream.place"
	thumbCID := "bafkreiaxufaozkxk63s7feoh2utmqwowmd52conp32yaejzul7rmb4e2tm"
	c, err := cid.Decode(thumbCID)
	require.NoError(t, err)
	ls := &placestream.Livestream{
		CreatedAt: "2025-03-25T00:39:49.121Z",
		Post: &comatproto.RepoStrongRef{
			Cid: "bafyreiczmyne5jd4lpax5ttyb5p2fbcageyt6fsthdpyymecokcsmyh4a4",
			Uri: "at://did:plc:2zmxikig2sj7gqaezl5gntae/app.bsky.feed.post/3ll5zuomua22x",
		},
		Title: "Back up! Once again water in the firehose. Link cards if this stays stable",
		Url:   &sp,
		Thumb: &glex.Blob{Ref: glex.Link(c), MimeType: "image/jpeg"},
	}
	lsv := &placestream.Livestream_LivestreamView{
		Author: appbsky.ActorDefs_ProfileViewBasic{
			Handle: "iame.li",
			Did:    "did:plc:2zmxikig2sj7gqaezl5gntae",
		},
		Cid:       "bafyreib2ohz45jileumnuwa3wdoo3o7caikfyq467eanleqcscouh5wery",
		IndexedAt: "2025-03-25T01:16:14Z",
		Record:    &glex.LexiconTypeDecoder{Val: ls},
		Uri:       "at://did:plc:2zmxikig2sj7gqaezl5gntae/place.stream.livestream/3ll5zuop2k22x",
	}
	linkCard, err := linker.GenerateStreamerCard(context.Background(), u, lsv, "")
	require.NoError(t, err)
	linkStr := string(linkCard)
	require.True(t, strings.Contains(linkStr, "iame.li"))
	require.True(t, strings.Contains(linkStr, ls.Title), "should contain the livestream title")
	require.True(t, strings.Count(linkStr, "<title>") == 1, "should have exactly one title tag")

	// at-tags (https://tangled.org/chrisshank.com/at-tags)
	require.Contains(t, linkStr, `<meta name="at:canonical" content="`+lsv.Uri+`"/>`,
		"should map the page to the canonical livestream record")
	require.Contains(t, linkStr, `<meta name="at:author" content="at://did:plc:2zmxikig2sj7gqaezl5gntae"/>`,
		"should identify the streamer as the page author")
	require.NotContains(t, linkStr, `at:me`,
		"at:me should be omitted when the linker has no CLI/broadcaster host")
	require.Contains(t, linkStr, `<meta property="og:image" content="https://cdn.bsky.app/img/feed_thumbnail/plain/did:plc:2zmxikig2sj7gqaezl5gntae/`+thumbCID+`@jpeg"/>`,
		"a live stream's card shows its thumbnail")

	ended := "2025-03-25T02:00:00.000Z"
	ls.EndedAt = &ended
	linkCard, err = linker.GenerateStreamerCard(context.Background(), u, lsv, "")
	require.NoError(t, err)
	require.Contains(t, string(linkCard), `<meta property="og:image" content="https://stream.place/xrpc/place.stream.live.getProfileCard?id=did:plc:2zmxikig2sj7gqaezl5gntae"/>`,
		"an ended stream's card falls back to the profile card")
}

func TestGenerateVideoCard(t *testing.T) {
	index := IndexHTML(t)
	linker, err := NewLinker(context.Background(), index, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, linker)

	u, err := url.Parse("https://stream.place/iame.li/video/3mms3tfkcxstu")
	require.NoError(t, err)

	thumbCID := "bafyreib2ohz45jileumnuwa3wdoo3o7caikfyq467eanleqcscouh5wery"
	c, err := cid.Decode(thumbCID)
	require.NoError(t, err)

	video := &placestream.Video{
		Title: "My excellent VOD",
		Thumb: &glex.Blob{
			Ref:      glex.Link(c),
			MimeType: "image/jpeg",
		},
	}
	vv := &placestream.MediaGetVideo_VideoView{
		Author: appbsky.ActorDefs_ProfileViewBasic{
			Handle: "iame.li",
			Did:    "did:plc:2zmxikig2sj7gqaezl5gntae",
		},
		Cid:    "bafyreib2ohz45jileumnuwa3wdoo3o7caikfyq467eanleqcscouh5wery",
		Record: &glex.LexiconTypeDecoder{Val: video},
		Uri:    "at://did:plc:2zmxikig2sj7gqaezl5gntae/place.stream.video/3mms3tfkcxstu",
	}

	linkCard, err := linker.GenerateVideoCard(context.Background(), u, vv, "")
	require.NoError(t, err)
	linkStr := string(linkCard)
	require.True(t, strings.Contains(linkStr, "iame.li"), "should contain the author handle")
	require.Contains(t, linkStr, "<title>My excellent VOD</title>",
		"page title is the video's own title")
	require.Contains(t, linkStr, `<meta property="og:title" content="iame.li&#39;s video on streamplace node"/>`,
		"og:title names the author (handle without a display name) and the site")
	require.Contains(t, linkStr, `<meta property="og:description" content="`+video.Title+`"/>`,
		"og:description is the video's own title")
	require.Contains(t, linkStr, `<meta property="og:type" content="video.other"/>`)
	require.True(t, strings.Contains(linkStr,
		"https://cdn.bsky.app/img/feed_thumbnail/plain/did:plc:2zmxikig2sj7gqaezl5gntae/"+thumbCID+"@jpeg"),
		"og:image should be the video thumbnail served via the bsky CDN")
	require.True(t, strings.Count(linkStr, "<title>") == 1, "should have exactly one title tag")

	// at-tags (https://tangled.org/chrisshank.com/at-tags)
	require.Contains(t, linkStr, `<meta name="at:canonical" content="`+vv.Uri+`"/>`,
		"should map the page to the canonical place.stream.video record")
	require.Contains(t, linkStr, `<meta name="at:author" content="at://did:plc:2zmxikig2sj7gqaezl5gntae"/>`,
		"should identify the streamer as the page author")
}

func TestGenerateDefaultCardAtMe(t *testing.T) {
	index := IndexHTML(t)
	linker, err := NewLinker(context.Background(), index, nil, &config.CLI{BroadcasterHost: "stream.place"})
	require.NoError(t, err)
	require.NotNil(t, linker)

	u, err := url.Parse("https://stream.place/")
	require.NoError(t, err)
	linkCard, err := linker.GenerateDefaultCard(context.Background(), u, "")
	require.NoError(t, err)
	linkStr := string(linkCard)
	require.Contains(t, linkStr, `<meta name="at:me" content="at://did:web:stream.place"/>`,
		"should identify the node via its did:web")
	require.NotContains(t, linkStr, "at:canonical", "front page has no canonical record")
	require.NotContains(t, linkStr, "at:author", "front page has no single author")
}

// The app template ships first-party link-preview tags; a card must replace
// them rather than append after them, since crawlers take the first tag.
func TestPageReplacesTemplatePreviewTags(t *testing.T) {
	base := []byte(`<!doctype html><html><head>
<meta name="viewport" content="width=device-width" />
<!-- sp-head -->
<title>Streamplace</title>
<meta name="description" content="The video layer for everything." />
<meta property="og:title" content="Streamplace — the video layer for everything" />
<meta property="og:image" content="/linkbanner.png" />
<!-- /sp-head -->
</head><body></body></html>`)
	linker, err := NewLinker(context.Background(), base, nil, &config.CLI{BroadcasterHost: "example.com"})
	require.NoError(t, err)
	u, err := url.Parse("https://example.com/")
	require.NoError(t, err)
	head, err := linker.GenerateDefaultCard(context.Background(), u, "")
	require.NoError(t, err)
	page := string(linker.Page(head))
	require.NotContains(t, page, "video layer for everything")
	require.NotContains(t, page, `content="/linkbanner.png"`)
	require.Contains(t, page, `name="viewport"`)
	require.NotContains(t, page, "sp-head")
	require.Equal(t, 1, strings.Count(page, `property="og:title"`))
	require.Equal(t, 1, strings.Count(page, "<title>"))
}

// The banner lives in the node-owned head region, so the fragment carries it.
func TestAppBanner(t *testing.T) {
	ctx := context.Background()
	sdb, err := statedb.MakeDB(ctx, &config.CLI{DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	linker := NewHeadLinker(sdb, &config.CLI{BroadcasterHost: "example.com"})
	head, err := linker.RenderHead(&PageConfig{Title: "Hi"})
	require.NoError(t, err)
	require.Contains(t, string(head), `name="apple-itunes-app"`)

	require.NoError(t, sdb.PutBrandingBlob("did:web:example.com", "mobileAppBanner", "text/plain", []byte("off"), nil, nil))
	head, err = linker.RenderHead(&PageConfig{Title: "Hi"})
	require.NoError(t, err)
	require.NotContains(t, string(head), "apple-itunes-app")
}

func TestHomeCardFallsBackToSite(t *testing.T) {
	ctx := context.Background()
	linker, err := NewLinker(ctx, IndexHTML(t), nil, nil)
	require.NoError(t, err)
	home, _ := url.Parse("https://stream.place/")
	out, err := linker.GenerateLandingCard(ctx, home, LandingHome, "")
	require.NoError(t, err)
	page := string(out)
	require.Contains(t, page, `<meta property="og:title" content="streamplace node"/>`)
	require.Contains(t, page, `<meta property="og:description" content="Open-source livestreaming on the AT Protocol."/>`)
	require.Equal(t, 1, strings.Count(page, `property="og:title"`))
}

func TestLandingPageFor(t *testing.T) {
	require.Equal(t, LandingHome, LandingPageFor("/"))
	require.Equal(t, LandingHome, LandingPageFor(""))
	require.Equal(t, LandingVideos, LandingPageFor("/video"))
	require.Equal(t, LandingVideos, LandingPageFor("/video/"))
	require.Equal(t, LandingGoLive, LandingPageFor("/live"))
	require.Equal(t, LandingGoLive, LandingPageFor("/go-live"))
	require.Equal(t, LandingDefault, LandingPageFor("/settings"))
	require.Equal(t, LandingDefault, LandingPageFor("/ada.example"))
	require.Equal(t, LandingDefault, LandingPageFor("/ada.example/video"))
}

// The card templates: {name} is the display name when the profile is
// indexed, the handle otherwise; {site} is cardSiteName over siteTitle; the
// tabs each carry their own title and description.
func TestCardTemplates(t *testing.T) {
	ctx := context.Background()
	index := IndexHTML(t)
	cli := &config.CLI{BroadcasterHost: "example.com"}
	sdb, err := statedb.MakeDB(ctx, &config.CLI{DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	linker, err := NewLinker(ctx, index, sdb, cli)
	require.NoError(t, err)
	put := func(key, value string) {
		require.NoError(t, sdb.PutBrandingBlob("did:web:example.com", key, "text/plain", []byte(value), nil, nil))
	}
	put("siteTitle", "Example Social")
	put("siteDescription", "Trust your feed")
	put("cardSiteName", "X")
	put("cardHomeTitle", "Live streams on {site}")
	put("cardHomeDescription", "Watch live streams from verified accounts on {site}.")
	put("cardVideosTitle", "{site} play")
	put("cardVideosDescription", "Watch replays of live streams from verified accounts on {site}.")
	put("cardVideoTitle", "{name} on {site} play")

	name := "Ada Lovelace"
	ls := &placestream.Livestream{CreatedAt: "2025-03-25T00:39:49.121Z", Title: "Going live from the lab"}
	lsv := &placestream.Livestream_LivestreamView{
		Author: appbsky.ActorDefs_ProfileViewBasic{Handle: "ada.example", Did: "did:plc:ada", DisplayName: &name},
		Record: &glex.LexiconTypeDecoder{Val: ls},
		Uri:    "at://did:plc:ada/place.stream.livestream/3ll5zuop2k22x",
	}
	u, _ := url.Parse("https://example.com/ada.example")
	out, err := linker.GenerateStreamerCard(ctx, u, lsv, "")
	require.NoError(t, err)
	page := string(out)
	require.Contains(t, page, `<meta property="og:title" content="Ada Lovelace is live on X"/>`)
	require.Contains(t, page, `<meta property="og:description" content="Going live from the lab"/>`)
	require.Contains(t, page, `<meta property="og:site_name" content="Example Social"/>`)
	require.Contains(t, page, "<title>Ada Lovelace is live on X</title>")

	lsv.Author.DisplayName = nil
	out, err = linker.GenerateStreamerCard(ctx, u, lsv, "")
	require.NoError(t, err)
	require.Contains(t, string(out), `content="ada.example is live on X"`, "no display name: the handle")

	video := &placestream.Video{Title: "Lab replay"}
	vv := &placestream.MediaGetVideo_VideoView{
		Author: appbsky.ActorDefs_ProfileViewBasic{Handle: "ada.example", Did: "did:plc:ada", DisplayName: &name},
		Record: &glex.LexiconTypeDecoder{Val: video},
		Uri:    "at://did:plc:ada/place.stream.video/3mms3tfkcxstu",
	}
	vu, _ := url.Parse("https://example.com/ada.example/video/3mms3tfkcxstu")
	out, err = linker.GenerateVideoCard(ctx, vu, vv, "")
	require.NoError(t, err)
	page = string(out)
	require.Contains(t, page, `<meta property="og:title" content="Ada Lovelace on X play"/>`)
	require.Contains(t, page, `<meta property="og:description" content="Lab replay"/>`)
	require.Contains(t, page, "<title>Lab replay</title>")

	video.Title = "  "
	out, err = linker.GenerateVideoCard(ctx, vu, vv, "")
	require.NoError(t, err)
	require.Contains(t, string(out), "<title>Ada Lovelace on X play</title>", "untitled video: the card title")

	home, _ := url.Parse("https://example.com/")
	out, err = linker.GenerateLandingCard(ctx, home, LandingHome, "")
	require.NoError(t, err)
	page = string(out)
	require.Contains(t, page, `<meta property="og:title" content="Live streams on X"/>`)
	require.Contains(t, page, `<meta property="og:description" content="Watch live streams from verified accounts on X."/>`)
	require.Contains(t, page, `<meta property="og:image" content="https://example.com/linkbanner.png"/>`)

	videos, _ := url.Parse("https://example.com/video")
	out, err = linker.GenerateLandingCard(ctx, videos, LandingVideos, "")
	require.NoError(t, err)
	page = string(out)
	require.Contains(t, page, `<meta property="og:title" content="X play"/>`)
	require.Contains(t, page, `content="Watch replays of live streams from verified accounts on X."`)

	// The go-live templates were left at their defaults.
	golive, _ := url.Parse("https://example.com/live")
	out, err = linker.GenerateLandingCard(ctx, golive, LandingGoLive, "")
	require.NoError(t, err)
	page = string(out)
	require.Contains(t, page, `<meta property="og:title" content="Go live on X"/>`)
	require.Contains(t, page, `content="Set up and start your live stream on X."`)

	// Any other page: the site's own title and description.
	out, err = linker.GenerateLandingCard(ctx, home, LandingDefault, "")
	require.NoError(t, err)
	page = string(out)
	require.Contains(t, page, `<meta property="og:title" content="Example Social"/>`)
	require.Contains(t, page, `<meta property="og:description" content="Trust your feed"/>`)
}

func TestBootstrapBrandingRejectsCSSInjection(t *testing.T) {
	ctx := context.Background()
	sdb, err := statedb.MakeDB(ctx, &config.CLI{DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	linker, err := NewLinker(ctx, IndexHTML(t), sdb, &config.CLI{BroadcasterHost: "example.com"})
	require.NoError(t, err)
	require.NoError(t, sdb.PutBrandingBlob("did:web:example.com", "backgroundColor", "text/plain", []byte(" #123456 "), nil, nil))
	require.NoError(t, sdb.PutBrandingBlob("did:web:example.com", "primaryColor", "text/plain", []byte(`</style><script>alert(1)</script>`), nil, nil))

	out, err := linker.RenderHead(&PageConfig{})
	require.NoError(t, err)
	require.Contains(t, string(out), "--bootstrap-background:#123456")
	require.NotContains(t, string(out), "--bootstrap-primary:")
	require.NotContains(t, string(out), "alert(1)")
}

// Without the home templates the front page keeps the site's own card.
