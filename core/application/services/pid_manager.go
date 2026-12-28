// PIDManager handles process lifecycle for sessions: CWD-based PID discovery,
// ProcessWatcher registration, exit handling, and periodic liveness sweeps.
// It was extracted from SessionDetector to separate process management from
// session detection.
package services

import (
	"sync"
	"sync/atomic"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// LiveCWDsFunc returns the set of working directories currently held by live
// processes whose binary name matches processName. Implementations live in
// the processlifecycle adapter; the function is injected to preserve the
// hexagonal layering. A nil result with a nil error means "no live processes
// matched"; a non-nil error means the lookup failed and callers should treat
// the answer as unknown (do NOT delete sessions on this signal).
type LiveCWDsFunc func(processName string) (map[string]struct{}, error)

// LauncherEnvReader captures the terminal/IDE identity from the process env
// of pid. Returns nil when env cannot be read or no launcher is identifiable.
// Implementations must never block longer than a couple of seconds and must
// never prompt the user (no TCC). The real implementation lives in the
// processlifecycle adapter and is injected to preserve the hexagonal layering.
//
// hostKnown distinguishes "this read established that there is no host window"
// from "this read could not determine one" (#1485). Only the first is evidence.
// The distinction exists because a herdr pane's host lives in a separate
// process found by an external probe, and that probe has three outcomes rather
// than two: attached, detached, or it never ran. Every caller that MERGES a
// read into a launcher it already holds must decline to clear host fields on
// hostKnown == false — their emptiness carries no information. Callers that
// only CAPTURE a first launcher may ignore it (captureLauncher does, and says
// why). An implementation that cannot look at all — a platform with no probe,
// a revoked consent — returns false rather than true.
type LauncherEnvReader func(pid int) (l *session.Launcher, hostKnown bool)

// RouteReader observes a session's provider-endpoint route (issue #2002):
// from pid's process env, and for a Claude Code session from its settings
// files first (issue #2010) — which is why it is handed the session's
// adapter and working directory, the directory those files are found from.
// Unlike LauncherEnvReader it carries no hostKnown-style completeness flag,
// and it is captured once at first PID assignment (captureRoute) and not
// re-evaluated. That is exact for the process env, which is fixed at exec
// time. It is not exact for settings: Claude Code applies a saved change to
// a settings file's env block in the running session (its env-var
// documentation), and nothing re-reads the files: captureRoute and
// backfillRoute leave any informative route in place, so a mid-session edit
// is never reflected for that session (a new session reads afresh).
// routedkey.Reader re-checks the route file's base URL before each key read,
// which covers an edit away from the provider's host, not one towards it. Always returns a non-nil observation — the reader itself
// distinguishes denied/unreadable/absent/malformed/observed
// (processlifecycle.ObserveRoute / ObserveClaudeCodeRoute) rather than
// collapsing any of them to nil. The real implementation lives in the
// processlifecycle adapter and is injected to preserve the hexagonal
// layering.
type RouteReader func(pid int, adapter, cwd string) *session.RouteObservation

// BackgroundReader reports adapter-specific background-agent metadata for a PID
// (e.g. Claude Code's kind:"bg" registry entry for an Agent-View background
// agent). Returns nil for ordinary interactive sessions or PIDs the adapter
// doesn't recognize. The real reader lives in the claudecode adapter and is
// injected to preserve the hexagonal layering (#744).
type BackgroundReader func(pid int) *session.BackgroundAgent

// HerdrPaneRecorder hands the launcher reader the herdr pane a process
// reported about ITSELF, keyed by pid (#1936).
//
// It is a one-way seam on purpose: this layer never reads the recorded value
// back. The recorded pane's only consumer is the reader — the pane has to be
// known BEFORE ReadLauncherEnv resolves the attached client, or the session
// gets an address with no window — so recording and then re-reading through
// LauncherEnvReader is what puts it in front of that resolution without this
// package learning how a herdr pane is confirmed.
//
// Nil (tests, demo mode, a revoked launcher consent) disables the self-report
// path entirely, and disabling it costs nothing that was not already absent:
// the reader keeps resolving panes the way it does for every other agent.
type HerdrPaneRecorder func(pid int, paneID, socketPath string)

// PIDManager manages the process lifecycle for sessions. It discovers PIDs,
// registers them with ProcessWatcher, handles exits, and sweeps dead processes.
type PIDManager struct {
	pw          outbound.ProcessWatcher    // optional — nil disables PID tracking
	repo        outbound.SessionRepository // shared with SessionDetector
	log         outbound.Logger
	broadcaster outbound.PushBroadcaster // optional
	readyTTL    time.Duration            // max idle time for ready sessions

	// pidDiscovers maps adapter name → PID discovery function.
	// Nil or missing entry means no PID discovery for that adapter.
	pidDiscovers map[string]agent.PIDDiscoverFunc
	// sharedPIDOwners is opt-in. The consent gate applies before each probe.
	sharedPIDOwners map[string]agent.SharedPIDOwnerFunc
	// releasedPIDs is opt-in too, behind the same consent gate (#2080).
	releasedPIDs map[string]agent.ReleasedPIDFunc
	// pidClaims is opt-in too, behind the same consent gate (#2330).
	pidClaims   map[string]agent.PIDClaimFunc
	consentGate func(adapter string) bool

	// processNames maps adapter name → OS process name (the binary `pgrep -x`
	// would match). Used by the startup zombie sweep to detect orphaned
	// sessions of DB-backed adapters (OpenCode), where transcript-mtime
	// staleness can't tell a live session from a historical row.
	// Nil or missing entry disables the DB-backed-orphan check for that
	// adapter — those sessions are kept until their PID is discovered.
	processNames map[string]string

	// liveCWDs is the live-process lookup used by the DB-backed-orphan
	// branch of the startup zombie sweep. Injected from main.go (typically
	// processlifecycle.LiveCWDs). Nil disables the branch.
	liveCWDs LiveCWDsFunc

	// launcherEnv reads launcher env from a PID. Optional — nil skips capture.
	launcherEnv LauncherEnvReader

	// routeEnv observes a session's provider-endpoint route from a PID
	// (#2002). Optional — nil skips capture.
	routeEnv RouteReader

	// herdrPaneRecorder forwards a session's own report of the herdr pane it
	// runs in to the launcher reader. Optional — nil skips the self-report
	// path (#1936).
	herdrPaneRecorder HerdrPaneRecorder

	// background reads background-agent metadata from a PID. Optional — nil
	// skips capture (#744).
	background BackgroundReader

	// argvExcluders maps adapter name → its Process.ExcludeArgv predicate, and
	// readArgv reads a live PID's argv. Together they let the liveness sweep
	// reap a session bound to a still-alive PID that is actually the adapter's
	// background infra (e.g. Claude Code's --bg-spare pool helper sharing the
	// session's cwd) rather than the interactive process — the ghost in #727.
	// Both nil disables the check; installed once at startup via SetInfraReaper.
	argvExcluders map[string]func([]string) bool
	readArgv      func(pid int) []string

	// requireKnownHost maps adapter name → whether Process.RequireKnownHost is
	// set, and isKnownHost checks a PID's process ancestry against known
	// terminals/IDEs. Together they let session admission reject a candidate
	// PID that is real and alive but was launched by something other than an
	// interactive terminal or IDE (e.g. CodexBar keeping an Antigravity `agy`
	// process running for quota polling — issue #784). Both nil disables the
	// check; installed once at startup via SetHostGate.
	//
	// isKnownHost takes the session id it is deciding about purely so it can
	// SAY so: the gate is the only place that knows the pid and why it decided,
	// and this layer is the only place that knows the id the session is about
	// to get, so a line that can name a phantom admission needs the id passed
	// inward (#1525). Nothing here reads a verdict out of it beyond the bool.
	//
	// hostGatePIDs maps adapter name → its Process.HostGatePID, the lookup for
	// the process the gate judges where that is not the one binding finds
	// (#2330). Installed once at startup via SetHostGatePIDs.
	requireKnownHost map[string]bool
	isKnownHost      func(sessionID string, pid int) bool
	hostGatePIDs     map[string]agent.PIDDiscoverFunc

	// onSessionDeleted is called when a session is deleted so the caller can
	// clean up its own tracking structures (e.g. projectSessions map).
	onSessionDeleted func(sessionID string)

	// onSessionRemoved is called from deleteSession — the single choke point
	// for an actual repo-row removal — with the session's last known state,
	// just before that row is deleted. Unlike onSessionDeleted (id-only, and
	// also fired earlier from HandleProcessExit before any state is loaded),
	// this exists so a caller can cache the state itself: SessionDetector
	// uses it to let a hook that authoritatively signals turn-done but loses
	// the teardown race still settle the session to ready instead of being
	// silently dropped (issue #1772). Optional; nil disables the cache.
	onSessionRemoved func(*session.SessionState)

	// onSessionReplaced is called by cleanupStalePIDHolders with the root
	// session it is about to delete and the pid that a new session took from
	// it, right after onSessionDeleted fires for the same id. SessionDetector uses
	// it to let the replaced session's own hooks revive it when the
	// replacement was wrong (issue #2059). Optional.
	onSessionReplaced func(old *session.SessionState, pid int)

	// onChildDeleted is called when a child session is removed by the
	// liveness sweep so the SessionDetector can re-evaluate the parent.
	// Without this the parent can be left stuck in `working` forever
	// when it was being held active solely because of the just-deleted
	// child (see hasActiveChildren in session_detector_subagent.go).
	onChildDeleted func(parentID string)

	// onSessionSuperseded is called when a presession is retired because a
	// real session was reconciled onto the same identity (same PID, or same
	// adapter+project/CWD). Unlike onSessionDeleted, it carries BOTH ids, so
	// a subsystem that keeps its own per-session state can carry that state
	// forward onto the new id instead of losing it — the presession row is
	// about to be deleted outright, unlike onSessionDeleted's other callers
	// which only need to forget the old id (issue #997). No subsystem
	// registers a handler since #1875 retired terminal read-back; the seam is
	// kept because every reconciliation path already reports through it.
	onSessionSuperseded func(oldID, newID string)

	// pendingPIDs stores PIDs discovered by background goroutines, to be
	// applied by processActivity on its next run. This avoids a race where
	// HandlePIDAssigned's load-modify-save overwrites a state transition
	// made by processActivity (e.g. working → ready).
	pendingMu   sync.Mutex
	pendingPIDs map[string]int

	// preSessionPIDs holds, per real session, the PID of the one pre-session
	// it retired (issue #2042). DiscoverPIDWithRetry falls back to it only when
	// the adapter's own first discovery attempt finds nothing. Guarded by
	// pendingMu.
	preSessionPIDs map[string]int

	// assignMu serializes every critical section that reads or writes the repo's
	// shared *SessionState pointers: HandlePIDAssigned's load-modify-save +
	// same-PID cleanup scan, claimedPIDs' scan, AND the SessionDetector event
	// loop's own load-modify-save in processActivity (via WithSessionStateLock).
	// The PID-discovery goroutine spawned by processActivity runs concurrently
	// with that same processActivity call; without a shared lock, assignPIDLocked
	// writes state.PID while processActivity writes state.State on the same
	// pointer (issue #606). Never held across detector callbacks (Watch/delete
	// run after assignPIDLocked releases it) so it can't invert with any
	// SessionDetector lock.
	assignMu sync.Mutex
	// assignmentMu serializes competing PID claims while ownership probes run
	// outside assignMu. It is released before watcher and deletion callbacks.
	assignmentMu sync.Mutex

	// releaseStreaks counts, per root, how many sweeps in a row its release
	// probe answered "released" (#2080), and misboundRoots holds the roots
	// whose PID discovery named another owner when a streak ran out; see
	// endReleasedRoots. releaseMu serializes the whole release step, because
	// the sweep goroutine and a test's direct CheckPIDLiveness call can
	// overlap.
	releaseMu      sync.Mutex
	releaseStreaks map[releaseKey]int
	misboundRoots  map[releaseKey]bool

	// sessionHosts maps adapter name → its Process.SessionHostArgv, and
	// hostReadArgv reads a live PID's argv; together they recognize a root
	// bound to its adapter's session host. The presession sweep's pairing
	// reads them directly in hostGroups/pairHostedRoots, and needs a
	// LauncherPID too (#2082); onSessionHost reads them for the launcher
	// backfill/refresh skip (boundToSessionHost, #2083), the ready-TTL host
	// rule (idlesOnHost, #2107) and the launcher-capture skip
	// (hostedWithoutClient, #2107). Both nil disables every one of these;
	// installed once at startup via SetSessionHosts.
	sessionHosts map[string]func([]string) bool
	hostReadArgv func(pid int) []string
	// launcherPIDs maps adapter name → its Process.LauncherPID: for a root
	// bound to a host process, the process whose env and tty feed the
	// launcher instead (#2083). Its absence for an adapter is read as "this
	// adapter's hosts have no client" by the pairing gate (hostGroups) and the
	// launcher-capture skip (hostedWithoutClient), so it is wired together with
	// sessionHosts; see SetLauncherPIDs. Installed once at startup via
	// SetLauncherPIDs. Consulted only behind observe consent.
	launcherPIDs map[string]agent.LauncherPIDFunc
	// launcherReadAllowed reports whether the launcher read the hook's answer
	// feeds is granted. Nil allows it; installed via SetLauncherReadGate.
	launcherReadAllowed func() bool
	// hostClaims holds the hosted roots that have already retired a
	// placeholder, so a root retires at most one however many sweeps see it;
	// see hostedPlaceholderVictims. hostClaimMu guards it for the same reason
	// releaseMu exists.
	hostClaimMu sync.Mutex
	hostClaims  map[string]bool

	// clientPIDs maps adapter name → its Process.ClientPIDs, and rootClients
	// holds the client process recorded for a hosted root, whose exit ends it;
	// see pid_manager_clients.go. In memory only: a restarted daemon finds again
	// just a client that is alone in its root's cwd (linkClient). clientMu guards
	// rootClients and is held across no call.
	clientPIDs  map[string]agent.ClientPIDsFunc
	clientMu    sync.Mutex
	rootClients map[string]int

	// recorder captures lifecycle events for offline replay (optional).
	// Set by SessionDetector.SetRecorder.
	recorder    outbound.EventRecorder
	recorderSeq *int64 // shared with SessionDetector for monotonic ordering
}

// PIDManagerDeps bundles NewPIDManager's dependencies. PW and Broadcaster may
// be nil (optional). ProcessNames + LiveCWDs may both be nil — that disables
// the DB-backed-orphan branch of the startup zombie sweep.
type PIDManagerDeps struct {
	PW               outbound.ProcessWatcher
	Repo             outbound.SessionRepository
	Log              outbound.Logger
	Broadcaster      outbound.PushBroadcaster
	ReadyTTL         time.Duration
	PIDDiscovers     map[string]agent.PIDDiscoverFunc
	SharedPIDOwners  map[string]agent.SharedPIDOwnerFunc
	ReleasedPIDs     map[string]agent.ReleasedPIDFunc
	PIDClaims        map[string]agent.PIDClaimFunc
	ProcessNames     map[string]string
	LiveCWDs         LiveCWDsFunc
	OnSessionDeleted func(sessionID string)
	OnSessionRemoved func(*session.SessionState)
	// OnSessionReplaced: see PIDManager.onSessionReplaced.
	OnSessionReplaced func(old *session.SessionState, pid int)
}

// NewPIDManager creates a PIDManager with the given dependencies.
func NewPIDManager(deps PIDManagerDeps) *PIDManager {
	return &PIDManager{
		pw:                deps.PW,
		repo:              deps.Repo,
		log:               deps.Log,
		broadcaster:       deps.Broadcaster,
		readyTTL:          deps.ReadyTTL,
		pidDiscovers:      deps.PIDDiscovers,
		sharedPIDOwners:   deps.SharedPIDOwners,
		releasedPIDs:      deps.ReleasedPIDs,
		pidClaims:         deps.PIDClaims,
		processNames:      deps.ProcessNames,
		liveCWDs:          deps.LiveCWDs,
		onSessionDeleted:  deps.OnSessionDeleted,
		onSessionRemoved:  deps.OnSessionRemoved,
		onSessionReplaced: deps.OnSessionReplaced,
		pendingPIDs:       make(map[string]int),
		preSessionPIDs:    make(map[string]int),
		rootClients:       make(map[string]int),
	}
}

// SetConsentGate keeps shared-PID lock reads behind the adapter's observe grant.
// Nil keeps direct tests and replay tooling unrestricted.
func (pm *PIDManager) SetConsentGate(fn func(adapter string) bool) {
	pm.consentGate = fn
}

// observeAllowed reports whether adapter's observe consent is granted. A nil
// gate allows everything, as SessionDetector.observeAllowed does.
func (pm *PIDManager) observeAllowed(adapter string) bool {
	return pm.consentGate == nil || pm.consentGate(adapter)
}

// SetRecorder enables lifecycle event recording on this PIDManager.
// The shared sequence counter ensures monotonic ordering across the
// SessionDetector and PIDManager.
func (pm *PIDManager) SetRecorder(r outbound.EventRecorder, seq *int64) {
	pm.recorder = r
	pm.recorderSeq = seq
}

// SetChildDeletedHandler registers a callback invoked whenever a child
// session is deleted by the liveness sweep. The parent's ID is passed so
// the caller can re-evaluate the parent, which may have been held in
// `working` solely because of that child.
func (pm *PIDManager) SetChildDeletedHandler(fn func(parentID string)) {
	pm.onChildDeleted = fn
}

// SetSessionSupersededHandler registers a callback invoked whenever a
// presession is retired in favor of a reconciled real session — from every
// PIDManager-owned path that performs that reconciliation (same-PID match at
// PID-assignment time, and both the seed-time and periodic pre-session
// sweeps). Both ids are passed so the caller can re-key any per-session state
// it owns onto the new id before the presession row is deleted (issue #997).
func (pm *PIDManager) SetSessionSupersededHandler(fn func(oldID, newID string)) {
	pm.onSessionSuperseded = fn
}

// SetLauncherEnvReader installs a reader that captures launcher identity
// (terminal/IDE env vars) from a session's PID. Called once at startup.
// Nil disables launcher capture.
func (pm *PIDManager) SetLauncherEnvReader(fn LauncherEnvReader) {
	pm.launcherEnv = fn
}

// SetRouteReader installs a reader that observes a session's provider
// endpoint from its PID (#2002). Called once at startup. Nil disables route
// capture — captureRoute then leaves state.Route nil, same as a session that
// predates this field.
func (pm *PIDManager) SetRouteReader(fn RouteReader) {
	pm.routeEnv = fn
}

// SetHerdrPaneRecorder installs the seam that hands a session's own report of
// its herdr pane to the launcher reader (#1936). Nil disables the self-report
// path. Called once at startup.
func (pm *PIDManager) SetHerdrPaneRecorder(fn HerdrPaneRecorder) {
	pm.herdrPaneRecorder = fn
}

// SetBackgroundReader installs a reader that flags a session as a background
// agent (e.g. a detached Claude Code Agent View bg agent) when its PID is
// assigned. Nil disables the check. Called once at startup (#744).
func (pm *PIDManager) SetBackgroundReader(fn BackgroundReader) {
	pm.background = fn
}

// SetInfraReaper installs the seam the liveness sweep uses to reap a session
// bound to a still-alive PID that is the adapter's background infrastructure
// rather than the interactive session (issue #727). excluders maps adapter name
// → Process.ExcludeArgv; readArgv reads a PID's argv. Both nil (the default, and
// what tests/demo mode leave) disables the check. Called once at startup.
func (pm *PIDManager) SetInfraReaper(excluders map[string]func([]string) bool, readArgv func(pid int) []string) {
	pm.argvExcluders = excluders
	pm.readArgv = readArgv
}

// SetSessionHosts installs the seam that recognizes a root bound to its
// adapter's session host: the presession sweep uses it to retire the
// placeholder a hosted root's client left behind (#2082, with SetLauncherPIDs
// too), the liveness sweep to let the ready TTL end an idle root such a host
// still holds (idlesOnHost, #2107), and launcher capture to skip a root on a
// host with no client (hostedWithoutClient). hosts maps adapter name →
// Process.SessionHostArgv; readArgv reads a PID's argv. Both nil (the default,
// and what tests/demo mode leave) disables all of these, and the launcher
// backfill/refresh skip of #2083 (boundToSessionHost) with them; see the
// sessionHosts field. Called once at startup.
func (pm *PIDManager) SetSessionHosts(hosts map[string]func([]string) bool, readArgv func(pid int) []string) {
	pm.sessionHosts = hosts
	pm.hostReadArgv = readArgv
}

// SetLauncherPIDs installs the seam launcher capture uses to read a hosted
// root's launcher from the process the user talks to (#2083). hooks maps
// adapter name → Process.LauncherPID. Nil (the default, and what tests/demo
// mode leave) keeps every launcher read on the session's own PID — except
// where SetSessionHosts is wired: there an adapter with no entry here is one
// whose hosts have no client, so a root on its host captures no launcher
// (hostedWithoutClient, #2107) and pairs with no placeholder (hostGroups).
// Startup wires the two together. Called once at startup.
func (pm *PIDManager) SetLauncherPIDs(hooks map[string]agent.LauncherPIDFunc) {
	pm.launcherPIDs = hooks
}

// SetLauncherReadGate installs the check that the launcher read is granted
// (#2083): the LauncherPID hook's answer feeds only that read, so while it is
// not granted the hook's process scan is skipped. Nil (tests, demo mode)
// allows it. Checked per call, so a grant takes effect on the next read.
func (pm *PIDManager) SetLauncherReadGate(fn func() bool) {
	pm.launcherReadAllowed = fn
}

// SetHostGate installs the seam session admission uses to reject a candidate
// PID launched by something other than a known terminal or IDE (issue #784).
// requireKnownHost maps adapter name → Process.RequireKnownHost; isKnownHost
// resolves a PID's process ancestry. Both nil (the default, and what
// tests/demo mode leave) disables the check. Called once at startup.
func (pm *PIDManager) SetHostGate(requireKnownHost map[string]bool, isKnownHost func(sessionID string, pid int) bool) {
	pm.requireKnownHost = requireKnownHost
	pm.isKnownHost = isKnownHost
}

// SetHostGatePIDs installs the per-adapter lookup for the process the host gate
// judges (Process.HostGatePID, #2330). Nil, or no entry for an adapter, judges
// the process its PID discovery names. Called once at startup.
func (pm *PIDManager) SetHostGatePIDs(pids map[string]agent.PIDDiscoverFunc) {
	pm.hostGatePIDs = pids
}

// record emits a lifecycle event if recording is enabled.
func (pm *PIDManager) record(ev lifecycle.Event) {
	if pm.recorder == nil {
		return
	}
	if pm.recorderSeq != nil {
		ev.Seq = atomic.AddInt64(pm.recorderSeq, 1)
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	pm.recorder.Record(ev)
}

// broadcast sends a push notification if a broadcaster is configured.
func (pm *PIDManager) broadcast(msgType string, state *session.SessionState) {
	if pm.broadcaster != nil {
		pm.broadcaster.Broadcast(outbound.PushMessage{Type: msgType, Session: state})
	}
}
