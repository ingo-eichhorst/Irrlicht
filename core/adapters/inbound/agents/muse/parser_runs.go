package muse

import (
	"strings"

	"irrlicht/core/pkg/tailer"
)

// parseRunEvent dispatches on payload.event.kind for kind:"run".
func (p *Parser) parseRunEvent(payload map[string]any, ev *tailer.ParsedEvent) {
	event, _ := payload["event"].(map[string]any)
	switch str(event, "kind") {
	case runEventStarted:
		p.parseRunStarted(event, ev)
	case runEventTerminal:
		p.parseRunTerminal(event, ev)
	case runEventModelCompleted:
		parseModelCompleted(event, ev)
	case runEventGoalUsageAttribution:
		// Duplicate of model_completed's usage — see the package doc.
		ev.Skip = true
	case runEventAssistantMessage:
		parseAssistantMessageCommitted(event, ev)
	case runEventAssistantToolCalls:
		parseAssistantToolCallsCommitted(event, ev)
	case runEventToolResultBatch:
		parseToolResultBatchCommitted(event, ev)
	case runEventFatalErrorClassified:
		p.parseRunFatalErrorClassified(event, ev)
	case runEventTodoSnapshotUpdated:
		p.parseTodoSnapshotUpdated(event, ev)
	case runEventInboxItemQueued:
		parseInboxItemQueued(event, ev)
	default:
		// context_block_diagnostic, provider_request_options_configured,
		// model_input_trace_recorded, model_response_created,
		// reasoning_committed, reasoning_summary_delta,
		// reasoning_summary_committed, model_request_configured,
		// memory_reminder_child_session_linked, resource_usage_sampled,
		// reminder_proposal, reminder_reconciler_outcome,
		// reminder_installed, task_stream_linked,
		// inbox_item_drained, inbox_delivery_anomaly,
		// skill_read_observed, skill_reminder_decision — high-volume
		// internal bookkeeping this stage has no use for. Format-spec §11
		// confirms context_block_diagnostic in particular is prompt-assembly
		// bookkeeping (which context blocks loaded), never a real
		// compaction/eviction event in this corpus.
		ev.Skip = true
	}
}

// parseRunStarted opens a turn: the literal user prompt that launched this
// run (format-spec §3).
func (p *Parser) parseRunStarted(event map[string]any, ev *tailer.ParsedEvent) {
	p.lastErrorClass = ""
	ev.EventType = "user_message"
	ev.ClearToolNames = true
	if prompt := str(event, "prompt"); prompt != "" {
		ev.UserText = strings.TrimSpace(prompt)
	}
}

// parseRunTerminal closes a turn. terminal discriminates the outcome
// (format-spec §3, 37 samples across the corpus: 31 completed, 5 cancelled,
// 1 failed). EventType is "turn_done" for all three: every one of them is
// the run's own terminal record, so the turn objectively ended in every
// case — the classifier's session_error rule (fed by SessionError below) is
// what routes a failed run to `error` rather than `ready`, not a different
// EventType.
func (p *Parser) parseRunTerminal(event map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "turn_done"
	switch str(event, "terminal") {
	case terminalFailed:
		class := p.lastErrorClass
		if class == "" {
			class = "terminal_failed"
		}
		ev.SessionError = &tailer.SessionError{
			// PHASE UNKNOWN, deliberately (the junie/copilot precedent):
			// muse's terminal record never says whether another attempt is
			// coming — no attempt/max_attempts counters, no retry field —
			// and unlike copilot's session.error this one IS itself the
			// turn boundary, so ErrorPhaseRetrying's "clears on the next
			// turn_done" exit would have nothing left to guard: the next
			// run always opens with its own "started" (→ user_message,
			// ClearToolNames=true), which clears any phase unconditionally
			// via ParsedEvent.StartsNewUserTurn before a bare turn_done
			// check is ever reached (core/pkg/tailer/tailer_session_error.go
			// clearSessionErrorOnRecovery). UNVERIFIED whether muse ever
			// auto-retries a failed run without a fresh "started" in
			// between — no such example exists in the available corpus.
			Phase:   tailer.ErrorPhaseUnknown,
			Class:   class,
			Message: strings.TrimSpace(str(event, "reason")),
		}
	case terminalCancelled:
		// UNVERIFIED whether this represents a genuine user ESC keypress.
		// Every terminal:"cancelled" example in the corpus (format-spec §3)
		// came from a subagent's own run stream with internal-sounding
		// reasons ("cancelled during model step", "...end-of-turn reminder
		// wait", "...tool result reconciliation") that read like
		// programmatic cancellation (e.g. a parent cancelling a child task)
		// rather than an explicit interrupt tag — no live ESC keypress was
		// driven to check. So IsUserInterrupt is deliberately left false
		// here: the turn still correctly ends (EventType=turn_done above),
		// it just isn't asserted to be a HUMAN cancellation this parser
		// never confirmed.
	case terminalCompleted:
		p.lastErrorClass = ""
	}
}

// parseModelCompleted is the token-accounting source for one LLM call
// (format-spec §6). Skip=true: pure bookkeeping the tailer folds through
// applySkippedEvent/applyMetadata regardless (#1798's routing, the same
// pattern junie/copilot's own metrics events use).
func parseModelCompleted(event map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	usage, _ := event["usage"].(map[string]any)
	if usage == nil {
		return
	}
	// tailer.ExtractUsage (parser_helpers.go's shared helper) is deliberately NOT used
	// here: it reads Claude/Codex-style field names (input_tokens,
	// cache_read_input_tokens, ...) or Pi's (input, cacheRead, ...) and sums
	// them assuming input_tokens is ALREADY the fresh (non-cached) count — the
	// opposite of muse's convention below, where input_tokens is INCLUSIVE of
	// the cache. Calling it unmodified on muse's raw usage map would count
	// cache_read_tokens twice: once inside its unmodified input_tokens read,
	// once again in its own CacheRead field. The netting immediately below is
	// muse-specific and has to happen before any total is summed.
	//
	// input_tokens is INCLUSIVE of the cached portion, the same OpenAI-
	// Responses-API convention codex's parser documents and corrects for
	// (core/adapters/inbound/agents/codex/parser_usage.go's
	// applyCodexCachedTokens). Verified directly against this corpus: across
	// 476 real model_completed records with nonzero usage, input_tokens was
	// never once smaller than cache_read_tokens/cached_tokens, and the gap
	// tracked the small amount of genuinely fresh context each turn adds on
	// top of an already-cached, growing prompt — the signature of an
	// inclusive total, not two independent counters. cached_tokens and
	// cache_read_tokens were byte-identical in every one of those 476
	// records; cache_read_tokens is preferred since it is the field name
	// muse itself uses whenever both are present, with cached_tokens as a
	// fallback for the shape (seen live under --provider echo) that omits
	// cache_read_tokens/cache_write_tokens entirely.
	cacheRead := i64(usage, "cache_read_tokens")
	if cacheRead == 0 {
		cacheRead = i64(usage, "cached_tokens")
	}
	bd := tailer.UsageBreakdown{
		Input:  nonNegative(i64(usage, "input_tokens") - cacheRead),
		Output: i64(usage, "output_tokens"),
		// Muse doesn't distinguish cache-write TTLs (no field resembling a
		// 5m/1h split anywhere in this corpus); 5m is the default tier the
		// price map falls back through for a provider that doesn't
		// distinguish them, the same reasoning copilot's cacheWriteTokens
		// comment gives for the identical gap.
		CacheCreation5m: i64(usage, "cache_write_tokens"),
		CacheRead:       cacheRead,
	}
	model := str(event, "model")
	if model == "" && bd == (tailer.UsageBreakdown{}) {
		return
	}
	if model != "" {
		applyModelIdentity(model, ev)
	}
	ev.Contribution = &tailer.PerTurnContribution{Model: tailer.NormalizeModelName(model), Usage: bd}
	if bd.Input > 0 || bd.Output > 0 {
		// Total is the sum of the four buckets above, NOT a second read of
		// some raw "total_tokens" field (muse's usage object has none — see
		// the real fixture: input_tokens/output_tokens/cached_tokens/
		// cache_write_tokens/cache_read_tokens/reasoning_tokens only). bd.Input
		// is already netted (input_tokens minus cache_read_tokens, per the
		// doc comment above), so summing it with CacheRead here reconstructs
		// the ORIGINAL inclusive input rather than double-counting the cached
		// portion — the same hand-summed idiom aider's closeModelCall and
		// geminicli's applyTokens use for their own TokenSnapshot.Total.
		ev.Tokens = &tailer.TokenSnapshot{
			Input:         bd.Input,
			Output:        bd.Output,
			CacheRead:     bd.CacheRead,
			CacheCreation: bd.CacheCreation5m,
			Total:         bd.Input + bd.Output + bd.CacheRead + bd.CacheCreation5m,
		}
	}
}

// parseRunFatalErrorClassified remembers the error_class a subsequent
// terminal:"failed" event should carry (see lastErrorClass). Skip=true:
// bookkeeping, not itself a turn boundary or activity signal beyond what the
// terminal event that follows already provides.
func (p *Parser) parseRunFatalErrorClassified(event map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	p.lastErrorClass = str(event, "error_class")
}

// parseMetadata reads the session-wide build version (format-spec §7).
// Skip=true: session metadata is not activity.
func parseMetadata(payload map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	record, _ := payload["record"].(map[string]any)
	build, _ := record["build"].(map[string]any)
	if semver := str(build, "semver"); semver != "" {
		ev.AgentVersion = semver
	}
}

// parseRouteFacts reads the session's working directory (format-spec §2),
// the only place a Muse transcript names it. Skip=true: bookkeeping, but
// wanted as early as possible so PID binding and dashboard project grouping
// don't wait for the first turn — the same reasoning copilot's
// parseSessionStart gives for its own cwd stamp.
func parseRouteFacts(payload map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	record, _ := payload["record"].(map[string]any)
	if cwd := str(record, "cwd"); cwd != "" {
		ev.CWD = cwd
	}
}

// parseRunModelConfigured reads the model a specific run is using
// (format-spec §7) — fires per run, before that run's first model_completed,
// so it lights up the model display (and, via applyModelIdentity, the
// context-window budget) as early as possible each turn. Skip=true:
// bookkeeping.
func parseRunModelConfigured(payload map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	record, _ := payload["record"].(map[string]any)
	if model := str(record, "model_id"); model != "" {
		applyModelIdentity(model, ev)
	}
}

// parseModelReconfigure reads the session's effective model after a startup
// resolution or a mid-session /model switch (format-spec §7). Skip=true:
// bookkeeping.
func parseModelReconfigure(payload map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	record, _ := payload["record"].(map[string]any)
	effective, _ := record["effective"].(map[string]any)
	if model := str(effective, "model_id"); model != "" {
		applyModelIdentity(model, ev)
	}
}

// applyModelIdentity sets ev.ModelName from model — the raw id muse reports
// (run.model.configured's model_id, runtime.model_reconfigure.completed's
// effective.model_id, or model_completed's own model field; all three name
// the same session-scoped concept, format-spec §7) — and, when the local
// model-catalog cache has a matching row (issue #1960 stage 3;
// contextWindowForModel, catalog.go), ev.ContextWindow alongside it. The raw
// (pre-normalize) id is what's looked up: NormalizeModelName only rewrites a
// handful of Claude short aliases and strips a "[1m]" suffix (tailer/parser_helpers.go's
// own NormalizeModelName), neither of which ever appears on a muse model id,
// so the catalog's model_id column (muse-spark-1.3-contributor, verified
// live on this machine) matches the raw string unchanged. Shared by every
// call site that learns a model id so the lookup isn't triplicated.
func applyModelIdentity(model string, ev *tailer.ParsedEvent) {
	ev.ModelName = tailer.NormalizeModelName(model)
	if window, ok := contextWindowForModel(model); ok {
		ev.ContextWindow = window
	}
}
