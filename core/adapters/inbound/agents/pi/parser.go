package pi

import (
	"encoding/json"
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// Parser implements tailer.TranscriptParser for Pi coding agent transcripts.
// Pi nests role, stopReason, content, and usage inside a "message" object:
//
//	{"type": "message", "message": {"role": "assistant", "stopReason": "stop", ...}}
type Parser struct {
	provider string // see provider.go
	// cwd is the session's working directory (access.go).
	cwd string
}

// ParseLine parses a Pi JSONL line into a normalized ParsedEvent.
func (p *Parser) ParseLine(raw map[string]interface{}) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{
		Timestamp: tailer.ParseTimestamp(raw),
	}

	eventType, _ := raw["type"].(string)

	// No type field → skip (shouldn't happen for Pi but be defensive).
	if eventType == "" {
		ev.Skip = true
		return ev
	}

	p.readAccess(raw, ev)

	if p.handleNonMessageEvent(ev, eventType, raw) {
		return ev
	}

	// All remaining Pi events should be type: "message" with a nested message object.
	if eventType != "message" {
		ev.Skip = true
		return ev
	}

	piMsg, ok := raw["message"].(map[string]interface{})
	if !ok {
		ev.Skip = true
		return ev
	}

	role, _ := piMsg["role"].(string)

	switch role {
	case "assistant":
		parseAssistantMessage(ev, piMsg)
		p.noteAnswer(piMsg)

	case "user":
		ev.EventType = "user_message"
		ev.ClearToolNames = true
		ev.UserText = tailer.ExtractUserText(raw) // heuristic summary (#738)

	case "toolResult":
		parseToolResultMessage(ev, piMsg)

	case "bashExecution":
		// User-side shell escape (! command) — skip.
		//
		// go:S1871 — same body as default below, kept as its own case
		// deliberately: this documents "bashExecution" as a recognized,
		// understood role (as opposed to default's true catch-all for roles
		// this parser doesn't know about), so default can later change
		// without silently changing behavior for this one.
		ev.Skip = true

	default:
		ev.Skip = true
	}

	return ev
}

// handleNonMessageEvent handles the Pi top-level event types that aren't a
// "message" envelope. It mutates ev in place and reports whether eventType
// was one of these (in which case ParseLine should return immediately).
func (p *Parser) handleNonMessageEvent(ev *tailer.ParsedEvent, eventType string, raw map[string]interface{}) bool {
	switch eventType {
	case "session":
		handleSessionEvent(ev, raw)
		return true

	case "model_change":
		// Model change — extract model info and skip.
		if model, ok := raw["modelId"].(string); ok && model != "" {
			ev.ModelName = tailer.NormalizeModelName(model)
		}
		applyPiModelChangeProvider(ev, raw)
		p.provider = providerOf(raw)
		ev.Skip = true
		return true

	case "thinking_level_change", "branch_summary", "custom":
		// Non-message metadata types — skip.
		ev.Skip = true
		return true

	case "compaction":
		// Compaction is active model work and should promote ready→working.
		// Pi emits this as a top-level event instead of a message block.
		ev.EventType = "assistant"
		return true
	}

	return false
}

// piProviderRouteState classifies raw["provider"] on a model_change event
// into one of five distinct outcomes (issue #2005 §6's fixture table). Only
// piProviderRouteMapped ever stamps ev.RateLimit; the other four all leave it
// nil — but the distinct return value gives "malformed" and "unmapped" a
// witness separate from "absent", instead of collapsing all non-mapped cases
// into one indistinguishable no-op.
type piProviderRouteState string

const (
	piProviderRouteAbsent    piProviderRouteState = "absent"    // key missing entirely
	piProviderRouteEmpty     piProviderRouteState = "empty"     // present, empty string
	piProviderRouteMalformed piProviderRouteState = "malformed" // present, non-string
	piProviderRouteUnmapped  piProviderRouteState = "unmapped"  // string, no entry in piProviderRoutes
	piProviderRouteMapped    piProviderRouteState = "mapped"    // string, resolves to a canonical provider
)

// piProviderRoutes maps the route names that make a model_change an identity
// stamp on the session (applyPiModelChangeProvider) to Irrlicht's canonical
// billing-provider IDs (issue #2005 §9 question 2: the route name is not itself
// an Irrlicht provider ID, so the mapping is an explicit literal table, never a
// string match). "openai-codex" is the only one, because that stamp exists for
// the shared Codex quota. The plans with a quota of their own are in
// planProviders (provider.go) and are not stamped: the tailer would put the
// stamp over the quota reading again at every transcript pass.
var piProviderRoutes = map[string]string{
	"openai-codex": tailer.ProviderOpenAI,
}

// classifyPiProviderRoute reads raw["provider"] and reports which of
// piProviderRouteState's five outcomes it falls into, resolving the mapped
// provider ID when the outcome is piProviderRouteMapped.
func classifyPiProviderRoute(raw map[string]interface{}) (piProviderRouteState, string) {
	v, present := raw["provider"]
	if !present {
		return piProviderRouteAbsent, ""
	}
	s, ok := v.(string)
	if !ok {
		return piProviderRouteMalformed, ""
	}
	if s == "" {
		return piProviderRouteEmpty, ""
	}
	provider, ok := piProviderRoutes[s]
	if !ok {
		return piProviderRouteUnmapped, ""
	}
	return piProviderRouteMapped, provider
}

// applyPiModelChangeProvider stamps ev.RateLimit with the route Pi's own
// model_change event named, when — and only when — that route resolves to a
// known provider (see classifyPiProviderRoute). This is identity evidence
// only, not a quota snapshot: it carries no Windows, no Credits and no
// ConfirmedAccountRef, because Pi's transcript names the route it selected,
// not a confirmed billing account (issue #2005 §1.3 / §9 question 1). The
// tailer folds this into the session's Metrics.RateLimit
// (tailer_rate_limit.go's ingestRateLimit) exactly as codex/parser_ratelimit.go's
// own rate_limits stamp does, so quotainherit.go's ProviderForSession resolves
// it identically regardless of which adapter observed the evidence.
//
// A later model_change naming a different route replaces this stamp for
// SUBSEQUENT attribution only: cost_tracker.go's RecordSnapshot appends one
// row per write rather than rewriting a stored row, so a row already written
// under an earlier provider keeps that provider even after this stamp
// changes (issue #2005 §6 row 5 — see TestParser_ModelChange_LaterProviderDoesNotRelabelEarlierUsage).
func applyPiModelChangeProvider(ev *tailer.ParsedEvent, raw map[string]interface{}) {
	state, provider := classifyPiProviderRoute(raw)
	if state != piProviderRouteMapped {
		return
	}
	ev.RateLimit = &tailer.RateLimitSnapshot{
		SampledAt:           ev.Timestamp.Unix(),
		Provider:            provider,
		ObservationSource:   "transcript",
		AttributionEvidence: "pi_transcript_model_change",
		AttributionQuality:  tailer.AttributionQualityConfirmed,
	}
}

// handleSessionEvent fills ev from a Pi "session" header event:
// {"type": "session", "version": 3, "cwd": "..."}.
func handleSessionEvent(ev *tailer.ParsedEvent, raw map[string]interface{}) {
	if cwd, ok := raw["cwd"].(string); ok && cwd != "" {
		ev.CWD = cwd
	}
	ev.Skip = true
}

// parseAssistantMessage fills ev from an assistant-role Pi message.
func parseAssistantMessage(ev *tailer.ParsedEvent, piMsg map[string]interface{}) {
	stopReason, _ := piMsg["stopReason"].(string)
	switch stopReason {
	case "stop":
		ev.EventType = "turn_done" // end-of-turn (primary path for IsAgentDone)
	case "error":
		// #1800. A failed turn is an ENDED turn, and this arm fixes two
		// defects at once. Before it, "error" fell into the mid-turn branch
		// below and emitted "assistant": pi has no inactivity sweep on
		// `working` and writes nothing further after a refusal, so the
		// session stuck in `working` for the rest of its life. And the
		// errorMessage — the only place pi says WHY — was read by nothing.
		ev.EventType = "turn_done"
		ev.SessionError = piSessionError(piMsg)
	default:
		ev.EventType = "assistant" // mid-turn (toolUse, etc.)
	}

	// Extract tool calls from message.content[]; text blocks are scanned
	// in full for the task-estimate marker (issue #558) — the display
	// text below is tail-truncated and would lose early markers.
	extractPiToolCallsAndMarkers(ev, piMsg)

	// Extract assistant text for waiting-state display.
	ev.AssistantText = extractPiAssistantText(piMsg)

	// Model and tokens from the message.
	if model, ok := piMsg["model"].(string); ok && model != "" {
		ev.ModelName = tailer.NormalizeModelName(model)
	}
	if usage, ok := piMsg["usage"].(map[string]interface{}); ok {
		// Tokens for context-utilization display.
		ev.Tokens = tailer.ExtractUsage(usage)
		// Contribution for cost accumulation — uses Pi-specific field names
		// and prefers provider-reported cost when present.
		ev.Contribution = extractPiContribution(ev.ModelName, usage)
	}
}

// piSessionError builds the session-level failure from an assistant message
// whose stopReason is "error".
//
// Never nil: stopReason already IS the verdict, so a message with no
// errorMessage still reports the failure — with an empty Message rather than
// no error at all. Silently returning nil would make a pi release that stops
// writing errorMessage look like a healthy turn.
//
// errorMessage is a DOUBLE-ENCODED JSON string in the recorded fixture:
//
//	"errorMessage": "{\"detail\":\"The 'x' model is not supported …\"}"
//
// so the readable sentence is one unwrap down. The unwrap is best-effort and
// falls back to the raw string, which is still readable prose — never worse
// than what a UI would show today, which is nothing.
//
// Phase is always terminal. Pi records no retry ladder: there is no attempt
// counter, no retry delay, and the message carrying stopReason:"error" closes
// the turn. ErrorPhaseRetrying is unreachable for this adapter, not merely
// unimplemented.
//
// No HTTPStatus: the recorded refusal is a model-unsupported error rendered as
// prose with no status anywhere in the payload. A pointer field left nil is
// #1798's whole reason for making these pointers — "attempt 0 of 0" from data
// that said nothing is the failure mode being avoided.
func piSessionError(piMsg map[string]interface{}) *tailer.SessionError {
	rawMsg, _ := piMsg["errorMessage"].(string)
	se := &tailer.SessionError{
		Phase:   tailer.ErrorPhaseTerminal,
		Class:   "provider",
		Message: strings.TrimSpace(rawMsg),
	}
	var detail struct {
		Detail  string `json:"detail"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(rawMsg), &detail); err == nil {
		if detail.Detail != "" {
			se.Message = detail.Detail
		} else if detail.Message != "" {
			se.Message = detail.Message
		}
	}
	return se
}

// extractPiToolCallsAndMarkers walks an assistant message's content[] blocks,
// collecting tool-call uses and scanning text blocks for task-estimate and
// task-summary markers.
func extractPiToolCallsAndMarkers(ev *tailer.ParsedEvent, piMsg map[string]interface{}) {
	contentArr, ok := piMsg["content"].([]interface{})
	if !ok {
		return
	}
	for _, item := range contentArr {
		block, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		applyPiContentBlock(ev, block)
	}
}

// applyPiContentBlock handles a single message.content[] block: recording a
// tool-call use, or scanning a text block for task-estimate/summary markers.
func applyPiContentBlock(ev *tailer.ParsedEvent, block map[string]interface{}) {
	switch block["type"] {
	case "toolCall":
		id, _ := block["id"].(string)
		name, _ := block["name"].(string)
		if name != "" {
			ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: id, Name: name})
		}
	case "text":
		text, ok := block["text"].(string)
		if !ok {
			return
		}
		// Execution-confidence sample (#737): summed over every text block,
		// so the message yields one sample even though the display text
		// below keeps only the last block.
		ev.Hedge = ev.Hedge.Plus(session.MeasureHedging(text))
		if est := tailer.ScanTaskEstimate(text, ev.Timestamp); est != nil {
			ev.TaskEstimate = est
		}
		if s := tailer.ScanTaskSummary(text, ev.Timestamp); s != nil {
			ev.TaskSummary = s
		}
	}
}

// parseToolResultMessage fills ev from a toolResult-role Pi message.
func parseToolResultMessage(ev *tailer.ParsedEvent, piMsg map[string]interface{}) {
	ev.EventType = "tool_result"
	if toolCallID, ok := piMsg["toolCallId"].(string); ok && toolCallID != "" {
		ev.ToolResultIDs = []string{toolCallID}
	}
	if isErr, ok := piMsg["isError"].(bool); ok && isErr {
		ev.IsError = true
	}
}

// extractPiContribution builds a PerTurnContribution from Pi's usage object.
// Pi uses short field names (input/output/cacheRead/cacheWrite) and may also
// include a direct per-turn cost under "cost". When cost is present, it is
// used as the authoritative ProviderCostUSD and token pricing is skipped.
func extractPiContribution(modelName string, usage map[string]interface{}) *tailer.PerTurnContribution {
	contrib := &tailer.PerTurnContribution{Model: modelName, Usage: extractPiUsage(usage)}

	// Provider-reported cost wins over token×price calculation.
	if cost, ok := usage["cost"].(float64); ok && cost > 0 {
		c := cost
		contrib.ProviderCostUSD = &c
	}

	if contrib.Usage.Input == 0 && contrib.Usage.Output == 0 && contrib.ProviderCostUSD == nil {
		return nil
	}
	return contrib
}

// extractPiUsage reads Pi's short-named token fields (input/output/cacheRead/
// cacheWrite) into a format-neutral UsageBreakdown.
func extractPiUsage(usage map[string]interface{}) tailer.UsageBreakdown {
	var u tailer.UsageBreakdown
	if v, ok := usage["input"].(float64); ok {
		u.Input = int64(v)
	}
	if v, ok := usage["output"].(float64); ok {
		u.Output = int64(v)
	}
	if v, ok := usage["cacheRead"].(float64); ok {
		u.CacheRead = int64(v)
	}
	if v, ok := usage["cacheWrite"].(float64); ok {
		// Pi calls them cacheWrite; map to CacheCreation5m (5m is the default).
		u.CacheCreation5m = int64(v)
	}
	return u
}

// extractPiAssistantText extracts text from Pi's nested message.content[] blocks.
func extractPiAssistantText(piMsg map[string]interface{}) string {
	contentArr, ok := piMsg["content"].([]interface{})
	if !ok {
		return ""
	}
	var text string
	for _, item := range contentArr {
		if block, ok := item.(map[string]interface{}); ok {
			if block["type"] == "text" {
				if t, ok := block["text"].(string); ok && t != "" {
					text = t // Use the last text block.
				}
			}
		}
	}
	return tailer.TruncateAssistantText(text)
}

// usageCoverage declares what this parser counts (#2061): extractPiUsage reads
// input, output, cacheRead and cacheWrite (as cache_write). Subagent exclusion
// is not declared: pi has no subagents (adapters.json marks its subagent
// traits absent), and whether a session pi links to a parent through its
// header's parentSession repeats that parent's usage has not been checked.
func usageCoverage() *session.UsageCoverage {
	return &session.UsageCoverage{
		TokenTypes: []session.TokenType{
			session.TokenInput, session.TokenOutput, session.TokenCacheRead, session.TokenCacheWrite,
		},
	}
}
