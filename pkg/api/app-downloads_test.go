package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/julienschmidt/httprouter"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
)

func TestRegexStreamplace(t *testing.T) {
	tests := []struct {
		filename       string
		shouldMatch    bool
		expectedGroups []string
	}{
		{"streamplace-v1.2.3-abcdef-foo-bar.txt", true, []string{"", "v1.2.3", "-abcdef", "foo", "bar", "", "txt"}},
		{"streamplace-v1.0.0-123456-hello-world.csv", true, []string{"", "v1.0.0", "-123456", "hello", "world", "", "csv"}},
		{"streamplace-v2.5.1-abc123-done-done.xml", true, []string{"", "v2.5.1", "-abc123", "done", "done", "", "xml"}},
		{"streamplace-v3.2.1-xyz-abc.json", true, []string{"", "v3.2.1", "", "xyz", "abc", "", "json"}},
		{"streamplace-v3.2.1-nohash-xyz.json", true, []string{"", "v3.2.1", "", "nohash", "xyz", "", "json"}},
		{"streamplace-v10.2.10-abc123-linux-amd64.json", true, []string{"", "v10.2.10", "-abc123", "linux", "amd64", "", "json"}},
		{"streamplace-v10.2.10-darwin-arm64.json", true, []string{"", "v10.2.10", "", "darwin", "arm64", "", "json"}},
		{"streamplace-desktop-v3.2.1-nohash-xyz.json", true, []string{"-desktop", "v3.2.1", "", "nohash", "xyz", "", "json"}},
		{"streamplace-desktop-v10.2.10-abc123-linux-amd64.json", true, []string{"-desktop", "v10.2.10", "-abc123", "linux", "amd64", "", "json"}},
		{"streamplace-desktop-v10.2.10-darwin-arm64.json", true, []string{"-desktop", "v10.2.10", "", "darwin", "arm64", "", "json"}},
		{"streamplace-desktop-v0.1.3-5742a5a4-windows-amd64.1cbc2208decb3e55c7aea7320258aa36e3297f18.nupkg", true, []string{"-desktop", "v0.1.3", "-5742a5a4", "windows", "amd64", "1cbc2208decb3e55c7aea7320258aa36e3297f18", "nupkg"}},
		{"streamplace-123-abc.txt", false, nil},
		{"streamplace-v1.2.3-abc.txt", false, nil},
	}

	for _, test := range tests {
		t.Run(test.filename, func(t *testing.T) {
			match := re.FindStringSubmatch(test.filename)
			if test.shouldMatch {
				require.NotNil(t, match, "Expected match for filename %s", test.filename)
				require.Len(t, match, len(test.expectedGroups)+1)
				for i, expected := range test.expectedGroups {
					require.Equal(t, expected, match[i+1])
				}
			} else {
				require.Nil(t, match, "Expected no match for filename %s", test.filename)
			}
		})
	}
}

func TestRegexInput(t *testing.T) {
	tests := []struct {
		filename       string
		shouldMatch    bool
		expectedGroups []string
	}{
		{"streamplace-foo-bar.txt", true, []string{"", "foo", "bar", "txt"}},
		{"streamplace-abc-def.csv", true, []string{"", "abc", "def", "csv"}},
		{"streamplace-desktop-x-y.xml", true, []string{"-desktop", "x", "y", "xml"}},
		{"streamplace-desktop-hello-world.json", true, []string{"-desktop", "hello", "world", "json"}},
		{"streamplace-foo.txt", false, nil},
		{"streamplace-foo-bar-baz.txt", false, nil},
		{"streamplacefoo-bar.txt", false, nil},
		{"streamplace-foo-bar.", false, nil},
	}

	for _, test := range tests {
		t.Run(test.filename, func(t *testing.T) {
			match := inputRe.FindStringSubmatch(test.filename)
			if test.shouldMatch {
				require.NotNil(t, match)
				require.Len(t, match, len(test.expectedGroups)+1)
				for i, expected := range test.expectedGroups {
					require.Equal(t, expected, match[i+1])
				}
			} else {
				require.Nil(t, match)
			}
		})
	}
}

func TestDownloadRedirects(t *testing.T) {
	pds := "https://pds.example.com"
	did := "did:plc:rbvrr34edl5ddpuwcubjiost"
	cli := &config.CLI{ReleasePDS: pds, ReleaseDID: did}

	nodeArtifacts := []map[string]any{
		blobEntry("streamplace-v0.13.13-linux-amd64.tar.gz", "bafkreilinuxamd64"),
		blobEntry("streamplace-v0.13.13-linux-arm64.tar.gz", "bafkreilinuxarm64"),
		blobEntry("streamplace-v0.13.13-darwin-amd64.tar.gz", "bafkreidarwinamd64"),
		blobEntry("streamplace-v0.13.13-darwin-arm64.tar.gz", "bafkreidarwinarm64"),
		blobEntry("streamplace-v0.13.13-windows-amd64.zip", "bafkreiwinamd64"),
	}
	desktopArtifacts := []map[string]any{
		blobEntry("streamplace-desktop-v0.13.13-windows-amd64.exe", "bafkreideskwinexe"),
		blobEntry("streamplace-desktop-v0.13.13-darwin-amd64.dmg", "bafkreideskdaramd64dmg"),
		blobEntry("streamplace-desktop-v0.13.13-darwin-arm64.dmg", "bafkreideskdararm64dmg"),
		blobEntry("streamplace-desktop-v0.13.13-darwin-amd64.zip", "bafkreideskdaramd64zip"),
		blobEntry("streamplace-desktop-v0.13.13-darwin-arm64.zip", "bafkreideskdararm64zip"),
		blobEntry("streamplace-desktop-v0.13.13-linux-amd64.AppImage", "bafkreidesklinamd64app"),
		blobEntry("streamplace-desktop-v0.13.13-linux-arm64.AppImage", "bafkreidesklinarm64app"),
	}

	records := map[string]any{
		"software.release.channel/streamplace:latest": map[string]any{
			"version": map[string]any{"uri": fmt.Sprintf("at://%s/software.release.version/streamplace:v0.13.13", did), "cid": "cidv1"},
		},
		"software.release.version/streamplace:v0.13.13": map[string]any{
			"manifest": map[string]any{"uri": fmt.Sprintf("at://%s/software.release.manifest/3n5node", did), "cid": "cidm1"},
		},
		"software.release.manifest/3n5node": map[string]any{
			"artifacts": nodeArtifacts,
		},
		"software.release.channel/streamplace-desktop:latest": map[string]any{
			"version": map[string]any{"uri": fmt.Sprintf("at://%s/software.release.version/streamplace-desktop:v0.13.13", did), "cid": "cidv2"},
		},
		"software.release.version/streamplace-desktop:v0.13.13": map[string]any{
			"manifest": map[string]any{"uri": fmt.Sprintf("at://%s/software.release.manifest/3n5desk", did), "cid": "cidm2"},
		},
		"software.release.manifest/3n5desk": map[string]any{
			"artifacts": desktopArtifacts,
		},
	}

	queryReleasePDS = func(ctx context.Context, rawURL string) (io.ReadCloser, error) {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		key := fmt.Sprintf("%s/%s", u.Query().Get("collection"), u.Query().Get("rkey"))
		val, ok := records[key]
		if !ok {
			return nil, fmt.Errorf("record not found: %s", key)
		}
		bs, err := json.Marshal(map[string]any{"uri": "at://" + did + "/" + key, "cid": "cid", "value": val})
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(bs)), nil
	}
	defer func() { queryReleasePDS = queryReleasePDSReal }()

	tests := []struct {
		in  string
		cid string
	}{
		{"streamplace-linux-amd64.tar.gz", "bafkreilinuxamd64"},
		{"streamplace-linux-arm64.tar.gz", "bafkreilinuxarm64"},
		{"streamplace-darwin-amd64.tar.gz", "bafkreidarwinamd64"},
		{"streamplace-darwin-arm64.tar.gz", "bafkreidarwinarm64"},
		{"streamplace-windows-amd64.zip", "bafkreiwinamd64"},
		{"streamplace-desktop-windows-amd64.exe", "bafkreideskwinexe"},
		{"streamplace-desktop-darwin-amd64.dmg", "bafkreideskdaramd64dmg"},
		{"streamplace-desktop-darwin-arm64.dmg", "bafkreideskdararm64dmg"},
		{"streamplace-desktop-darwin-amd64.zip", "bafkreideskdaramd64zip"},
		{"streamplace-desktop-darwin-arm64.zip", "bafkreideskdararm64zip"},
		{"streamplace-desktop-linux-amd64.AppImage", "bafkreidesklinamd64app"},
		{"streamplace-desktop-linux-arm64.AppImage", "bafkreidesklinarm64app"},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			a := StreamplaceAPI{CLI: cli, Model: &model.DBModel{}}
			handler := a.HandleAppDownload(context.Background())

			req := httptest.NewRequest("GET", "/dl/latest/"+tt.in, nil)
			rr := httptest.NewRecorder()
			handler(rr, req, httprouter.Params{})

			result := rr.Result()
			require.Equal(t, http.StatusTemporaryRedirect, result.StatusCode)
			loc, err := result.Location()
			require.NoError(t, err)
			expected := fmt.Sprintf("%s/xrpc/com.atproto.sync.getBlob?cid=%s&did=%s", pds, tt.cid, url.QueryEscape(did))
			require.Equal(t, expected, loc.String())
		})
	}
}

func blobEntry(fileName, cid string) map[string]any {
	return map[string]any{
		"$type":    "software.release.defs#blobArtifact",
		"fileName": fileName,
		"blob": map[string]any{
			"ref":  map[string]any{"$link": cid},
			"size": 1024,
		},
	}
}
