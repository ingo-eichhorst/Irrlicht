package services

import (
	"fmt"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// HandlePermissionHook processes a Claude Code PermissionRequest, PreToolUse,
// PostToolUse, or PostToolUseFailure hook event. It updates the in-memory
// permission-pending flag and injects a synthetic activity event to trigger
// re-classification.
//
// PreToolUse fires synchronously when the model emits a tool_use block, before
// the assistant message is persisted to JSONL. For AskUserQuestion and
// ExitPlanMode (matched by the installer), this lets the daemon flip
// working → waiting without depending on transcript flush latency (issue #307).
//
// Safe to call from any goroutine (e.g. HTTP handler).
func (d *SessionDetector) HandlePermissionHook(sessionID, transcriptPath, hookEventName string) {
	// session.HookSignal is the shared hook-name → SignalKind table, also read
	// by the replay harness's applyHookEvent. It used to be a switch here and a
	// second switch there, and they had drifted (issue #1320).
	if effect, ok := session.HookSignal(hookEventName); ok {
		d.signals.ApplyHook(sessionID, effect, d.nowFn())
	}

	// processActivity overlays PermissionPending onto the metrics before
	// calling ClassifyState.
	d.dispatchHookActivity(sessionID, transcriptPath, hookEventName)
}

// dispatchHookActivity records a hook-received lifecycle event and injects a
// synthetic activity event so the event loop re-classifies the session now —
// without waiting on a transcript flush. Shared by the permission and
// compaction hook handlers, whose only differences are which pending map they
// set (done by the caller) and the hook name.
//
// The injected event is marked Synthetic so forceReadyToWorkingIfActive still
// bounces a ready session on it despite the transcript not having grown yet
// (PreToolUse fires before the write) — while a real fswatcher pass with no
// transcript growth (e.g. mistral-vibe's content-less slash-command touch)
// does not force the bounce. See issue #905.
//
// It is also marked Terminal exactly when hookName is session.HookStop — the
// one hook name in this shared dispatch that means "the turn is authoritatively
// done," as opposed to a permission prompt or compaction signal. processActivity
// reads Terminal to decide whether a hook arriving for an already-tombstoned
// session (this call racing PIDManager's own teardown) still deserves a
// classify pass against the cached snapshot rather than being dropped
// (issue #1772).
func (d *SessionDetector) dispatchHookActivity(sessionID, transcriptPath, hookName string) {
	d.record(lifecycle.Event{
		Kind:      lifecycle.KindHookReceived,
		SessionID: sessionID,
		HookName:  hookName,
	})

	select {
	case d.debouncedEvents <- agent.Event{
		Type:           agent.EventActivity,
		SessionID:      sessionID,
		TranscriptPath: transcriptPath,
		Synthetic:      true,
		Terminal:       hookName == session.HookStop,
	}:
	default:
		d.log.LogError("hook-receiver", sessionID,
			fmt.Sprintf("debouncedEvents channel full, %s hook event dropped", hookName))
	}
}

// HandleStopHook records the authoritative turn-done signal from Claude Code's
// Stop hook (issue #1161), which fires once at true turn end and carries the
// turn's final assistant text. Holding SignalTurnDone makes the next classify
// pass overlay SessionMetrics.HookTurnDone (so IsAgentDone is authoritative,
// not inferred from the transcript tail) and overwrite LastAssistantText /
// PendingWaitingCue from the hook's message — so a turn that ended on a
// question still routes to waiting, not ready. The hold is consume-once (see
// session.signalPolicies), so it never bleeds into the following turn.
//
// Safe to call from any goroutine (e.g. the HTTP handler).
func (d *SessionDetector) HandleStopHook(sessionID, transcriptPath, lastAssistantText string, waitingCue bool) {
	d.signals.Hold(sessionID, session.SignalTurnDone, session.SignalPayload{
		LastAssistantText: lastAssistantText,
		WaitingCue:        waitingCue,
	}, d.nowFn())

	// Tell the tailer the turn ended, so it can retire a session error the same
	// way it would on the transcript's own `turn_done` line (#1799). The hold
	// above cannot do it: SignalTurnDone is consume-once, so the HookTurnDone it
	// overlays suppresses the classifier's session_error rule for exactly one
	// pass, and the pass after that would read the untouched error again — the
	// error → ready → error pair #1798 named and deferred to the first producer.
	//
	// It retires only what a completed turn actually retires
	// (tailer.SessionError.ClearedByTurnBoundary). This hook fires for whichever
	// turn just ended, INCLUDING one that ended by failing — both of #1799's
	// producers write their terminal failure inside a turn that then ends
	// normally — so an unconditional clear here would erase the very failures
	// the fourth state exists to show.
	//
	// Nil-guarded the same way the background-process purge at
	// session_detector_background.go is: a detector constructed without a metrics
	// collector has no tailer, and therefore no error to retire.
	if d.metrics != nil {
		d.metrics.IngestTurnBoundary(transcriptPath)
	}

	// classifyAndTransition overlays HookTurnDone onto the metrics before
	// calling ClassifyState. The Stop hook fires at true turn end (after the
	// transcript flush), so a synthetic activity event is what drives the
	// re-classification now rather than waiting for the next fswatcher pass.
	d.dispatchHookActivity(sessionID, transcriptPath, session.HookStop)
}

// HandleHerdrPaneHint records the herdr pane a session reported about itself
// (#1936). Called by the pi hook receiver, which is the only adapter that can
// report one: irrlicht runs code inside a pi session, and for a Node agent
// that is the one vantage point from which $HERDR_PANE_ID is legible at all
// (#1934).
//
// paneID and socketPath arrive validated and confined — the receiver rejects a
// pane address that is not shaped like one and a socket outside herdr's own
// tree, before this is called.
//
// A pure forward, deliberately: this method neither classifies nor pushes.
// Everything about a launcher belongs to PIDManager, including the decision
// that nothing needs doing, and duplicating any part of it here would give the
// hook path its own opinion about a field the PID path owns.
//
// Safe to call from any goroutine (the HTTP handler), like HandleStopHook.
func (d *SessionDetector) HandleHerdrPaneHint(sessionID, paneID, socketPath string) {
	d.pidMgr.AdoptSelfReportedHerdrPane(sessionID, paneID, socketPath)
}

// HandlePermissionPromptHook records a notification-shaped "a prompt is open
// right now, and the user is blocked on it" signal. Two adapters call it:
// gemini-cli's Notification/ToolPermission (issue #1717, the original caller)
// and claudecode's Notification/permission_prompt (issue #1861, for the
// blocking dialogs that carry no tool name and therefore raise no
// PermissionRequest at any matcher width).
//
// A dedicated method rather than the generic name-keyed HandlePermissionHook,
// and that is load-bearing rather than a style choice — the two callers above
// are the demonstration. Both adapters' wire name for this event is literally
// "Notification", the SAME string copilot uses for its own, which
// session.HookSignal deliberately has no row for (its gate is adapter-side:
// claudecode dispatches idle_prompt to HandleIdlePromptHook and
// permission_prompt to here, never through the generic table). hookSignalEffects is
// one flat map with no adapter dimension, so adding a row keyed on
// "Notification" to make THIS call hold SignalPermissionPrompt would also
// change what claudecode's and copilot's OWN Notification dispatches do —
// copilot's in particular, whose package comment explains that copilot must
// dispatch its identically-named notification WITHOUT a hold, because copilot
// emits nothing at all when the user denies a prompt and a hold with no
// release would pin the session waiting for the 12-hour ceiling
// (permissionPromptHoldTimeout). A shared-table row would silently reintroduce
// that exact bug into copilot.
//
// NEITHER CALLER MAY HOLD WITHOUT A CLEARING EDGE, which is the obligation
// that sentence describes and the reason each one is justified separately
// below rather than by "gemini-cli already does it".
//
// claudecode (#1861) has three, and none of them is this event: the emitter is
// a repeating 6s poll that is suppressed while the user keeps interacting, and
// it emits nothing at all when the dialog closes (see handleNotificationHook
// for the mechanism and what that does and does not guarantee). It holds the
// same SignalPermissionPrompt
// kind as the tool-keyed path precisely so it inherits that path's releases —
// PostToolUse / PostToolUseFailure (broad since #1861 widened hookMatcher to
// match-all, so every dialog raised during a tool call is covered), the
// transcript's tool-denial marker, and the turn-end staleness rule #1861 added
// to the policy row for the two dialogs that appear before any tool runs.
//
// gemini-cli is not in copilot's position: unlike copilot, its AfterAgent
// event reliably fires after a cancelled confirmation too (a cancelled tool
// call is converted to a terminal, completed batch entry carrying a synthetic
// error functionResponse fed back to the model, so the turn completes
// normally) — source-verified against the installed CLI, not assumed. That is
// what makes holding here safe: geminicli's AfterAgent handling calls
// ReleasePermissionPromptHold unconditionally, closing the one case (a denied
// confirmation) where AfterTool's broad release never fires. See that method
// and geminicli/hooks.go's package comment for the other half of this pair.
//
// Persistent, not consume-once — matching the existing SignalPermissionPrompt
// policy row's own semantics (session.signalPolicies), which every other
// asserter of this signal (claudecode's PreToolUse, codex's PermissionRequest)
// already relies on: the hold must survive every re-evaluation between the
// prompt opening and it being resolved.
//
// Safe to call from any goroutine (e.g. the HTTP handler).
func (d *SessionDetector) HandlePermissionPromptHook(sessionID, transcriptPath, hookName string) {
	d.signals.Hold(sessionID, session.SignalPermissionPrompt, session.SignalPayload{}, d.nowFn())
	d.dispatchHookActivity(sessionID, transcriptPath, hookName)
}

// ReleasePermissionPromptHold drops any held SignalPermissionPrompt for
// sessionID without requiring a name-keyed hook event to carry the release.
//
// Exists for gemini-cli's AfterAgent handler (issue #1717), which calls this
// alongside HandleStopHook rather than relying solely on AfterTool's broad
// release. The gap it closes: on a CANCELLED tool confirmation, gemini-cli's
// scheduler returns before ever running the tool, so AfterTool never fires for
// that call — source-verified against the installed CLI (the cancel path
// converts straight to a terminal batch entry without reaching the tool
// execution step AfterTool is fired from). Without this call, a denied prompt
// would stay held until SignalPermissionPrompt's own 12-hour ceiling
// (permissionPromptHoldTimeout) — technically bounded, but a needless half-day
// of false `waiting` when the turn that resolved it has, in fact, already
// completed.
//
// Safe to release unconditionally: fireAfterAgentHookSafe (gemini-cli's own
// gate on firing AfterAgent) cannot fire while a confirmation from that turn
// is still genuinely open — the agent loop is blocked awaiting the user's
// answer at that point and has not yet reached the point where AfterAgent
// could fire — so by the time AfterAgent arrives, any permission prompt opened
// during that turn has already been resolved one way or another. Release on
// an unheld signal is a no-op (SignalHolds.Release), so this costs nothing on
// the far more common case where nothing was held.
//
// Safe to call from any goroutine (e.g. the HTTP handler).
func (d *SessionDetector) ReleasePermissionPromptHold(sessionID string) {
	d.signals.Release(sessionID, session.SignalPermissionPrompt)
}

// HandleIdlePromptHook records Claude Code's Notification/idle_prompt hook
// (issue #1173): the agent has finished its turn and is now idle at the prompt.
// The hook fires ~60 s after EVERY turn end, so since #2176 it does not promote
// a plain-statement turn from ready to waiting. Holding SignalIdlePrompt makes
// every subsequent classify pass overlay SessionMetrics.IdlePromptPending; the
// idle_prompt rule then reads it only when the turn already reads waiting
// (IsWaitingForUserInput), attributing that verdict to the hook tier. The hold
// is persistent rather than consume-once (see session.signalPolicies) and lasts
// until the next turn begins, when its staleness rule drops it as IsAgentDone
// flips false.
//
// The hook arrives after the turn went idle (the session is typically already
// ready by then), so the synthetic activity below must leave a ready session
// ready: forceReadyToWorkingIfActive skips its ready→working bounce while this
// flag is pending.
//
// Safe to call from any goroutine (e.g. the HTTP handler).
func (d *SessionDetector) HandleIdlePromptHook(sessionID, transcriptPath string) {
	d.signals.Hold(sessionID, session.SignalIdlePrompt, session.SignalPayload{}, d.nowFn())

	d.dispatchHookActivity(sessionID, transcriptPath, session.HookNotification)
}

// HandleCompactHook processes a Claude Code PreCompact hook for a manual
// /compact. The compaction window writes nothing to the transcript, so without
// an out-of-band push the session stays frozen in its pre-compact state instead
// of showing working (issue #657). Holding SignalCompactInProgress makes
// classifyAndTransition's Overlay set CompactInProgress so ClassifyState holds
// the session in working until the compact_boundary lands (which #656 turns
// into turn_done → ready) or the policy's timeout drops an orphaned hold.
//
// Only manual compaction is handled: auto-compaction fires mid-turn while the
// session is already working, so a forced working blip would be spurious. The
// HTTP handler already gates on trigger=="manual"; this re-checks defensively.
//
// Safe to call from any goroutine (e.g. HTTP handler).
func (d *SessionDetector) HandleCompactHook(sessionID, transcriptPath, trigger string) {
	if trigger != "manual" {
		return
	}

	d.signals.Hold(sessionID, session.SignalCompactInProgress, session.SignalPayload{}, d.nowFn())

	// Flip the session to working immediately — there is no transcript flush
	// coming during the compaction window to trigger a natural re-evaluation.
	d.dispatchHookActivity(sessionID, transcriptPath, session.HookPreCompact)
}
