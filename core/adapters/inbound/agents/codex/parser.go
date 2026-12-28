package codex

import (
	"strings"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/pkg/transcript"
)

// assistantContentContainsBlock returns true when a single `text` /
// `output_text` content block contains both openTag and closeTag, with
// closeTag appearing after openTag. Bypasses tailer.ExtractAssistantText's
// 200-rune tail truncation, which would drop the leading tag.
func assistantContentContainsBlock(raw map[string]interface{}, openTag, closeTag string) bool {
	if arr, ok := raw["content"].([]interface{}); ok && codexBlockHasOpenClose(arr, openTag, closeTag) {
		return true
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if arr, ok := msg["content"].([]interface{}); ok && codexBlockHasOpenClose(arr, openTag, closeTag) {
			return true
		}
	}
	return false
}

// codexBlockHasOpenClose reports whether any `text` / `output_text` content
// block in arr contains openTag followed later (within the same block) by closeTag.
func codexBlockHasOpenClose(arr []interface{}, openTag, closeTag string) bool {
	for _, item := range arr {
		block, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		bt, _ := block["type"].(string)
		if bt != "text" && bt != "output_text" {
			continue
		}
		text, _ := block["text"].(string)
		openIdx := strings.Index(text, openTag)
		if openIdx < 0 {
			continue
		}
		if strings.Contains(text[openIdx+len(openTag):], closeTag) {
			return true
		}
	}
	return false
}

// Parser implements tailer.TranscriptParser for OpenAI Codex transcripts.
// Codex uses top-level "role" fields on "message" events and separate
// "function_call" / "function_call_output" events for tool calls.
//
// The parser is stateful: it tracks the last seen total_token_usage so it can
// emit per-turn delta contributions rather than cumulative totals.
type Parser struct {
	// cursor tracks the last committed cumulative total from total_token_usage.
	// Deltas (current − cursor) are emitted as PerTurnContribution.
	cursor tailer.UsageBreakdown
}

// ParseLine parses a Codex JSONL line into a normalized ParsedEvent.
func (p *Parser) ParseLine(raw map[string]interface{}) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{
		Timestamp: tailer.ParseTimestamp(raw),
	}

	eventType := ""
	if et, ok := raw["type"].(string); ok {
		eventType = et
	}

	// Session header: {"id": "...", "timestamp": "..."} — no type field.
	if eventType == "" {
		ev.Skip = true
		return ev
	}

	// State records: {"record_type": "state"} — skip.
	if _, ok := raw["record_type"]; ok && eventType != "message" {
		ev.Skip = true
		return ev
	}

	// Reasoning events — skip but extract nothing.
	if eventType == "reasoning" {
		ev.Skip = true
		return ev
	}

	ev.CWD = transcript.ExtractCWDFromLine(raw)

	// Model/token extraction from payload-wrapped events.
	var cumBreakdown *tailer.UsageBreakdown
	ev.ModelName, ev.ContextWindow, ev.Tokens, cumBreakdown = extractCodexMetadata(raw)

	applyCodexRateLimit(eventType, raw, ev)
	p.applyCumulativeContribution(cumBreakdown, ev)

	// Map event types to normalized forms.
	applyCodexEventType(eventType, raw, ev)

	return ev
}

// applyCodexRateLimit sets ev.RateLimit from a token_count event_msg's
// payload.rate_limits. Lives on event_msg.payload.rate_limits and is emitted
// on every API turn (clean cadence — no zero-delta noise like Claude Code's
// statusline). Other event types either don't carry the block or carry stale
// duplicates, so this is a no-op for them.
func applyCodexRateLimit(eventType string, raw map[string]interface{}, ev *tailer.ParsedEvent) {
	if eventType != "event_msg" {
		return
	}
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return
	}
	if pt, _ := payload["type"].(string); pt == "token_count" {
		ev.RateLimit = extractCodexRateLimits(payload, ev.Timestamp)
	}
}

// applyCumulativeContribution emits a PerTurnContribution when cumulative
// usage advances (monotonic delta relative to p.cursor), and advances the
// cursor to the new cumulative total. No-op when cumBreakdown is nil (event
// carried no total_token_usage) or the delta is zero.
func (p *Parser) applyCumulativeContribution(cumBreakdown *tailer.UsageBreakdown, ev *tailer.ParsedEvent) {
	if cumBreakdown == nil {
		return
	}
	// Split the growth of the whole prompt (net input plus cached) rather than
	// diffing each bucket. A cursor persisted before cached_input_tokens was
	// read (#2233) holds the whole prompt in Input and 0 in CacheRead; bucket
	// diffs against it would drop new input and count old cached tokens again.
	prompt := max(0, cumBreakdown.Input+cumBreakdown.CacheRead-p.cursor.Input-p.cursor.CacheRead)
	cached := min(prompt, max(0, cumBreakdown.CacheRead-p.cursor.CacheRead))
	delta := tailer.UsageBreakdown{
		Input:     prompt - cached,
		Output:    max(0, cumBreakdown.Output-p.cursor.Output),
		CacheRead: cached,
	}
	if delta.Input > 0 || delta.Output > 0 || delta.CacheRead > 0 {
		ev.Contribution = &tailer.PerTurnContribution{
			Model: ev.ModelName,
			Usage: delta,
		}
		p.cursor = *cumBreakdown
	}
	ev.CumulativeTokens = ev.Tokens
}

// applyCodexEventType dispatches on the event's top-level "type" and mutates
// ev accordingly, setting ev.Skip for anything that carries no observable
// signal. Split out of ParseLine so each case's own nested lookups don't
// compound that function's cognitive complexity.
func applyCodexEventType(eventType string, raw map[string]interface{}, ev *tailer.ParsedEvent) {
	switch eventType {
	case "message":
		if !parseCodexMessage(raw, ev) {
			ev.Skip = true
		}

	case "response_item":
		applyCodexResponseItem(raw, ev)

	case "function_call":
		if !parseCodexFunctionCall(raw, ev) {
			ev.Skip = true
		}

	case "function_call_output":
		parseCodexFunctionCallOutput(raw, ev)

	case "event_msg":
		// Most event_msg payloads are metadata (token_count, task_started,
		// exec_command_*) that we skip. Two payloads signal a turn boundary
		// and must be emitted as `turn_done` so IsAgentDone() fires via the
		// primary path: `task_complete` (the canonical "turn finished" signal)
		// and `turn_aborted` (the turn was cancelled via ESC or errored
		// mid-flight — Codex emits it *instead of* task_complete, so without
		// it an interrupted turn never settles and the session sticks in
		// `working` until the process exits or an idle sweep fires).
		//
		// Treating task_complete as terminal also prevents flicker: codex
		// falls into the assistant_message fallback otherwise and
		// flickers working→ready→working every time the agent writes an
		// intermediate assistant message before calling a tool (typical at
		// the start of a turn).
		//
		// #1800 reads turn_aborted's `reason`, which the parser previously
		// ignored entirely: an errored abort and a user ESC produced a
		// byte-identical event, so a failed turn settled green. The turn
		// boundary itself is unchanged — both still emit `turn_done` — and
		// only the failure detail is added.
		if codexEventMsgIsTurnDone(raw) {
			ev.EventType = "turn_done"
			ev.SessionError = codexAbortError(raw)
		} else {
			ev.Skip = true
		}

	case "session_meta", "turn_context":
		// session_meta.payload.cli_version carries the Codex CLI version (e.g.
		// "0.137.0"). Capture it before skipping — the tailer applies metadata
		// from Skip=true events too.
		if v, ok := codexAgentVersion(raw); ok {
			ev.AgentVersion = v
		}
		ev.Skip = true

	default:
		ev.Skip = true
	}
}

// applyCodexResponseItem handles the "response_item" case: unlike
// function_call/message, its payload is nested one level down, so the lookup
// is split out of applyCodexEventType's switch (go:S3776).
func applyCodexResponseItem(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok || !parseCodexResponseItem(payload, ev) {
		ev.Skip = true
	}
}

// codexEventMsgIsTurnDone reports whether an event_msg payload signals a turn
// boundary (task_complete or turn_aborted) — see applyCodexEventType's
// "event_msg" case for the full rationale.
func codexEventMsgIsTurnDone(raw map[string]interface{}) bool {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return false
	}
	pt, _ := payload["type"].(string)
	return pt == "task_complete" || pt == "turn_aborted"
}

// codexAbortReasonInterrupted is the only value any committed codex fixture
// carries on turn_aborted. Measured, not assumed — across all 48 recorded
// codex transcripts there are exactly 4 turn_aborted events and all 4 read
// "interrupted":
//
//	find replaydata/agents/codex -name transcript.jsonl -print0 | xargs -0 cat \
//	  | jq -r 'select(.type=="event_msg" and .payload.type=="turn_aborted") | .payload.reason' \
//	  | sort | uniq -c
//	   4 interrupted
//
// Corroborated against a much larger INDEPENDENT corpus — the developer's own
// ~/.codex history, which is not fixture data and was never curated for this:
//
//	find ~/.codex/sessions -name '*.jsonl' | wc -l          → 327
//	(same jq over those 327 files)                          → 47 interrupted
//
// 51 aborts across two unrelated corpora, one value. So "interrupted" is not a
// fixture artefact.
//
// It means the USER pressed ESC. That is not a failure, and #1798's
// SessionError doc is explicit that a deliberate cancel must not turn a
// session red.
const codexAbortReasonInterrupted = "interrupted"

// codexAbortError reports the session-level failure a turn boundary carries,
// or nil when the turn ended normally.
//
// THE HONEST STATE OF THIS ADAPTER, recorded rather than papered over: codex
// has no recorded provider-error fixture at all. There is no `stream_error`
// event anywhere in the repository (`rg -uuu stream_error replaydata/` → 0
// matches, hidden and gitignored files included), and the only turn_aborted
// reason ever recorded is a user ESC. So the branch below that produces an
// error is exercised by hand-built unit fixtures only, and says so; its cell
// (replaydata/agents/codex/scenarios/2-14_turn-aborted-by-error) is frozen
// applicable:false for want of an OpenAI-side 5xx injector.
//
// What that costs, and why the branch still ships: reading `reason` is what
// makes an errored abort DISTINGUISHABLE from an ESC at all. Without it the
// two are the same event and the distinction can never be made, recording or
// no recording. With it, the day a recording exists the mapping is already
// there — and until then the ESC path, which IS recorded, is pinned by
// TestParser_TurnAbortedInterrupted_IsNotASessionError.
//
// An UNRECOGNIZED reason reports an error rather than nothing. codex is free
// to add values, and "an abort we cannot explain" is closer to a failure than
// to a clean finish; the alternative — treating every unknown reason as a
// normal turn end — is the silent-green outcome the fourth state exists to
// prevent.
//
// THERE IS DELIBERATELY NO ALLOWLIST OF KNOWN REASONS, and that is what makes
// the paragraph above safe to write without codex's own enum in hand. Only one
// value is named in this file — "interrupted", the one measured 51 times above
// — and everything else falls through to the error branch. An allowlist would
// need the real TurnAbortReason variants, and I could not establish them:
// codex 0.148.0 ships as a native binary with no source, and while its string
// table does contain the bare literals "error" and "timeout" alongside
// "interrupted", the strings are concatenated into one blob with no recoverable
// adjacency, so there is no way to tell a serde variant from any other use of
// those extremely common words. UNVERIFIED, therefore, and deliberately not
// relied on: the hand-built fixtures below use reason:"error" as a
// REPRESENTATIVE non-interrupted value, not as a claim about the enum.
//
// task_complete carries no reason and returns nil, which is the whole of the
// clean path.
func codexAbortError(raw map[string]interface{}) *tailer.SessionError {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return nil
	}
	if pt, _ := payload["type"].(string); pt != "turn_aborted" {
		return nil
	}
	reason, _ := payload["reason"].(string)
	if reason == codexAbortReasonInterrupted {
		return nil
	}
	return &tailer.SessionError{
		// Terminal: codex emits turn_aborted INSTEAD OF task_complete, so the
		// turn is over. It records no retry ladder — no attempt counter, no
		// delay — anywhere in the corpus, so ErrorPhaseRetrying is
		// unreachable for this adapter rather than unimplemented.
		Phase: tailer.ErrorPhaseTerminal,
		Class: "aborted",
		// The reason is the only thing codex says about the abort; there is
		// no message field on this payload. Carried verbatim rather than
		// prettified so a value codex adds tomorrow reaches the user as
		// codex's own word for it.
		Message: codexAbortMessage(reason),
	}
}

// codexAbortMessage renders the abort reason as display prose. An empty
// reason — a turn_aborted with the field absent, which no fixture shows but
// the payload permits — must not render as an empty error line.
func codexAbortMessage(reason string) string {
	if reason == "" {
		return "turn aborted (no reason reported)"
	}
	return "turn aborted: " + reason
}

// codexAgentVersion extracts payload.cli_version from a session_meta /
// turn_context event, if present.
func codexAgentVersion(raw map[string]interface{}) (string, bool) {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return "", false
	}
	v, ok := payload["cli_version"].(string)
	return v, ok
}

// scanCodexTaskEstimate scans the FULL assistant text blocks for the
// task-estimate marker (issue #558) and sets ev.TaskEstimate to the latest
// valid one. It walks the same two content paths as ExtractAssistantText
// (top-level content[] and message.content[]) but over the untruncated text —
// AssistantText keeps only the last 200 runes and would lose early markers.
func scanCodexTaskEstimate(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	if arr, ok := raw["content"].([]interface{}); ok {
		scanCodexTaskEstimateBlocks(arr, ev)
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if arr, ok := msg["content"].([]interface{}); ok {
			scanCodexTaskEstimateBlocks(arr, ev)
		}
	}
}

// scanCodexTaskEstimateBlocks scans one content array for task-estimate /
// task-summary markers. Split out of scanCodexTaskEstimate (go:S3776) since
// it walks both the top-level content[] and message.content[] paths.
func scanCodexTaskEstimateBlocks(arr []interface{}, ev *tailer.ParsedEvent) {
	for _, item := range arr {
		block, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		bt, _ := block["type"].(string)
		if bt != "text" && bt != "output_text" {
			continue
		}
		text, ok := block["text"].(string)
		if !ok {
			continue
		}
		applyCodexTaskEstimateMarkers(text, ev)
	}
}

// applyCodexTaskEstimateMarkers scans a single text block for the
// task-estimate and task-summary markers and applies whichever are found.
func applyCodexTaskEstimateMarkers(text string, ev *tailer.ParsedEvent) {
	if est := tailer.ScanTaskEstimate(text, ev.Timestamp); est != nil {
		ev.TaskEstimate = est
	}
	if s := tailer.ScanTaskSummary(text, ev.Timestamp); s != nil {
		ev.TaskSummary = s
	}
}

func parseCodexMessage(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	role, _ := raw["role"].(string)
	switch role {
	case "assistant":
		ev.EventType = "assistant_message"
		full := tailer.ExtractAssistantFullText(raw)
		ev.AssistantText = tailer.TruncateAssistantText(full)
		// Execution-confidence sample (#737) from the FULL text, never the display tail.
		ev.Hedge = session.MeasureHedging(full)
		// issue #1159: mirror the claudecode fix (#1150). The prose waiting
		// heuristics see only the tail-truncated AssistantText, so a cue or
		// question sitting before the trailing 200 runes is invisible to them.
		// Scan a larger (but bounded) tail window of the FULL text and carry the
		// verdict as PendingWaitingCue — the prose analogue of the TaskQuestion
		// marker path. The plumbing (ParsedEvent.PendingWaitingCue → tailer →
		// domain) is adapter-agnostic; codex only had to compute the flag here.
		//
		// Codex-specific: this fires on the preliminary assistant_message codex
		// emits before tool calls too, but IsAgentDone() excludes
		// assistant_message from its fallback (codex settles only on the
		// turn_done primary path from task_complete), so a mid-turn cue can't
		// route to waiting — only the last assistant text before turn_done does.
		ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(full))
		scanCodexTaskEstimate(raw, ev)
		// Codex's `<proposed_plan>` block has no structured tool-use; map
		// it to ExitPlanMode so the classifier treats it as user-blocking.
		if assistantContentContainsBlock(raw, "<proposed_plan>", "</proposed_plan>") {
			ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{
				ID:   "codex-proposed-plan",
				Name: "ExitPlanMode",
			})
		}
	case "user", "developer":
		ev.EventType = "user_message"
		ev.ClearToolNames = true
		// Only a real user prompt feeds the heuristic summary (#738). The
		// "developer" role carries system instructions, and Codex injects its
		// AGENTS.md / <INSTRUCTIONS> preamble as the FIRST user-role message —
		// neither is a prompt, and the summary is captured set-once, so skip
		// both or the summary becomes the preamble.
		if role == "user" {
			if text := tailer.ExtractUserText(raw); !isCodexInjectedContext(text) {
				ev.UserText = text
			}
		}
	default:
		return false
	}
	return true
}

// isCodexInjectedContext reports whether a user-role message is Codex's
// injected instructions/environment preamble rather than a real prompt. Codex
// prepends an "# AGENTS.md instructions for …" / <INSTRUCTIONS> block as the
// first user message; it must not become the heuristic task summary (#738),
// mirroring the gemini parser's <session_context> guard.
func isCodexInjectedContext(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, "# AGENTS.md instructions for ") ||
		strings.Contains(t, "<INSTRUCTIONS>") ||
		strings.Contains(t, "<environment_context>") ||
		strings.Contains(t, "<user_instructions>")
}

func parseCodexResponseItem(payload map[string]interface{}, ev *tailer.ParsedEvent) bool {
	payloadType, _ := payload["type"].(string)
	switch payloadType {
	case "message":
		return parseCodexMessage(payload, ev)
	case "function_call", "custom_tool_call":
		return parseCodexFunctionCall(payload, ev)
	case "function_call_output", "custom_tool_call_output":
		parseCodexFunctionCallOutput(payload, ev)
		return true
	case "web_search_call":
		// Self-closing tool: both opens and closes in the same event.
		ev.EventType = "function_call_output"
		id, _ := payload["id"].(string)
		ev.ToolUses = []tailer.ToolUse{{ID: id, Name: "web_search"}}
		ev.ToolResultIDs = []string{id}
		return true
	default:
		return false
	}
}

func parseCodexFunctionCall(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	name, _ := raw["name"].(string)
	callID, _ := raw["call_id"].(string)
	ev.EventType = "function_call"
	if name != "" || callID != "" {
		ev.ToolUses = []tailer.ToolUse{{ID: callID, Name: name}}
	}
	return true
}

func parseCodexFunctionCallOutput(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	ev.EventType = "function_call_output"
	if callID, ok := raw["call_id"].(string); ok && callID != "" {
		ev.ToolResultIDs = []string{callID}
	}
}

// extractCodexMetadata extracts model, context window, and token info from Codex events.
// Returns (modelName, contextWindow, lastTurnTokens, cumulativeBreakdown).
// lastTurnTokens = last_token_usage (for context utilization display);
// cumulativeBreakdown = total_token_usage as UsageBreakdown (for cost delta calculation).
func extractCodexMetadata(raw map[string]interface{}) (string, int64, *tailer.TokenSnapshot, *tailer.UsageBreakdown) {
	var modelName string
	var contextWindow int64
	var tokens *tailer.TokenSnapshot
	var cumBreakdown *tailer.UsageBreakdown

	// Direct model field.
	if model, ok := raw["model"].(string); ok && model != "" {
		modelName = tailer.NormalizeModelName(model)
	}

	// Payload-wrapped events (event_msg, response_item, etc.).
	if payload, ok := raw["payload"].(map[string]interface{}); ok {
		pModel, pContextWindow, pTokens, pCumBreakdown := extractCodexPayloadMetadata(payload)
		if pModel != "" {
			modelName = pModel
		}
		if pContextWindow > 0 {
			contextWindow = pContextWindow
		}
		tokens = pTokens
		cumBreakdown = pCumBreakdown
	}

	// Message-level usage (Codex responses API format).
	if usage, ok := raw["usage"].(map[string]interface{}); ok {
		tokens = tailer.ExtractUsage(usage)
	}

	return modelName, contextWindow, tokens, cumBreakdown
}

// extractCodexPayloadMetadata extracts model/context-window/token info from a
// payload-wrapped event's "payload" object (event_msg, response_item, etc.).
// Split out of extractCodexMetadata (go:S3776) since the payload shape nests
// several independent lookups.
func extractCodexPayloadMetadata(payload map[string]interface{}) (modelName string, contextWindow int64, tokens *tailer.TokenSnapshot, cumBreakdown *tailer.UsageBreakdown) {
	if model, ok := payload["model"].(string); ok && model != "" {
		modelName = tailer.NormalizeModelName(model)
	}
	// Token info from payload.info.
	// IMPORTANT: codex emits two usage blocks on every token_count event:
	//   - total_token_usage: cumulative running total across all turns in
	//     the session (sum of input+output for every turn). This grows
	//     unbounded and quickly exceeds the model context window.
	//   - last_token_usage: per-turn snapshot. last_token_usage.input_tokens
	//     is the prompt size for the most recent turn = current context
	//     window usage. This matches the per-turn semantics Claude Code's
	//     parser already produces.
	// We use last_token_usage for context utilization (stays in [0, 100%])
	// and total_token_usage for cumulative cost calculation.
	if info, ok := payload["info"].(map[string]interface{}); ok {
		tokens, contextWindow, cumBreakdown = extractCodexInfoMetadata(info)
	}
	// model_context_window directly on payload (task_started).
	if cw, ok := payload["model_context_window"].(float64); ok && cw > 0 {
		contextWindow = int64(cw)
	}
	// Direct usage on payload.
	if tokens == nil {
		if usage, ok := payload["usage"].(map[string]interface{}); ok {
			tokens = tailer.ExtractUsage(usage)
		}
	}
	return modelName, contextWindow, tokens, cumBreakdown
}

// extractCodexInfoMetadata extracts token/context-window info from a
// payload.info object. Split out of extractCodexPayloadMetadata (go:S3776).
func extractCodexInfoMetadata(info map[string]interface{}) (tokens *tailer.TokenSnapshot, contextWindow int64, cumBreakdown *tailer.UsageBreakdown) {
	if usage, ok := info["last_token_usage"].(map[string]interface{}); ok {
		tokens = tailer.ExtractUsage(usage)
	}
	if usage, ok := info["total_token_usage"].(map[string]interface{}); ok {
		cumBreakdown = extractOpenAIUsageBreakdown(usage)
	}
	if cw, ok := info["model_context_window"].(float64); ok && cw > 0 {
		contextWindow = int64(cw)
	}
	return tokens, contextWindow, cumBreakdown
}

// GetParserLedger implements tailer.ParserStateProvider. Saves the cumulative
// total_token_usage cursor so per-turn deltas are computed correctly after restart.
func (p *Parser) GetParserLedger() tailer.ParserLedger {
	return tailer.ParserLedger{CumCursor: &p.cursor}
}

// SetParserLedger implements tailer.ParserStateProvider. Restores the cursor
// so the first delta after restart is relative to the last committed total.
func (p *Parser) SetParserLedger(l tailer.ParserLedger) {
	if l.CumCursor != nil {
		p.cursor = *l.CumCursor
	}
}

// extractCodexRateLimits parses payload.rate_limits from a Codex token_count
// event into a tailer.RateLimitSnapshot. Returns nil when no rate_limits
// block is present (older transcripts, or pre-first-response events).
//
// Handles three observed schema versions:
//
//   - v1 (Oct 2025): primary/secondary with window_minutes + resets_in_seconds
//     (relative). 82 samples carry off-by-one minutes (299, 10079); we keep
//     them verbatim — the matching logic downstream tolerates ±1.
//   - v2 (Nov–Dec 2025): adds plan_type + credits, uses resets_at (absolute).
//   - v3 (Jan 2026+): adds limit_id, limit_name, rate_limit_reached_type.
//
// sampledAt is the event's wall-clock time; used as the snapshot timestamp
// and as the anchor when converting v1's relative resets_in_seconds to
// absolute epoch seconds.
//
// This is one of the two places (claudecode/statusline.go is the other)
// that stamps a RateLimitSnapshot's issue #1994 identity fields: reaching
// this line at all means Codex's own transcript reported a rate_limits
// block, which only Codex's OpenAI API ever emits — session-specific,
// confirmed evidence, not a guess from the "codex" adapter name (which
// core/application/services/quotainherit.go's ProviderForSession no longer
// reads). This holds regardless of ChatGPT-subscription vs. API-key auth:
// both talk to the same OpenAI API, so both are confirmed OpenAI evidence
// for THIS session's own cost attribution — auth mode only gates whether a
// session may DONATE its snapshot to a wrapper: that needs a
// ConfirmedAccountRef the AccountBinder stamps from AccountReader (account.go),
// which yields none for a non-chatgpt auth.json — a separate concern.
func extractCodexRateLimits(payload map[string]interface{}, sampledAt time.Time) *tailer.RateLimitSnapshot {
	rl, ok := payload["rate_limits"].(map[string]interface{})
	if !ok {
		return nil
	}
	snap := &tailer.RateLimitSnapshot{
		SampledAt:           sampledAt.Unix(),
		Provider:            tailer.ProviderOpenAI,
		ObservationSource:   "transcript",
		AttributionEvidence: "codex_transcript_rate_limits",
		AttributionQuality:  tailer.AttributionQualityConfirmed,
	}

	if v, ok := rl["plan_type"].(string); ok {
		snap.PlanType = v
	}
	if v, ok := rl["rate_limit_reached_type"].(string); ok {
		snap.ReachedType = v
	}
	if c, ok := rl["credits"].(map[string]interface{}); ok {
		creds := &tailer.CreditsSnapshot{}
		if v, ok := c["has_credits"].(bool); ok {
			creds.HasCredits = v
		}
		if v, ok := c["unlimited"].(bool); ok {
			creds.Unlimited = v
		}
		if v, ok := c["balance"].(float64); ok {
			creds.Balance = v
		}
		snap.Credits = creds
	}

	// Windows: read primary/secondary in that order so the slice is stable.
	if w := extractCodexRateLimitWindow(rl["primary"], sampledAt); w != nil {
		snap.Windows = append(snap.Windows, *w)
	}
	if w := extractCodexRateLimitWindow(rl["secondary"], sampledAt); w != nil {
		snap.Windows = append(snap.Windows, *w)
	}
	if len(snap.Windows) == 0 && snap.PlanType == "" && snap.Credits == nil {
		// Nothing useful to surface — block was empty.
		return nil
	}
	return snap
}

// extractCodexRateLimitWindow parses one window (primary or secondary) from
// the rate_limits block. Returns nil when the value is missing or not a map.
func extractCodexRateLimitWindow(raw interface{}, sampledAt time.Time) *tailer.RateLimitWindow {
	m, ok := raw.(map[string]interface{})
	if !ok {
		return nil
	}
	w := &tailer.RateLimitWindow{}
	if v, ok := m["used_percent"].(float64); ok {
		w.UsedPercent = v
	}
	if v, ok := m["window_minutes"].(float64); ok {
		w.WindowMinutes = int(v)
	}
	if v, ok := m["resets_at"].(float64); ok && v > 0 {
		w.ResetsAt = int64(v)
	} else if v, ok := m["resets_in_seconds"].(float64); ok && v > 0 {
		// v1 schema: relative seconds. Anchor to the event timestamp so
		// downstream consumers see a consistent absolute epoch.
		w.ResetsAt = sampledAt.Add(time.Duration(v) * time.Second).Unix()
	}
	return w
}

// extractOpenAIUsageBreakdown parses an OpenAI-style usage map into a UsageBreakdown,
// including the cached share of the input for accurate cache-hit pricing.
func extractOpenAIUsageBreakdown(usage map[string]interface{}) *tailer.UsageBreakdown {
	bd := &tailer.UsageBreakdown{}
	hasData := false

	if v, ok := usage["input_tokens"].(float64); ok {
		bd.Input = int64(v)
		hasData = true
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		bd.Output = int64(v)
		hasData = true
	}

	// Codex rollouts write a flat cached_input_tokens beside input_tokens. The
	// raw OpenAI Responses API nests the same count in input_tokens_details.
	applyCodexCachedTokens(bd, usage["cached_input_tokens"])
	if details, ok := usage["input_tokens_details"].(map[string]interface{}); ok && bd.CacheRead == 0 {
		applyCodexCachedTokens(bd, details["cached_tokens"])
	}
	// Fallback for older Codex format.
	if bd.CacheRead == 0 {
		if details, ok := usage["prompt_tokens_details"].(map[string]interface{}); ok {
			if v, ok := details["cached_tokens"].(float64); ok {
				bd.CacheRead = int64(v)
			}
		}
	}

	if !hasData {
		return nil
	}
	return bd
}

// applyCodexCachedTokens sets bd.CacheRead from a cached-token count and
// deducts it from bd.Input to avoid double-counting (cached tokens are
// already included in input_tokens by OpenAI). Split out of
// extractOpenAIUsageBreakdown (go:S3776).
func applyCodexCachedTokens(bd *tailer.UsageBreakdown, count interface{}) {
	v, ok := count.(float64)
	if !ok || v <= 0 {
		return
	}
	bd.CacheRead = int64(v)
	bd.Input -= bd.CacheRead
	if bd.Input < 0 {
		bd.Input = 0
	}
}
