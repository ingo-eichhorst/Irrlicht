// statusline.go provides the HTTP handler for receiving Claude Code's
// statusline JSON. Claude Code is configured (via settings.json's
// statusLine.command) to pipe the statusline payload to a curl that POSTs
// here. The handler extracts rate_limits (subscription quota data only
// available to Claude.ai Pro/Max users) and sends the reading to the session detector.
//
// Statusline JSON shape (Pro/Max account):
//
//	{
//	  "session_id":     "...",
//	  "transcript_path":"/path/to/session.jsonl",
//	  "rate_limits": {
//	    "five_hour": { "used_percentage": 16,    "resets_at": 1778761800 },
//	    "seven_day": { "used_percentage": 14.0,  "resets_at": 1779188400 }
//	  }
//	}
//
// An absent block can be normal for API keys, Bedrock and Vertex. The handler
// passes that on as a report without a quota. An existing reading stays, marked
// as last known, until another sample arrives.
package claudecode

import (
	"net/http"
	"time"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// statuslineNow is a package-level clock the handler uses to stamp incoming
// snapshots. Indirected so tests can pin time deterministically.
var statuslineNow = time.Now

// statuslinePayload models the fields the handler reads from Claude Code's
// statusline JSON. Anything outside `rate_limits` is currently ignored.
type statuslinePayload struct {
	SessionID      string                `json:"session_id"`
	TranscriptPath string                `json:"transcript_path"`
	RateLimits     *statuslineRateLimits `json:"rate_limits,omitempty"`
}

// statuslineRateLimits mirrors the on-the-wire shape Claude Code sends —
// flat `five_hour` / `seven_day` keys (subset of the Codex schema). The
// 7-day percentage often carries floating-point noise (14.000000000000002);
// we keep it as-is and let the UI round.
type statuslineRateLimits struct {
	FiveHour *statuslineWindow `json:"five_hour,omitempty"`
	SevenDay *statuslineWindow `json:"seven_day,omitempty"`
}

type statuslineWindow struct {
	UsedPercentage float64 `json:"used_percentage"`
	ResetsAt       int64   `json:"resets_at"`
}

// StatuslineReceiver validates and publishes a complete statusline update. A nil
// snap is a tick without a rate_limits block.
// The detector implements this so the cache and saved session change together.
type StatuslineReceiver interface {
	ReceiveClaudeStatusline(sessionID, transcriptPath string, snap *session.RateLimitSnapshot) bool
}

// logComponentStatuslineReceiver is the Logger component tag for the
// statusline HTTP handler below.
const logComponentStatuslineReceiver = "statusline-receiver"

// NewStatuslineHandler returns the HTTP handler for
// POST /api/v1/hooks/claudecode/statusline. The handler returns 200 with an
// empty body on success; on bad input or missing transcript_path it returns
// the appropriate 4xx. It acknowledges rejected or untracked updates without
// changing a session. A tracked update is saved and broadcast by the detector.
//
// The returned hookjson.HookHandler is an http.Handler carrying the confiner it
// guards caller-supplied transcript paths with (issue #1390).
//
// gate is the consent check for the "statusline" permission; while not
// granted the payload is dropped with 200. A nil gate means no gating —
// used by tests.
func NewStatuslineHandler(target StatuslineReceiver, gate ConsentGranter, log outbound.Logger) hookjson.HookHandler {
	return hookjson.NewHandler(transcriptConfiner(),
		hookjson.RequireConsent(gate, AdapterName, PermissionKeyStatusline),
		func(consent hookjson.Consent, c *hookjson.PathConfiner, w http.ResponseWriter, r *http.Request) {
			serveStatuslineRequest(target, consent, log, c, w, r)
		})
}

// serveStatuslineRequest is NewStatuslineHandler's request logic, pulled out of
// the returned closure so the constructor reads like its two siblings in
// hooks.go and the branching isn't counted at the closure's extra nesting
// depth.
func serveStatuslineRequest(target StatuslineReceiver, consent hookjson.Consent, log outbound.Logger, confiner *hookjson.PathConfiner, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// The statusline permission covers the feed. Use the confined path to
	// identify the session without opening its transcript (#1466, #1488).
	if !consent.Granted(PermissionKeyStatusline) {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Match the path spelling the hook receiver uses (TestStatuslinePathConfined).
	var payload statuslinePayload
	if !hookjson.DecodeConfined(w, r, log, logComponentStatuslineReceiver, consent, confiner, &payload,
		func(p *statuslinePayload) string { return p.TranscriptPath },
		func(p *statuslinePayload, confined string) { p.TranscriptPath = confined },
	) {
		return
	}
	transcriptPath := payload.TranscriptPath

	sessionID := sessionIDFromTranscriptPath(transcriptPath)
	snap := statuslineToSnapshot(payload.RateLimits)
	accepted := target.ReceiveClaudeStatusline(sessionID, transcriptPath, snap)
	message := "discarded statusline update"
	switch {
	case snap == nil:
		// API-key / Bedrock / Vertex users, or a subscription before its first answer.
		message = "received statusline tick with no rate_limits block"
	case accepted:
		message = "accepted rate-limit snapshot"
	}
	log.LogInfo(logComponentStatuslineReceiver, sessionID, message)
	w.WriteHeader(http.StatusOK)
}

// statuslineToSnapshot converts Claude Code's two-window statusline payload
// into the domain RateLimitSnapshot shape. Returns nil when both windows
// are absent — the API-key / no-subscription case, and also Claude Code
// running against Bedrock or Vertex, neither of which ever sends a
// rate_limits block here.
//
// Mapping:
//   - five_hour → WindowMinutes=300
//   - seven_day → WindowMinutes=10080
//
// SampledAt is derived from statuslineNow() rather than any payload
// timestamp: Claude Code's statusline JSON doesn't carry one, and the
// request landed within the last few hundred milliseconds.
//
// This is one of the two places (codex/parser_ratelimit.go is the other) that
// stamps a RateLimitSnapshot's issue #1994 identity fields: reaching this line at
// all means Claude Code's own statusline hook reported a rate_limits block,
// which is only ever the Anthropic consumer subscription's own reporting —
// session-specific, confirmed evidence, not a guess from the "claude-code"
// adapter name (which core/application/services/quotainherit.go's
// ProviderForSession no longer reads).
func statuslineToSnapshot(rl *statuslineRateLimits) *session.RateLimitSnapshot {
	if rl == nil || (rl.FiveHour == nil && rl.SevenDay == nil) {
		return nil
	}
	snap := &session.RateLimitSnapshot{
		SampledAt:           statuslineNow().Unix(),
		Provider:            session.ProviderAnthropic,
		ObservationSource:   "hook",
		AttributionEvidence: "claude_code_statusline",
		AttributionQuality:  session.AttributionQualityConfirmed,
	}
	if rl.FiveHour != nil {
		snap.Windows = append(snap.Windows, session.RateLimitWindow{
			UsedPercent:   rl.FiveHour.UsedPercentage,
			WindowMinutes: 300,
			ResetsAt:      rl.FiveHour.ResetsAt,
		})
	}
	if rl.SevenDay != nil {
		snap.Windows = append(snap.Windows, session.RateLimitWindow{
			UsedPercent:   rl.SevenDay.UsedPercentage,
			WindowMinutes: 10080,
			ResetsAt:      rl.SevenDay.ResetsAt,
		})
	}
	return snap
}
