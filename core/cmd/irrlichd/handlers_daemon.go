package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// handleGetVersion serves the daemon's build version. Frontends use it to
// render `Irrlicht v$VERSION` in their app header without baking the value
// into their own bundle.
func handleGetVersion(version string) http.HandlerFunc {
	type versionResp struct {
		Version string `json:"version"`
	}
	body, _ := json.Marshal(versionResp{Version: version})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, contentTypeJSON)
		w.Write(body)
	}
}

// handleGetAgents serves the registered adapter branding so frontends can look
// up an adapter's display name and icon by `name` instead of hardcoding their
// own switches. The slice mirrors the order configured in main.go's agents;
// frontends should treat ordering as informational only and key by `name`.
func handleGetAgents(allAgents []agent.Agent) http.HandlerFunc {
	type agentEntry struct {
		Name         string `json:"name"`
		DisplayName  string `json:"display_name"`
		IconSVGLight string `json:"icon_svg_light"`
		IconSVGDark  string `json:"icon_svg_dark"`
	}
	entries := make([]agentEntry, 0, len(allAgents))
	for _, a := range allAgents {
		entries = append(entries, agentEntry{
			Name:         a.Identity.Name,
			DisplayName:  a.Identity.DisplayName,
			IconSVGLight: a.Identity.IconSVGLight,
			IconSVGDark:  a.Identity.IconSVGDark,
		})
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headerContentType, contentTypeJSON)
		json.NewEncoder(w).Encode(entries)
	}
}

// publishStatusResp is the shared shape of the GET and PUT
// /api/v1/relay/publish responses: {"enabled":false} when publishing is off,
// otherwise the forwarder's live link state. History says whether the daemon
// sends its history along (#2385).
type publishStatusResp struct {
	Enabled     bool   `json:"enabled"`
	History     *bool  `json:"history,omitempty"`
	URL         string `json:"url,omitempty"`
	State       string `json:"state,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	DaemonID    string `json:"daemonId,omitempty"`
	DaemonLabel string `json:"daemonLabel,omitempty"`
}

// writePublishStatus encodes the controller's current publish state as JSON.
func writePublishStatus(w http.ResponseWriter, controller *relay.PublishController) {
	w.Header().Set(headerContentType, contentTypeJSON)
	enabled, s := controller.Status()
	if !enabled {
		json.NewEncoder(w).Encode(publishStatusResp{Enabled: false})
		return
	}
	history := controller.SharesHistory()
	json.NewEncoder(w).Encode(publishStatusResp{
		Enabled:     true,
		History:     &history,
		URL:         s.URL,
		State:       s.State,
		LastError:   s.LastError,
		DaemonID:    s.DaemonID,
		DaemonLabel: s.DaemonLabel,
	})
}

// handleGetPublishStatus serves the daemon → relay forwarder's live link state
// so the macOS app can show a publish-connection indicator (issue #718). The
// forwarder runs only while publishing is enabled; when it is off the controller
// reports {"enabled":false}.
func handleGetPublishStatus(controller *relay.PublishController) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writePublishStatus(w, controller)
	}
}

// handlePutPublishStatus reconfigures publishing on the running daemon (issue
// #722): the macOS app PUTs {enabled,url,token,history} when its publish settings
// change instead of relaunching the daemon. Apply is idempotent, so the app can POST on
// every nudge. Responds with the resulting status (same shape as GET) so the
// caller sees the effect immediately. Registered loopback-only in startup_http.go — it
// mutates forwarder config and carries the relay token in its body.
//
// A body without "history" leaves that switch as it is: an app from before #2385
// must not turn sharing on again. A value that is neither true nor false means
// off; the response says what holds.
func handlePutPublishStatus(controller *relay.PublishController) http.HandlerFunc {
	type publishConfigReq struct {
		Enabled bool            `json:"enabled"`
		URL     string          `json:"url"`
		Token   string          `json:"token"`
		History json.RawMessage `json:"history"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		var req publishConfigReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		cfg := relay.PublishConfig{Enabled: req.Enabled, URL: req.URL, Token: req.Token}
		if req.History != nil {
			cfg.History = controller.HistoryChoice(string(req.History))
		}
		controller.Apply(cfg)
		writePublishStatus(w, controller)
	}
}

func handleGetState(repo outbound.SessionRepository) http.HandlerFunc {
	type sessionEntry struct {
		ID                 string  `json:"id"`
		ProjectName        string  `json:"projectName,omitempty"`
		State              string  `json:"state"`
		Model              string  `json:"model,omitempty"`
		ContextUtilization float64 `json:"contextUtilization"`
		TotalTokens        int64   `json:"totalTokens"`
	}

	// One count per canonical state. ErrorCount joins the other three in #1801:
	// without it an errored session was counted in SessionCount and in none of
	// the buckets, so the parts stopped summing to the whole and a red session
	// was invisible in every aggregate. TestStateEndpoint_CountsEveryCanonicalState
	// pins that this list keeps pace with session.CanonicalStates().
	type stateResponse struct {
		Sessions     []sessionEntry `json:"sessions"`
		SessionCount int            `json:"sessionCount"`
		WorkingCount int            `json:"workingCount"`
		WaitingCount int            `json:"waitingCount"`
		ReadyCount   int            `json:"readyCount"`
		ErrorCount   int            `json:"errorCount"`
		LastUpdated  string         `json:"lastUpdated"`
	}

	return func(w http.ResponseWriter, r *http.Request) {
		sessions, err := repo.ListAll()
		if err != nil {
			http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
			return
		}

		entries := make([]sessionEntry, 0, len(sessions))
		// Tally into a map rather than a switch (#1801). A switch over the
		// state constants is an enumeration that reads as complete and goes
		// silently incomplete the next time the vocabulary grows — which is
		// precisely how `error` came to be dropped here. Counting by key can't.
		byState := map[string]int{}
		for _, s := range sessions {
			var ctxUtil float64
			var totalTokens int64
			if s.Metrics != nil {
				ctxUtil = s.Metrics.ContextUtilization
				totalTokens = s.Metrics.TotalTokens
			}
			model := s.Model
			if s.Metrics != nil && s.Metrics.ModelName != "" && s.Metrics.ModelName != "unknown" {
				model = s.Metrics.ModelName
			}
			entries = append(entries, sessionEntry{
				ID:                 s.SessionID,
				ProjectName:        s.ProjectName,
				State:              s.State,
				Model:              model,
				ContextUtilization: ctxUtil,
				TotalTokens:        totalTokens,
			})
			byState[s.State]++
		}

		resp := stateResponse{
			Sessions:     entries,
			SessionCount: len(sessions),
			WorkingCount: byState[session.StateWorking],
			WaitingCount: byState[session.StateWaiting],
			ReadyCount:   byState[session.StateReady],
			ErrorCount:   byState[session.StateError],
			LastUpdated:  time.Now().UTC().Format(time.RFC3339),
		}

		w.Header().Set(headerContentType, contentTypeJSON)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		enc.Encode(resp)
	}
}

// handleDiagnosticsBundle serves the diagnostics bundle (#736) as a gzip+tar
// download. Must be wrapped in localhostOnly by the caller — the bundle carries
// session paths and (pre-redaction) process argv. The bundle is bounded, so it
// builds in memory: a build failure returns a clean 500 rather than a truncated
// download.
func handleDiagnosticsBundle(svc *services.DiagnosticsService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		if err := svc.WriteBundle(&buf); err != nil {
			http.Error(w, "failed to build diagnostics bundle", http.StatusInternalServerError)
			return
		}
		w.Header().Set(headerContentType, "application/gzip")
		w.Header().Set("Content-Disposition",
			fmt.Sprintf(`attachment; filename="irrlicht-diag-%s.tar.gz"`, fileSafe(Version)))
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		_, _ = w.Write(buf.Bytes())
	}
}

// fileSafe makes a version string safe for use in a download filename.
func fileSafe(s string) string {
	if s == "" {
		return "unknown"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, s)
}
