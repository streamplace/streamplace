package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	glex "github.com/streamplace/glex/runtime"

	apierrors "stream.place/streamplace/pkg/errors"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
)

const obsStopOnTeleport = "desktop-obs-stop-on-teleport"

func (a *StreamplaceAPI) requireDesktopOBS(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if a.CLI.UpstreamStation == "" {
		apierrors.WriteHTTPNotFound(w, "OBS requests are only available on single-user nodes", nil)
		return false
	}
	return requireDirectOBSRequest(w, r)
}

func (a *StreamplaceAPI) handleOBSStopOnTeleportSetting(w http.ResponseWriter, r *http.Request) {
	if !a.requireDesktopOBS(w, r) {
		return
	}
	var enabled bool
	if r.Method == http.MethodPut {
		var value *bool
		if err := json.NewDecoder(r.Body).Decode(&value); err != nil || value == nil {
			apierrors.WriteHTTPBadRequest(w, "expected an OBS stop-on-teleport setting", err)
			return
		}
		enabled = *value
		if err := a.StatefulDB.PutConfig(obsStopOnTeleport, strconv.AppendBool(nil, enabled)); err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not save the OBS stop-on-teleport setting", err)
			return
		}
	} else {
		config, err := a.StatefulDB.GetConfig(obsStopOnTeleport)
		if err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not read the OBS stop-on-teleport setting", err)
			return
		}
		enabled = config == nil || string(config.Value) != "false"
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(enabled); err != nil {
		log.Error(r.Context(), "could not send the OBS stop-on-teleport setting", "error", err)
	}
}

// Each OBS output polls with the account and start time from its ingest configuration.
func (a *StreamplaceAPI) handleOBSTeleportStop(w http.ResponseWriter, r *http.Request) {
	if !a.requireDesktopOBS(w, r) {
		return
	}
	query := r.URL.Query()
	since, err := time.Parse(time.RFC3339Nano, query.Get("since"))
	if err != nil {
		apierrors.WriteHTTPBadRequest(w, "invalid OBS output start time", err)
		return
	}
	config, err := a.StatefulDB.GetConfig(obsStopOnTeleport)
	if err != nil {
		apierrors.WriteHTTPInternalServerError(w, "could not read the OBS stop-on-teleport setting", err)
		return
	}
	if config != nil {
		if string(config.Value) == "false" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Enabling the setting must not replay a teleport that happened while it was off.
		if config.UpdatedAt.After(since) {
			since = config.UpdatedAt
		}
	}
	dids, err := a.StatefulDB.IndexingDIDs(r.Context())
	if err != nil {
		apierrors.WriteHTTPInternalServerError(w, "could not read the Desktop account", err)
		return
	}
	if len(dids) != 1 || dids[0] != query.Get("did") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ls, err := a.Model.GetLatestLivestreamForRepo(dids[0])
	if err != nil {
		apierrors.WriteHTTPInternalServerError(w, "could not read the Desktop livestream", err)
		return
	}
	if ls != nil && ls.Livestream != nil {
		var rec placestream.Livestream
		if err := glex.DecodeCBOR(*ls.Livestream, &rec); err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not decode the Desktop livestream", err)
			return
		}
		if rec.EndedByTeleport != nil && *rec.EndedByTeleport && rec.EndedAt != nil {
			if ended, err := time.Parse(time.RFC3339Nano, *rec.EndedAt); err == nil && ended.After(since) {
				w.WriteHeader(http.StatusOK)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandleDesktopOBS receives OBS's Get Stream Key navigation in the system browser.
func (a *StreamplaceAPI) HandleDesktopOBS(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.requireDesktopOBS(w, r) {
			return
		}
		a.desktopObsPending.Store(true)
		writeDesktopReturn(ctx, w, "Connect OBS to Streamplace", "Finish connecting OBS in Streamplace Desktop. You can close this window.")
	}
}

// HandleDesktopOBSRequest consumes the pending request once for Desktop's poller.
func (a *StreamplaceAPI) HandleDesktopOBSRequest(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if a.CLI.UpstreamStation == "" {
			apierrors.WriteHTTPNotFound(w, "OBS requests are only available on single-user nodes", nil)
			return
		}
		// No Content while idle, so the steady poll doesn't log as a client error.
		if !a.desktopObsPending.Swap(false) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte("{}")); err != nil {
			log.Error(ctx, "error writing OBS request response", "error", err)
		}
	}
}

func requireDirectOBSRequest(w http.ResponseWriter, r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "none" {
		apierrors.WriteHTTPForbidden(w, "OBS requests must be opened directly", nil)
		return false
	}
	return true
}
