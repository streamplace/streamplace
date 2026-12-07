package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
)

// https://docs.expo.dev/linking/ios-universal-links/
func (a *StreamplaceAPI) HandleAppleAppSiteAssociation(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.CLI.AppleTeamID == "" || a.CLI.AppBundleID == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		appID := a.CLI.AppleTeamID + "." + a.CLI.AppBundleID
		w.Header().Set("Content-Type", "application/json")
		data := map[string]any{
			"applinks": map[string]any{
				"details": []map[string]any{
					{
						"appIDs": []string{appID},
						// iOS evaluates components in order and stops at the first match,
						// so OAuth and API exclusions must come before the catch-all.
						"components": []map[string]any{
							{"/": "/docs/*", "exclude": true},
							{"/": "/api/*", "exclude": true},
							{"/": "/xrpc/*", "exclude": true},
							{"/": "/oauth/*", "exclude": true},
							{"/": "/.well-known/*", "exclude": true},
							{"/": "/app-return/*", "exclude": true},
							{"/": "/login", "?": map[string]string{"code": "?*"}, "exclude": true},
							{"/": "/login", "?": map[string]string{"error": "?*"}, "exclude": true},
							{"/": "/*"},
						},
					},
				},
			},
			"activitycontinuation": map[string]any{
				"apps": []string{appID},
			},
			"webcredentials": map[string]any{
				"apps": []string{appID},
			},
		}
		err := json.NewEncoder(w).Encode(data)
		if err != nil {
			log.Printf("error encoding apple app site association: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}
}

// https://docs.expo.dev/linking/android-app-links/
func (a *StreamplaceAPI) HandleAndroidAssetLinks(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.CLI.AndroidCertFingerprint == "" || a.CLI.AppBundleID == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		data := []map[string]any{
			{
				"relation": []string{"delegate_permission/common.handle_all_urls"},
				"target": map[string]any{
					"namespace":    "android_app",
					"package_name": a.CLI.AppBundleID,
					"sha256_cert_fingerprints": []string{
						a.CLI.AndroidCertFingerprint,
					},
				},
			},
		}
		err := json.NewEncoder(w).Encode(data)
		if err != nil {
			log.Printf("error encoding android asset links: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}
}
