package tailer

import "time"

// eventTypeAgentContinuation is the lifecycle anchor written when an adapter
// reports that a machine event started a new inference turn. It is not a user
// event, so it cannot trigger genuine-user-turn cleanup. See issue #1899.
const eventTypeAgentContinuation = "agent_continuation"

// applyBackgroundProcessTerminations drains completed background commands.
// An origin notification that matches an open process also starts Claude's
// next inference turn. Subagent notifications do not match this ledger, and
// attachment-form notifications do not carry OriginTaskNotification.
func (t *TranscriptTailer) applyBackgroundProcessTerminations(parsed *ParsedEvent) bool {
	for _, id := range parsed.TerminatedBackgroundTaskIDs {
		if _, tracked := t.openBackgroundProcs[id]; tracked && parsed.OriginTaskNotification {
			t.metrics.LastEventType = eventTypeAgentContinuation
		}
		t.deleteBackgroundProc(id)
	}
	return len(parsed.TerminatedBackgroundTaskIDs) > 0
}

// monitorPersistentHoldCeiling bounds the clock-bound hold for a persistent
// Claude Code Monitor task (launched with `persistent: true`, `timeoutMs: 0`
// — "runs until TaskStop or session end", so it carries no deadline of its
// own). Without a ceiling here, a persistent Monitor whose terminal
// <task-notification> the tailer never observes (TaskStop's own notification
// shape is unverified — #1982's triage comment) would hold the session
// `working` for the life of the ledger entry, which the ledger's own restart
// survival (#445) would then make indefinite.
//
// The maintainer's settled spec for #1982 is to err long: "We should keep
// working for the time monitor runs. That can be very long. but we should
// not switch to ready or waiting as long as monitor is active." Evidence for
// how long "very long" runs in practice: of 115 Monitor launches across 32
// transcripts under ~/.claude/projects/-Users-ingo-projects-irrlicht/
// (triage's own census), 11 non-persistent launches carried timeoutMs
// ranging 20-45 minutes (avg 30) —
//
//	python3 -c "import json,glob,os; ts=[json.loads(l)['toolUseResult']['timeoutMs'] for p in glob.glob(os.path.expanduser('~/.claude/projects/-Users-ingo-projects-irrlicht/*.jsonl')) for l in open(p,errors='replace') if '\"taskId\"' in l and 'Monitor started' in l for d in [json.loads(l)] if not d['toolUseResult'].get('persistent') and d['toolUseResult'].get('timeoutMs')]; print(min(ts)/60000, max(ts)/60000)"
//
// -> 20.0 45.0
//
// and none of the 5 sampled persistent launches had a terminal notification
// anywhere in the same transcript (still open when the session ended) — so
// there is no measured upper bound for a persistent Monitor to calibrate
// against, only the instruction to not cut a real one short. This takes the
// same 12-hour value as permissionPromptHoldTimeout, idlePromptHoldTimeout
// and sessionErrorHoldTimeout in core/domain/session/signal_kind.go, and for
// the same governing reason stated there: an agent left running overnight
// must still read the right state when its user looks in the morning. A
// too-short ceiling here would silently reinstate #1982's bug for exactly
// the long-running Monitor tasks (a slow CI pipeline, a long build) the
// tool exists for.
const monitorPersistentHoldCeiling = 12 * time.Hour

// applyBackgroundProcessDeltas tracks agent-spawned background processes
// (Bash run_in_background, and — since #1982 — Claude Code Monitor tasks) in
// openBackgroundProcs, the source of truth for BackgroundProcessCount. A
// spawn adds the background id; a matched terminated BashOutput poll, a
// KillShell, or a terminal task-notification removes it. See issues #445 and
// #661.
func (t *TranscriptTailer) applyBackgroundProcessDeltas(parsed *ParsedEvent) {
	t.applyBackgroundSpawns(parsed.BackgroundSpawns, parsed.Timestamp)
	t.applyBashOutputPolls(parsed.BashOutputPolls)
	t.applyTerminatedBashOutputPolls(parsed.TerminatedBashOutputIDs)
	t.clearResolvedBashOutputPolls(parsed.ToolResultIDs)
	t.applyKilledShells(parsed.KilledShellIDs)
	t.applyTerminatedBackgroundTasks(parsed.TerminatedBackgroundTaskIDs)
}

func (t *TranscriptTailer) applyBackgroundSpawns(spawns []BackgroundSpawn, timestamp time.Time) {
	for _, sp := range spawns {
		if sp.BashID == "" {
			continue
		}
		t.openBackgroundProcs[sp.BashID] = sp.OutputPath
		if sp.IsMonitor || sp.NoProbeHold {
			t.openBackgroundDeadlines[sp.BashID] = noProbeHoldDeadline(sp, timestamp)
		}
	}
}

func (t *TranscriptTailer) applyBashOutputPolls(polls []BashOutputPoll) {
	for _, poll := range polls {
		if poll.ToolUseID != "" && poll.BashID != "" {
			t.pendingBashPolls[poll.ToolUseID] = poll.BashID
		}
	}
}

func (t *TranscriptTailer) applyTerminatedBashOutputPolls(ids []string) {
	for _, id := range ids {
		if bashID, ok := t.pendingBashPolls[id]; ok {
			t.deleteBackgroundProc(bashID)
		}
	}
}

// clearResolvedBashOutputPolls drops a poll pairing when its tool result
// arrives, regardless of whether that result reports a running or terminated
// process. This bounds pendingBashPolls by concurrent polls.
func (t *TranscriptTailer) clearResolvedBashOutputPolls(ids []string) {
	// A poll is resolved once its tool_result arrives (terminated OR still
	// running) — drop the pairing either way so pendingBashPolls only ever
	// holds in-flight polls (bounded by concurrent polls, not total polls).
	for _, id := range ids {
		delete(t.pendingBashPolls, id)
	}
}

func (t *TranscriptTailer) applyKilledShells(ids []string) {
	for _, bashID := range ids {
		t.deleteBackgroundProc(bashID)
	}
}

func (t *TranscriptTailer) applyTerminatedBackgroundTasks(ids []string) {
	// Terminal task-notification completion (orchestrated/SDK path): the
	// <task-id> is the backgroundTaskId, or — since #1982 — a Monitor task id
	// registered the same way. A non-matching id is a harmless no-op. See
	// issue #445.
	//
	// This loop is redundant with applyBackgroundProcessTerminations for a
	// real task-notification line (Skip=true, so applySkippedEvent's call to
	// that function is the one that actually runs — see its own doc comment).
	// Kept here too because a future ParsedEvent producer is not obliged to
	// set Skip for a termination signal, and because it is the doc-comment
	// contract of TerminatedBackgroundTaskIDs itself: "the tailer folds these
	// into its open-background-process set", not "the tailer folds these in
	// only on the non-skip path". deleteBackgroundProc's delete-on-absent-key
	// is a no-op, so running it from both call sites for the same event costs
	// nothing beyond the redundant call.
	for _, id := range ids {
		t.deleteBackgroundProc(id)
	}
}

// deleteBackgroundProc removes id from BOTH openBackgroundProcs and its
// clock-bound counterpart openBackgroundDeadlines — every removal site for
// the background-process ledger must clear both, since a Bash/PID entry is
// simply absent from openBackgroundDeadlines (delete is a harmless no-op) and
// a Monitor entry needs both cleared to actually stop being clock-bound. One
// helper here, rather than a delete pair copy-pasted at each of the ledger's
// six removal sites, so the invariant can't drift the way it already had at
// one of them before this refactor (applyBackgroundProcessTerminations, the
// terminal-notification path a real Skip=true task-notification event
// actually takes — see issue #1982 PR review). See also issue #445.
func (t *TranscriptTailer) deleteBackgroundProc(id string) {
	delete(t.openBackgroundProcs, id)
	delete(t.openBackgroundDeadlines, id)
}

// noProbeHoldDeadline bounds a clock-held background entry. Monitor tasks use
// their reported timeout. Other adapters can use a measured timeout or the
// same conservative ceiling while waiting for an explicit terminal notice.
func noProbeHoldDeadline(sp BackgroundSpawn, launchedAt time.Time) time.Time {
	if launchedAt.IsZero() {
		launchedAt = time.Now()
	}
	if sp.NoProbeHold {
		if sp.NoProbeHoldTimeoutMs > 0 {
			return launchedAt.Add(time.Duration(sp.NoProbeHoldTimeoutMs) * time.Millisecond)
		}
		return launchedAt.Add(monitorPersistentHoldCeiling)
	}
	if sp.MonitorPersistent {
		return launchedAt.Add(monitorPersistentHoldCeiling)
	}
	return launchedAt.Add(time.Duration(sp.MonitorTimeoutMs) * time.Millisecond)
}

// PurgeBackgroundProcs drops the tracked background processes whose output
// path is in outputs. Called when the detector's liveness probe verdicts them
// dead (no live writer on any probed output file): the transcript never
// recorded a termination — the process died with its parent shell — so
// without this the entries persist in the ledger and resurrect as phantom
// open processes on every daemon restart. Scoped to the probed outputs, not
// purge-all: the probe runs async, and a process spawned after the snapshot
// was taken must survive (its own probe will judge it). Caller (the metrics
// adapter) holds the per-tailer lock, mirroring IngestRateLimit. See #649.
func (t *TranscriptTailer) PurgeBackgroundProcs(outputs []string) {
	if len(outputs) == 0 {
		return
	}
	dead := make(map[string]bool, len(outputs))
	for _, o := range outputs {
		dead[o] = true
	}
	for id, path := range t.openBackgroundProcs {
		if dead[path] {
			t.deleteBackgroundProc(id)
		}
	}
}

// PurgeBackgroundProcsByID is PurgeBackgroundProcs's key-keyed counterpart: it
// drops tracked background processes whose background id (a PID, for adapters
// like Gemini CLI that key the open set on the PID with no output path) is in
// ids. Same dead-PID-doesn't-resurrect rationale as PurgeBackgroundProcs.
// See issue #661.
func (t *TranscriptTailer) PurgeBackgroundProcsByID(ids []string) {
	for _, id := range ids {
		t.deleteBackgroundProc(id)
	}
}

// purgeExpiredBackgroundDeadlines drops every clock-bound entry (a Claude
// Code Monitor task) whose deadline has passed from both openBackgroundProcs
// and openBackgroundDeadlines — the timeoutMs/ceiling release path from
// #1982's design ("release on the first of three events"), the other two
// being the terminal <task-notification> and an explicit
// KillShell/BashOutput termination, both handled unchanged in
// applyBackgroundProcessDeltas since #445. Runs every pass, including an
// empty one, for the same reason computeBackgroundProcessMetrics itself does:
// a restart must not resurrect an entry whose deadline elapsed while the
// daemon was down.
//
// now is the caller's single wall-clock read for the whole pass (computeMetrics'
// currentTime) rather than a fresh time.Now() here, so a pass with an open
// Monitor task doesn't read the clock twice. This path is live-only, like the
// lsof probe it stands beside: no fixture in replaydata carries a Monitor
// launch (triage's own `git grep -l "Monitor started" -- replaydata` returned
// nothing), so BackgroundProcessClockBound — and the HasLiveBackgroundProcess
// it feeds via applyBackgroundLiveness — is never exercised under replay,
// matching HasLiveBackgroundProcess's existing live-only contract.
func (t *TranscriptTailer) purgeExpiredBackgroundDeadlines(now time.Time) {
	if len(t.openBackgroundDeadlines) == 0 {
		return
	}
	for id, deadline := range t.openBackgroundDeadlines {
		if !now.Before(deadline) {
			delete(t.openBackgroundDeadlines, id)
			delete(t.openBackgroundProcs, id)
		}
	}
}
