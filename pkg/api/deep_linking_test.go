package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/julienschmidt/httprouter"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
)

func TestHandleAppleAppSiteAssociation(t *testing.T) {
	t.Run("404 when unconfigured", func(t *testing.T) {
		a := StreamplaceAPI{CLI: &config.CLI{}}
		req := httptest.NewRequest(http.MethodGet, "/.well-known/apple-app-site-association", nil)
		rr := httptest.NewRecorder()
		a.HandleAppleAppSiteAssociation(context.Background())(rr, req)
		require.Equal(t, http.StatusNotFound, rr.Code)
	})

	t.Run("excludes oauth and app-return paths before catch-all using modern components", func(t *testing.T) {
		a := StreamplaceAPI{CLI: &config.CLI{
			AppleTeamID: "TEAM123456",
			AppBundleID: "tv.aquareum",
		}}
		req := httptest.NewRequest(http.MethodGet, "/.well-known/apple-app-site-association", nil)
		rr := httptest.NewRecorder()
		a.HandleAppleAppSiteAssociation(context.Background())(rr, req)

		require.Equal(t, http.StatusOK, rr.Code)
		require.Equal(t, "application/json", rr.Header().Get("Content-Type"))

		var body struct {
			Applinks struct {
				Apps    []string `json:"apps"`
				Details []struct {
					AppID      string           `json:"appID"`
					AppIDs     []string         `json:"appIDs"`
					Paths      []string         `json:"paths"`
					Components []map[string]any `json:"components"`
				} `json:"details"`
			} `json:"applinks"`
		}
		require.NoError(t, json.NewDecoder(rr.Body).Decode(&body))
		require.Nil(t, body.Applinks.Apps, "modern AASA format must not mix legacy applinks.apps")
		require.Len(t, body.Applinks.Details, 1)

		detail := body.Applinks.Details[0]
		require.Empty(t, detail.AppID, "modern AASA format must not mix legacy appID")
		require.Empty(t, detail.Paths, "modern AASA format must not mix legacy paths")
		require.Equal(t, []string{"TEAM123456.tv.aquareum"}, detail.AppIDs)
		require.NotEmpty(t, detail.Components)

		// Catch-all must be last so all exclusions take precedence.
		last := detail.Components[len(detail.Components)-1]
		require.Equal(t, "/*", last["/"])
		require.Nil(t, last["exclude"])

		excludedPaths := map[string]bool{}
		excludedLoginQueries := map[string]bool{}
		for _, comp := range detail.Components[:len(detail.Components)-1] {
			require.Equal(t, true, comp["exclude"], "every rule before catch-all should be an exclusion: %v", comp)
			path, _ := comp["/"].(string)
			if q, ok := comp["?"].(map[string]any); ok && path == "/login" {
				for k := range q {
					excludedLoginQueries[k] = true
				}
			} else {
				excludedPaths[path] = true
			}
		}
		for _, required := range []string{"/oauth/*", "/api/*", "/app-return/*", "/docs/*", "/xrpc/*", "/.well-known/*"} {
			require.True(t, excludedPaths[required], "missing AASA exclusion for %s", required)
		}
		require.True(t, excludedLoginQueries["code"], "missing AASA exclusion for /login?code=...")
		require.True(t, excludedLoginQueries["error"], "missing AASA exclusion for /login?error=...")
	})
}

func TestHandleAppReturn(t *testing.T) {
	ctx := context.Background()

	t.Run("501 when app bundle id is unset", func(t *testing.T) {
		a := StreamplaceAPI{CLI: &config.CLI{}}
		router := httprouter.New()
		router.GET("/api/app-return", a.HandleAppReturn(ctx))
		router.GET("/api/app-return/*anything", a.HandleAppReturn(ctx))

		req := httptest.NewRequest(http.MethodGet, "/api/app-return?code=abc&state=xyz", nil)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		require.Equal(t, http.StatusNotImplemented, rr.Code)
	})

	t.Run("serves /api/app-return directly without 301 redirect", func(t *testing.T) {
		a := StreamplaceAPI{CLI: &config.CLI{AppBundleID: "tv.aquareum"}}
		router := httprouter.New()
		router.GET("/api/app-return", a.HandleAppReturn(ctx))
		router.GET("/api/app-return/*anything", a.HandleAppReturn(ctx))

		for _, path := range []string{
			"/api/app-return?code=abc&state=xyz&iss=https://stream.place",
			"/api/app-return/?code=abc&state=xyz&iss=https://stream.place",
		} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)

			require.Equal(t, http.StatusOK, rr.Code, "path %s should not redirect", path)
			require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
			require.Contains(t, rr.Header().Get("Content-Type"), "text/html")

			body := rr.Body.String()
			require.Contains(t, body, `const appBundleId = "tv.aquareum";`)
			require.Contains(t, body, "window.location.replace(target)")
			require.Contains(t, body, "Complete Login")
		}
	})
}
