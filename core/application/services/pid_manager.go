// PIDManager handles process lifecycle for sessions: CWD-based PID discovery,
// ProcessWatcher registration, exit handling, and periodic liveness sweeps.
// It was extracted from SessionDetector to separate process management from
// session detection.
package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
	// child (see hasActiveChildren in session_detector.go).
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

// RequiresKnownHost reports whether adapter has opted into the host-ancestry
// admission gate (Process.RequireKnownHost), so callers can decide whether
// it's worth resolving a cwd before calling AllowsSession.
func (pm *PIDManager) RequiresKnownHost(adapter string) bool {
	return pm.requireKnownHost[adapter]
}

// AllowsSession reports whether a new session should be admitted for adapter,
// given the candidate PID (if any) a synchronous one-shot discovery attempt
// finds at cwd. Adapters that don't opt into RequireKnownHost always return
// true — this check is additive and inert everywhere except antigravity.
//
// When the adapter opts in: a PID discovered now but whose ancestry doesn't
// resolve to a known terminal/IDE rejects admission outright, so no
// SessionState (and no menu-bar circle) is ever created for it. No PID found
// yet fails open — discovery is best-effort and a real session's process is
// virtually always already running by the time its transcript file appears,
// but a rare timing race must not block a legitimate session forever.
//
// Uses the same claim-aware disambiguator as TryDiscoverPID (via sessionID)
// so this check and the real PID binding that follows always agree on which
// PID they're looking at — a mismatch would let the gate ancestry-check a
// stale/unrelated PID sharing the same cwd instead of the one that's actually
// about to be bound. An adapter that declares a HostGatePID gives that up on
// purpose: the gate judges only what that lookup names, and binding may name
// another process, which is then admitted unjudged (hostGateCandidate).
//
// Note what a `true` from here does and does not mean, because #1525 turned on
// it: only the LAST return is a gate outcome. The four before it — the adapter
// did not opt in, no discoverer is installed, no PID was found, no gate is
// wired — are admissions the gate was never asked about, and they are
// indistinguishable from a resolved interactive host at this layer and at every
// layer above it. That is why the gate's own outcomes are counted where they
// are decided rather than here.
func (pm *PIDManager) AllowsSession(sessionID, adapter, cwd, transcriptPath string) bool {
	if !pm.requireKnownHost[adapter] {
		return true
	}
	pid := pm.hostGateCandidate(sessionID, adapter, cwd, transcriptPath)
	if pid == 0 {
		return true
	}
	if pm.isKnownHost == nil {
		return true
	}
	return pm.isKnownHost(sessionID, pid)
}

// hostGateCandidate returns the PID the host gate judges for a session, or 0
// when there is none: the adapter's HostGatePID's answer when it declares one,
// else the PID binding would name.
func (pm *PIDManager) hostGateCandidate(sessionID, adapter, cwd, transcriptPath string) int {
	discover := pm.hostGatePIDs[adapter]
	if discover == nil {
		return pm.DiscoverPIDOnly(sessionID, adapter, cwd, transcriptPath)
	}
	pid, err := discover(cwd, transcriptPath, pm.claimAwareDisambiguate(sessionID))
	if err != nil {
		return 0
	}
	return pid
}

// captureLauncher invokes the launcher-env reader if one is installed and
// the session does not yet have a launcher recorded. Safe to call multiple
// times; only populates on the first successful read.
//
// The read is of launcherSourcePID's answer, which is pid itself except for a
// root its adapter's Process.LauncherPID attributes to another process
// (#2083); state.PID is never changed here. A root bound to a host with no
// client (hostedWithoutClient) captures none (#2107): the host's env is the
// spawning client's, not the session's.
func (pm *PIDManager) captureLauncher(state *session.SessionState, pid int) {
	if pm.launcherEnv == nil || state == nil || state.Launcher != nil || pid <= 0 {
		return
	}
	if pm.hostedWithoutClient(state.Adapter, pid) {
		return
	}
	// hostKnown is deliberately ignored: a first capture has no stored host to
	// protect, and refusing the read over an unresolved one would leave the
	// session with no Launcher at all — losing the herdr address, and with it
	// herdr host resolution, to buy nothing. The refresh paths, which do have
	// something to lose, are where it is honoured (#1485).
	if l, _ := pm.launcherEnv(pm.launcherSourcePID(state, pid)); l != nil {
		state.Launcher = l
	}
}

// launcherSourcePID returns the PID whose env and tty feed state's launcher
// while state is bound to pid: its adapter's Process.LauncherPID answer when
// that names a process (#2083), else pid. The hook reads the adapter's own
// processes, so it runs only behind the adapter's observe consent, like
// sharedPIDOwners and releasedPIDs, and only while the launcher read it feeds
// is granted.
//
// Its caller is captureLauncher, so it runs on three paths, each where the
// launcher read it feeds already runs and only while the session has no
// launcher yet. Both bind paths hold assignMu: assignPIDLocked takes it
// directly, and the detector's applyPendingPID runs inside
// processActivityLocked, which both of its callers wrap in
// WithSessionStateLock (read in session_detector_activity.go). The third is
// the startup seed (backfillLauncher). Its cost is the adapter's to bound;
// codex's is described on codex.LauncherPID.
// refreshMultiplexerHosts skips a hosted root rather than ask it on every
// sweep, and AdoptSelfReportedHerdrPane does not consult it: only pi's hooks
// send that report, and pi declares no LauncherPID.
func (pm *PIDManager) launcherSourcePID(state *session.SessionState, pid int) int {
	hook := pm.launcherPIDs[state.Adapter]
	if hook == nil || !pm.observeAllowed(state.Adapter) {
		return pid
	}
	if pm.launcherReadAllowed != nil && !pm.launcherReadAllowed() {
		return pid
	}
	if src := hook(state.CWD, state.TranscriptPath, pid); src > 0 {
		return src
	}
	return pid
}

// boundToSessionHost reports whether state is bound to its adapter's session
// host (Process.SessionHostArgv) and that adapter declares a LauncherPID —
// the roots whose launcher must never be read from their own PID once set
// (#2083). Behind observe consent, because it reads the bound PID's argv.
func (pm *PIDManager) boundToSessionHost(state *session.SessionState) bool {
	return pm.launcherPIDs[state.Adapter] != nil && pm.onSessionHost(state.Adapter, state.PID)
}

// captureRoute invokes the route reader if one is installed and the session
// does not yet have an INFORMATIVE route recorded. Safe to call multiple
// times.
//
// RouteDenied is deliberately NOT locked in the way every other status is:
// it means "the permission was pending or denied at read time", a fact about
// consent state, not about the process's environment — and consent can
// change after this capture runs. Every other status
// (observed/absent/unreadable/malformed) is locked in on first read,
// matching captureLauncher's own set-once shape for Launcher. For an
// env-sourced route that is exact (the env is fixed at exec time); for a
// settings-sourced one it is the value at first assignment — see
// RouteReader for the mid-session-edit limitation.
//
// Before this guard existed, ObserveRoute's non-nil-on-every-call contract
// (unlike LauncherEnvReader, which returns nil on denial) meant the very
// first capture attempt under a pending grant stored `denied` permanently:
// state.Route != nil was already true, so no later call — including
// backfillRoute below — ever looked again, even after the user granted the
// permission. A caller must still supply a FRESH grant-state read each call
// (the wiring in startup.go reads permService.Granted per invocation) for
// the retry to see the grant.
func (pm *PIDManager) captureRoute(state *session.SessionState, pid int) {
	if pm.routeEnv == nil || state == nil || pid <= 0 {
		return
	}
	if state.Route != nil && state.Route.Status != session.RouteDenied {
		return
	}
	state.Route = pm.routeEnv(pid, state.Adapter, state.CWD)
}

// captureBackground flags state as a background agent when the reader recognizes
// its PID, stamping Detached from the captured Launcher TTY. Must run AFTER
// captureLauncher so the controlling TTY is known. Returns true when it set
// Background so callers can persist (#744).
//
// Set-once, but only the IDENTIFICATION half: this is a no-op once Background
// is already set, when no reader is installed, or for an unrecognized PID.
// Detached is not an identification, it is derived from a field that is
// explicitly repairable, so it is re-derived by refreshBackgroundDetached on
// the paths that repair it (#1546).
func (pm *PIDManager) captureBackground(state *session.SessionState, pid int) bool {
	if pm.background == nil || state == nil || state.Background != nil || pid <= 0 {
		return false
	}
	bg := pm.background(pid)
	if bg == nil {
		return false
	}
	bg.Detached = detachedFromLauncher(state.Launcher)
	state.Background = bg
	return true
}

// detachedFromLauncher derives BackgroundAgent.Detached from the launcher a
// session currently holds: no controlling terminal ⇒ no window/tab owns it,
// which is the "detached" signature (#744). One function so the first stamp
// and every later re-derivation cannot drift apart on what the badge means.
func detachedFromLauncher(l *session.Launcher) bool {
	return l == nil || l.TTY == ""
}

// refreshBackgroundDetached re-derives Detached for a session that already
// carries a background badge, and reports whether the value moved so the
// caller can persist and push only on a real change. It is #1546.
//
// Launcher.TTY has two ways of being empty and they are not the same fact: the
// process genuinely has no controlling terminal, or the `ps` behind
// processTTY was killed by its 2s ceiling and never answered. Nothing that
// reaches this layer distinguishes them — ReadLauncherEnv discards
// hostIdentity's completeness verdict for the agent's own read — so
// captureBackground's first stamp can be a claim made on no evidence. Read
// that discard carefully before building on it: its stated reasons (see
// ReadLauncherEnv's doc comment) are about the ANCESTRY walk and predate
// #1533 folding the tty probe into the same bit, so the verdict being dropped
// now carries tty information its rationale does not cover.
//
// The rest of the codebase already handles that correctly by treating an empty
// TTY as MISSING rather than absent: launcherBackfillNeedsFor returns
// `tty: l.TTY == ""`, and both refresh paths re-read it until one answers. What
// was missing is the second half — the badge derived from that field never
// followed it, because captureBackground is set-once and a record carrying a
// wrong badge is by definition one that already has a Background. So the
// repair ran and its result was discarded, and since SessionState is persisted
// whole the badge outlived the daemon that wrote it: a permanent amber "no open
// window; runs in the daemon pool" on a session with a perfectly good terminal.
//
// This can only ever move the badge true → false, which is why it is a repair
// and not a new way to be wrong: applyLauncherBackfill copies a fresh TTY only
// when it is non-empty, AdoptHostIdentity refuses to move a client's tty onto a
// pane that has none, and no path ever nils a stored Launcher — so the field
// this reads is monotone once set. Correcting a stale FALSE (an agent whose
// window closed after capture) would need the stored TTY to be invalidated,
// which nothing does today; that is a separate gap, not one this closes.
func refreshBackgroundDetached(state *session.SessionState) bool {
	if state == nil || state.Background == nil {
		return false
	}
	want := detachedFromLauncher(state.Launcher)
	if state.Background.Detached == want {
		return false
	}
	state.Background.Detached = want
	return true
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

// HandleProcessExit deletes a session when its process exits. reason describes
// the triggering edge (e.g. "pid exited (ESRCH)") and is recorded on both the
// KindProcessExited event and the resulting deletion, so a trace explains why
// the session went away (issue #757).
// WHATEVER STATE THE ROW WAS IN — including mid-turn `working` (#1860). #1800
// added a branch in front of this that converted a mid-turn exit into a
// retained `error` row instead, on the theory that a process which vanished
// with a turn open had FAILED rather than finished. It was removed because the
// premise does not hold: irrlicht is not the agent's parent, so no exit status
// is available on any platform, and a segfault, an OOM kill, a `kill -9` and a
// clean exit(0) are one observation. The verdict had to be guessed from the
// session's SHAPE, and the guess was wrong for the two commonest endings — an
// ESC interrupt and a denied tool prompt — because the classifier's activity
// debounce means the exit edge routinely reads a row that has not yet seen
// them. A wrong red is worse than no red, so the whole producer is gone; a
// genuine mid-turn crash now disappears silently, which is the accepted cost.
//
// This is the single-session primitive: it acts on exactly the sessionID it
// is given, once. Two entry points funnel here — the periodic sweep
// (reapDeadOrInfraPID) calls it directly, once per session in its own
// snapshot, and the kqueue/pidfd watcher edge calls it indirectly, once per
// PID holder, via HandleWatcherExit (see that method's doc comment for why a
// single watcher callback needs to fan out here rather than call straight
// through).
func (pm *PIDManager) HandleProcessExit(pid int, sessionID, reason string) {
	pm.record(lifecycle.Event{Kind: lifecycle.KindProcessExited, SessionID: sessionID, PID: pid, Reason: reason})

	if pm.onSessionDeleted != nil {
		pm.onSessionDeleted(sessionID)
	}

	state, loadErr := pm.repo.Load(sessionID)
	if loadErr != nil || state == nil {
		pm.log.LogInfo(logComponentProcessExit, sessionID,
			fmt.Sprintf("pid %d exited but session not found (already cleaned up)", pid))
		return
	}

	pm.log.LogInfo(logComponentProcessExit, sessionID,
		fmt.Sprintf("pid %d exited, deleting session (was %s)", pid, state.State))

	pm.deleteWithChildren(state, reason)
}

// HandleWatcherExit is the fan-out entry point for the process-watcher exit
// edge (kqueue EVFILT_PROC NOTE_EXIT on darwin, pidfd/poll on linux — see
// monitor_darwin.go / monitor_linux.go). The watcher can only ever deliver
// its callback for ONE session per PID: its internal `watched` map is keyed
// by pid alone and last-write-wins, so when N sessions share a PID — a muse
// parent session plus its ParentSessionID-linked goal-reminder /
// verify-reminder subagents, which run in-process and report the same PID —
// only the session that most recently called Watch() for that PID is ever
// named, and N-1 of the others never see process_exited at this edge
// (issue #1962).
//
// This resolves attribution from the session repository instead: it
// snapshots every session currently bound to pid (state.PID == pid) under
// assignMu — the same lock assignPIDLocked and snapshotLivenessStates take —
// then, AFTER releasing the lock, calls the single-session primitive
// HandleProcessExit once per holder. Children (ParentSessionID != "") are
// delivered before parents, so each child is removed by its own edge and the
// parent's deleteWithChildren then finds nothing left to do; see pidHolders'
// own doc comment for why the ordering is sorted rather than left to
// repo.ListAll.
//
// When no session currently holds pid — the watcher's hint was already
// accurate, or something else already cleaned the session up — this still
// calls HandleProcessExit exactly once, with the passed sessionID, so
// today's "pid exited but session not found (already cleaned up)" log line
// and its recorded event are unchanged.
//
// pid <= 0 skips the repository scan entirely and falls through to the
// single-session primitive, matching the guard on essentially every other
// PID check in this file (e.g. reapDeadOrInfraPID). This is defence in
// depth, not a reachable production path: both monitors' Watch rejects
// pid <= 0 outright (see monitor_darwin.go / monitor_linux.go), and each
// Run loop only ever derives pid from a live kevent/pidfd, so the watcher
// callback itself can never carry pid <= 0. Without the guard,
// pidHolders(0) would match every session still waiting on PID discovery —
// state.PID's zero value — and fan process_exited out to all of them
// (TestSessionDetector_HandleProcessExit_PIDZeroDoesNotMassDelete pins
// this).
//
// A hosted root is not among pid's holders when pid is only its client, so the
// roots recorded for pid as a client end here too (endRootsOfClient, #2233).
//
// The periodic sweep never calls this: reapDeadOrInfraPID already iterates
// every session's own liveness snapshot and calls HandleProcessExit
// directly, so routing it through here too would fan out a second time.
func (pm *PIDManager) HandleWatcherExit(pid int, sessionID, reason string) {
	if pid <= 0 {
		pm.HandleProcessExit(pid, sessionID, reason)
		return
	}
	holders := pm.pidHolders(pid)
	if len(holders) == 0 {
		holders = []string{sessionID}
	}
	for _, id := range holders {
		pm.HandleProcessExit(pid, id, reason)
	}
	pm.endRootsOfClient(pid, reason)
}

// rootPIDHolders returns the root sessions other than exclude that hold pid.
// Same lock as pidHolders, for the same reason: it reads state.PID across
// sessions.
func (pm *PIDManager) rootPIDHolders(pid int, exclude string) []*session.SessionState {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	var holders []*session.SessionState
	for _, s := range states {
		if s.PID == pid && s.ParentSessionID == "" && s.SessionID != exclude {
			holders = append(holders, s)
		}
	}
	return holders
}

// pidHolders returns the ids of every session currently bound to pid
// (state.PID == pid), children (ParentSessionID != "") first, each group
// sorted by session id. The production repository never needs this for
// determinism on its own: filesystem.SessionRepository.ListAll builds its
// slice from os.ReadDir (core/adapters/outbound/filesystem/repository.go),
// which returns entries already sorted by filename, and
// cachedSessionRepository.ListAll's deepCopySessions preserves that order
// (both read to confirm this). The sort exists for two things ListAll's
// order does NOT give: a fixed children-before-parents grouping regardless
// of id ordering, and determinism for the mockRepo test double used
// throughout this package's tests, which ranges over a Go map
// (testhelpers_test.go) and so has no stable order of its own. Reads under
// assignMu, the same lock assignPIDLocked and snapshotLivenessStates take,
// so the scan can't race a concurrent PID-discovery write.
func (pm *PIDManager) pidHolders(pid int) []string {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	var children, parents []string
	for _, s := range states {
		if s.PID != pid {
			continue
		}
		if s.ParentSessionID != "" {
			children = append(children, s.SessionID)
		} else {
			parents = append(parents, s.SessionID)
		}
	}
	sort.Strings(children)
	sort.Strings(parents)
	return append(children, parents...)
}

// CleanupZombies is a one-shot synchronous startup sweep that deletes any
// persisted session whose process is provably gone. The same dead-PID and
// PID=0-orphan predicates also run later via SeedPIDs in seedFromDisk, but
// seedFromDisk executes inside the detector goroutine that starts after the
// HTTP server is already serving — so without this synchronous pre-pass the
// API briefly returns zombies inherited from the previous daemon run.
//
// Three predicates, all narrower than CheckPIDLiveness so we never delete an
// in-flight session (at startup nothing is in-flight, but the predicates
// stay conservative anyway in case CleanupZombies is ever called later):
//  1. Known PID and syscall.Kill returns ESRCH        → process exited.
//  2. PID == 0, not a subagent, transcript file has
//     not been modified within orphanTranscriptAge    → orphan that
//     never bound.
//  3. PID == 0, not a subagent, DB-backed transcript
//     (path contains "?session="), no live process of
//     the adapter's binary owns the session's CWD     → DB-backed orphan
//     (the carryover-state case for OpenCode where
//     isStaleTranscript can't help — the WAL is shared
//     across all sessions in the DB).
//
// Note: a "live PID, old record" case is intentionally NOT included. A
// long-idle but still-running agent (user away from keyboard for >2 min)
// would match that predicate and be wiped on the next daemon restart, even
// though the process is fine. Detecting recycled PIDs reliably needs an
// adapter-specific process-name cross-check, which is out of scope here.
//
// Thread-safety (issue #628): this reads shared *SessionState fields without
// assignMu, but it is a startup-only synchronous pass — main.go calls it
// before SessionDetector.Run, so the event loop hasn't started and no
// PID-discovery goroutine (spawned only by onNewSession/processActivity) can
// exist yet to write state.PID concurrently.
//
// Returns the number of sessions deleted.
func (pm *PIDManager) CleanupZombies() int {
	states, err := pm.repo.ListAll()
	if err != nil {
		return 0
	}
	// Memoize live-CWD lookups per adapter for the duration of this sweep —
	// when M ghost candidates share an adapter, the lookup is identical and
	// each call shells out to pgrep. At startup with heavy carryover state,
	// M can easily reach 10+.
	liveLookup := pm.newLiveLookupCache()
	deleted := 0
	for _, state := range states {
		if !pm.isStartupZombie(state, liveLookup) {
			continue
		}
		pm.log.LogInfo("startup-cleanup", state.SessionID,
			fmt.Sprintf("zombie session (pid=%d, state=%s, adapter=%s) — deleting", state.PID, state.State, state.Adapter))
		pm.deleteWithChildren(state, fmt.Sprintf("startup zombie sweep: pid=%d state=%s", state.PID, state.State))
		deleted++
	}
	return deleted
}

// newLiveLookupCache returns a memoizing adapter→live-CWDs lookup backed by
// pm.liveCWDs / pm.processNames. Returns nil when liveCWDs is unset (the
// DB-backed-orphan branch is disabled). The returned closure caches both
// successful results and the "no process name registered" / "lookup failed"
// states so that repeat calls within a single sweep don't re-fork pgrep.
func (pm *PIDManager) newLiveLookupCache() func(adapter string) map[string]struct{} {
	if pm.liveCWDs == nil {
		return nil
	}
	cache := make(map[string]map[string]struct{})
	cached := make(map[string]bool)
	return func(adapter string) map[string]struct{} {
		if cached[adapter] {
			return cache[adapter]
		}
		cached[adapter] = true
		name, ok := pm.processNames[adapter]
		if !ok || name == "" {
			return nil
		}
		live, err := pm.liveCWDs(name)
		if err != nil {
			return nil
		}
		cache[adapter] = live
		return live
	}
}

// HasLiveProcessInCWD reports whether a live process of adapter's binary
// currently has cwd as its working directory. Used by the stale-transcript
// rescue (issue #576): when consent is granted after sessions started, the
// backfill sweep sees idle transcripts whose process is still alive. Returns
// false when the lookup is unavailable or fails — "unknown" must preserve
// the orphan-skip behavior, never force a session into existence. The cwd is
// canonicalized via EvalSymlinks before the membership test because LiveCWDs
// builds its set from OS-canonical CWDOf paths, while transcript-derived
// cwds may carry symlink components (macOS /var → /private/var).
func (pm *PIDManager) HasLiveProcessInCWD(adapter, cwd string) bool {
	if pm.liveCWDs == nil || cwd == "" {
		return false
	}
	name, ok := pm.processNames[adapter]
	if !ok || name == "" {
		return false
	}
	live, err := pm.liveCWDs(name)
	if err != nil || len(live) == 0 {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	_, alive := live[cwd]
	return alive
}

// StaleTranscriptWriter returns the pid of the live process holding
// transcriptPath open for writing, for the stale-transcript admission of issue
// #2081: (pid, nil) for a writer, (0, nil) when the probe found none or was
// not asked, and an error when the probe could not run.
//
// Only an adapter declaring a SharedPIDOwner is asked, because its
// PIDForSession is a per-session probe: read in each such adapter's pid.go
// (codex, dsh and muse on 2026-10-11), each one asks
// processlifecycle.DiscoverPIDByTranscriptWriter about the transcript or its
// session lock. Muse asks about the lock and then the transcript, so a muse
// session nobody holds costs two probes. Kiro-ide (#513) reads the session's
// lease file instead and returns the leasing process only while it is alive
// with a Kiro IDE argv (kiroide/pid.go) — a holder of that one session, not a
// writer, and no lsof. Opencode declares one too (#2107),
// with a cwd-match PIDForSession, and is never asked here: its keys are
// DB-backed (`?session=`), for which isStaleTranscript is false, so
// admitStaleTranscript admits before reaching this probe (see
// agent.Process.SharedPIDOwner). Every other adapter, including
// claude-code, which writes and closes its transcript, gets (0, nil) and no
// probe. The probe sits behind the same observe-consent gate as the shared-PID
// probes. Its darwin cost is the lsof.writer row of the measurement quoted on
// darwinObserver.HoldsForWriting.
func (pm *PIDManager) StaleTranscriptWriter(sessionID, adapter, cwd, transcriptPath string) (int, error) {
	if pm.sharedPIDOwners[adapter] == nil || pm.pidDiscovers[adapter] == nil || !pm.observeAllowed(adapter) {
		return 0, nil
	}
	pid, err := pm.discoverOwner(sessionID, adapter, cwd, transcriptPath)
	if errors.Is(err, agent.ErrOwnerGone) {
		return 0, nil // it looked, and nobody holds the transcript
	}
	return pid, err
}

// isStartupZombie returns true for sessions whose process is provably gone.
// Mirrors the predicate documented on CleanupZombies. liveLookup may be nil
// (disables the DB-backed-orphan branch); callers that need the branch must
// supply one — typically pm.newLiveLookupCache().
func (pm *PIDManager) isStartupZombie(state *session.SessionState, liveLookup func(adapter string) map[string]struct{}) bool {
	if state == nil {
		return false
	}
	if state.PID > 0 {
		return syscall.Kill(state.PID, 0) == syscall.ESRCH
	}
	// Subagents share their parent's PID and are cleaned up via child-
	// specific paths in CheckPIDLiveness.
	if state.ParentSessionID != "" {
		return false
	}
	// DB-backed adapters: WAL is shared across sessions, so transcript-mtime
	// staleness is meaningless. Fall back to "is any process of this adapter
	// owning the session's CWD?" — no owner ⇒ orphan.
	if isDBBackedTranscriptPath(state.TranscriptPath) && state.CWD != "" && liveLookup != nil {
		if live := liveLookup(state.Adapter); live != nil {
			if _, alive := live[state.CWD]; !alive {
				return true
			}
		}
	}
	return isStaleTranscript(state.TranscriptPath)
}

// deleteSession removes one session through a single choke point: caller-side
// tracking is evicted via onSessionDeleted (history rings, projectSessions —
// the leak in #593), the removal is logged and recorded for offline replay
// (same transcript_removed convention as the same-PID cleanup, issue #169),
// and the deletion is broadcast so clients drop the row. Every PIDManager
// session removal must route through here so no path leaks history again.
func (pm *PIDManager) deleteSession(s *session.SessionState, reason string) {
	pm.record(lifecycle.Event{
		Kind:           lifecycle.KindTranscriptRemoved,
		SessionID:      s.SessionID,
		Adapter:        s.Adapter,
		TranscriptPath: s.TranscriptPath,
		Reason:         reason,
	})
	if pm.onSessionDeleted != nil {
		pm.onSessionDeleted(s.SessionID)
	}
	if pm.onSessionRemoved != nil {
		pm.onSessionRemoved(s)
	}
	_ = pm.repo.Delete(s.SessionID)
	pm.unlinkClient(s.SessionID)
	pm.log.LogInfo("session-cleanup", s.SessionID,
		fmt.Sprintf("deleted (%s, state=%s)", reason, s.State))
	pm.broadcast(outbound.PushTypeDeleted, s)
}

// deleteWithChildren removes a session and all its child sessions (subagents).
// reason is recorded on the parent's deletion event so the trace explains why
// it was reaped; children carry "parent deleted" (issue #757).
func (pm *PIDManager) deleteWithChildren(state *session.SessionState, reason string) {
	if states, err := pm.repo.ListAll(); err == nil {
		for _, s := range states {
			if s.ParentSessionID == state.SessionID {
				pm.deleteSession(s, "parent deleted")
			}
		}
	}
	pm.deleteSession(state, reason)
}

// cleanupChildren removes all child sessions of the given parent.
func (pm *PIDManager) cleanupChildren(parentID string) {
	states, err := pm.repo.ListAll()
	if err != nil {
		return
	}
	for _, s := range states {
		if s.ParentSessionID == parentID && !strings.Contains(s.TranscriptPath, "?session=") {
			pm.deleteSession(s, "parent finished — child cleanup")
		}
	}
}

// HandlePIDAssigned records a newly-discovered PID for a session, registers it
// with the ProcessWatcher, and cleans up old sessions that shared the same PID.
//
// The PID is saved directly to the repo AND stored as a pending PID. The direct
// save ensures the PID is persisted even if no subsequent processActivity call
// happens. The pending PID is a safety net: if this direct save races with a
// concurrent processActivity and overwrites a state transition (e.g. working →
// ready), the next processActivity call will consume the pending PID and
// re-classify the state correctly.
func (pm *PIDManager) HandlePIDAssigned(pid int, sessionID string) {
	pm.assignPID(pid, sessionID, "")
}

// assignPID is HandlePIDAssigned, and logs message first. It reports false, with
// nothing logged, recorded or stored, when there is no pid or the session may not
// have it (claimRefused).
func (pm *PIDManager) assignPID(pid int, sessionID, message string) bool {
	if pid <= 0 {
		return false
	}
	state, stale, refused := pm.claimAndStorePID(pid, sessionID, message)
	if refused {
		return false
	}
	if state == nil {
		return true
	}

	// Register with ProcessWatcher for exit monitoring.
	if pm.pw != nil {
		if err := pm.pw.Watch(pid, sessionID); err != nil {
			pm.log.LogError(logComponentSessionDetector, sessionID,
				fmt.Sprintf("failed to watch pid %d: %v", pid, err))
		}
	}

	pm.cleanupStalePIDHolders(stale, sessionID, pid)
	return true
}

// claimAndStorePID is assignPID's part under assignmentMu: the claim is judged and
// the PID stored with no other assignment in between.
func (pm *PIDManager) claimAndStorePID(pid int, sessionID, message string) (state *session.SessionState, stale []*session.SessionState, refused bool) {
	pm.assignmentMu.Lock()
	defer pm.assignmentMu.Unlock()
	if pm.claimRefused(pid, sessionID) {
		return nil, nil, true
	}
	if message != "" {
		pm.log.LogInfo(logComponentSessionDetector, sessionID, message)
	}
	pm.record(lifecycle.Event{Kind: lifecycle.KindPIDDiscovered, SessionID: sessionID, PID: pid})

	// Store pending PID FIRST so processActivity can correct any stale state
	// that our direct save below might overwrite.
	pm.pendingMu.Lock()
	pm.pendingPIDs[sessionID] = pid
	pm.pendingMu.Unlock()

	// Assign the PID and collect stale same-PID sessions under assignMu so
	// concurrent assignments don't race on the shared SessionState pointers.
	// Callbacks (Watch, delete) run after the lock is released.
	claims := pm.snapshotSharedPIDClaims(pid, sessionID)
	confirmed := pm.confirmSharedPIDClaims(pid, claims)
	state, stale = pm.assignPIDLocked(pid, sessionID, confirmed)
	return state, stale, false
}

type sharedPIDClaim struct {
	sessionID, adapter, cwd, transcriptPath string
}

func (pm *PIDManager) snapshotSharedPIDClaims(pid int, sessionID string) []sharedPIDClaim {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	winner := pm.sharedPIDClaimWinnerLocked(sessionID)
	if winner == nil {
		return nil
	}
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	return collectSharedPIDClaimsLocked(states, pid, winner)
}

func (pm *PIDManager) sharedPIDClaimWinnerLocked(sessionID string) *session.SessionState {
	winner, err := pm.repo.Load(sessionID)
	if err != nil {
		return nil
	}
	if winner == nil {
		return nil
	}
	if winner.ParentSessionID != "" {
		return nil
	}
	if pm.sharedPIDOwners[winner.Adapter] == nil {
		return nil
	}
	return winner
}

func collectSharedPIDClaimsLocked(states []*session.SessionState, pid int, winner *session.SessionState) []sharedPIDClaim {
	var claims []sharedPIDClaim
	for _, old := range states {
		if old.Adapter != winner.Adapter {
			continue
		}
		if !isDedupDeleteCandidate(old, pid, winner) {
			continue
		}
		claims = append(claims, sharedPIDClaimOf(old))
	}
	return claims
}

func (pm *PIDManager) confirmSharedPIDClaims(pid int, claims []sharedPIDClaim) map[string]sharedPIDClaim {
	confirmed := make(map[string]sharedPIDClaim)
	for _, claim := range claims {
		if pm.confirmsSharedPID(claim, claim.adapter, pid) {
			confirmed[claim.sessionID] = claim
		}
	}
	return confirmed
}

func (pm *PIDManager) confirmsSharedPID(claim sharedPIDClaim, winnerAdapter string, pid int) bool {
	if pid <= 0 {
		return false
	}
	if claim.adapter != winnerAdapter {
		return false
	}
	probe := pm.sharedPIDOwners[claim.adapter]
	if probe == nil {
		return false
	}
	if !pm.observeAllowed(claim.adapter) {
		return false
	}
	return probe(claim.cwd, claim.transcriptPath, pid)
}

// observeAllowed reports whether adapter's observe consent is granted. A nil
// gate allows everything, as SessionDetector.observeAllowed does.
func (pm *PIDManager) observeAllowed(adapter string) bool {
	return pm.consentGate == nil || pm.consentGate(adapter)
}

func sharedPIDClaimOf(state *session.SessionState) sharedPIDClaim {
	return sharedPIDClaim{
		sessionID: state.SessionID, adapter: state.Adapter,
		cwd: state.CWD, transcriptPath: state.TranscriptPath,
	}
}

func sharedPIDClaimStillMatches(old *session.SessionState, claim sharedPIDClaim) bool {
	return old.Adapter == claim.adapter && old.CWD == claim.cwd && old.TranscriptPath == claim.transcriptPath
}

// cleanupStalePIDHolders deletes every unproven same-PID root in stale. The
// default is exclusive ownership (e.g. /clear replacing a transcript UUID).
// An adapter that proves both roots still own the PID keeps both rows. Each
// deletion emits transcript_removed so the pattern is recoverable from the offline replay
// stream — without it, replay-based analysis sees the old UUID's
// session_created and state transitions but never a corresponding removal,
// and the session looks "leaked" in the recording (issue #169).
func (pm *PIDManager) cleanupStalePIDHolders(stale []*session.SessionState, sessionID string, pid int) {
	for _, old := range stale {
		pm.log.LogInfo(logComponentSessionDetector, old.SessionID,
			fmt.Sprintf("replaced by new session %s (same pid %d) — deleting", sessionID, pid))

		pm.record(lifecycle.Event{
			Kind:           lifecycle.KindTranscriptRemoved,
			SessionID:      old.SessionID,
			Adapter:        old.Adapter,
			TranscriptPath: old.TranscriptPath,
		})

		// Fire before the delete so a re-key handler's own Load(old.SessionID)
		// is guaranteed to still succeed (issue #997).
		if pm.onSessionSuperseded != nil {
			pm.onSessionSuperseded(old.SessionID, sessionID)
		}
		if pm.onSessionDeleted != nil {
			pm.onSessionDeleted(old.SessionID)
		}
		if pm.onSessionReplaced != nil {
			pm.onSessionReplaced(old, pid)
		}

		_ = pm.repo.Delete(old.SessionID)
		pm.broadcast(outbound.PushTypeDeleted, old)
	}
}

// assignPIDLocked persists pid onto sessionID's state and returns it along with
// the unproven non-subagent sessions currently holding the same PID (the stale
// ones the caller should delete). It holds assignMu across the load-modify-save
// and the same-PID scan so concurrent assignments can't race on the repo's
// shared SessionState pointers. Returns (nil, nil) when there is nothing to do
// (session gone, or PID already assigned). Subagent sessions share the parent's
// PID, so no cleanup is reported for them.
func (pm *PIDManager) assignPIDLocked(pid int, sessionID string, confirmed map[string]sharedPIDClaim) (*session.SessionState, []*session.SessionState) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()

	state, _ := pm.repo.Load(sessionID)
	if state == nil || state.PID == pid {
		return nil, nil
	}

	state.PID = pid
	pm.captureLauncher(state, pid)
	pm.captureBackground(state, pid) // after captureLauncher: needs the TTY (#744)
	pm.captureRoute(state, pid)      // independent of the two above (#2002)
	state.UpdatedAt = time.Now().Unix()
	_ = pm.repo.Save(state)

	if state.ParentSessionID != "" {
		return state, nil
	}

	states, err := pm.repo.ListAll()
	if err != nil {
		return state, nil
	}
	// isDedupDeleteCandidate carries the #1960 proc-*-never-evicts-real guard
	// (a scanner poll's later proc-<pid> claim must never delete a real,
	// transcript-backed session already holding the PID — confirmed via live
	// muse recordings and reproduced in
	// TestHandlePIDAssigned_PresessionNeverEvictsRealSession, which stays
	// green under this extraction) alongside the general same-pid duplicate
	// policy this loop used to spell out inline. Both now live in that one
	// predicate, shared with the seed-time (dedupeByPID) and periodic
	// (dedupeByPIDPeriodic) reconciliation paths (issue #1992). A leftover
	// proc-* row this predicate declines to evict here is not orphaned: it is
	// still cleanly retired, in the correct direction, by
	// sweepSupersededPreSessionsPeriodic's PID-match branch on the next
	// SweepDeadPIDs tick (matchPID: "always safe, no grace period").
	return state, stalePIDHolders(states, pid, state, confirmed)
}

func stalePIDHolders(states []*session.SessionState, pid int, winner *session.SessionState, confirmed map[string]sharedPIDClaim) []*session.SessionState {
	var stale []*session.SessionState
	for _, old := range states {
		if !isDedupDeleteCandidate(old, pid, winner) || confirmedSharedPIDHolder(old, winner, confirmed) {
			continue
		}
		stale = append(stale, old)
	}
	return stale
}

func confirmedSharedPIDHolder(old, winner *session.SessionState, confirmed map[string]sharedPIDClaim) bool {
	claim, ok := confirmed[old.SessionID]
	return ok && old.Adapter == winner.Adapter && sharedPIDClaimStillMatches(old, claim)
}

// claimRefused reports whether sessionID may not have pid, as the adapter's
// Process.MayClaimPID decides (#2330). Without that check, a session that ended
// before its process was bound finds the process of a live one in the same
// directory, takes it, and the live row is deleted as the replaced one.
//
// False without a MayClaimPID and for a subagent, which shares its parent's PID.
// The caller holds assignmentMu, so no holder can change before the assignment.
func (pm *PIDManager) claimRefused(pid int, sessionID string) bool {
	adapter, transcriptPath, holders := pm.claimParties(pid, sessionID)
	mayClaim := pm.pidClaims[adapter]
	if mayClaim == nil || !pm.observeAllowed(adapter) {
		return false
	}
	if len(holders) == 0 {
		return !mayClaim(pid, transcriptPath, "")
	}
	for _, holderPath := range holders {
		if !mayClaim(pid, transcriptPath, holderPath) {
			return true
		}
	}
	return false
}

// claimParties returns the root that wants pid and the transcripts of the roots
// of its adapter that would be deleted if it got it. No adapter for a session
// that is gone, is a subagent or has the pid already.
func (pm *PIDManager) claimParties(pid int, sessionID string) (adapter, transcriptPath string, holders []string) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	claimant, _ := pm.repo.Load(sessionID)
	if claimant == nil || claimant.ParentSessionID != "" || claimant.PID == pid || pm.pidClaims[claimant.Adapter] == nil {
		return "", "", nil
	}
	states, _ := pm.repo.ListAll()
	for _, holder := range states {
		if holder.Adapter == claimant.Adapter && isDedupDeleteCandidate(holder, pid, claimant) {
			holders = append(holders, holder.TranscriptPath)
		}
	}
	return claimant.Adapter, claimant.TranscriptPath, holders
}

// ConsumePendingPID returns and removes a pending PID for the given session.
// Called by processActivity to atomically apply PID assignment during the
// normal state-update flow, avoiding the race with direct Save.
func (pm *PIDManager) ConsumePendingPID(sessionID string) (int, bool) {
	pm.pendingMu.Lock()
	defer pm.pendingMu.Unlock()
	pid, ok := pm.pendingPIDs[sessionID]
	if ok {
		delete(pm.pendingPIDs, sessionID)
	}
	return pid, ok
}

// WithSessionStateLock runs fn while holding assignMu, the lock that also
// guards assignPIDLocked's write to the shared *SessionState. The SessionDetector
// event loop wraps its own load-modify-save of session state in this so the
// PID-discovery goroutine it spawns can't write state.PID concurrently with the
// loop writing state.State on the same pointer (issue #606). fn must not call
// back into any PIDManager method that takes assignMu (assignPIDLocked,
// claimedPIDs) — those run only from the spawned goroutine, never inline.
func (pm *PIDManager) WithSessionStateLock(fn func()) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	fn()
}

// claimedPIDs returns the set of PIDs already assigned to sessions other than
// excludeSessionID.
func (pm *PIDManager) claimedPIDs(excludeSessionID string) map[int]bool {
	// Guarded by assignMu: this scan reads state.PID across all sessions and
	// would otherwise race a concurrent assignPIDLocked write.
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	claimed := make(map[int]bool)
	for _, s := range states {
		if s.PID > 0 && s.SessionID != excludeSessionID {
			claimed[s.PID] = true
		}
	}
	return claimed
}

// TryDiscoverPID finds the PID for a session using the adapter-specific
// discovery function. Prefers unclaimed PIDs but falls back to already-
// claimed PIDs when no unclaimed candidate exists (the /clear scenario where
// the same process starts a new transcript). Returns true if a PID was found
// and the session may have it (claimRefused).
func (pm *PIDManager) TryDiscoverPID(sessionID, cwd, transcriptPath, adapter string) bool {
	found, _ := pm.tryDiscoverPID(sessionID, cwd, transcriptPath, adapter)
	return found
}

// tryDiscoverPID is TryDiscoverPID that also returns the adapter's error, for
// the caller that acts on agent.ErrOwnerGone (retryDiscoverPID).
func (pm *PIDManager) tryDiscoverPID(sessionID, cwd, transcriptPath, adapter string) (bool, error) {
	state, _ := pm.repo.Load(sessionID)
	if state != nil && state.PID > 0 {
		return true, nil
	}

	// Pre-sessions encode their PID in the session ID by construction
	// (processlifecycle/scanner.go mints `proc-<pid>`). Skip adapter-level
	// CWD discovery — it can misattribute the PID to a sibling process
	// sharing the same CWD during the new agent's brief pre-`cd` window
	// (issue #345). This bypass intentionally runs before the pw / discoverFn
	// guards below: it only needs to parse the ID and call HandlePIDAssigned,
	// which is safe regardless of whether the adapter has a PIDForSession
	// registered or whether the daemon has a live ProcessWatcher.
	if strings.HasPrefix(sessionID, "proc-") {
		var pid int
		if _, err := fmt.Sscanf(sessionID, "proc-%d", &pid); err == nil && pid > 0 {
			pm.log.LogInfo(logComponentSessionDetector, sessionID,
				fmt.Sprintf("encoded pid %d for %s pre-session", pid, adapter))
			pm.HandlePIDAssigned(pid, sessionID)
			return true, nil
		}
		return false, nil
	}

	if pm.pw == nil {
		return false, nil
	}
	pid, err := pm.discoverOwner(sessionID, adapter, cwd, transcriptPath)
	if err != nil {
		return false, err
	}
	return pm.assignPID(pid, sessionID, fmt.Sprintf("discovered pid %d for %s session", pid, adapter)), nil
}

// DiscoverPIDOnly runs adapter's PID discovery for a session and returns the
// PID it names, or 0, without assigning it (TryDiscoverPID does that).
// AllowsSession and replaced-session revival (issue #2059) use it as evidence.
func (pm *PIDManager) DiscoverPIDOnly(sessionID, adapter, cwd, transcriptPath string) int {
	pid, err := pm.discoverOwner(sessionID, adapter, cwd, transcriptPath)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// errNoPIDDiscovery is discoverOwner's answer for an adapter that declares no
// PID discovery.
var errNoPIDDiscovery = errors.New("adapter declares no pid discovery")

// discoverOwner runs adapter's PID discovery for a session and returns its
// answer uncollapsed: an owner; (0, nil) for "looked and found nobody";
// agent.ErrOwnerGone for "the owner has provably ended"; or any other error for
// "could not ask". DiscoverPIDOnly folds the last three into 0.
func (pm *PIDManager) discoverOwner(sessionID, adapter, cwd, transcriptPath string) (int, error) {
	discover := pm.pidDiscovers[adapter]
	if discover == nil {
		return 0, errNoPIDDiscovery
	}
	return discover(cwd, transcriptPath, pm.claimAwareDisambiguate(sessionID))
}

// claimAwareDisambiguate builds a disambiguator that prefers the highest
// unclaimed PID among candidates sharing a cwd, falling back to the highest
// claimed PID when every candidate is already claimed by another session
// (the /clear scenario). Shared by TryDiscoverPID and AllowsSession so both
// pick the same PID for the same session — they used to disagree (AllowsSession
// passed a nil disambiguate, which falls back to each adapter's own default,
// e.g. antigravity's lowestPID), letting the admission gate ancestry-check a
// different, possibly stale, PID than the one that would actually get bound.
func (pm *PIDManager) claimAwareDisambiguate(sessionID string) func([]int) int {
	claimed := pm.claimedPIDs(sessionID)
	return func(pids []int) int {
		bestUnclaimed, bestAny := 0, 0
		for _, p := range pids {
			if p > bestAny {
				bestAny = p
			}
			if !claimed[p] && p > bestUnclaimed {
				bestUnclaimed = p
			}
		}
		if bestUnclaimed > 0 {
			return bestUnclaimed
		}
		return bestAny
	}
}

// DiscoverPIDWithRetry tries to discover a PID immediately, then retries at
// 500ms, 1s, 2s intervals. This covers the timing where the agent process
// hasn't started yet or the transcript file isn't open yet.
//
// Once a root is bound, it records the client the root belongs to
// (linkClient).
func (pm *PIDManager) DiscoverPIDWithRetry(sessionID, cwd, transcriptPath, adapter string) {
	found := pm.TryDiscoverPID(sessionID, cwd, transcriptPath, adapter)
	offered := pm.takePreSessionPID(sessionID)
	if offered > 0 && pm.inheritPreSessionPID(sessionID, offered) {
		found = true
	}
	if !found {
		pm.retryDiscoverPID(sessionID, cwd, transcriptPath, adapter)
	}
	pm.linkClient(sessionID, offered)
}

// retryDiscoverPID is DiscoverPIDWithRetry's delayed attempts.
//
// When the last one answers agent.ErrOwnerGone, the session is removed: its
// process ended before the daemon could watch it, so no exit will ever arrive,
// and a turn that was open then reads working until the ready TTL (#2192). Only
// the last answer counts. The attempts before it are the time an agent has to
// put its own record in place of the dead process's, for a session a user has
// just reopened.
func (pm *PIDManager) retryDiscoverPID(sessionID, cwd, transcriptPath, adapter string) {
	var err error
	for _, delay := range []time.Duration{500 * time.Millisecond, 1 * time.Second, 2 * time.Second} {
		time.Sleep(delay)
		state, _ := pm.repo.Load(sessionID)
		if state == nil || state.PID > 0 {
			return
		}
		var found bool
		if found, err = pm.tryDiscoverPID(sessionID, cwd, transcriptPath, adapter); found {
			return
		}
	}
	if errors.Is(err, agent.ErrOwnerGone) {
		pm.endOwnerlessRoot(sessionID)
	}
}

// endOwnerlessRoot removes sessionID and its children, unless it has been bound
// to a process since, or is a child: a subagent runs in its parent's process and
// ends with it. It reads the row under assignMu, like stillBoundTo.
func (pm *PIDManager) endOwnerlessRoot(sessionID string) {
	pm.assignMu.Lock()
	state, err := pm.repo.Load(sessionID)
	ownerless := err == nil && state != nil && state.PID == 0 && state.ParentSessionID == ""
	pm.assignMu.Unlock()
	if !ownerless {
		return
	}
	pm.deleteWithChildren(state, "owner process is gone, by the agent's own record — pid discovery")
}

// OfferPreSessionPID records that sessionID retired the pre-session for pid, so
// DiscoverPIDWithRetry can fall back to that process when the adapter's own
// discovery finds nothing (issue #2042). The pre-session match is by project
// or cwd, not by process, so the offer never overrides a discovered PID.
func (pm *PIDManager) OfferPreSessionPID(sessionID string, pid int) {
	if pid <= 0 {
		return
	}
	pm.pendingMu.Lock()
	pm.preSessionPIDs[sessionID] = pid
	pm.pendingMu.Unlock()
}

// takePreSessionPID returns and removes sessionID's offered pre-session PID,
// or 0 when there is none.
func (pm *PIDManager) takePreSessionPID(sessionID string) int {
	pm.pendingMu.Lock()
	defer pm.pendingMu.Unlock()
	pid := pm.preSessionPIDs[sessionID]
	delete(pm.preSessionPIDs, sessionID)
	return pid
}

// inheritPreSessionPID binds pid to sessionID when that process is still
// alive and the session is still unbound. The unbound check is what keeps a
// PID the adapter's discovery just bound from being overwritten. It runs right
// after the first
// discovery attempt rather than after the retries: in the #2042 incident the
// resume process exited 0.5s after its pre-session was retired, and binding it
// is what lets that exit end the session.
func (pm *PIDManager) inheritPreSessionPID(sessionID string, pid int) bool {
	if !pm.IsPIDAlive(pid) {
		return false
	}
	if state, _ := pm.repo.Load(sessionID); state == nil || state.PID != 0 {
		return false
	}
	pm.log.LogInfo(logComponentSessionDetector, sessionID,
		fmt.Sprintf("adapter discovery found no pid; inheriting pid %d from the retired pre-session", pid))
	if !pm.assignPID(pid, sessionID, "") {
		pm.log.LogInfo(logComponentSessionDetector, sessionID,
			fmt.Sprintf("pid %d not inherited: it is not this session's (claimRefused)", pid))
		return false
	}
	return true
}

// SweepDeadPIDs periodically checks all sessions for dead processes and deletes
// them. This is a safety net for cases where kqueue misses an exit (PID not
// registered, daemon restart window, race conditions). Blocks until ctx is
// cancelled. The sweep interval backs off from 5s to 15s when no dead PIDs
// are found for several consecutive sweeps.
func (pm *PIDManager) SweepDeadPIDs(ctx context.Context) {
	// baseInterval is read out of this source, by name and in this spelling, by
	// processlifecycle's TestClientHostReadFitsTheLivenessSweepTick: this handler
	// calls refreshMultiplexerHosts synchronously, so the herdr launcher read has to
	// fit inside one tick, and an adapter can neither import this package nor a
	// function-local const. Renaming or moving it fails that test loudly rather
	// than silently unpinning the bound — which is the intended behaviour, not a
	// nuisance: it means re-pointing the test, or noticing that the coupling has
	// changed.
	const baseInterval = 5 * time.Second
	const backoffInterval = 15 * time.Second
	const cleanThreshold = 3

	ticker := time.NewTicker(baseInterval)
	defer ticker.Stop()

	cleanSweeps := 0
	currentInterval := baseInterval

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			foundDead := pm.CheckPIDLiveness()

			if foundDead {
				cleanSweeps = 0
			} else {
				cleanSweeps++
			}

			var targetInterval time.Duration
			if cleanSweeps >= cleanThreshold {
				targetInterval = backoffInterval
			} else {
				targetInterval = baseInterval
			}
			if targetInterval != currentInterval {
				ticker.Reset(targetInterval)
				currentInterval = targetInterval
			}
		}
	}
}

// livenessSnapshot freezes the volatile *SessionState fields CheckPIDLiveness
// bases its decisions on (PID/State/UpdatedAt, plus the immutable identity
// fields it branches on). The values are read once under assignMu so the sweep
// never reads state.PID/UpdatedAt mid-write by a discovery goroutine's
// assignPIDLocked (issue #628). The state pointer is retained only for the
// delete callbacks, which run after assignMu is released.
type livenessSnapshot struct {
	state           *session.SessionState
	pid             int
	sessionState    string
	updatedAt       int64
	parentSessionID string
	transcriptPath  string
	adapter         string
	cwd             string
	// multiplexerPane marks a session hosted in a herdr or tmux pane — the
	// Launchers whose host identity is not static for the process's lifetime,
	// and so the only ones the sweep re-resolves (#1405 for herdr, #1501 for
	// tmux; refreshMultiplexerHosts).
	multiplexerPane bool
	// awaitedBackgroundAgent marks a child its parent still awaits as a
	// running background agent (session.SessionMetrics.AwaitsBackgroundAgent),
	// read off the parent in the same locked pass as every other field here
	// (#2184). reapStaleChild spares such a child its stale-transcript reap.
	awaitedBackgroundAgent bool
}

// hostedInAMultiplexerPane reports whether l's host belongs to an attached
// client rather than to l's own process — the gate that decides which sessions
// the periodic refresh pays a read for.
//
// It is deliberately CHEAPER than the test the reader itself applies
// (processlifecycle.tmuxPaneAwaitsItsClient): this runs under assignMu for
// every session on every sweep, so it may only look at fields.
//
// It used to be WIDER as well, because the stored launcher could not
// distinguish a genuine tmux pane whose host was ADOPTED from one whose
// $TMUX_PANE was merely inherited by a GUI terminal launched from a pane — both
// ended up with a pane address and a host, and nothing recorded which process
// the host came from. #1582 removed the shape rather than the ambiguity: the
// capture no longer stores an inherited address at all
// (processlifecycle.dropInheritedTmuxPane), so a TmuxPane reaching this gate is
// the pane its process is in.
//
// One case survives that, and it is why the cost argument stays here rather
// than being deleted with the shape: a session whose Launcher was captured by a
// daemon older than #1582 keeps its inherited address in the persisted state,
// and this gate pays a read per sweep for it. What that does NOT cost is
// correctness — the reader re-derives the narrow test from the live env every
// time, so such a session resolves to its OWN identity, which is what it
// already stored, and the merge reports no change and writes nothing. The wide
// gate spends work on it; it cannot corrupt it.
func hostedInAMultiplexerPane(l *session.Launcher) bool {
	return l != nil && (l.HerdrPaneID != "" || l.TmuxPane != "")
}

// snapshotLivenessStates reads every session's liveness-relevant fields under
// assignMu — the same lock assignPIDLocked takes — so the sweep's reads of
// state.PID/UpdatedAt don't race a concurrent discovery write. The lock is held
// only for the field copies; no callback or syscall runs inside it.
func (pm *PIDManager) snapshotLivenessStates() []livenessSnapshot {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	byID := make(map[string]*session.SessionState, len(states))
	for _, state := range states {
		byID[state.SessionID] = state
	}
	snaps := make([]livenessSnapshot, 0, len(states))
	for _, state := range states {
		snaps = append(snaps, livenessSnapshot{
			state:                  state,
			pid:                    state.PID,
			sessionState:           state.State,
			updatedAt:              state.UpdatedAt,
			parentSessionID:        state.ParentSessionID,
			transcriptPath:         state.TranscriptPath,
			adapter:                state.Adapter,
			cwd:                    state.CWD,
			multiplexerPane:        hostedInAMultiplexerPane(state.Launcher),
			awaitedBackgroundAgent: awaitedByParent(byID, state),
		})
	}
	return snaps
}

// awaitedByParent reports whether state is a child that its parent, looked up
// in byID, still awaits as a running background agent (#2184). Called from
// snapshotLivenessStates, so the parent is read from the same ListAll, under
// the same assignMu hold, as the child's own fields, never from snap.state
// later in the sweep (#628).
func awaitedByParent(byID map[string]*session.SessionState, state *session.SessionState) bool {
	if state.ParentSessionID == "" {
		return false
	}
	parent := byID[state.ParentSessionID]
	return parent != nil && parent.Metrics.AwaitsBackgroundAgent(state.TranscriptPath)
}

// CheckPIDLiveness checks all sessions for dead PIDs and stale state.
// Returns true if any dead PID was found and cleaned up.
//
// Runs off the event loop (the SweepDeadPIDs goroutine), so its reads of the
// shared *SessionState fields would otherwise race a concurrent discovery
// goroutine's assignPIDLocked write of state.PID/UpdatedAt (issue #628). The
// fields are snapshotted under assignMu first (snapshotLivenessStates); the
// sweep then acts on the immutable snapshot, never holding assignMu across a
// delete callback (the invariant documented on assignMu).
func (pm *PIDManager) CheckPIDLiveness() bool {
	// Retire proc-* ghosts whose real session was PID-bound to a sibling
	// process — the seed-time sweep can't reach them (issue #645) — and the
	// placeholders hosted roots' clients left behind (issue #2082).
	pm.sweepSupersededPreSessionsPeriodic()
	// Retire real-UUID duplicate root sessions sharing a live PID with a
	// newer sibling, minted after startup — dedupeByPID only runs once, at
	// seed time (issue #1992).
	pm.dedupeByPIDPeriodic()

	snaps := pm.snapshotLivenessStates()
	foundDead := false
	for _, snap := range snaps {
		if pm.reapDeadOrInfraPID(snap) {
			foundDead = true
		}
	}
	// A root hosted by a process that outlives it never sees that process
	// exit, so the reap above never fires for it: it ends when its client is
	// gone (#2233), or, with no client recorded, once the host has released
	// its transcript (#2080).
	if pm.endClientlessRoots() {
		foundDead = true
	}
	if pm.endReleasedRoots(snaps) {
		foundDead = true
	}

	// Sweep stale sessions that can't be cleaned up via PID liveness:
	// - Ready sessions (idle beyond TTL)
	// - Working/waiting sessions with PID=0 (zombies where PID discovery
	//   failed and no kqueue/sweep cleanup path can fire)
	// - Child sessions: ready or stale transcript (finished/zombie subagents)
	if pm.readyTTL > 0 {
		for _, snap := range snaps {
			pm.sweepStaleSnapshot(snap)
		}
	}

	// Last, so a session reaped above is already gone by the time its refresh
	// tries to load it — and gets nothing back — rather than being written
	// out again.
	pm.refreshMultiplexerHosts(snaps)
	return foundDead
}

// releaseStreakThreshold is how many sweeps in a row must find a root's
// transcript released before endReleasedRoots ends it (#2080), so that one
// answer racing the agent's move to a new file cannot end a live session
// there: if a codex thread that rolls over to a new segment is released from
// the old one before the detector re-points the session
// (followRolledTranscript), a sweep in between reads "released". The order of
// those two is not measured. The streak covers only this step. A root that is
// not the newest on a shared PID is judged by the same-PID sweep first
// (dedupeByPIDPeriodic), which still retires it on one OwnsSharedPID answer
// (#2077), so for that root the re-point is the only protection.
const releaseStreakThreshold = 2

// releaseKey identifies one release question. A root that is re-pointed at a
// new transcript or bound to a new PID starts its streak again.
type releaseKey struct {
	sessionID      string
	pid            int
	transcriptPath string
}

// releaseOutcome is what endReleasedRoot did with a root whose streak ran out.
type releaseOutcome int

const (
	// releaseKept: the root moved, or its discovery could not answer; a new
	// streak asks again.
	releaseKept releaseOutcome = iota
	// releaseEnded: discovery found no owner at all, and the root ended.
	releaseEnded
	// releaseMisbound: discovery named another live owner, so the root is
	// bound to a process that does not write its transcript.
	releaseMisbound
)

// endReleasedRoots ends each root session whose PID is alive but has released
// the session's transcript for releaseStreakThreshold sweeps in a row, for an
// adapter that declares Process.ReleasedPID (#2080). It reaches the root that
// the same-PID sweep never asks about — the newest on its PID, or the only
// one — which is how a closed codex TUI's root left the dashboard only when the
// managed app-server daemon exited. The streaks are rebuilt every sweep from
// this sweep's answers alone, so any other answer (held, could not ask, not
// asked) resets a root's count. A root found misbound is not asked again while
// it keeps that PID and transcript: its bound process's exit ends it. Returns
// true when it ended a session.
func (pm *PIDManager) endReleasedRoots(snaps []livenessSnapshot) bool {
	if len(pm.releasedPIDs) == 0 {
		return false
	}
	pm.releaseMu.Lock()
	defer pm.releaseMu.Unlock()
	streaks := make(map[releaseKey]int)
	misbound := make(map[releaseKey]bool)
	ended := false
	for _, snap := range snaps {
		key := releaseKey{snap.state.SessionID, snap.pid, snap.transcriptPath}
		if pm.misboundRoots[key] {
			misbound[key] = true
			continue
		}
		if !pm.releasedTranscript(snap) {
			continue
		}
		streaks[key] = pm.releaseStreaks[key] + 1
		if streaks[key] < releaseStreakThreshold {
			continue
		}
		delete(streaks, key)
		switch pm.endReleasedRoot(snap) {
		case releaseEnded:
			ended = true
		case releaseMisbound:
			misbound[key] = true
		}
	}
	pm.releaseStreaks, pm.misboundRoots = streaks, misbound
	return ended
}

// releasedTranscript runs the adapter's release probe for one snapshot. It
// asks only about a root with a transcript and a live PID, of an adapter that
// declares the probe and whose observe consent is granted: a subagent shares
// its parent's PID and is reaped with it, a pre-session has no transcript to
// release, and a dead PID (IsPIDAlive is false for a non-positive one too) is
// reapDeadOrInfraPID's.
func (pm *PIDManager) releasedTranscript(snap livenessSnapshot) bool {
	if snap.parentSessionID != "" || snap.transcriptPath == "" {
		return false
	}
	probe := pm.releasedPIDs[snap.adapter]
	if probe == nil {
		return false
	}
	if !pm.observeAllowed(snap.adapter) {
		return false
	}
	if !pm.IsPIDAlive(snap.pid) {
		return false
	}
	return probe(snap.cwd, snap.transcriptPath, snap.pid)
}

// endReleasedRoot ends snap's root and its children, recorded as
// transcript_removed by deleteSession, unless the root has since moved to
// another PID or transcript (the streak was about the one it had), or the
// adapter's own PID discovery still answers with an owner or an error.
//
// That last check exists because the release probe asked about the bound PID
// only: a root bound to a live process that never held its transcript reads
// "released" every sweep — for codex, a root that inherited a TUI's
// pre-session PID (#2042) while the app-server daemon writes its rollout. For
// codex the discovery is the whole-table writer scan, run once per streak
// that runs out; a root it finds misbound is then skipped (endReleasedRoots),
// and its binding is left as it is.
func (pm *PIDManager) endReleasedRoot(snap livenessSnapshot) releaseOutcome {
	if !pm.stillBoundTo(snap) {
		return releaseKept
	}
	owner, err := pm.discoverOwner(snap.state.SessionID, snap.adapter, snap.cwd, snap.transcriptPath)
	if err != nil || owner > 0 {
		pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
			fmt.Sprintf("pid %d released the session's transcript, but discovery answered pid %d (err %v) — keeping session",
				snap.pid, owner, err))
		if err == nil && owner != snap.pid {
			return releaseMisbound
		}
		return releaseKept
	}
	pm.deleteWithChildren(snap.state,
		fmt.Sprintf("transcript released by live pid %d for %d sweeps — liveness sweep", snap.pid, releaseStreakThreshold))
	return releaseEnded
}

// stillBoundTo reports whether snap's session still exists with the PID and
// transcript the snapshot froze. It reads under assignMu, like the snapshot.
func (pm *PIDManager) stillBoundTo(snap livenessSnapshot) bool {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	state, err := pm.repo.Load(snap.state.SessionID)
	return err == nil && state != nil && state.PID == snap.pid && state.TranscriptPath == snap.transcriptPath
}

// probesRelease reports whether adapter declares a release probe. The session
// detector asks it before following a session to a newer transcript, which
// that probe needs (followRolledTranscript).
func (pm *PIDManager) probesRelease(adapter string) bool {
	return pm.releasedPIDs[adapter] != nil
}

// IsPIDAlive reports whether pid still refers to a live OS process, using the
// same syscall.Kill(pid, 0) probe reapDeadOrInfraPID already uses for
// dead-PID reaping. Exposed as a standalone predicate so callers outside the
// periodic sweep (e.g. parentProcessLive, issue #999) can reuse the exact
// same liveness semantics instead of re-deriving them. A pid <= 0 is never
// alive (mirrors reapDeadOrInfraPID's own guard, which never calls this probe
// for such a pid, but a defensive check keeps this exported predicate safe
// for any future caller). Note: like reapDeadOrInfraPID's own check, this
// can't distinguish a still-alive original process from an unrelated process
// that later reused the same PID — an existing, accepted risk, not one this
// helper introduces.
func (pm *PIDManager) IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) != syscall.ESRCH
}

// parentProcessLive is the child-session analog of a superseded live
// pre-session (see finalizeNewSession's liveSignal computation in
// session_detector_activity.go): proof that a subagent's parent OS process is
// still running right now, as opposed to the daemon cold-rediscovering an
// already-finished historical subagent after a restart (issue #999). Returns
// false — and thus no synthesis — when the parent session is unknown or was
// never PID-bound (state.PID <= 0), so a genuinely live but
// very-recently-spawned parent (PID discovery still in flight) is treated the
// same as a dead one: a narrow, deliberately accepted false-negative window
// traded for guaranteed safety against a backlog flood.
//
// Lives on PIDManager rather than SessionDetector because every dependency it
// touches — repo, WithSessionStateLock, IsPIDAlive — already lives here; it is
// pure PID-liveness plumbing, not session-detection policy (unlike
// holdParentWorkingForNewChild, which mutates the parent's classified state
// and stays a SessionDetector-level decision).
//
// Runs under WithSessionStateLock, matching holdParentWorkingForNewChild's
// existing parent-load pattern: the parent may have its own PID-discovery
// goroutine in flight, and reading its fields without the lock would race
// that goroutine's assignPIDLocked write to the same shared *SessionState
// (issue #606).
func (pm *PIDManager) parentProcessLive(parentID string) bool {
	live := false
	pm.WithSessionStateLock(func() {
		parent, err := pm.repo.Load(parentID)
		if err != nil || parent == nil || parent.PID <= 0 {
			return
		}
		live = pm.IsPIDAlive(parent.PID)
	})
	return live
}

// reapDeadOrInfraPID handles the two ways a bound PID can prove the session is
// gone: the process has actually exited (ESRCH), or — for the case ESRCH can
// never catch — the PID is alive but is the adapter's background infra (e.g.
// Claude Code's --bg-spare pool helper) that discovery mis-bound rather than
// the interactive session; such a helper outlives every session, so it must
// be recognized by argv instead of liveness (issue #727). Returns true when it
// reaped the session via HandleProcessExit. A PID <= 0 is left untouched —
// PID=0 ghosts are handled by the readyTTL sweep below, not here.
func (pm *PIDManager) reapDeadOrInfraPID(snap livenessSnapshot) bool {
	if snap.pid <= 0 {
		return false
	}
	if syscall.Kill(snap.pid, 0) == syscall.ESRCH {
		pm.HandleProcessExit(snap.pid, snap.state.SessionID, "pid exited (ESRCH)")
		return true
	}
	if pm.isBoundToInfra(snap) {
		pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
			fmt.Sprintf("pid %d is %s background infra, not the session — reaping ghost",
				snap.pid, snap.adapter))
		pm.HandleProcessExit(snap.pid, snap.state.SessionID,
			fmt.Sprintf("infra-bound ghost: pid %d is %s background infra, not the session", snap.pid, snap.adapter))
		return true
	}
	return false
}

// sweepStaleSnapshot applies the readyTTL-branch special cases to one
// snapshot, in priority order: finished/zombie subagents, PID=0 ghosts whose
// transcript went stale shortly after creation, and finally the general
// idle-beyond-TTL reap. Each case is mutually exclusive with the others for a
// given snapshot (a child session is fully handled by reapStaleChild and
// never falls through to the PID=0 or TTL checks), mirroring the original
// continue-chained control flow.
func (pm *PIDManager) sweepStaleSnapshot(snap livenessSnapshot) {
	// Child sessions: clean up immediately when ready, or when stale
	// (transcript stopped updating — zombie from a previous run). Exception:
	// DB-backed adapters (TranscriptPath contains "?session=") manage their
	// own session lifetime via maxAge; their subagents are persistent
	// historical records, not transient process-bound children.
	if snap.parentSessionID != "" {
		pm.reapStaleChild(snap)
		return
	}

	// Sessions with PID=0 that are ready: the process likely exited before
	// PID discovery succeeded. Clean up quickly (30s) rather than waiting the
	// full readyTTL — BUT only if the transcript itself is stale. A
	// freshly-written transcript with no PID yet means PID discovery is
	// still catching up (e.g. Claude hasn't written ~/.claude/sessions/
	// <pid>.json yet, or multiple claude processes share a cwd and the
	// metadata lookup is retrying). Deleting under those conditions causes
	// the flap loop in issue #109.
	if pm.reapUnboundReadyGhost(snap) {
		return
	}

	if !pm.reapsIdleTopLevel(snap) {
		return
	}
	pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
		fmt.Sprintf("%s session (pid=%d) idle for >%v, deleting",
			snap.sessionState, snap.pid, pm.readyTTL))
	pm.deleteWithChildren(snap.state,
		fmt.Sprintf("%s session (pid=%d) idle >%v — liveness sweep", snap.sessionState, snap.pid, pm.readyTTL))
}

// reapsIdleTopLevel reports whether an idle top-level session is due for
// deletion by the liveness sweep. Broken out of sweepStaleSnapshot so the
// decision has a name and the sweep reads as dispatch rather than as a ladder
// of guards.
func (pm *PIDManager) reapsIdleTopLevel(snap livenessSnapshot) bool {
	if !isStaleUpdatedAt(snap.updatedAt, pm.readyTTL) {
		return false
	}
	if pm.livePIDKeeps(snap) {
		return false
	}
	return snap.sessionState == session.StateReady || snap.pid == 0
}

// livePIDKeeps reports whether snap's process is still alive and so keeps the
// session from the idle reap — unless that process is a host whose life says
// nothing about the session's (idlesOnHost).
func (pm *PIDManager) livePIDKeeps(snap livenessSnapshot) bool {
	if snap.pid <= 0 || syscall.Kill(snap.pid, 0) != nil {
		return false
	}
	return !pm.idlesOnHost(snap)
}

// idlesOnHost reports whether snap's root is bound to its adapter's session
// host (onSessionHost) while that adapter declares no ReleasedPID — the root
// whose live PID is no evidence the session is still open (#2107).
// The host outlives every session it holds, and with no release probe nothing
// else ends one: opencode 2.x's service hosts the sessions no client runs, and
// a client detaching writes nothing distinctive to the store (#2104's
// measurement). So for such a root the ready-session TTL is the end rule,
// which reapsIdleTopLevel applies. Codex declares a ReleasedPID and ends a
// released root through endReleasedRoots instead, so its idle roots keep the
// live-PID protection: TestCheckPIDLiveness_IdleCodexRootOnAppServerIsNotReapedAsInfra
// is that lock.
func (pm *PIDManager) idlesOnHost(snap livenessSnapshot) bool {
	return pm.releasedPIDs[snap.adapter] == nil && pm.onSessionHost(snap.adapter, snap.pid)
}

// onSessionHost reports whether pid is adapter's session host: the adapter
// declares a Process.SessionHostArgv and pid's argv matches it. Behind observe
// consent, because it reads the PID's argv; an unreadable argv is not the
// host, as the SessionHostArgv contract has it — which also covers a pid <= 0,
// whose argv processlifecycle.ReadArgv answers nil without a read.
func (pm *PIDManager) onSessionHost(adapter string, pid int) bool {
	isHost := pm.sessionHosts[adapter]
	if isHost == nil || pm.hostReadArgv == nil {
		return false
	}
	return pm.observeAllowed(adapter) && isHost(pm.hostReadArgv(pid))
}

// hostedWithoutClient reports whether pid is adapter's session host while the
// adapter declares no LauncherPID — a root bound there has no client process
// to take a launcher from (#2107). Opencode 2.x's service is such a host: it
// hosts the sessions no client runs, and it inherits the env of whichever
// client spawned it, so its terminal is no session's.
func (pm *PIDManager) hostedWithoutClient(adapter string, pid int) bool {
	return pm.launcherPIDs[adapter] == nil && pm.onSessionHost(adapter, pid)
}

// reapStaleChild deletes snap when it's a finished or zombie subagent (ready,
// its transcript stopped updating, or its transcript is confirmed deleted)
// and notifies onChildDeleted so the parent — which may have been held in
// `working` solely because of this child — gets re-evaluated. Without that
// nudge the parent stays stuck until its own next transcript event, which may
// never come for a finished session. DB-backed adapters are exempt: they
// manage their own subagent lifetime via maxAge.
func (pm *PIDManager) reapStaleChild(snap livenessSnapshot) {
	if strings.Contains(snap.transcriptPath, "?session=") {
		return
	}
	if snap.sessionState != session.StateReady && !snap.childTranscriptGone() {
		return
	}
	reason := "child ready — liveness sweep"
	if snap.sessionState != session.StateReady {
		reason = "child transcript stale — liveness sweep"
	}
	pm.deleteSession(snap.state, reason)
	if pm.onChildDeleted != nil {
		pm.onChildDeleted(snap.parentSessionID)
	}
}

// childTranscriptGone reports whether the child's transcript says it is
// finished or gone, for reapStaleChild.
//
// A subagent whose transcript has been deleted outright (its worktree
// was torn down mid-run, or similar) is orphaned regardless of its own
// State or inherited PID — subagents share their parent's PID rather than
// owning one, so a live PID proves nothing about this specific child, and
// the sweep is its only backstop (see the comment on isStartupZombie).
// isDeletedTranscript can't tell "deleted" apart from "not written yet",
// so it's only trusted once the child has existed for orphanTranscriptAge
// — long past any normal spawn-to-first-write race.
//
// A background agent its parent still awaits is spared the stale-mtime
// term only (#2184): a long model call leaves its transcript unwritten
// past orphanTranscriptAge while the agent runs. A deleted transcript still
// counts as gone for it, reapStaleChild still reaps it once it is ready, and
// the parent's own exit removes it through deleteWithChildren.
func (snap livenessSnapshot) childTranscriptGone() bool {
	stale := !snap.awaitedBackgroundAgent && isStaleTranscript(snap.transcriptPath)
	return stale ||
		(isDeletedTranscript(snap.transcriptPath) &&
			time.Since(time.Unix(snap.state.FirstSeen, 0)) > orphanTranscriptAge)
}

// reapUnboundReadyGhost deletes snap when it's a ready, non-child session
// that never got a PID and whose transcript has been stale for over 30s —
// the pre-session-never-bound-a-process signature. Returns true when it
// deleted the session.
func (pm *PIDManager) reapUnboundReadyGhost(snap livenessSnapshot) bool {
	if snap.pid != 0 || snap.sessionState != session.StateReady {
		return false
	}
	if time.Since(time.Unix(snap.updatedAt, 0)) <= 30*time.Second {
		return false
	}
	if !isStaleTranscript(snap.transcriptPath) {
		return false
	}
	pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
		"ready session with no PID and stale transcript for >30s, deleting")
	pm.deleteWithChildren(snap.state,
		"ghost reaped: PID=0, ready, stale transcript >30s — pre-session never bound a process")
	return true
}

// isBoundToInfra reports whether snap's still-alive bound PID is one of the
// adapter's background-infra processes (per its Process.ExcludeArgv) rather than
// the interactive session — AND the session has been inert long enough that
// reaping cannot interrupt real work. It returns false when no reaper is wired,
// the adapter declares no ExcludeArgv, the PID's argv is unreadable (never reap
// on absence of evidence — the ExcludeArgv contract), the session is a subagent
// (it shares the parent's PID), or either staleness guard fails. The two guards
// (stale transcript AND stale UpdatedAt) make this strictly narrower than the
// TTL-branch reap below: a genuinely active session — including one blocked on a
// permission prompt, which is bound to the real `claude` PID, not infra — is
// never reaped here.
func (pm *PIDManager) isBoundToInfra(snap livenessSnapshot) bool {
	if pm.readArgv == nil || snap.pid <= 0 || snap.parentSessionID != "" {
		return false
	}
	exclude := pm.argvExcluders[snap.adapter]
	if exclude == nil {
		return false
	}
	if !isStaleTranscript(snap.transcriptPath) || !isStaleUpdatedAt(snap.updatedAt, pm.readyTTL) {
		return false
	}
	return exclude(pm.readArgv(snap.pid))
}

// isStaleUpdatedAt mirrors SessionState.IsStale on a snapshotted UpdatedAt so
// the staleness test reads the frozen value rather than the live pointer's
// (issue #628).
func isStaleUpdatedAt(updatedAt int64, maxAge time.Duration) bool {
	if maxAge <= 0 {
		return false
	}
	return time.Since(time.Unix(updatedAt, 0)) > maxAge
}

// SeedPIDs cleans up dead sessions and registers alive PIDs with ProcessWatcher
// during startup. Called from SessionDetector.seedFromDisk.
//
// Thread-safety (issue #628): SeedPIDs and its helpers (handleAlivePIDState,
// backfillLauncher, dedupeByPID, sweepSupersededPreSessions) read and write
// shared *SessionState fields without assignMu. This is safe because
// seedFromDisk runs synchronously inside SessionDetector.Run BEFORE the event
// loop's select begins and BEFORE the SweepDeadPIDs goroutine is spawned — so
// no PID-discovery goroutine (spawned only by onNewSession/processActivity from
// inside that loop) can be in flight to write state.PID concurrently.
func (pm *PIDManager) SeedPIDs(states []*session.SessionState) {
	newestByPID := pm.seedAlivePIDs(states)
	pm.dedupeByPID(states, newestByPID)
	pm.sweepSupersededPreSessions(states)
}

// seedAlivePIDs walks all seeded sessions, deletes dead ones, watches alive
// PIDs, backfills missing launcher info, and records the newest non-subagent
// session per PID for later dedup.
func (pm *PIDManager) seedAlivePIDs(states []*session.SessionState) map[int]*session.SessionState {
	newestByPID := make(map[int]*session.SessionState)
	for _, state := range states {
		switch {
		case state.PID > 0:
			if pm.handleAlivePIDState(state) {
				pm.trackNewestByPID(state, newestByPID)
			}
		case state.PID == 0 && isOrphanAtSeed(state):
			// Orphan from exited process (PID discovery never succeeded).
			// Child sessions (ParentSessionID set) are exempt — they run
			// inside the parent process and never get their own PID.
			// cwdMissing also catches zombies re-touched by `claude --resume`
			// after the worktree was deleted (#321).
			pm.log.LogInfo(logComponentSessionDetectorSeed, state.SessionID, "deleting orphan session")
			pm.deleteWithChildren(state, "orphan session at seed — PID discovery never succeeded")
		}
	}
	return newestByPID
}

// trackNewestByPID records state as the newest non-subagent, non-proc-*
// session for its PID, for later dedup via dedupeByPID. Subagents (identified
// by ParentSessionID) and proc-* placeholders are exempt from tracking.
func (pm *PIDManager) trackNewestByPID(state *session.SessionState, newestByPID map[int]*session.SessionState) {
	if state.ParentSessionID != "" || strings.HasPrefix(state.SessionID, "proc-") {
		return
	}
	if prev, ok := newestByPID[state.PID]; ok && prev.FirstSeen >= state.FirstSeen {
		return
	}
	newestByPID[state.PID] = state
}

// isOrphanAtSeed reports whether state is an orphan from an exited process at
// seed time: not a child session, and either its transcript is stale or its
// CWD no longer exists.
func isOrphanAtSeed(state *session.SessionState) bool {
	return state.ParentSessionID == "" && (isStaleTranscript(state.TranscriptPath) || cwdMissing(state.CWD))
}

// handleAlivePIDState processes a state whose PID > 0: deletes it when the
// process is dead, otherwise watches it and backfills launcher metadata.
// Returns true when the state remains alive after processing.
func (pm *PIDManager) handleAlivePIDState(state *session.SessionState) bool {
	if syscall.Kill(state.PID, 0) == syscall.ESRCH {
		// A SECOND DEAD-PID DELETER. CleanupZombies runs first and would normally
		// have taken this row already; this path is what catches it when that sweep
		// is skipped (demo mode) or when SeedPIDs is reached by any route that did
		// not run it.
		pm.log.LogInfo(logComponentSessionDetectorSeed, state.SessionID,
			fmt.Sprintf("pid %d dead, deleting session", state.PID))
		pm.deleteWithChildren(state, fmt.Sprintf("pid %d dead at seed (ESRCH)", state.PID))
		return false
	}
	if pm.pw != nil {
		if err := pm.pw.Watch(state.PID, state.SessionID); err != nil {
			pm.log.LogError(logComponentSessionDetectorSeed, state.SessionID,
				fmt.Sprintf("failed to watch existing pid %d: %v", state.PID, err))
		}
	}
	pm.backfillLauncher(state)
	pm.backfillRoute(state) // independent of Launcher (#2002)
	// Re-attach the background-agent badge to sessions persisted before the
	// field existed, or restored after a daemon restart (#744). Runs after
	// backfillLauncher so Detached reflects the refreshed TTY.
	stamped := pm.captureBackground(state, state.PID)
	// ...and for a session restored WITH a badge, captureBackground is a
	// set-once no-op, so the refreshed TTY reaches Detached only through this
	// second call. That is the whole of #1546: a record already carrying the
	// wrong badge is precisely the one the line above cannot correct. Both
	// calls are evaluated — no short-circuit — because a just-stamped badge is
	// already consistent and the refresh then reports no change anyway.
	refreshed := refreshBackgroundDetached(state)
	if stamped || refreshed {
		state.UpdatedAt = time.Now().Unix()
		_ = pm.repo.Save(state)
	}
	return true
}

// backfillLauncher reattempts Launcher capture for pre-existing sessions that
// shipped before newer fields existed. Each missing field is filled in
// independently from a fresh env read, without clobbering fields that are
// already populated (the stored env-based identity is the authoritative one).
//
// Currently backfills:
//   - TTY: shipped after the initial Launcher type — older sessions are missing it.
//   - KittyPID: shipped to support per-process kitty activation (issue #326).
//     Without it, KittyActivator on macOS falls back to bundle-level activation
//     which can pick the wrong kitty when multiple kitty.app instances run.
//   - The host identity of a herdr pane (issue #1350), which is resolved from
//     the attached herdr client rather than from the pane itself. A session
//     that was detached when its PID was bound has no host to record, so this
//     is the path by which one attached since then is picked up at startup.
//     It is no longer the *only* such path: because a herdr pane's host is the
//     one Launcher field that is not static for the process's lifetime, it is
//     also re-resolved on every periodic liveness sweep (refreshMultiplexerHosts,
//     #1405). Both share launcherBackfillNeedsFor/applyLauncherBackfill, so
//     the seed and the sweep cannot drift apart on what a refresh means.
//
// A root bound to its adapter's session host whose adapter declares a
// LauncherPID keeps a launcher it already has (#2083): its own PID is the
// host's, whose env is not this session's terminal, so nothing is merged in
// from it. Nor is the stored launcher re-attributed: nothing records whether
// it was read from the host or from a client the hook named, and the review of
// PR #2090 found a counterexample for each rule tried that inferred it from
// the fields. A root with no launcher yet is captured above, through
// the hook. So a hosted root whose launcher came from the host — captured
// before #2083, or while its cwd was ambiguous — keeps it for its life.
func (pm *PIDManager) backfillLauncher(state *session.SessionState) {
	if state.Launcher == nil {
		pm.captureLauncher(state, state.PID)
		if state.Launcher != nil {
			pm.touchAndSave(state)
		}
		return
	}
	if pm.launcherEnv == nil {
		return
	}
	if pm.boundToSessionHost(state) {
		return
	}
	needs := launcherBackfillNeedsFor(state.Launcher)
	if !needs.any() {
		return
	}
	fresh, hostKnown := pm.launcherEnv(state.PID)
	if fresh == nil {
		return
	}
	if applyLauncherBackfill(state.Launcher, needs, fresh, hostKnown) {
		pm.touchAndSave(state)
	}
}

// backfillRoute reattempts Route capture for a session carrying no
// informative observation yet: nil (predates the field) or RouteDenied (the
// endpoint permission was pending or denied the last time this session was
// read). Mirrors backfillLauncher's top branch, minus its per-field merge —
// Route is one atomic value, not a struct assembled from independently
// missing parts.
//
// This is what makes a permission granted AFTER a session's first PID
// assignment actually take effect for that already-running session: nothing
// re-probes a live process's env continuously, so seeding at the next daemon
// startup is the sole retry path (#2002 review finding). Outside this seed,
// captureRoute runs only where a PID is first bound: assignPIDLocked on a NEW
// pid, and the activity pass that applies a pending one (#2010,
// processActivityLocked). Neither runs again for a session whose PID never
// changes.
func (pm *PIDManager) backfillRoute(state *session.SessionState) {
	if state.Route != nil && state.Route.Status != session.RouteDenied {
		return
	}
	before := state.Route
	pm.captureRoute(state, state.PID)
	if state.Route != before {
		pm.touchAndSave(state)
	}
}

// touchAndSave bumps UpdatedAt and persists state, ignoring the save error
// (mirrors the existing best-effort backfill-save call sites).
func (pm *PIDManager) touchAndSave(state *session.SessionState) {
	state.UpdatedAt = time.Now().Unix()
	_ = pm.repo.Save(state)
}

// AdoptSelfReportedHerdrPane records the herdr pane sessionID reported for
// itself and, when that session's launcher has none, repairs it on the spot
// (#1936). paneID and socketPath are already validated and confined by the
// receiver that decoded them.
//
// # Why the repair is here rather than on a sweep
//
// A pane-less launcher asks for nothing: launcherBackfillNeedsFor returns no
// need for it, and refreshMultiplexerHosts skips it because
// hostedInAMultiplexerPane is false. Both are deliberate — they are what keeps
// a machine running no multiplexer from paying a read per session per sweep —
// and neither should change for this. Adding a "the pane might be missing"
// need would make needs.any() true for essentially every session on every
// machine, which is a cost regression against exactly what that gate exists to
// prevent (#1405, #1485, #1492).
//
// So the repair is driven by the event instead. A report arriving IS the cheap
// evidence that this session is in a herdr pane, and it is the only moment at
// which anything new can be learned, so one read is paid here and none
// anywhere else. A machine with no herdr never reaches this function: no
// report is ever sent.
//
// # Why it re-reads instead of writing the reported pane straight in
//
// Writing paneID onto the stored launcher would produce a session that
// addresses a pane and has no window to raise. The host of a pane belongs to
// the herdr CLIENT displaying it (#1350), which only ReadLauncherEnv resolves
// — and it would stay unresolved forever after, because the periodic refresh
// requires the fresh read to describe the same pane (SamePaneAs) and a read
// that cannot see the pane never will. Recording first and re-reading second
// is what puts the pane in front of that resolution.
//
// At most one read per report, and only for a session that is missing a pane:
// a session that already has one records the report — so a later read, after a
// daemon restart or a PID re-bind, is the cheap kind — and returns.
func (pm *PIDManager) AdoptSelfReportedHerdrPane(sessionID, paneID, socketPath string) {
	if pm.herdrPaneRecorder == nil {
		return
	}
	pid, paneMissing := pm.launcherPaneState(sessionID)
	if pid <= 0 {
		// No PID bound yet: the hook beat process discovery. Nothing is
		// stashed for later, because the extension re-sends the report at
		// every turn end — the next one finds a bound session. A stash would
		// buy one turn of latency in exchange for a map whose entries have no
		// natural end.
		return
	}
	pm.herdrPaneRecorder(pid, paneID, socketPath)
	if !paneMissing || pm.launcherEnv == nil {
		return
	}
	// Outside the lock, like every other launcher read: it can block on the
	// herdr socket and on the client probe, and assignMu serializes PID
	// discovery for every session.
	fresh, hostKnown := pm.launcherEnv(pid)
	if fresh == nil || fresh.HerdrPaneID == "" {
		// The report did not survive confirmation against herdr — the pane no
		// longer holds this pid, or no server answered. Either way the session
		// keeps what it had.
		return
	}
	state := pm.applySelfReportedHerdrPane(sessionID, fresh, hostKnown)
	if state == nil {
		return
	}
	pm.log.LogInfo(logComponentSessionDetector, sessionID,
		fmt.Sprintf("herdr pane adopted from the session's own report: pane=%q host_bundle_id=%q tty=%q",
			state.Launcher.HerdrPaneID, state.Launcher.HostBundleID, state.Launcher.TTY))
	pm.broadcast(outbound.PushTypeUpdated, state)
}

// launcherPaneState reports sessionID's PID and whether its launcher exists
// and is missing a herdr pane — the two facts AdoptSelfReportedHerdrPane
// decides on, read together under the lock so they cannot disagree.
//
// A session with no Launcher at all reports paneMissing false rather than
// true: there is nothing to repair yet, and captureLauncher will run the
// ordinary read (which now consults the report just recorded) when the PID is
// bound.
func (pm *PIDManager) launcherPaneState(sessionID string) (pid int, paneMissing bool) {
	pm.WithSessionStateLock(func() {
		state, err := pm.repo.Load(sessionID)
		if err != nil {
			return
		}
		if state == nil {
			return
		}
		pid = state.PID
		paneMissing = paneLessLauncher(state) != nil
	})
	return pid, paneMissing
}

// paneLessLauncher returns state's launcher when there is one and it carries no
// herdr pane — the single condition both halves of the self-report path decide
// on, so they cannot come to differ about what "needs a pane" means.
//
// Sequential guards rather than one disjunction: the three ways to answer nil
// are unrelated facts (no session, no launcher, a pane already resolved) and
// only the last of them is about this feature at all.
func paneLessLauncher(state *session.SessionState) *session.Launcher {
	if state == nil {
		return nil
	}
	if state.Launcher == nil {
		return nil
	}
	if state.Launcher.HerdrPaneID != "" {
		return nil
	}
	return state.Launcher
}

// applySelfReportedHerdrPane merges a read that resolved a pane into
// sessionID's stored launcher, returning the updated state when something
// changed and nil otherwise.
//
// Load-modify-save under WithSessionStateLock for the reason
// applyMultiplexerHostRefresh gives: the caller's read happened outside the
// lock, so the session may have been reaped or re-bound meanwhile, and the
// lock is the one assignPIDLocked takes around its own load-modify-save.
//
// The pane guard is re-checked rather than trusted from before the read: a
// concurrent capture may have resolved the same pane already, and overwriting
// it here would race two sources for one field.
func (pm *PIDManager) applySelfReportedHerdrPane(sessionID string, fresh *session.Launcher, hostKnown bool) *session.SessionState {
	var updated *session.SessionState
	pm.WithSessionStateLock(func() {
		state, err := pm.repo.Load(sessionID)
		if err != nil {
			return
		}
		launcher := paneLessLauncher(state)
		if launcher == nil {
			return
		}
		launcher.HerdrPaneID = fresh.HerdrPaneID
		launcher.HerdrSocketPath = fresh.HerdrSocketPath
		// hostKnown gates only the host adoption, exactly as
		// applyMultiplexerHostBackfill does: a client probe that did not run
		// yields empty host fields that mean "not looked up", and adopting them
		// would write emptiness over the ancestry-derived host the session
		// already has (#1485). The pane itself is unconditional — it came from
		// the process, not from the probe.
		if hostKnown {
			launcher.AdoptHostIdentity(fresh)
		}
		// The pane may have arrived with a tty the stored launcher lacked, and
		// BackgroundAgent.Detached is derived from it (#744/#1546).
		refreshBackgroundDetached(state)
		pm.touchAndSave(state)
		updated = state
	})
	return updated
}

// refreshMultiplexerHosts re-resolves the host window of every herdr-hosted session,
// on the periodic liveness sweep. Called from CheckPIDLiveness.
//
// Why the sweep and not capture time: every other Launcher field describes
// something fixed for the life of the process, so capturing it once is
// correct. A herdr pane's host is not — it belongs to whichever client is
// attached right now, and detaching in one terminal to re-attach in another is
// the entire point of a persistent multiplexer. Resolved once and never
// revisited, the session goes on naming the terminal the user walked away
// from, and a click raises that window: the misroute class #1348 was opened to
// remove, arriving by a slower route (#1405). The sweep is the only thing that
// runs while a session sits idle, which is exactly when a user re-attaches.
//
// Why not at focus time instead: the macOS row tap (SessionRowView →
// SessionLauncher.jump) reads the session state the app already holds and
// never round-trips to the daemon, so resolving there would route the
// most-used interaction in the app through the daemon. Refreshing here needs
// no click-path change — the corrected launcher rides the ordinary
// session_updated push.
//
// Why this is affordable on a 5s timer:
//
//   - It is gated on the *stored* launcher already being a herdr pane, so a
//     machine running no herdr sessions pays one bool per session per sweep
//     and never calls the reader at all.
//   - A herdr pane skips the process-ancestry walk by construction (see
//     hostIdentity), which is the `ps` shellout chain the non-herdr path
//     memoizes precisely because it is the expensive part. It still pays one
//     `ps` for its controlling tty (~2ms measured), which is why the read is
//     memoized per PID across the pass.
//   - The one genuinely costly step — the lsof scan that finds the
//     attached client, and the per-candidate identity probes behind it —
//     is memoized per socket path, so N panes of one herdr server cost one
//     probe per socket per TTL rather than N — "per sweep" while a pass runs
//     inside one TTL, which is the normal case and is now also the case under
//     the load that produces a non-answer, because #1529 capped what one such
//     probe can cost (clientHostBudget) rather than only how often it is
//     paid. That now holds for every outcome,
//     including the ones that determine nothing, and it did not always:
//     #1492 routed an unreadable candidate to the same "could not look"
//     answer as a failed scan, and #1485's rule was that such an answer is
//     never memoized — so from #1492 until #1514 this bullet was false in
//     exactly the case that costs the most: N panes each re-paid a scan
//     plus up to four candidates, every candidate two ancestry walks on a
//     2s ceiling, under precisely the load that made the candidate
//     unreadable. herdrClientLauncher carries the reversal and its
//     argument.
//   - applyLauncherBackfill reports no change when the client has not moved,
//     so the steady state writes nothing: no Save, no UpdatedAt bump, no push.
//     The UpdatedAt bump is churn only, not a lifetime hazard: this runs solely
//     for pid > 0 sessions, and sweepStaleSnapshot exempts any session with a
//     live PID from the readyTTL reap before UpdatedAt is ever consulted.
//
// The read runs outside assignMu deliberately: ReadLauncherEnv may block, and
// assignMu serializes PID discovery for every session. Only the merge is taken
// under the lock. What it may block FOR, on this path, is
// processlifecycle.shelloutTimeout + clientHostBudget: the pane's own
// controlling-tty `ps` plus one aggregate deadline over the whole herdr client
// indirection. That sum is asserted to fit inside baseInterval below, by
// processlifecycle's TestClientHostReadFitsTheLivenessSweepTick, which reads this
// function's own cadence out of this file rather than restating it.
//
// This said "for up to two seconds", and it was wrong in the same way the
// bullet above was: each shellout was bounded at 2s and the herdr candidate
// loop was bounded by a COUNT rather than by time, so one resolve could outlast
// this ticker — which drops ticks it overruns. #1529 gave that loop the
// aggregate deadline; the memo above makes the cost rarer, and this is what
// makes it short.
func (pm *PIDManager) refreshMultiplexerHosts(snaps []livenessSnapshot) {
	if pm.launcherEnv == nil {
		return
	}
	// Memoized for the duration of one pass because subagent sessions share
	// their parent's PID and each carries its own herdr launcher: a parent
	// with five subagents in one pane would otherwise pay six identical reads,
	// every one of them a `ps` shellout for the controlling tty.
	read := memoizedLauncherEnv(pm.launcherEnv)
	for _, snap := range snaps {
		if !snap.multiplexerPane || snap.pid <= 0 {
			continue
		}
		// A root bound to its adapter's session host is skipped (#2083): its
		// PID is the host's, whose env carries whichever pane the client that
		// spawned the host was in, and asking the LauncherPID hook for the
		// right process costs a process scan with no bound on every sweep. So
		// a hosted pane root's client reattach is not followed for that
		// root's life. The check is one argv read, and only for a pane
		// launcher of an adapter declaring the hook.
		if pm.boundToSessionHost(snap.state) {
			continue
		}
		fresh, hostKnown := read(snap.pid)
		if fresh == nil {
			continue
		}
		state := pm.applyMultiplexerHostRefresh(snap.state.SessionID, fresh, hostKnown)
		if state == nil {
			continue
		}
		// Not "host re-resolved": since #1546 this pass reports a change when
		// the host moved, when the background badge was re-derived from a
		// repaired tty, or both — and in the badge-only case all three values
		// printed here are identical to the ones printed last time, so the
		// older wording named the one thing that provably had NOT happened.
		pm.log.LogInfo(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("herdr session refreshed: term_program=%q host_bundle_id=%q tty=%q",
				state.Launcher.TermProgram, state.Launcher.HostBundleID, state.Launcher.TTY))
		pm.broadcast(outbound.PushTypeUpdated, state)
	}
}

// memoizedLauncherEnv wraps read so repeated calls for the same PID within one
// pass resolve it once. Deliberately per-pass and not a field: the whole point
// of the refresh is to observe a change between sweeps, so nothing here may
// outlive the sweep that created it.
func memoizedLauncherEnv(read LauncherEnvReader) LauncherEnvReader {
	type result struct {
		launcher  *session.Launcher
		hostKnown bool
	}
	seen := map[int]result{}
	return func(pid int) (*session.Launcher, bool) {
		if r, ok := seen[pid]; ok {
			return r.launcher, r.hostKnown
		}
		l, hostKnown := read(pid)
		seen[pid] = result{launcher: l, hostKnown: hostKnown}
		return l, hostKnown
	}
}

// applyMultiplexerHostRefresh merges fresh into sessionID's stored launcher and
// persists it, returning the updated state when something actually changed and
// nil otherwise — so the caller pushes only on a real move.
//
// The load-modify-save under WithSessionStateLock is not ceremony. The sweep's
// snapshot holds a deep copy (the repository hands those out so callers can
// mutate freely), so writing through it would persist nothing; and the lock is
// the one assignPIDLocked takes around its own load-modify-save of the same
// session, which is what keeps a concurrent PID discovery from being clobbered
// by this one.
func (pm *PIDManager) applyMultiplexerHostRefresh(sessionID string, fresh *session.Launcher, hostKnown bool) *session.SessionState {
	var updated *session.SessionState
	pm.WithSessionStateLock(func() {
		// Gone: reaped between the snapshot and here — possibly earlier in this
		// very sweep. Returning rather than saving is what stops a deleted
		// session being written back out.
		state, err := pm.repo.Load(sessionID)
		if err != nil || state == nil {
			return
		}
		// Present but no longer launcher-bearing: a separate concern from
		// existing, and the guard launcherBackfillNeedsFor's deref relies on.
		if state.Launcher == nil {
			return
		}
		needs := launcherBackfillNeedsFor(state.Launcher)
		if !needs.multiplexerHost {
			return
		}
		// The fresh read has to still be the same pane. It may not be: a PID
		// can be reused by an unrelated process, and assignPIDLocked re-binds a
		// session to a new PID while captureLauncher — set-once — keeps the old
		// Launcher (the --bg-spare pool re-bind of #727). Either way the reader
		// sees no HERDR_PANE_ID, so launcherFromEnv skips its herdr
		// early-return, hostIdentity runs the ancestry fallbacks that resolve
		// the herdr *server's* terminal, and AdoptHostIdentity would copy that
		// wholesale — re-introducing the #1348 misroute on a timer, which is
		// the opposite of what this refresh exists to do. A genuinely detached
		// pane still carries its own address, so the honest clear survives.
		//
		// SamePaneAs rather than a field comparison, because the question is
		// about the session's OWN pane and which multiplexer that is now has
		// two answers (#1501). Comparing both addresses would be wrong in the
		// direction that matters: a herdr client running inside tmux
		// contributes a TmuxPane of its own, and requiring THAT to be stable
		// would freeze the refresh for exactly the sessions whose client moved.
		if !state.Launcher.SamePaneAs(fresh) {
			return
		}
		changed := applyLauncherBackfill(state.Launcher, needs, fresh, hostKnown)
		// The tty this sweep may just have acquired is what
		// BackgroundAgent.Detached is derived from — launcherBackfillNeedsFor's
		// doc gives that derivation as the whole reason the tty need survives
		// the client adoption for a herdr pane. For such a session this is the
		// only repair that runs inside a daemon's lifetime; everything else
		// waits for a restart (#1546). It does not disturb the affordability
		// argument above: once badge and tty agree this reports no change, so
		// the steady state still writes nothing.
		if refreshBackgroundDetached(state) {
			changed = true
		}
		if changed {
			pm.touchAndSave(state)
			updated = state
		}
	})
	return updated
}

// launcherBackfillNeeds tracks which Launcher fields are missing and should
// be refreshed from a fresh env read.
type launcherBackfillNeeds struct {
	tty, kittyPID, kittyListen, kittyWindow, multiplexerHost bool
}

// any reports whether anything needs refreshing. Compares against the zero
// value rather than or-ing the fields, so a need added to the struct is covered
// without a second edit here.
func (n launcherBackfillNeeds) any() bool {
	return n != launcherBackfillNeeds{}
}

// launcherBackfillNeedsFor computes which fields of l are missing and
// eligible for backfill. The three Kitty-specific fields only ever need
// backfilling for a kitty launcher.
//
// A pane — herdr since #1350, tmux since #1501 — returns exactly one need, and
// it is unconditional. Both halves of that matter:
//
//   - None of the kitty ones, because a pane owns no kitty field — they are
//     adopted wholesale from the attached client (AdoptHostIdentity). Under
//     the earlier rule the kitty needs happened to be mutually exclusive with
//     the herdr one, since they all required TermProgram == "kitty" and the
//     herdr need required it to be empty. Dropping that precondition removes
//     the coincidence, and a herdr pane whose *client* runs in kitty is exactly
//     the shape that would satisfy both — so the exclusivity is now by
//     construction. Letting the per-field kitty copies run first would report
//     an update for a client that never moved.
//   - The tty need stays, and it is the one host-ish field that is NOT covered
//     by the adoption: AdoptHostIdentity deliberately refuses to move the
//     client's tty onto a pane that has none, because BackgroundAgent.Detached
//     is derived from it (#744). So a pane launcher stored without a tty —
//     processTTY's `ps` timed out at capture, say — has no other route to
//     acquiring one, and dropping this need would stall Terminal.app's
//     tab-level targeting for that session permanently.
//   - Unconditional, because "a host was already resolved" is not a reason to
//     stop looking. Every other Launcher field is static for a process's
//     lifetime; the attached client is not — detach-here-reattach-there is the
//     whole point of a persistent multiplexer, and gating on *no* host ever
//     being recorded meant a session that moved terminals kept naming the one
//     the user left (#1405).
//
// A TMUX pane ADDS the host need to the ordinary set instead of replacing it,
// which is the one place the two multiplexers are not symmetric. The herdr
// branch can replace, because $HERDR_PANE_ID is injected per pane and so always
// describes THIS pane; $TMUX_PANE is inherited by every descendant, so this
// branch was also reached by sessions whose host is their own and whose pane
// address is stale. Suppressing their kitty needs would take a working
// per-field backfill away from them in exchange for an adoption that
// ReadLauncherEnv correctly refuses to make, leaving them with neither.
//
// Since #1582 the capture no longer stores such an address, so the only
// launchers still carrying one were captured by an older daemon — see
// hostedInAMultiplexerPane. The asymmetry is kept because it is conservative
// for exactly those, not because it is load-bearing for a fresh capture.
func launcherBackfillNeedsFor(l *session.Launcher) launcherBackfillNeeds {
	if l.HerdrPaneID != "" {
		return launcherBackfillNeeds{tty: l.TTY == "", multiplexerHost: true}
	}
	isKitty := l.TermProgram == "kitty"
	return launcherBackfillNeeds{
		tty:         l.TTY == "",
		kittyPID:    isKitty && l.KittyPID == 0,
		kittyListen: isKitty && l.KittyListenOn == "",
		kittyWindow: isKitty && l.KittyWindowID == "",
		// Equivalent to hostedInAMultiplexerPane here — the herdr disjunct is
		// already spent by the early return above — and spelled as the field so
		// the two gates stay one set.
		multiplexerHost: l.TmuxPane != "",
	}
}

// applyLauncherBackfill copies each field fresh has that l is missing per
// needs. Returns true when any field was updated.
//
// hostKnown gates only the herdr host adoption, not the whole merge: the tty
// and kitty fields are read from the process itself and are unaffected by a
// client probe that did not run, so a pane still acquires a missing tty on a
// sweep where the host is unknown.
func applyLauncherBackfill(l *session.Launcher, needs launcherBackfillNeeds, fresh *session.Launcher, hostKnown bool) bool {
	updated := false
	if needs.tty && fresh.TTY != "" {
		l.TTY = fresh.TTY
		updated = true
	}
	if applyKittyLauncherBackfill(l, needs, fresh) {
		updated = true
	}
	if applyMultiplexerHostBackfill(l, needs, fresh, hostKnown) {
		updated = true
	}
	return updated
}

// applyMultiplexerHostBackfill adopts the host identity a fresh read resolved
// from the attached client. Split out for the same reason
// applyKittyLauncherBackfill is — applyLauncherBackfill stays one branch per
// *kind* of backfill — and because the two conditions it ANDs are unrelated
// facts about different things, which is worth a line each rather than a
// three-term conditional.
//
// needs.multiplexerHost comes from the STORED launcher: does this address a
// pane at all.
// hostKnown comes from the FRESH read: did it determine that pane's host — and
// since #1501 those are genuinely two questions rather than one asked twice,
// because a stored $TMUX_PANE can be inherited. Such a session satisfies the
// need and fails hostKnown, and the AND below is what leaves its own identity
// alone. fresh was
// produced by the same reader, so its host fields are already the attached
// client's, and a still-detached session yields none — AdoptHostIdentity then
// reports no change rather than writing empties over empties.
//
// Unless the reader could not determine the host at all, in which case those
// empties are not "detached" — they are "unknown", and adopting them clears a
// resolved host on a probe that never ran (#1485). The stored host stays until
// a probe actually answers; a genuine detach still clears it on the first
// sweep whose probe runs.
func applyMultiplexerHostBackfill(l *session.Launcher, needs launcherBackfillNeeds, fresh *session.Launcher, hostKnown bool) bool {
	if !needs.multiplexerHost || !hostKnown {
		return false
	}
	return l.AdoptHostIdentity(fresh)
}

// applyKittyLauncherBackfill copies the three kitty fields fresh has that l is
// missing per needs. Split out of applyLauncherBackfill so that function stays
// one branch per *kind* of backfill rather than one per field.
func applyKittyLauncherBackfill(l *session.Launcher, needs launcherBackfillNeeds, fresh *session.Launcher) bool {
	updated := false
	if needs.kittyPID && fresh.KittyPID != 0 {
		l.KittyPID = fresh.KittyPID
		updated = true
	}
	if needs.kittyListen && fresh.KittyListenOn != "" {
		l.KittyListenOn = fresh.KittyListenOn
		updated = true
	}
	if needs.kittyWindow && fresh.KittyWindowID != "" {
		l.KittyWindowID = fresh.KittyWindowID
		updated = true
	}
	return updated
}

// dedupeByPID removes non-subagent sessions that share a PID with a newer
// sibling (e.g. orphans left by /clear). Subagent and proc-* sessions are
// exempt from the dedup.
func (pm *PIDManager) dedupeByPID(states []*session.SessionState, newestByPID map[int]*session.SessionState) {
	for pid, newest := range newestByPID {
		for _, state := range states {
			if !isDedupDeleteCandidate(state, pid, newest) {
				continue
			}
			if pm.confirmsSharedPID(sharedPIDClaimOf(state), newest.Adapter, pid) {
				continue
			}
			if s, _ := pm.repo.Load(state.SessionID); s == nil {
				continue
			}
			pm.retireSamePIDDuplicate(logComponentSessionDetectorSeed, state,
				fmt.Sprintf("duplicate pid %d (keeping %s) — deleting", pid, newest.SessionID))
		}
	}
}

// retireSamePIDDuplicate removes a same-PID victim on the startup (dedupeByPID)
// and periodic (retireUnprovenPIDVictim) paths. For an adapter that declares a
// SharedPIDOwner, both callers reach here only after confirmsSharedPID declined
// the victim — normally because its own probe found it no longer owns the
// shared PID (for codex: the app-server released its rollout, #2077), else
// because the probe could not confirm (inconclusive read, a different winning
// adapter, consent withdrawn) — so the session is gone either way, and the
// removal is recorded as transcript_removed exactly as cleanupStalePIDHolders
// records the assignment-time one. Every other
// adapter's victim is a bookkeeping duplicate (#1992) and stays unrecorded.
// TestSamePIDRetirement_ReleasedCodexRootRecordsTranscriptRemoved and
// TestSamePIDRetirement_NonOptInDuplicateRecordsNothing pin both halves.
func (pm *PIDManager) retireSamePIDDuplicate(tag string, victim *session.SessionState, msg string) {
	if pm.sharedPIDOwners[victim.Adapter] != nil {
		pm.record(lifecycle.Event{
			Kind:           lifecycle.KindTranscriptRemoved,
			SessionID:      victim.SessionID,
			Adapter:        victim.Adapter,
			TranscriptPath: victim.TranscriptPath,
		})
	}
	pm.removeSessionUntracked(tag, victim, msg, "")
}

// removeSessionUntracked deletes s via the same log→onSessionSuperseded→
// onSessionDeleted→repo.Delete→broadcast sequence used by the reconciliation
// sweeps (dedup and pre-session supersession). Unlike deleteSession/
// deleteWithChildren, it does NOT emit a lifecycle recorder event — these
// paths reconcile bookkeeping artifacts (a duplicate PID row, a superseded
// proc-* placeholder) rather than tearing down a session whose disappearance
// belongs in the offline replay trace. tag and msg are the caller's log
// identity and message, kept verbatim so log output is unchanged by this
// extraction. supersededBy is the reconciled session's id s is being retired
// in favor of (empty for a plain same-PID dedup, which has no single
// superseding identity to re-key state onto — issue #997).
//
// The same-PID startup and periodic paths reach here through
// retireSamePIDDuplicate, which records transcript_removed first when the
// victim's adapter declares a SharedPIDOwner — there the removal is a session
// ending, not a bookkeeping row (#2077).
func (pm *PIDManager) removeSessionUntracked(tag string, s *session.SessionState, msg string, supersededBy string) {
	pm.log.LogInfo(tag, s.SessionID, msg)
	if supersededBy != "" && pm.onSessionSuperseded != nil {
		pm.onSessionSuperseded(s.SessionID, supersededBy)
	}
	if pm.onSessionDeleted != nil {
		pm.onSessionDeleted(s.SessionID)
	}
	_ = pm.repo.Delete(s.SessionID)
	pm.broadcast(outbound.PushTypeDeleted, s)
}

// isDedupDeleteCandidate returns true when victim is a duplicate PID
// candidate. The caller still checks opt-in shared-PID ownership before
// deletion — and only for candidates: the winner is never one, so for an
// adapter declaring a SharedPIDOwner a root whose probe would no longer
// confirm the PID is kept while it is the winner (for the startup and
// periodic sweeps, the newest root on that PID), until a newer root binds the
// PID or the process exits (#2077's residual). An adapter that also declares
// a ReleasedPID has that winner ended by CheckPIDLiveness's release step
// instead, once its transcript is released (endReleasedRoots, #2080).
//
// This candidate policy is shared by all three same-PID reconciliation paths
// (issue #1992 unified these from two independent spellings):
// assignment-time cleanup (assignPIDLocked's same-PID scan, acted on by
// cleanupStalePIDHolders), seed-time dedup (dedupeByPID, via SeedPIDs), and
// the periodic sweep (dedupeByPIDPeriodic, via CheckPIDLiveness).
//
//   - A subagent (ParentSessionID != "") is never a victim: it shares its
//     parent's PID by design, never its own.
//   - A proc-* victim is never evicted by this policy either — proc-*
//     retirement is the presession-sweep family's job alone
//     (findSupersedingSession / sweepSupersededPreSessions[Periodic]).
//   - A proc-* winner never evicts anything here (issue #1960): only a real
//     session superseding a proc-* placeholder is ever a valid direction, and
//     that direction is, again, the presession-sweep family's — confirmed via
//     TestHandlePIDAssigned_PresessionNeverEvictsRealSession, which stays
//     green under this extraction.
//   - A pid <= 0 selects no victim (issue #2157): PID 0 means "no PID found
//     yet", not a PID two sessions share. Of the three paths, only the
//     periodic sweep reaches here with one — HandlePIDAssigned returns early
//     for pid <= 0 and seedAlivePIDs tracks only state.PID > 0, while
//     snapshotPeriodicPIDVictims tracks every row — and before this guard it
//     deleted every PID-0 root but the newest. PID-0 rows keep their own
//     cleanup: the liveness sweep's TTL branch, isOrphanAtSeed and
//     reapStaleChild. TestIsDedupDeleteCandidate and
//     TestCheckPIDLiveness_PeriodicDedup_PIDZeroRootsAreNotDuplicates were
//     seen red without it.
func isDedupDeleteCandidate(victim *session.SessionState, pid int, winner *session.SessionState) bool {
	if pid <= 0 {
		return false
	}
	if victim.PID != pid || victim.SessionID == winner.SessionID {
		return false
	}
	if victim.ParentSessionID != "" || strings.HasPrefix(victim.SessionID, "proc-") {
		return false
	}
	return !strings.HasPrefix(winner.SessionID, "proc-")
}

// preSessionSweepGrace is how long a proc-* pre-session must exist before the
// periodic sweep is allowed to retire it via the adapter+CWD fallback. The
// PID-strict scanner check (HasRealSessionForPID, issue #113) deliberately
// keeps a freshly-opened process's pre-session alive even when an active
// session already exists in the same cwd (two claude instances in one dir).
// The periodic CWD fallback would kill such a legitimate pre-session on sight,
// so it waits out this grace window — long enough for normal transcript
// creation + PID binding to complete — before treating an unbound proc-* as a
// permanent ghost. The PID-match path needs no grace and is exempt, as is the
// hosted-root pairing (hostedPlaceholderVictims), whose own guards stand in for it.
const preSessionSweepGrace = 90 * time.Second

// presessionMatch reports the kind of real session that supersedes a proc-*
// pre-session. The two paths carry different safety properties, so the periodic
// sweep gates them differently (PID = always safe; CWD = grace-period guarded).
type presessionMatch int

const (
	matchNone presessionMatch = iota
	matchPID                  // a real session is PID-bound to the same process
	matchCWD                  // same adapter + cwd, but a different (or no) PID
)

// sweepSupersededPreSessions deletes proc-* pre-sessions once a matching
// real session exists. Match is by PID (preferred) or by adapter + CWD for
// adapters like Codex whose PID discovery may not have completed yet. This is
// the seed-time variant: it runs once during startup before the event loop and
// the SweepDeadPIDs goroutine begin, so it needs no grace period or locking.
// The periodic equivalent is sweepSupersededPreSessionsPeriodic.
func (pm *PIDManager) sweepSupersededPreSessions(states []*session.SessionState) {
	for _, proc := range states {
		if !strings.HasPrefix(proc.SessionID, "proc-") {
			continue
		}
		if s, _ := pm.repo.Load(proc.SessionID); s == nil {
			continue
		}
		if candidate, _ := findSupersedingSession(proc, states); candidate != nil {
			pm.removeSessionUntracked(logComponentSessionDetectorSeed, proc,
				fmt.Sprintf("pre-session superseded by %s — deleting", candidate.SessionID), candidate.SessionID)
		}
	}
}

// sweepSupersededPreSessionsPeriodic retires proc-* pre-sessions whose real
// session was PID-bound to a sibling process (issue #645). The seed-time sweep
// only runs once at startup, before the scanner's first poll mints the ghost;
// and the scanner's own live check (HasRealSessionForPID) is PID-strict, so a
// proc-A pre-session whose session bound to a distinct PID B is never retired.
//
// It reuses findSupersedingSession (the single matching policy) and gates the
// adapter+CWD fallback behind two #113 guards: the pre-session must be older
// than preSessionSweepGrace, and the superseding session's PID must be alive
// and distinct from the proc-* PID (the ghost signature — a real session
// running under a sibling process). The PID-match path is always safe and
// retires with no grace, mirroring the seed-time behaviour. A placeholder that
// a hosted root pairs with retires with no grace too (hostedPlaceholderVictims,
// #2082).
//
// Runs off the event loop (CheckPIDLiveness, on the SweepDeadPIDs ticker). It
// snapshots the session list and the proc-* identity fields under assignMu so
// its reads never race a concurrent discovery goroutine's assignPIDLocked
// write of state.PID (issue #628); the snapshot is then acted on without the
// lock held across delete callbacks. Deletion routes through onSessionDeleted
// (which records the proc-* id in deletedSessions) so the scanner — whose own
// PID-strict check would never mark this ghost superseded — cannot re-mint it.
func (pm *PIDManager) sweepSupersededPreSessionsPeriodic() {
	pm.assignMu.Lock()
	states, err := pm.repo.ListAll()
	if err != nil {
		pm.assignMu.Unlock()
		return
	}
	var victims []presessionVictim
	now := time.Now()
	for _, proc := range states {
		if !strings.HasPrefix(proc.SessionID, "proc-") {
			continue
		}
		candidate, kind := findSupersedingSession(proc, states)
		if kind == matchNone {
			continue
		}
		if kind == matchCWD && !preSessionCWDGuardPasses(proc, candidate, now) {
			continue
		}
		victims = append(victims, presessionVictim{state: proc, by: candidate.SessionID, reason: "PID-bound to a sibling"})
	}
	pm.assignMu.Unlock()

	// Both kinds come from the same snapshot, so one placeholder can be in
	// both lists; the reload below skips it the second time.
	victims = append(victims, pm.hostedPlaceholderVictims(states)...)
	for _, v := range victims {
		if s, _ := pm.repo.Load(v.state.SessionID); s == nil {
			continue
		}
		pm.removeSessionUntracked(logComponentSessionDetector, v.state,
			fmt.Sprintf("pre-session superseded by %s (%s) — deleting", v.by, v.reason), v.by)
	}
}

// presessionVictim is a proc-* placeholder the periodic sweep retires in
// favour of the real session by, for reason (logged).
type presessionVictim struct {
	state  *session.SessionState
	by     string
	reason string
}

// hostGroup holds one (adapter, cwd)'s hosted-root candidates and
// placeholders, and the adapter's session-host predicate.
type hostGroup struct {
	isHost       func([]string) bool
	roots        []*session.SessionState
	placeholders []*session.SessionState
}

// hostedPlaceholderVictims picks, for retirement without waiting out
// preSessionSweepGrace, the placeholder a hosted root's client left behind
// (#2082). A codex TUI's root binds to the app-server that hosts its thread
// (#2077), never to the TUI's own PID, so the PID-match path never retires the
// TUI's placeholder and the cwd fallback waits 90s.
//
// The rule, for an adapter that declares a session host
// (Process.SessionHostArgv) and a LauncherPID (see hostGroups for why) and
// whose observe consent is granted: within one
// cwd, each root whose bound PID's argv that predicate recognizes retires the
// oldest placeholder that was first seen before the root (or within
// hostedPlaceholderMintLag after it) and does not share its PID — one
// placeholder per root, ever, which hostClaims remembers across sweeps. So N
// placeholders and M such roots lose at most the M oldest, and a placeholder
// minted well after every root in its cwd (a TUI opened with no thread yet, or
// one re-minted at daemon start beside a seeded root) keeps the grace path.
// Which TUI a root came from is not known (#2083); the oldest is a stand-in.
//
// hostClaims covers this sweep only. When a root is born, the session
// detector's cleanupPreSessionsForProject retires every same-cwd placeholder
// and records no claim, so such a root can still pair with a placeholder
// minted within the lag after it.
//
// states is the sweep's snapshot. The argv reads run outside assignMu.
func (pm *PIDManager) hostedPlaceholderVictims(states []*session.SessionState) []presessionVictim {
	if pm.hostReadArgv == nil || len(pm.sessionHosts) == 0 {
		return nil
	}
	groups := pm.hostGroups(states)
	pm.hostClaimMu.Lock()
	defer pm.hostClaimMu.Unlock()
	claims := make(map[string]bool)
	var victims []presessionVictim
	for _, g := range groups {
		for _, root := range g.roots {
			if pm.hostClaims[root.SessionID] {
				claims[root.SessionID] = true
			}
		}
		victims = append(victims, pm.pairHostedRoots(g, claims)...)
	}
	pm.hostClaims = claims
	return victims
}

// hostGroups groups states by (adapter, cwd) for the adapters that declare a
// session host and a LauncherPID and whose observe consent is granted:
// placeholders, and the roots that could have been hosted — top-level, with a
// transcript and a PID.
//
// The LauncherPID is what says a hosted root has a client process of its own
// — the process whose placeholder the pairing retires — as boundToSessionHost
// reads it too. Codex declares one. Opencode does not (#2107): a 2.x client's
// session binds to the client, whose own PID retires its placeholder, and a
// root bound to the service has no client at all, so pairing it would retire
// the placeholder of an unrelated client in the same directory.
func (pm *PIDManager) hostGroups(states []*session.SessionState) map[[2]string]*hostGroup {
	groups := make(map[[2]string]*hostGroup)
	for _, s := range states {
		if s.CWD == "" || !pm.pairsHostedRoots(s.Adapter) {
			continue
		}
		if !pm.observeAllowed(s.Adapter) {
			continue
		}
		placeholder := strings.HasPrefix(s.SessionID, "proc-")
		if !placeholder && (s.ParentSessionID != "" || s.TranscriptPath == "" || s.PID <= 0) {
			continue
		}
		key := [2]string{s.Adapter, s.CWD}
		g := groups[key]
		if g == nil {
			g = &hostGroup{isHost: pm.sessionHosts[s.Adapter]}
			groups[key] = g
		}
		if placeholder {
			g.placeholders = append(g.placeholders, s)
		} else {
			g.roots = append(g.roots, s)
		}
	}
	return groups
}

// pairsHostedRoots reports whether adapter's roots take part in the hosted
// pairing: it declares a session host and a LauncherPID (see hostGroups).
func (pm *PIDManager) pairsHostedRoots(adapter string) bool {
	return pm.sessionHosts[adapter] != nil && pm.launcherPIDs[adapter] != nil
}

// hostedPlaceholderMintLag is how much later than a root its client's
// placeholder may be first seen and still be paired with it. The process
// scanner polls every 1s, backing off to 5s while its PID set is stable
// (defaultInterval and backoffInterval in processlifecycle/scanner.go), so a
// TUI launched with a prompt can have its root before its placeholder is
// minted; FirstSeen is whole seconds, so one more second covers the rounding.
// A TUI opened within this lag after another TUI's root in the same cwd can
// lose its pre-thread row early.
const hostedPlaceholderMintLag = 6 * time.Second

// pairHostedRoots pairs g's unclaimed hosted roots, oldest first, each with the
// oldest unpaired placeholder first seen no later than hostedPlaceholderMintLag
// after it and not on its own PID, and records each pairing in claims.
func (pm *PIDManager) pairHostedRoots(g *hostGroup, claims map[string]bool) []presessionVictim {
	if len(g.placeholders) == 0 {
		return nil
	}
	byFirstSeen := func(a, b *session.SessionState) int {
		if c := cmp.Compare(a.FirstSeen, b.FirstSeen); c != 0 {
			return c
		}
		return strings.Compare(a.SessionID, b.SessionID)
	}
	slices.SortFunc(g.roots, byFirstSeen)
	slices.SortFunc(g.placeholders, byFirstSeen)
	paired := make([]bool, len(g.placeholders))
	mintLag := int64(hostedPlaceholderMintLag / time.Second)
	var victims []presessionVictim
	for _, root := range g.roots {
		if claims[root.SessionID] || !g.isHost(pm.hostReadArgv(root.PID)) {
			continue
		}
		for i, p := range g.placeholders {
			if paired[i] || p.FirstSeen > root.FirstSeen+mintLag || p.PID == root.PID {
				continue
			}
			paired[i] = true
			claims[root.SessionID] = true
			victims = append(victims, presessionVictim{state: p, by: root.SessionID, reason: "bound to its adapter's session host"})
			break
		}
	}
	return victims
}

type periodicPIDVictim struct {
	state         *session.SessionState
	winner        string
	winnerAdapter string
	claim         sharedPIDClaim
	pid           int
}

// dedupeByPIDPeriodic retires a real-UUID duplicate root session sharing a
// live PID with a newer sibling, minted after startup (issue #1992 — the
// real-UUID sibling of #645's proc-* gap). dedupeByPID only ever runs once,
// synchronously, inside SeedPIDs, before the event loop begins and before
// this sweep's own goroutine is spawned — see SeedPIDs' thread-safety doc
// comment. A duplicate that comes into existence after that point (the
// observed production shape: a Save racing a same-PID Delete re-creates the
// row cleanupStalePIDHolders just deleted — a separate, deliberately
// unfiled defect; see cleanupStalePIDHolders/removeSessionUntracked) is
// invisible to every other reaper and would otherwise survive until the next
// daemon restart.
//
// It reuses trackNewestByPID (the single "who wins" policy — already
// excluding subagents and proc-* placeholders from winning, issue #1961) and
// isDedupDeleteCandidate (the single "same pid, keep winner, drop victim"
// policy, issue #1992) so this path can never disagree with SeedPIDs'
// dedupeByPID or assignPIDLocked's assignment-time cleanup about what counts
// as a stale duplicate.
//
// Runs off the event loop (CheckPIDLiveness, on the SweepDeadPIDs ticker).
// Mirrors sweepSupersededPreSessionsPeriodic's shape exactly: it snapshots
// the session list and computes the victim list under assignMu — the same
// lock assignPIDLocked and snapshotLivenessStates take, so its reads never
// race a concurrent discovery goroutine's write of state.PID (issue #628) —
// then releases the lock before acting. Never holding assignMu across a
// delete callback is the invariant documented on assignMu itself. Deletion
// routes through removeSessionUntracked, which fires onSessionDeleted and so
// tombstones the id via SessionDetector.removeFromProjectSessions the same
// way every other reconciliation delete does — the tombstone is what keeps
// admitNewSession's recentlyDeleted check (which runs before
// admitStaleTranscript in the admission gate; confirmed by reading
// admitNewSession) from letting a late event for the deleted duplicate's
// frozen transcript re-mint it.
func (pm *PIDManager) dedupeByPIDPeriodic() {
	for _, victim := range pm.snapshotPeriodicPIDVictims() {
		pm.retireUnprovenPIDVictim(victim)
	}
}

func (pm *PIDManager) snapshotPeriodicPIDVictims() []periodicPIDVictim {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	newestByPID := make(map[int]*session.SessionState)
	for _, state := range states {
		pm.trackNewestByPID(state, newestByPID)
	}
	return selectPeriodicPIDVictims(states, newestByPID)
}

func selectPeriodicPIDVictims(states []*session.SessionState, newestByPID map[int]*session.SessionState) []periodicPIDVictim {
	var victims []periodicPIDVictim
	for pid, winner := range newestByPID {
		for _, state := range states {
			if !isDedupDeleteCandidate(state, pid, winner) {
				continue
			}
			victims = append(victims, periodicPIDVictim{
				state: state, winner: winner.SessionID,
				winnerAdapter: winner.Adapter, claim: sharedPIDClaimOf(state), pid: pid,
			})
		}
	}
	return victims
}

func (pm *PIDManager) retireUnprovenPIDVictim(victim periodicPIDVictim) {
	if pm.confirmsSharedPID(victim.claim, victim.winnerAdapter, victim.pid) {
		return
	}
	if state, _ := pm.repo.Load(victim.state.SessionID); state == nil {
		return
	}
	pm.retireSamePIDDuplicate(logComponentSessionDetector, victim.state,
		fmt.Sprintf("duplicate pid %d (keeping %s) — deleting", victim.state.PID, victim.winner))
}

// preSessionCWDGuardPasses implements the #113 guard for the matchCWD path: a
// freshly-opened process in a directory that already has an active session
// must keep its pre-session, so retirement is only allowed once the
// pre-session has existed past preSessionSweepGrace AND the superseding
// session is bound to a live PID distinct from proc's own — the ghost
// signature (a real session running under a sibling process), as opposed to
// a legitimate sibling whose own PID discovery just hasn't completed yet.
func preSessionCWDGuardPasses(proc, candidate *session.SessionState, now time.Time) bool {
	if now.Sub(time.Unix(proc.FirstSeen, 0)) < preSessionSweepGrace {
		return false
	}
	if candidate.PID <= 0 || candidate.PID == proc.PID {
		return false
	}
	return syscall.Kill(candidate.PID, 0) != syscall.ESRCH
}

// findSupersedingSession returns the first real (non-proc) session that
// supersedes proc, plus the kind of match. PID match takes precedence over the
// adapter+CWD fallback (the fallback covers adapters like Codex whose PID
// discovery may not have completed yet). Returns (nil, matchNone) when nothing
// matches. This is the canonical superseding-match policy — both the seed-time
// and periodic sweeps delegate here so the predicate can't drift.
func findSupersedingSession(proc *session.SessionState, states []*session.SessionState) (*session.SessionState, presessionMatch) {
	var cwdMatch *session.SessionState
	for _, candidate := range states {
		if strings.HasPrefix(candidate.SessionID, "proc-") || candidate.TranscriptPath == "" {
			continue
		}
		if proc.PID > 0 && proc.PID == candidate.PID {
			return candidate, matchPID
		}
		if cwdMatch == nil && proc.CWD != "" && proc.Adapter == candidate.Adapter && proc.CWD == candidate.CWD {
			cwdMatch = candidate
		}
	}
	if cwdMatch != nil {
		return cwdMatch, matchCWD
	}
	return nil, matchNone
}

// broadcast sends a push notification if a broadcaster is configured.
func (pm *PIDManager) broadcast(msgType string, state *session.SessionState) {
	if pm.broadcaster != nil {
		pm.broadcaster.Broadcast(outbound.PushMessage{Type: msgType, Session: state})
	}
}
