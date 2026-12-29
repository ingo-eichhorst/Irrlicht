// hooks.go provides the HTTP handler for receiving Claude Code hook events.
// The events we install are listed once, in installedHookEvents
// (hookinstaller.go); this comment deliberately does not restate them, because
// the copy that did drifted to six for the whole of #1173's seven-event install
// (#1356). The daemon uses them to surface user-blocking and turn-done state in
// the classifier. The roles worth calling out: PermissionRequest covers
// permission gates (issue #108); PreToolUse on AskUserQuestion / ExitPlanMode
// covers user-input overlays that block the agent before the transcript is
// flushed (issue #307); Stop is the authoritative per-turn done signal
// delivered at true turn end, carrying the final assistant text (issue #1161);
// Notification/idle_prompt reports the agent idle at the prompt about 60 s after
// every turn end (issue #1173). Since #2176 it only attributes a turn that
// already reads waiting to the hook tier; it never makes a finished turn waiting.
package claudecode

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/outbound"
)

// Hook event names. Claude Code fires these; the daemon recognizes only
// these seven and ignores everything else.
//
// The names themselves live in core/domain/session, next to the hook-name →
// SignalKind table that the detector and the replay harness share — neither of
// which may import this package (issue #1320). These are re-exports so
// adapter-side call sites read in adapter terms.
const (
	HookPermissionRequest  = session.HookPermissionRequest
	HookPreToolUse         = session.HookPreToolUse
	HookPostToolUse        = session.HookPostToolUse
	HookPostToolUseFailure = session.HookPostToolUseFailure
	HookPreCompact         = session.HookPreCompact
	// HookStop fires once at true turn end, carrying last_assistant_message.
	// It is the authoritative turn-done signal for claudecode (issue #1161).
	HookStop = session.HookStop
	// HookNotification fires for Claude Code UI notifications, carrying a
	// notification_type discriminator. The daemon acts on the types in
	// notificationTypesDrivingState: the blocking dialogs (issue #1861) mean a
	// human is blocked, while idle_prompt is the agent idle at the prompt after
	// a finished turn (issue #1173) and, since #2176, never changes the state
	// on its own. Every other type is accepted and ignored.
	HookNotification = session.HookNotification
)

// compactTriggerManual is the PreCompact trigger value for a user-invoked
// /compact (as opposed to "auto"). Only manual compaction forces working — an
// auto-compaction fires mid-turn while the session is already working (#657).
const compactTriggerManual = "manual"

// logComponentHookReceiver is the Logger component tag for every log line
// emitted by the hook HTTP handler below.
const logComponentHookReceiver = "hook-receiver"

// transcriptExt is the file extension of a Claude Code transcript. The hook
// receiver confines caller-supplied paths to this extension, and the session id
// is the filename stem once it is stripped.
const transcriptExt = ".jsonl"

// Tool names that suspend the agent waiting for user input. PreToolUse hooks
// must match one of these — anything else is rejected by the handler, even
// if the matcher in settings.json was edited to be broader. Defense-in-depth
// against the matcher being the sole filter.
const (
	toolAskUserQuestion = "AskUserQuestion"
	toolExitPlanMode    = "ExitPlanMode"
)

// hookPayload is the JSON body sent by Claude Code hook events.
// Only the fields used by the handler are decoded; the rest is ignored.
type hookPayload struct {
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path"`
	HookEventName  string          `json:"hook_event_name"`
	ToolName       string          `json:"tool_name"`
	ToolUseID      string          `json:"tool_use_id,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	IsInterrupt    bool            `json:"is_interrupt,omitempty"`
	ToolInput      json.RawMessage `json:"tool_input,omitempty"`
	// Trigger is "manual" or "auto" on PreCompact events (the compaction
	// cause). Empty on other hook events.
	Trigger string `json:"trigger,omitempty"`
	// LastAssistantMessage is the full text of the turn's final assistant
	// message, carried by the Stop hook (issue #1161). Empty on other events.
	LastAssistantMessage string `json:"last_assistant_message,omitempty"`
	// NotificationType is the Notification hook's discriminator (e.g.
	// "idle_prompt", "permission_prompt"). Empty on other events (issue #1173).
	NotificationType string `json:"notification_type,omitempty"`
}

// HookTarget is the interface the handler calls into. Satisfied by
// *services.SessionDetector without importing the services package.
type HookTarget interface {
	HandlePermissionHook(sessionID, transcriptPath, hookEventName string)
	// HandleCompactHook forces a session to working for the duration of a
	// manual /compact, whose compaction window writes nothing to the transcript
	// (#657). trigger is the PreCompact cause ("manual" / "auto").
	HandleCompactHook(sessionID, transcriptPath, trigger string)
	// HandleStopHook records the authoritative turn-done signal from Claude
	// Code's Stop hook (#1161). lastAssistantText is the turn's final assistant
	// text, already display-truncated; waitingCue reports whether that message
	// carried a question or imperative cue (computed from the full text so a cue
	// beyond the display tail still routes the turn to waiting, not ready).
	HandleStopHook(sessionID, transcriptPath, lastAssistantText string, waitingCue bool)
	// HandleIdlePromptHook records the Notification/idle_prompt signal — the
	// agent finished its turn and is idle at the prompt (issue #1173). Since
	// #2176 it adds hook-tier provenance to a turn that already reads waiting
	// and never turns a plain-statement turn into waiting.
	HandleIdlePromptHook(sessionID, transcriptPath string)
	// HandlePermissionPromptHook records the Notification/permission_prompt
	// signal — a blocking dialog is on screen right now (issue #1861). The only
	// hook signal for a dialog that carries no tool name, so it holds
	// SignalPermissionPrompt directly rather than going through the tool-keyed
	// PermissionRequest path. See handleNotificationHook for what retires it.
	//
	// hookName is the wire event name for the synthetic activity the detector
	// dispatches ("Notification" here). The detector method predates this caller
	// — it was added for gemini-cli's identically-named Notification hook
	// (#1717), and the reason it is a dedicated method rather than a
	// session.HookSignal row is precisely that "Notification" means different
	// things per adapter, which a single flat table cannot express.
	HandlePermissionPromptHook(sessionID, transcriptPath, hookName string)
}

// ConsentGranter is the shared consent check every JSON-hook receiver gates on
// (issue #570) — an alias, not a copy, so this adapter and codex cannot drift
// on it (issue #1179). See hookjson for why the HookTarget above is NOT shared
// the same way.
type ConsentGranter = hookjson.ConsentGranter

// sessionIDFromTranscriptPath extracts irrlicht's session ID (the UUID
// filename stem) from a Claude Code transcript path. The hook payload's
// session_id may differ from the transcript filename, so we always derive
// from the path — matching how fswatcher assigns session IDs.
func sessionIDFromTranscriptPath(p string) string {
	if p == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(p), transcriptExt)
}

// NewHookHandler returns the hook receiver for Claude Code hook events
// (PermissionRequest, PostToolUse, PostToolUseFailure), which dispatches them
// to the target. The returned hookjson.HookHandler is an http.Handler carrying
// the confiner it guards caller-supplied transcript paths with (issue #1390).
//
// The handler returns 200 with an empty body for recognized events. For
// PermissionRequest, an empty response means Claude Code shows its normal
// permission prompt (no auto-approve/deny).
//
// markers receives task-estimate markers found in PreToolUse tool inputs
// (#604) — a transport that bypasses the transcript writer, which drops
// mid-task assistant text on claude ≥2.1.162. The marker scan runs for ALL
// tools; the permission dispatch below stays strictly gated to the
// user-input tools — two independent paths, not a relaxation of the gate.
//
// gate is the consent check for the "hooks" permission; while not granted
// the payload is dropped with 200 (so the curl hook stays quiet). A nil
// gate means no gating — used by tests.
func NewHookHandler(target HookTarget, markers MarkerTarget, gate ConsentGranter, log outbound.Logger) hookjson.HookHandler {
	return hookjson.NewHandler(transcriptConfiner(),
		hookjson.RequireConsent(gate, AdapterName, PermissionKeyHooks, PermissionKeyTranscripts),
		func(consent hookjson.Consent, c *hookjson.PathConfiner, w http.ResponseWriter, r *http.Request) {
			serveHookRequest(target, markers, consent, log, c, w, r)
		})
}

// transcriptConfiner returns the confiner this adapter's hook receiver guards
// caller-supplied transcript paths with, rooted in the adapter's own
// agent.Source declaration so it cannot drift from the tree the daemon watches
// (issue #1361).
func transcriptConfiner() *hookjson.PathConfiner {
	return hookjson.ConfinerForSource(Source, runtime.GOOS, transcriptExt)
}

// admitHookRequest applies both consents this receiver needs and records the
// channel receipt between them. It answers the request itself on refusal and
// returns false; a true means the caller may proceed to read the body.
//
// All three steps live here together because their ORDER is the contract, and
// each boundary is load-bearing in a different direction:
//
//   - The "hooks" consent comes first. It authorizes WRITING our entries into
//     the user's settings.json — which is what makes a POST arrive at all.
//   - The receipt is counted between them, so a hooks-granted /
//     transcripts-denied install still reads as a LIVE channel. #1368's
//     liveness watchdog demotes a channel that produces no receipts and
//     releases the holds it placed; counting only fully-granted requests would
//     have it falsely accuse a working install of being dead. See receipt.go
//     for why each later rejection still counts and why a consent-denied
//     request must not.
//   - The "transcripts" consent comes last, and still BEFORE the decode and so
//     before confinement, so a denied session yields a quiet 200 and the path
//     is never resolved on that branch. Dispatching makes the detector open
//     the transcript, so that read needs its own consent: granting "hooks" is
//     not a licence to read the file those entries point at.
//
// codex and copilot have carried the transcripts gate since #1174 and mirror
// each other step for step; claudecode — the receiver the other two were
// modelled on — never got it, so a hook POST reached the detector's open on a
// transcript the user had denied (issue #1466). A hooks-granted /
// transcripts-denied session is not monitored anyway, so dropping the hook
// here is both consent-correct and behaviourally harmless.
//
// Both keys are asked of the receiver's OWN hookjson.Consent (issue #1488), so
// the pair this order is written for is the pair the handler publishes and the
// contract derives — not a second list that could drift from it. A key this
// receiver did not declare answers false, so the drift fails closed rather than
// silently gating on nothing.
func admitHookRequest(consent hookjson.Consent, w http.ResponseWriter) bool {
	if !consent.Granted(PermissionKeyHooks) {
		w.WriteHeader(http.StatusOK)
		return false
	}

	hookjson.ObserveHookReceipt(AdapterName)

	if !consent.Granted(PermissionKeyTranscripts) {
		w.WriteHeader(http.StatusOK)
		return false
	}
	return true
}

// serveHookRequest is NewHookHandler's request logic, pulled out of the
// returned closure so its branching isn't counted at the closure's extra
// nesting depth (go:S3776 — this dropped the reported complexity from 31 to
// within the 15-point budget without changing any behavior).
func serveHookRequest(target HookTarget, markers MarkerTarget, consent hookjson.Consent, log outbound.Logger, confiner *hookjson.PathConfiner, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !admitHookRequest(consent, w) {
		return
	}

	// transcript_path arrives in an HTTP body on a local, unauthenticated
	// endpoint, so it is untrusted: every dispatch below hands it to the
	// detector, which opens it. DecodeConfined reads the body and confines the
	// path in one step, so this receiver cannot reach its payload without
	// having supplied the confiner — and the caller's raw string is overwritten
	// with the confined one, so nothing below can pick it back up (issues
	// #1361, #1389). It has already answered the request when it returns false.
	var payload hookPayload
	if !hookjson.DecodeConfined(w, r, log, logComponentHookReceiver, consent, confiner, &payload,
		func(p *hookPayload) string { return p.TranscriptPath },
		func(p *hookPayload, confined string) { p.TranscriptPath = confined },
	) {
		return
	}
	transcriptPath := payload.TranscriptPath

	// Confinement already rejected an empty or non-.jsonl path, so the only
	// input still reaching this is a basename that is bare ".jsonl" — an empty
	// session id, which nothing downstream can key on.
	sessionID := sessionIDFromTranscriptPath(transcriptPath)
	if sessionID == "" {
		http.Error(w, "bad request: transcript_path has no session id", http.StatusBadRequest)
		return
	}

	dispatch := func() {
		log.LogInfo(logComponentHookReceiver, sessionID,
			fmt.Sprintf("received %s (tool=%s)", payload.HookEventName, payload.ToolName))
		target.HandlePermissionHook(sessionID, payload.TranscriptPath, payload.HookEventName)
	}

	switch payload.HookEventName {
	case HookPermissionRequest, HookPostToolUse, HookPostToolUseFailure:
		dispatch()
	case HookPreCompact:
		handlePreCompactHook(target, log, sessionID, payload)
	case HookPreToolUse:
		handlePreToolUseHook(markers, log, sessionID, payload, dispatch)
	case HookStop:
		handleStopHook(target, log, sessionID, payload)
	case HookNotification:
		handleNotificationHook(target, log, sessionID, payload)
	default:
		// Unrecognized hook event — accept but ignore, counted per name and
		// reported once, in the one place that behaviour is decided for every
		// receiver (issue #1364). The 200 below is unaffected.
		hookjson.IgnoreUnknownEvent(log, logComponentHookReceiver, AdapterName, sessionID, payload.HookEventName)
	}

	w.WriteHeader(http.StatusOK)
}

// handlePreCompactHook processes a PreCompact hook event. A manual /compact
// replaces the context; the compaction window (tens of seconds to minutes)
// writes nothing to the transcript, so without this hook the session stays
// frozen in its pre-compact state instead of showing working (#657). Force
// working now; the compact_boundary then releases it back to ready (#656).
// The installer matches "manual"; the trigger check here is defense-in-depth
// so an auto-compaction (already working, fires mid-turn) never gets a
// spurious working blip.
func handlePreCompactHook(target HookTarget, log outbound.Logger, sessionID string, payload hookPayload) {
	if payload.Trigger == compactTriggerManual {
		log.LogInfo(logComponentHookReceiver, sessionID,
			fmt.Sprintf("received %s (trigger=%s)", payload.HookEventName, payload.Trigger))
		target.HandleCompactHook(sessionID, payload.TranscriptPath, payload.Trigger)
	} else {
		log.LogInfo(logComponentHookReceiver, sessionID,
			fmt.Sprintf("ignored %s (trigger=%q, not manual)", payload.HookEventName, payload.Trigger))
	}
}

// handleStopHook processes a Claude Code Stop hook — the authoritative
// turn-done push delivered at true turn end (#1161). It forwards a turn-done
// signal plus the turn's final assistant text so the classifier decides
// ready-vs-waiting from the same message IsWaitingForUserInput reads, without
// depending on the transcript-tail heuristic (and its codex carve-out).
//
// The forwarded text is display-truncated; the waiting-cue verdict is computed
// from a bounded tail window (WaitingScanWindow) of the FULL message — the same
// window parser.go uses for PendingWaitingCue — so a question or cue sitting
// before the display tail still routes the turn to waiting, while ExtractWaitingCue
// is not fed the whole (possibly very long) turn, where it over-fires.
func handleStopHook(target HookTarget, log outbound.Logger, sessionID string, payload hookPayload) {
	log.LogInfo(logComponentHookReceiver, sessionID,
		fmt.Sprintf("received %s (%d chars of assistant text)", payload.HookEventName, len(payload.LastAssistantMessage)))

	target.HandleStopHook(sessionID, payload.TranscriptPath,
		tailer.TruncateAssistantText(payload.LastAssistantMessage),
		session.ProseIndicatesWaiting(tailer.WaitingScanWindow(payload.LastAssistantMessage)))
}

// handlePreToolUseHook processes a PreToolUse hook event: scans the tool
// input for task-estimate/task-summary markers for ALL tools (#604), then
// dispatches (via dispatch) only for the user-input tools (AskUserQuestion /
// ExitPlanMode) — rejecting anything else even if the settings.json matcher
// was misconfigured to be broader.
func handlePreToolUseHook(markers MarkerTarget, log outbound.Logger, sessionID string, payload hookPayload, dispatch func()) {
	// Marker scan first, for ALL tools (#604): the rules block lets
	// the agent carry its progress marker in a tool input (e.g. the
	// Bash description), and the payload reaches the daemon even
	// when the transcript drops the surrounding prose.
	if markers != nil {
		scanAndIngestMarkers(markers, log, sessionID, payload)
	}
	if payload.ToolName == toolAskUserQuestion || payload.ToolName == toolExitPlanMode {
		dispatch()
	} else {
		log.LogInfo(logComponentHookReceiver, sessionID,
			fmt.Sprintf("ignored PreToolUse for unexpected tool %q", payload.ToolName))
	}
}
