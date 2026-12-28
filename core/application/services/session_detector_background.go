package services

import (
	"fmt"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// applyBackgroundLiveness sets HasLiveBackgroundProcess on the session's
// metrics from the last-known liveness of its background processes — three
// kinds as of #1982: Claude Code's Bash run_in_background launches (probed
// via lsof on their output files), Gemini CLI's backgrounded shell commands
// (probed by signalling their reported PID, issue #661), and Claude Code's
// Monitor tasks, which report neither an output file nor a PID and so are
// asserted alive directly from BackgroundProcessClockBound instead of probed
// — and, for the first two, kicks off an off-loop refresh of that knowledge.
// When true, IsAgentDone returns false and the classifier holds the session
// `working` past end_turn until the process/task ends.
//
// Two deliberate choices (issue #445 review), both still true of the
// Monitor path added by #1982:
//   - Gated on state == working. The feature only ever needs to PREVENT a
//     working→ready transition; it must never RESURRECT a session the user
//     already cancelled (ESC → ready) just because a detached process is still
//     alive. Non-working sessions clear their cache and the flag.
//   - The probe runs in a goroutine, not inline, so a slow filesystem (lsof)
//     can't stall the single event-loop goroutine (and thus every other
//     session). processActivity uses the last-known value — optimistically
//     "alive" on first sight so a not-yet-probed process is never prematurely
//     declared dead — and a completed probe whose verdict changed nudges the
//     event loop (via debouncedEvents) to re-classify promptly. A clock-bound
//     Monitor entry needs none of this: its liveness is already known
//     synchronously, with no filesystem or process call involved.
func (d *SessionDetector) applyBackgroundLiveness(state *session.SessionState) {
	sid := state.SessionID
	m := state.Metrics

	if m == nil || state.State != session.StateWorking || m.BackgroundProcessCount == 0 {
		d.clearBackgroundTracking(sid, m)
		return
	}

	// A clock-bound entry (Claude Code's Monitor task, issue #1982) needs no
	// probe: computeBackgroundProcessMetrics already purges it the pass its
	// deadline passes, so surviving into this function means it is alive by
	// definition — the deadline check IS the liveness answer. Both reads
	// below are independent, side-effect-free field lookups; neither must
	// precede the other.
	clockAlive := m.BackgroundProcessClockBound
	hasProbe := d.hasBackgroundProbe(m)

	if !hasProbe && !clockAlive {
		// No output path, no PID, and no live clock-bound entry either —
		// nothing here can hold the session working.
		d.clearBackgroundTracking(sid, m)
		return
	}

	if !hasProbe {
		// Every open entry is clock-bound (the common Monitor-only case).
		// Routing it through beginBackgroundProbe/runBackgroundLivenessProbe
		// would be worse than a no-op: probeBackgroundLiveness treats an empty
		// outputs/pids list as a CONCLUSIVE "nothing to probe" (not unknown),
		// which reads as dead and would purge the very entry this branch
		// exists to hold. Assert liveness directly instead, and drop any
		// stale probe-cache verdict so a probe that reappears later (the
		// session regains an output/PID entry) starts fresh rather than
		// resuming a stale answer from before this session went clock-bound.
		d.clearBackgroundProbeCache(sid)
		m.HasLiveBackgroundProcess = true
		return
	}

	// The session carries a probeable (output/PID) entry, possibly alongside
	// a clock-bound one. A clock-bound entry can only ADD to the aggregate
	// liveness verdict, never remove from it — even a dead probe verdict for
	// the OTHER entry must not flip HasLiveBackgroundProcess false while a
	// Monitor task is still within its own deadline.
	alive, startProbe := d.beginBackgroundProbe(sid)
	m.HasLiveBackgroundProcess = alive || clockAlive
	if !startProbe {
		return
	}

	outputs := append([]string(nil), m.BackgroundProcessOutputs...) // copy: goroutine must not alias state
	pids := append([]string(nil), m.BackgroundProcessPIDs...)
	go d.runBackgroundLivenessProbe(sid, state.TranscriptPath, outputs, pids)
}

// hasBackgroundProbe reports whether m has a background process AND the
// matching liveness probe to check it: output files (Claude Code, via lsof)
// or PIDs (Gemini CLI, via kill -0). A session with neither has no detached
// process to hold it `working`. Only called once m's non-nilness is
// established by the caller's short-circuiting guard.
func (d *SessionDetector) hasBackgroundProbe(m *session.SessionMetrics) bool {
	hasOutputProbe := len(m.BackgroundProcessOutputs) > 0 && d.bgLiveProbe != nil
	hasPIDProbe := len(m.BackgroundProcessPIDs) > 0 && d.bgPIDProbe != nil
	return hasOutputProbe || hasPIDProbe
}

// clearBackgroundTracking drops sid's liveness/in-flight-probe bookkeeping
// and clears its HasLiveBackgroundProcess flag — the session no longer has a
// background process worth tracking (it finished, left working, or lost its
// last probeable process).
func (d *SessionDetector) clearBackgroundTracking(sid string, m *session.SessionMetrics) {
	d.clearBackgroundProbeCache(sid)
	if m != nil {
		m.HasLiveBackgroundProcess = false
	}
}

// clearBackgroundProbeCache drops sid's liveness/in-flight-probe bookkeeping
// without touching m.HasLiveBackgroundProcess — the half of
// clearBackgroundTracking a caller that is about to assert liveness by some
// OTHER means (applyBackgroundLiveness's clock-bound branch, issue #1982)
// still needs: a stale cached probe verdict must not resurface once the
// session regains a probeable entry later.
func (d *SessionDetector) clearBackgroundProbeCache(sid string) {
	d.bgMu.Lock()
	delete(d.bgLive, sid)
	delete(d.bgProbing, sid)
	delete(d.bgInconclusive, sid)
	d.bgMu.Unlock()
}

// maxInconclusiveBackgroundProbes bounds how many consecutive inconclusive
// verdicts may hold a session's previous liveness answer before the dead
// verdict is accepted anyway.
//
// Holding is right for a transient slow lsof, but "timed out" is not proof of
// transience: a permanently large process table, or a hung network mount that
// lsof blocks on, makes every probe time out forever. Unbounded holding would
// then pin the session `working` for the daemon's lifetime and — because the
// purge is skipped too — leave the ledger entry to replay the same loop after
// a restart. That is exactly the failure the pre-#1299 "always believe the
// silence" behavior avoided, so the bound preserves it as the floor: at the
// ~5s re-probe cadence this holds for roughly half a minute, then degrades to
// the old semantics.
const maxInconclusiveBackgroundProbes = 5

// noteInconclusiveProbe records another consecutive inconclusive verdict for
// sid and reports whether the previous verdict should still be held.
func (d *SessionDetector) noteInconclusiveProbe(sid string, outputs int) bool {
	d.bgMu.Lock()
	n := d.bgInconclusive[sid] + 1
	d.bgInconclusive[sid] = n
	d.bgMu.Unlock()

	hold := n <= maxInconclusiveBackgroundProbes
	if d.log == nil {
		return hold
	}
	// Edge-triggered: the first hold and the give-up, not every cycle — a
	// chronically slow lsof would otherwise emit a line per probe forever.
	switch {
	case n == 1:
		d.log.LogInfo(logComponentSessionDetector, sid, fmt.Sprintf(
			"background liveness probe inconclusive for %d output path(s); holding the previous verdict rather than purging", outputs))
	case !hold && n == maxInconclusiveBackgroundProbes+1:
		d.log.LogError(logComponentSessionDetector, sid, fmt.Sprintf(
			"background liveness probe inconclusive %d times running; accepting the dead verdict for %d output path(s) — a live background process may be purged", n, outputs))
	}
	return hold
}

// commitBackgroundVerdict records the probe outcome for sid and releases the
// in-flight slot, reporting whether the verdict changed (or is the first one)
// and therefore warrants nudging the event loop. When hold is set the previous
// answer is kept instead of the probe's, because the probe didn't find out.
func (d *SessionDetector) commitBackgroundVerdict(sid string, live, hold bool) (changed bool) {
	d.bgMu.Lock()
	defer d.bgMu.Unlock()

	prev, had := d.bgLive[sid]
	if hold {
		// Optimistically alive on first sight, matching beginBackgroundProbe's
		// never-declare-an-unprobed-process-dead rule (#445).
		live = true
		if had {
			live = prev
		}
	}
	d.bgLive[sid] = live
	d.bgProbing[sid] = false
	return !had || prev != live
}

// clearInconclusiveProbes resets sid's run of inconclusive verdicts once a
// probe has actually answered.
func (d *SessionDetector) clearInconclusiveProbes(sid string) {
	d.bgMu.Lock()
	delete(d.bgInconclusive, sid)
	d.bgMu.Unlock()
}

// beginBackgroundProbe reads the last-known liveness verdict for sid
// (optimistically alive on first sight, issue #445, so a not-yet-probed
// process is never prematurely declared dead) and claims the per-session
// in-flight probe slot if none is already running.
func (d *SessionDetector) beginBackgroundProbe(sid string) (alive, startProbe bool) {
	d.bgMu.Lock()
	defer d.bgMu.Unlock()

	known, seen := d.bgLive[sid]
	alive = true
	if seen {
		alive = known
	}
	startProbe = !d.bgProbing[sid]
	if startProbe {
		d.bgProbing[sid] = true
	}
	return alive, startProbe
}

// runBackgroundLivenessProbe shells out (lsof / kill -0) off the event-loop
// goroutine to answer whether any of sid's background processes are still
// alive — a session can carry both a Claude-Code output-file process and a
// Gemini PID process, and stays held while EITHER is alive — purges any
// that probed dead, and nudges the event loop to re-classify when the
// verdict changed (issues #649, #661). Must not alias state: outputs/pids
// are copies taken by the caller before this runs on its own goroutine.
func (d *SessionDetector) runBackgroundLivenessProbe(sid, transcriptPath string, outputs, pids []string) {
	probed := d.probeBackgroundLiveness(transcriptPath, outputs, pids)
	hold := d.holdOnInconclusiveProbe(sid, probed)

	// A held pass must purge nothing: the purge is durable (issue #1299), so
	// presenting the outputs as still-live is what suppresses it. PIDs are
	// unaffected — that probe has no inconclusive state to hold on.
	toPurge := probed
	toPurge.LiveOut = toPurge.LiveOut || hold
	d.purgeDeadBackgroundProcesses(toPurge)

	if d.commitBackgroundVerdict(sid, probed.alive(), hold) {
		d.nudgeReclassify(sid, transcriptPath)
	}
}

// probeBackgroundLiveness runs both liveness probes for one pass. Each kind is
// skipped when the session carries none of it (or its seam is unwired), and a
// skipped output probe is a conclusive "nothing here to keep the session
// alive", not an unknown — only a probe that actually ran can be inconclusive.
func (d *SessionDetector) probeBackgroundLiveness(transcriptPath string, outputs, pids []string) backgroundProbeResult {
	r := backgroundProbeResult{
		TranscriptPath: transcriptPath,
		Outputs:        outputs,
		PIDs:           pids,
		Conclusive:     true,
	}
	if len(outputs) > 0 && d.bgLiveProbe != nil {
		r.LiveOut, r.Conclusive = d.bgLiveProbe(outputs)
	}
	if len(pids) > 0 && d.bgPIDProbe != nil {
		r.LivePID = d.bgPIDProbe(pids)
	}
	return r
}

// holdOnInconclusiveProbe reports whether this pass's verdict must be withheld
// because the output probe never found out.
//
// An inconclusive output probe is not evidence of death, and the purge it would
// otherwise trigger is durable (issue #1299) — so the caller skips it and keeps
// whatever the last real verdict was. The guard tests the pass's overall
// liveness, not just the PID half, so a probe that reports (alive,
// inconclusive) is believed rather than discarded in favour of a stale cache;
// anyLiveOutputWriter never returns that pair today, but the backgroundProbe
// seam permits it.
func (d *SessionDetector) holdOnInconclusiveProbe(sid string, probed backgroundProbeResult) bool {
	if probed.Conclusive || probed.alive() {
		d.clearInconclusiveProbes(sid)
		return false
	}
	return d.noteInconclusiveProbe(sid, len(probed.Outputs))
}

// nudgeReclassify asks the event loop to re-classify sid now rather than
// waiting for the next refresh tick — used on a changed (or first) verdict. The
// send mirrors the debounce-timer path (a single event-loop goroutine owns
// processActivity); it drops if the buffer is full, because the 5s refresh is
// the backstop.
func (d *SessionDetector) nudgeReclassify(sid, transcriptPath string) {
	select {
	case d.debouncedEvents <- agent.Event{Type: agent.EventActivity, SessionID: sid, TranscriptPath: transcriptPath}:
	default:
	}
}

// backgroundProbeResult carries one runBackgroundLivenessProbe pass's probed
// outputs/PIDs and their liveness verdicts — keeping
// purgeDeadBackgroundProcesses's parameter list small (go:S107) instead of
// threading each field through individually.
//
// Conclusive is the output probe's "did I find out?" bit (see backgroundProbe),
// not a second liveness bit: false means the probe timed out, which must never
// be read as death.
type backgroundProbeResult struct {
	TranscriptPath string
	Outputs        []string
	PIDs           []string
	LiveOut        bool
	LivePID        bool
	Conclusive     bool
}

// alive reports whether EITHER kind of background process is still running — a
// session is held `working` while any one of them is (issue #661).
func (r backgroundProbeResult) alive() bool { return r.LiveOut || r.LivePID }

// purgeDeadBackgroundProcesses drops probed-dead outputs/PIDs from the
// tailer's open set and the metrics ledger. A dead process died without a
// transcript-observable termination (e.g. it exited with its parent shell),
// so the ledger entry would otherwise resurrect it as a phantom open process
// on every daemon restart, re-running this probe forever. Scoped to this
// probe's snapshot — a process spawned since must survive and be judged by
// its own probe. Outputs and PIDs are purged independently so a still-live
// one of either kind is kept. See issues #649, #661.
func (d *SessionDetector) purgeDeadBackgroundProcesses(result backgroundProbeResult) {
	if d.metrics == nil {
		return
	}
	transcriptPath, outputs, pids := result.TranscriptPath, result.Outputs, result.PIDs
	if !result.LiveOut && len(outputs) > 0 {
		d.metrics.PurgeDeadBackgroundProcs(transcriptPath, outputs)
	}
	if !result.LivePID && len(pids) > 0 {
		d.metrics.PurgeDeadBackgroundPIDs(transcriptPath, pids)
	}
}
