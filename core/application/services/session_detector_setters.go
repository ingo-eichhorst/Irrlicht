package services

import (
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// SetDeletedCooldown overrides the deleted-session cooldown.
// Intended for tests that need immediate re-creation.
func (d *SessionDetector) SetDeletedCooldown(dur time.Duration) {
	d.deletedCooldown = dur
}

// SetSessionSupersededHandler registers fn to run whenever any presession
// reconciliation path retires a presession in favor of a real session — both
// the PIDManager-owned paths (same-PID match at PID-assignment time, and the
// seed-time/periodic pre-session sweeps) and cleanupPreSessionsForProject's
// own project/CWD match, which deletes its row directly rather than through
// PIDManager. A single call here covers every path (issue #997). Stored only
// on pidMgr — cleanupPreSessionsForProject reads it back from there (same
// package) rather than keeping a second copy on SessionDetector.
func (d *SessionDetector) SetSessionSupersededHandler(fn func(oldID, newID string)) {
	d.pidMgr.SetSessionSupersededHandler(fn)
}

// SetBackgroundProbeForTest overrides the background-process liveness probe so
// tests can simulate live / dead background processes without real lsof. See
// issue #445. The second return is "was this conclusive?" — pass false to
// simulate an lsof timeout (issue #1299), not to mean "dead".
func (d *SessionDetector) SetBackgroundProbeForTest(p func(outputPaths []string) (alive, conclusive bool)) {
	d.bgLiveProbe = p
}

// SetBackgroundPIDProbeForTest overrides the PID-liveness probe so tests can
// simulate live / dead background PIDs without real OS processes. See issue
// #661.
func (d *SessionDetector) SetBackgroundPIDProbeForTest(p func(pids []string) bool) {
	d.bgPIDProbe = p
}

// RunPIDLivenessSweepForTest runs one iteration of the liveness sweep
// synchronously. Intended for tests that need to exercise the sweep's
// child-cleanup path without waiting for the real 5-second ticker.
func (d *SessionDetector) RunPIDLivenessSweepForTest() {
	d.pidMgr.CheckPIDLiveness()
}

// RunStaleSessionRefreshForTest runs one iteration of the stale-working
// refresh synchronously. Intended for tests that need to exercise the
// periodic re-classification pass without waiting for the real
// staleWorkingRefreshInterval ticker.
func (d *SessionDetector) RunStaleSessionRefreshForTest() {
	d.refreshStaleSessions()
}

// nowFn reads this detector's clock. The indirection is what lets a test drive
// the #1360 ceilings and the #1366 dwell on a virtual timeline; production
// leaves the field nil and gets time.Now.
//
// WHAT MUST COME THROUGH HERE: every instant that is later compared against
// another instant by the classify pipeline. Concretely that is the pass clock
// (holdContext.Now and the dwell), every SignalHolds placement (HeldSince is
// measured against the pass clock by both ceiling and ripe), and every
// SessionState.UpdatedAt write (reclassifyFromTranscript measures the refresh
// interval against it). Mixing a bare time.Now() into any of those makes two
// stamps that are supposed to share one timeline disagree, and the symptom is
// a guard silently short-circuiting rather than anything failing loudly.
//
// DELIBERATELY EXEMPT, because they are self-consistent wall-clock pairs that
// no pipeline guard reads: the deletedSessions tombstone and its prune
// threshold (session_detector_helpers.go / session_detector_lifecycle.go), and
// historyTracker timestamps, which pair with record()'s own event stamping, and
// the decision trace's line stamp (writeTrace), which pairs with it too.
// Naming them is the point — otherwise a reader cannot tell "deliberately wall
// clock" from "missed in the sweep".
func (d *SessionDetector) nowFn() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// StartDwellForTest records a decided-but-unpublished state change (#1366)
// with an explicit start time. Exported only so tests outside this package can
// set up a dwell the ticker then has to notice; production starts one solely
// from inside the classify pass, via admitTransition.
func (d *SessionDetector) StartDwellForTest(sessionID, current, candidate string, at time.Time) {
	d.dwell.Admit(sessionID, current, candidate, at)
}

// HoldSignalForTest places an out-of-band signal hold with an explicit
// HeldSince. Exported only so tests outside this package can set up a hold
// that is already older than its policy's ceiling; production code holds
// through ApplyHook, which always stamps time.Now.
func (d *SessionDetector) HoldSignalForTest(sessionID string, kind session.SignalKind, at time.Time) {
	d.signals.Hold(sessionID, kind, session.SignalPayload{}, at)
}

// CleanupZombies runs a one-shot startup sweep that deletes persisted
// sessions whose process is provably gone. Call before the daemon starts
// serving requests so the API never returns stale records inherited from a
// prior daemon run. Returns the number of sessions deleted.
func (d *SessionDetector) CleanupZombies() int {
	return d.pidMgr.CleanupZombies()
}

// SetRecorder enables lifecycle event recording. When set, the detector and
// its PIDManager will emit lifecycle events to the recorder for offline replay.
func (d *SessionDetector) SetRecorder(r outbound.EventRecorder) {
	d.recorder = r
	d.pidMgr.SetRecorder(r, &d.recorderSeq)
}

// SetDecisionTracer enables the per-pass decision trace (#2222). It is set
// beside SetRecorder, under --record only; the trace's seq is read from the
// recorder's counter, so it joins to the recording.
func (d *SessionDetector) SetDecisionTracer(t outbound.DecisionTracer) {
	d.tracer = t
}

// SetCostTracker wires an optional CostTracker; after each successful
// repo.Save the detector records a snapshot for downstream cost-window
// queries. Pass nil to disable.
func (d *SessionDetector) SetCostTracker(c outbound.CostTracker) {
	d.costTracker = c
}

// SetAutonomySpanStore wires an optional AutonomySpanStore (#1905); closed
// autonomy spans are appended to it as sessions leave `working`. Pass nil to
// disable — the open-span bookkeeping on the session still runs, so a daemon
// without a store never accumulates a stale "open since".
//
// It also loads the store's OPEN-RUN JOURNAL, which is what makes a run survive
// the daemon that was measuring it (#1905 recording). Done here rather than in
// startup_detector.go because this is the single wiring point every daemon and every
// test goes through, and a recovery that only ran on one of those paths would
// be a recovery nothing exercises.
func (d *SessionDetector) SetAutonomySpanStore(s outbound.AutonomySpanStore) {
	d.autonomySpans = s
	d.loadRecoverableAutonomySpans()
}

// SetFinishedSubagentStore wires the store that keeps a removed child
// session's final usage (#2061). Pass nil to disable.
func (d *SessionDetector) SetFinishedSubagentStore(s outbound.FinishedSubagentStore) {
	d.finishedSubagents = s
}

// SetHistoryTracker wires an optional HistoryTracker that records per-session
// state-transition timelines in memory. Pass nil to disable.
func (d *SessionDetector) SetHistoryTracker(h outbound.HistoryTracker) {
	d.historyTracker = h
}

// SetCacheBloatDetector wires the optional cache-creation regression detector
// (#374). When set, each processActivity pass drives it so it can flag a
// session whose cache-creation per turn regresses against the project baseline.
// Pass nil to disable.
func (d *SessionDetector) SetCacheBloatDetector(c *CacheBloatDetector) {
	d.cacheBloat = c
}

// SetHookLivenessWatchdog wires the optional per-adapter hook-liveness watchdog
// (#1368). When set, each processActivity pass drives it so an adapter whose
// hook channel has stopped delivering is demoted to TierTranscript and its
// pinned hook-tier holds are released. Pass nil to disable.
func (d *SessionDetector) SetHookLivenessWatchdog(w *HookLivenessWatchdog) {
	d.hookLiveness = w
}

// SetLauncherEnvReader installs a reader that captures terminal/IDE identity
// from a session's PID when the PID is first assigned.
func (d *SessionDetector) SetLauncherEnvReader(fn LauncherEnvReader) {
	d.pidMgr.SetLauncherEnvReader(fn)
}

// SetRouteReader installs a reader that observes a session's provider
// endpoint from its PID when the PID is first assigned (#2002).
func (d *SessionDetector) SetRouteReader(fn RouteReader) {
	d.pidMgr.SetRouteReader(fn)
}

// SetAccountBinder installs the binder that attributes each session's quota
// snapshot to the account it was observed against (#2095). nil (the default)
// leaves snapshots unconfirmed. Call before Run.
func (d *SessionDetector) SetAccountBinder(b *AccountBinder) {
	d.enricher.binder = b
}

// SetHerdrPaneRecorder installs the seam that hands a session's own report of
// its herdr pane to the launcher reader (#1936). Production wires
// processlifecycle.RememberHerdrPane behind the launcher consent; nil (the
// default) disables the self-report path. Call before Run.
func (d *SessionDetector) SetHerdrPaneRecorder(fn HerdrPaneRecorder) {
	d.pidMgr.SetHerdrPaneRecorder(fn)
}

// SetBackgroundReader installs a reader that flags a session as a detached
// background agent (e.g. a Claude Code Agent View bg agent) when its PID is
// first assigned (#744).
func (d *SessionDetector) SetBackgroundReader(fn BackgroundReader) {
	d.pidMgr.SetBackgroundReader(fn)
}

// SetInfraReaper installs the liveness-sweep seam that reaps a session bound to
// a still-alive PID which is actually the adapter's background infrastructure
// (e.g. Claude Code's --bg-spare helper) rather than the session (#727). Both
// args nil disables the check. Call before Run.
func (d *SessionDetector) SetInfraReaper(excluders map[string]func([]string) bool, readArgv func(pid int) []string) {
	d.pidMgr.SetInfraReaper(excluders, readArgv)
}

// SetSessionHosts installs the seam that recognizes a root bound to its
// adapter's session host: the presession sweep's pairing (#2082), the
// launcher backfill/refresh skip (#2083), the ready-TTL host rule and the
// launcher-capture skip (#2107); see PIDManager.SetSessionHosts. Both args nil
// disables them. Call before Run, together with SetLauncherPIDs.
func (d *SessionDetector) SetSessionHosts(hosts map[string]func([]string) bool, readArgv func(pid int) []string) {
	d.pidMgr.SetSessionHosts(hosts, readArgv)
}

// SetLauncherPIDs installs the launcher-capture seam that reads a hosted
// root's launcher from the process the user talks to (#2083). Nil disables
// it. Call before Run.
func (d *SessionDetector) SetLauncherPIDs(hooks map[string]agent.LauncherPIDFunc) {
	d.pidMgr.SetLauncherPIDs(hooks)
}

// SetClientPIDs installs the seam that ends a hosted root when its client
// process exits (#2233); see PIDManager.SetClientPIDs. Nil disables it. Call
// before Run, together with SetSessionHosts.
func (d *SessionDetector) SetClientPIDs(hooks map[string]agent.ClientPIDsFunc) {
	d.pidMgr.SetClientPIDs(hooks)
}

// SetLauncherReadGate installs the check that the launcher read is granted,
// so the LauncherPID hook is not run for a read that would be refused
// (#2083). Nil allows it. Call before Run.
func (d *SessionDetector) SetLauncherReadGate(fn func() bool) {
	d.pidMgr.SetLauncherReadGate(fn)
}

// SetHostGate installs the session-admission seam that rejects a candidate PID
// launched by something other than a known terminal or IDE (#784). Both args
// nil disables the check. Call before Run.
//
// isKnownHost is handed the session id it is deciding about so the gate can
// name it when it admits on a walk it could not complete (#1525); see
// PIDManager's field comment for why the id travels inward rather than the
// outcome travelling out.
func (d *SessionDetector) SetHostGate(requireKnownHost map[string]bool, isKnownHost func(sessionID string, pid int) bool) {
	d.pidMgr.SetHostGate(requireKnownHost, isKnownHost)
}

// SetHostGatePIDs installs, per adapter, the lookup for the process the host
// gate judges where that is not the one binding finds (#2330). Nil judges the
// bound one for every adapter. Call before Run.
func (d *SessionDetector) SetHostGatePIDs(pids map[string]agent.PIDDiscoverFunc) {
	d.pidMgr.SetHostGatePIDs(pids)
}

// SetConsentGate installs the per-adapter observe-consent check (#570).
// Call before Run. Production wires PermissionService.ObserveGranted; nil
// (the default) allows everything.
func (d *SessionDetector) SetConsentGate(fn func(adapter string) bool) {
	d.consentGate = fn
	d.pidMgr.SetConsentGate(fn)
}
