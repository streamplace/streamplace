// Package branding is the vocabulary of a node's branding: every key an
// operator can set, its kind, its default and its limits. The XRPC handlers,
// the link-card injector, the bundle export/import and the CLI all read
// from here so a key added once is understood everywhere.
package branding

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Kind is how a key's value is interpreted.
type Kind int

const (
	// KindText: a short free-text value (title, description, handle).
	KindText Kind = iota
	// KindColor: a hex color, #rgb or #rrggbb, stored lowercase.
	KindColor
	// KindEnum: one of a fixed set of strings.
	KindEnum
	// KindJSON: a JSON document (links, navigation).
	KindJSON
	// KindImage: a binary image asset.
	KindImage
)

// Spec describes one branding key.
type Spec struct {
	Key     string
	Kind    Kind
	Default string   // for text-valued kinds; "" when unset means the app default
	Enum    []string // for KindEnum
	MaxSize int      // bytes
	// Doc is the one-line description shown in exported bundles.
	Doc string
}

// TextMime is the MIME type every text-valued key is stored with.
const TextMime = "text/plain"

const (
	textMax  = 1024
	jsonMax  = 16 * 1024
	imageMax = 500 * 1024
	iconMax  = 64 * 1024
)

// Specs lists every known key in export order.
var Specs = []Spec{
	{Key: "siteTitle", Kind: KindText, MaxSize: textMax, Doc: "Name of the node, shown in the nav lockup, the browser tab and link cards."},
	{Key: "siteDescription", Kind: KindText, MaxSize: textMax, Doc: "One-line description for link cards and the page meta description."},
	{Key: "networkName", Kind: KindText, Default: "Bluesky", MaxSize: textMax, Doc: "What the app calls the social network viewers sign in with and share to."},
	{Key: "networkProfileUrl", Kind: KindText, MaxSize: textMax, Doc: "Where a chat user's profile link goes, with {handle} and {did} placeholders; default https://bsky.app/profile/{handle}."},
	{Key: "cardSiteName", Kind: KindText, MaxSize: textMax, Doc: "How link cards name the site in their titles: the {site} in the card templates below. Default siteTitle."},
	{Key: "cardLiveTitle", Kind: KindText, Default: "{name} is live on {site}", MaxSize: textMax, Doc: "Link-card title of a live stream page; {name} is the streamer's display name (their handle when unset), {handle} their handle, {site} cardSiteName. The description is the stream's post text."},
	{Key: "cardHomeTitle", Kind: KindText, MaxSize: textMax, Doc: "Link-card title of the front page (the live tab), e.g. \"Live streams on {site}\". Default siteTitle."},
	{Key: "cardHomeDescription", Kind: KindText, MaxSize: textMax, Doc: "Link-card description of the front page, e.g. \"Watch live streams from verified accounts on {site}.\" Default siteDescription."},
	{Key: "cardVideosTitle", Kind: KindText, Default: "Videos on {site}", MaxSize: textMax, Doc: "Link-card title of the on-demand videos tab (/video)."},
	{Key: "cardVideosDescription", Kind: KindText, Default: "Watch replays of live streams on {site}.", MaxSize: textMax, Doc: "Link-card description of the on-demand videos tab."},
	{Key: "cardVideoTitle", Kind: KindText, Default: "{name}'s video on {site}", MaxSize: textMax, Doc: "Link-card title of a video page; {name}, {handle} and {site} as in cardLiveTitle. The description is the video's title."},
	{Key: "cardGoLiveTitle", Kind: KindText, Default: "Go live on {site}", MaxSize: textMax, Doc: "Link-card title of the go-live tab (/live)."},
	{Key: "cardGoLiveDescription", Kind: KindText, Default: "Set up and start your live stream on {site}.", MaxSize: textMax, Doc: "Link-card description of the go-live tab."},
	{Key: "loginPlaceholder", Kind: KindText, MaxSize: textMax, Doc: "Example handle shown in the login form's empty handle field."},
	{Key: "defaultStreamer", Kind: KindText, MaxSize: textMax, Doc: "Handle or DID whose stream page is the node's front door (single-user nodes)."},
	{Key: "defaultVideo", Kind: KindText, MaxSize: textMax, Doc: "A video whose page is the node's front door while set, over defaultStreamer: its at:// URI (at://did/place.stream.video/rkey) or its path (<handle-or-did>/video/<rkey>). Clear it to return the front door to the streamer."},
	{Key: "primaryColor", Kind: KindColor, MaxSize: textMax, Doc: "Buttons, links, focus rings."},
	{Key: "accentColor", Kind: KindColor, MaxSize: textMax, Doc: "Secondary surfaces and highlights."},
	{Key: "accentColorLight", Kind: KindColor, MaxSize: textMax, Doc: "accentColor override for the light scheme."},
	{Key: "backgroundColor", Kind: KindColor, MaxSize: textMax, Doc: "Page background (dark mode); raised surfaces and borders derive from it."},
	{Key: "foregroundColor", Kind: KindColor, MaxSize: textMax, Doc: "Text color (dark mode); unset picks white or near-black to read on the background."},
	{Key: "backgroundColorLight", Kind: KindColor, MaxSize: textMax, Doc: "Page background (light mode)."},
	{Key: "foregroundColorLight", Kind: KindColor, MaxSize: textMax, Doc: "Text color (light mode)."},
	{Key: "dangerColor", Kind: KindColor, MaxSize: textMax, Doc: "Errors and destructive actions."},
	{Key: "dangerColorLight", Kind: KindColor, MaxSize: textMax, Doc: "dangerColor override for the light scheme."},
	{Key: "successColor", Kind: KindColor, MaxSize: textMax, Doc: "Success states."},
	{Key: "successColorLight", Kind: KindColor, MaxSize: textMax, Doc: "successColor override for the light scheme."},
	{Key: "warningColor", Kind: KindColor, MaxSize: textMax, Doc: "Warnings."},
	{Key: "warningColorLight", Kind: KindColor, MaxSize: textMax, Doc: "warningColor override for the light scheme."},
	{Key: "infoColor", Kind: KindColor, MaxSize: textMax, Doc: "Informational notes."},
	{Key: "infoColorLight", Kind: KindColor, MaxSize: textMax, Doc: "infoColor override for the light scheme."},
	{Key: "liveColor", Kind: KindColor, MaxSize: textMax, Doc: "The live badge."},
	{Key: "chatBadges", Kind: KindEnum, Enum: []string{"all", "custom", "none"}, MaxSize: textMax, Doc: "Badges beside chat names: all, only badges issued by badge definitions (no built-in streamer / moderator / bot marks), or none."},
	{Key: "chatNameColors", Kind: KindEnum, Enum: []string{"on", "off"}, MaxSize: textMax, Doc: "Whether chat shows display names in each user's chosen color (on) or the default text color (off)."},
	{Key: "chatLayout", Kind: KindEnum, Enum: []string{"compact", "avatar"}, MaxSize: textMax, Doc: "Chat message shape: compact one-line rows, or avatar rows with name, handle and time above the text."},
	{Key: "navLinks", Kind: KindJSON, MaxSize: jsonMax, Doc: "Navigation links replacing the sidebar sections: [{label, url, icon}]."},
	{Key: "navCta", Kind: KindJSON, MaxSize: jsonMax, Doc: "Highlighted button under the navigation links: {label, url}."},
	{Key: "legalLinks", Kind: KindJSON, MaxSize: jsonMax, Doc: "Footer legal links: [{text, url}]."},
	{Key: "mobileAppBanner", Kind: KindEnum, Enum: []string{"on", "off"}, MaxSize: textMax, Doc: "Whether the web app suggests the Streamplace mobile app on phones: the in-page banner and the iOS Smart App Banner meta tag. Default on; off for a node that is its own product."},
	{Key: "socialHeading", Kind: KindText, Default: "Say Hello?", MaxSize: textMax, Doc: "Heading above the social links at the bottom of the sidebar."},
	{Key: "socialLinks", Kind: KindJSON, MaxSize: jsonMax, Doc: "Social links at the bottom of the sidebar: [{label, url, icon}], icon a built-in name (bluesky, discord, ...) or socialIcon1..4; [] hides them."},
	{Key: "transcodeLadder", Kind: KindJSON, MaxSize: jsonMax, Doc: "Runtime transcoding ladder override: [{name, codec ('av1'|'h264'), width, height, bitrate, fpsNum, fpsDen, preset, crf}]. Unset uses the default high-quality AV1 ladder."},
	{Key: "mainLogo", Kind: KindImage, MaxSize: imageMax, Doc: "The logo mark (SVG preferred)."},
	{Key: "favicon", Kind: KindImage, MaxSize: 100 * 1024, Doc: "Browser tab icon."},
	{Key: "faviconLight", Kind: KindImage, MaxSize: 100 * 1024, Doc: "Browser tab icon for the light color scheme; falls back to favicon."},
	{Key: "faviconDark", Kind: KindImage, MaxSize: 100 * 1024, Doc: "Browser tab icon for the dark color scheme; falls back to favicon."},
	{Key: "sidebarBackgroundImage", Kind: KindImage, MaxSize: imageMax, Doc: "Decorative image at the bottom of the sidebar."},
	{Key: "linkBanner", Kind: KindImage, MaxSize: 2 * 1024 * 1024, Doc: "OpenGraph image for the front page's link card (1200x630)."},
	{Key: "verifiedIcon", Kind: KindImage, MaxSize: iconMax, Doc: "Badge shown beside verified chat users (SVG preferred); default a check in the primary color."},
	{Key: "networkIcon", Kind: KindImage, MaxSize: iconMax, Doc: "Icon on chat profile links to the network (SVG preferred); default the Bluesky butterfly."},
	{Key: "socialIcon1", Kind: KindImage, MaxSize: iconMax, Doc: "Custom icon for socialLinks (SVG preferred; use currentColor to take the sidebar's icon color)."},
	{Key: "socialIcon2", Kind: KindImage, MaxSize: iconMax, Doc: "Custom icon for socialLinks (SVG preferred; use currentColor to take the sidebar's icon color)."},
	{Key: "socialIcon3", Kind: KindImage, MaxSize: iconMax, Doc: "Custom icon for socialLinks (SVG preferred; use currentColor to take the sidebar's icon color)."},
	{Key: "socialIcon4", Kind: KindImage, MaxSize: iconMax, Doc: "Custom icon for socialLinks (SVG preferred; use currentColor to take the sidebar's icon color)."},
}

var specByKey = func() map[string]Spec {
	m := map[string]Spec{}
	for _, s := range Specs {
		m[s.Key] = s
	}
	return m
}()

// Lookup returns the spec for key.
func Lookup(key string) (Spec, bool) {
	s, ok := specByKey[key]
	return s, ok
}

// IsText reports whether key holds a text-valued kind.
func IsText(key string) bool {
	s, ok := specByKey[key]
	return ok && s.Kind != KindImage
}

// IsImage reports whether key holds an image.
func IsImage(key string) bool {
	s, ok := specByKey[key]
	return ok && s.Kind == KindImage
}

// Defaults returns every key with a non-empty default, for the app's
// getBranding fallbacks.
func Defaults() map[string]string {
	m := map[string]string{}
	for _, s := range Specs {
		if s.Kind != KindImage {
			m[s.Key] = s.Default
		}
	}
	return m
}

// hexColor accepts #rgb / #rrggbb, the only forms the app's theme accepts
// (it does string math on the value).
var hexColor = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

// MaxSize returns the byte cap for key; unknown keys get the image cap so
// forward-compatible clients are not rejected outright.
func MaxSize(key string) int {
	if s, ok := specByKey[key]; ok {
		return s.MaxSize
	}
	return imageMax
}

// Normalize validates a text-valued key's value and returns the canonical
// form to store. An empty value is always valid (it means "unset").
func Normalize(key string, value []byte) ([]byte, error) {
	s, ok := specByKey[key]
	if !ok || s.Kind == KindImage {
		return value, nil
	}
	v := strings.TrimSpace(string(value))
	if v == "" {
		return []byte(""), nil
	}
	switch s.Kind {
	case KindColor:
		if !hexColor.MatchString(v) {
			return nil, fmt.Errorf("%s must be a hex color like #1a2b3c", key)
		}
		return []byte(strings.ToLower(v)), nil
	case KindEnum:
		if !slices.Contains(s.Enum, v) {
			return nil, fmt.Errorf("%s must be one of %s", key, strings.Join(s.Enum, ", "))
		}
		return []byte(v), nil
	case KindJSON:
		// Stored in canonical form (compact, keys sorted) so a value that
		// went through YAML and back compares equal to the original.
		canon, err := CanonicalJSON([]byte(v))
		if err != nil {
			return nil, fmt.Errorf("%s must be JSON", key)
		}
		if check, ok := jsonShapes[key]; ok {
			if err := check(canon); err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
		return canon, nil
	}
	return []byte(v), nil
}

// jsonShapes is what each JSON key must look like; the app reads these
// without further checks, so a value of the wrong shape (an object where a
// list is documented) would crash it rather than be ignored.
var jsonShapes = map[string]func([]byte) error{
	"navLinks":        linkList("label", "url"),
	"socialLinks":     linkList("label", "url"),
	"legalLinks":      linkList("text", "url"),
	"navCta":          linkObject("label", "url"),
	"transcodeLadder": validateTranscodeLadder,
}

func validateTranscodeLadder(b []byte) error {
	var rungs []struct {
		Name    string `json:"name"`
		Codec   string `json:"codec"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		Bitrate int    `json:"bitrate"`
		FPSNum  int    `json:"fpsNum"`
		FPSDen  int    `json:"fpsDen"`
		Preset  *int   `json:"preset"`
		CRF     *int   `json:"crf"`
	}
	if err := json.Unmarshal(b, &rungs); err != nil {
		return fmt.Errorf("must be a JSON array of transcode rungs")
	}
	if len(rungs) > 16 {
		return fmt.Errorf("at most 16 transcode rungs are allowed")
	}
	seen := make(map[string]bool, len(rungs))
	for i, r := range rungs {
		if strings.TrimSpace(r.Name) == "" {
			return fmt.Errorf("rung %d needs a name", i+1)
		}
		if seen[r.Name] {
			return fmt.Errorf("duplicate rung name %q", r.Name)
		}
		seen[r.Name] = true
		switch strings.ToLower(strings.TrimSpace(r.Codec)) {
		case "av1", "h264":
		default:
			return fmt.Errorf("rung %q codec must be av1 or h264", r.Name)
		}
		if r.Width <= 0 || r.Height <= 0 || r.Width > 7680 || r.Height > 4320 {
			return fmt.Errorf("rung %q dimensions must be positive and at most 7680x4320", r.Name)
		}
		if r.Bitrate < 0 || r.Bitrate > 100_000_000 {
			return fmt.Errorf("rung %q bitrate out of range", r.Name)
		}
		if r.FPSNum < 0 || r.FPSDen < 0 || (r.FPSNum > 0) != (r.FPSDen > 0) {
			return fmt.Errorf("rung %q framerate must specify both positive fpsNum and fpsDen, or omit both", r.Name)
		}
		if r.Preset != nil && (*r.Preset < 0 || *r.Preset > 13) {
			return fmt.Errorf("rung %q preset must be between 0 and 13", r.Name)
		}
		if r.CRF != nil && (*r.CRF < 0 || *r.CRF > 63) {
			return fmt.Errorf("rung %q crf must be between 0 and 63", r.Name)
		}
	}
	return nil
}

// linkList accepts a JSON array of objects whose named fields are
// non-empty strings.
func linkList(fields ...string) func([]byte) error {
	return func(b []byte) error {
		var items []map[string]any
		if err := json.Unmarshal(b, &items); err != nil {
			return fmt.Errorf("must be a JSON list of objects")
		}
		for i, item := range items {
			if err := hasStringFields(item, fields); err != nil {
				return fmt.Errorf("item %d %w", i+1, err)
			}
		}
		return nil
	}
}

// linkObject accepts one JSON object whose named fields are non-empty
// strings.
func linkObject(fields ...string) func([]byte) error {
	return func(b []byte) error {
		var item map[string]any
		if err := json.Unmarshal(b, &item); err != nil {
			return fmt.Errorf("must be a JSON object")
		}
		return hasStringFields(item, fields)
	}
}

func hasStringFields(item map[string]any, fields []string) error {
	for _, f := range fields {
		if v, _ := item[f].(string); strings.TrimSpace(v) == "" {
			return fmt.Errorf("needs a %s", f)
		}
	}
	return nil
}

// CanonicalJSON re-serializes a JSON document compactly with object keys
// sorted (encoding/json sorts map keys), so equal documents are byte-equal.
func CanonicalJSON(b []byte) ([]byte, error) {
	var v interface{}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}
