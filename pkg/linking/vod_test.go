package linking

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func TestVODBootInjection(t *testing.T) {
	linker, err := NewLinker(context.Background(), []byte(`<html><head><!-- sp-head --><!-- /sp-head --></head><body><div id="root"></div></body></html>`), nil, nil)
	require.NoError(t, err)
	payload := &VODBootPayload{Manifest: map[string]string{"uri": "</script><script>alert('x')</script>&\u2028"}, Starter: &VODStarter{Video: VODStarterVideo{Track: "1"}}}
	data, err := VODData(payload)
	require.NoError(t, err)
	page := linker.Page(nil)
	require.Equal(t, page, linker.InsertVODBoot(page, data), "no boot scripts: page unchanged")
	require.NoError(t, linker.LoadVODBoot(fstest.MapFS{}))
	require.False(t, linker.HasVODBoot())
	scripts, err := json.Marshal(vodBootScripts{Boot: "window.booted=true;", Engine: "/_expo/static/js/web/vod-engine-test.js"})
	require.NoError(t, err)
	require.NoError(t, linker.LoadVODBoot(fstest.MapFS{"_expo/static/js/web/vod-boot.json": &fstest.MapFile{Data: scripts}}))
	require.True(t, linker.HasVODBoot())
	out := string(linker.InsertVODBoot(page, data))
	require.Contains(t, out, `<body><div id="sp-vod-boot" data-engine="/_expo/static/js/web/vod-engine-test.js"><video playsinline></video></div><script id="sp-vod-manifest" type="application/json">`)
	require.Contains(t, out, `\u003c/script\u003e`)
	require.NotContains(t, out, `<script>alert`)
	require.Contains(t, out, `\u0026\u2028`)
	require.Contains(t, out, `<script id="sp-vod-starter" type="application/json">{"video":{"track":"1","key":null,"rest":null}}</script>`)
	require.Less(t, strings.Index(out, "window.booted=true;"), strings.Index(out, `id="root"`))
	payload.Starter = nil
	data, err = VODData(payload)
	require.NoError(t, err)
	require.NotContains(t, string(linker.InsertVODBoot(page, data)), "sp-vod-starter")

	noBody, err := NewLinker(context.Background(), []byte(`<html><head><!-- sp-head --><!-- /sp-head --></head></html>`), nil, nil)
	require.NoError(t, err)
	require.Error(t, noBody.LoadVODBoot(fstest.MapFS{"_expo/static/js/web/vod-boot.json": &fstest.MapFile{Data: scripts}}))
}
