// SessionDetector orchestrates AgentWatchers + ProcessWatcher to detect
// and manage agent sessions from transcript file activity.
//
// It subscribes to one or more AgentWatcher event streams and delegates to
// three focused collaborators:
//   - StateClassifier: pure functions for state transition logic
//   - metadataEnricher: git metadata resolution and metrics computation
//   - PIDManager: process lifecycle (discovery, exit, liveness sweeps)
package services

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// orphanTranscriptAge is the maximum age of a transcript file for it to be
// considered active. Files older than this during initial scan are treated as
// orphans left by exited processes and skipped.
const orphanTranscriptAge = 2 * time.Minute

// activityDebounceWindow is the debounce window for transcript activity
// events. The first event fires immediately; subsequent events within this
// window are coalesced into a single processing when the timer expires.
const activityDebounceWindow = 2 * time.Second

// turnEndSettleWindow replaces activityDebounceWindow for the first transcript
// events after a turn-end hook (see onActivity). It is long enough for an agent
// to finish writing the turn the hook ended. Vibe 3 writes several records
// after its hook, the first of which still says the turn is running. In the
// committed mistral-vibe-v3 recordings the one that sets the session idle is
// dated at most 16 ms after the hook (#2334). A record that only sets the
// session's title follows in 6 of the 15, 0.6 to 1.3 s after the hook. This
// window does not wait for it, and need not: Vibe's parser skips it, so it
// changes no state.
const turnEndSettleWindow = 250 * time.Millisecond

// staleWorkingRefreshInterval is how often the event loop checks for working
// sessions that haven't received a transcript activity event recently. When
// all file-system watcher events for a session are dropped (e.g. subscriber
// channel overflow during concurrent bursts), the tailer's lastOffset falls
// behind and the classifier never sees the pending tool call. Re-reading the
// transcript on this interval catches the missed events.
const staleWorkingRefreshInterval = 5 * time.Second

// finishedSubagentPruneInterval is how often the detector checks whether the
// roots of retained subagent records still exist (#2061). Coarse: the
// retention window it enforces is days long.
const finishedSubagentPruneInterval = 10 * time.Minute

// Logger component tags shared by SessionDetector's collaborators, split
// across this file, the other session_detector_*.go files and the
// pid_manager*.go files.
const (
	// logComponentSessionDetector tags every log line the detector's steady
	// -state event handling emits.
	logComponentSessionDetector = "session-detector"
	// logComponentSessionDetectorSeed tags log lines emitted during the
	// initial-scan seeding pass, distinct from steady-state handling.
	logComponentSessionDetectorSeed = "session-detector-seed"

	// logComponentProcessExit tags the process-exit path's own log lines.
	// Named rather than repeated inline so the call sites in
	// pid_manager_exit.go and pid_manager_clients.go cannot drift apart on a
	// typo and split the stream in two silently.
	logComponentProcessExit = "process-exit"
)

// SubagentQuietWindow is how long a subagent's transcript must have been
// silent before finishOrphanedChildren will promote it to ready.
//
// The window has to survive the worst-case normal gap between transcript
// writes for an actively-running subagent. Background Task agents routinely
// sit with no writes for 5-15 seconds while waiting on API responses —
// session b27fdaef-6de4-403a-b277-790fe8d803bb showed a 9-second gap that
// falsely tripped a 2-second window (bumped to 30s to fix). A background
// research subagent making several WebSearch/WebFetch calls sits on a
// coarser latency budget than a single API round-trip: session
// d491a5f9-fc21-4fd1-a1df-f9dfcdc91fec (issue #881) showed a genuine
// 61-second gap between transcript writes mid-run, which the 30-second
// window falsely tripped — the child was promoted and deleted, and the
// parent surfaced "ready" for 67 seconds before the subagent's real
// completion landed. 90 seconds keeps comfortable headroom over that
// observed worst case while staying well short of the 2-minute
// stale-transcript sweep, which is the fallback cleanup path for anything
// this function misses.
const SubagentQuietWindow = 90 * time.Second

// debounceEntry holds debounce state for a single session.
type debounceEntry struct {
	timer   *time.Timer
	latest  agent.Event
	pending bool // true when timer is running with a coalesced event
	capped  bool // true when further events must not extend the window; see onActivity
	// turnEnded is true when a hook ended the turn this window was opened in,
	// and no event has arrived since; see noteHookPass.
	turnEnded bool
}

// identifiedEvent is the merge-channel element produced by Run(): each
// per-watcher drain goroutine wraps its inbound agent.Event with its
// watcher's Identity (captured once via inbound.Watcher.Identity()) so
// the dispatcher can tag downstream lifecycle records without bouncing
// the redundant adapter string through every agent.Event payload.
type identifiedEvent struct {
	Identity agent.Identity
	Event    agent.Event
}

// SessionDetector watches transcript files to detect sessions and orchestrate
// lifecycle management. It is a thin coordinator that delegates state
// classification, metadata enrichment, and PID management to focused
// collaborators.
type SessionDetector struct {
	watchers    []inbound.Watcher
	repo        outbound.SessionRepository
	log         outbound.Logger
	broadcaster outbound.PushBroadcaster // optional
	version     string                   // daemon version stamped on new sessions

	// merged is the fan-in channel every per-watcher drain goroutine sends
	// into and Run consumes. Created at construction (not in Run) so
	// watchers can be registered via AddWatcher before or after Run starts
	// — the consent wizard grants/revokes monitoring at any time (#570).
	// Never closed; Run exits on ctx cancellation instead.
	merged chan identifiedEvent

	enricher       *metadataEnricher
	pidMgr         *PIDManager
	costTracker    outbound.CostTracker       // optional; nil = disabled
	planUsage      *PlanUsageTracker          // optional; nil = disabled (#2369)
	recordQuota    QuotaRecorder              // optional; nil = disabled (#2378)
	autonomySpans  outbound.AutonomySpanStore // optional; nil = disabled (#1905)
	historyTracker outbound.HistoryTracker    // optional; nil = disabled
	transitions    TransitionObserver         // optional; nil = disabled
	cacheBloat     *CacheBloatDetector        // optional; nil = disabled (#374)
	hookLiveness   *HookLivenessWatchdog      // optional; nil = disabled (#1368)
	metrics        outbound.MetricsCollector

	// finishedSubagents keeps the final usage of removed child sessions
	// (#2061). Optional; nil = nothing retained.
	finishedSubagents outbound.FinishedSubagentStore

	// finishedSessions keeps the final usage of sessions that ended in a herdr
	// pane (#2374). Optional; nil = nothing retained. seeded turns true when
	// Run has finished its startup cleanup.
	finishedSessions outbound.FinishedSessionStore
	seeded           atomic.Bool

	// projectSessions tracks sessionID → projectDir for pre-session cleanup.
	mu              sync.Mutex
	projectSessions map[string]string // sessionID → projectDir

	// autonomyRecovered holds the open autonomy runs a PREVIOUS daemon left in
	// the span store's journal, keyed by session id, waiting to be adopted by
	// the session they belong to as it is rediscovered (#1905 recording).
	//
	// An entry is removed when it is adopted, and settled — closed where the
	// previous daemon last saw it alive — when autonomyRecoveryDeadline passes
	// without adoption. That deadline is what stops recovery from becoming
	// resurrection: a session that finished or went away while the daemon was
	// down is never rediscovered, so its run closes at the last instant anyone
	// measured rather than being credited with the downtime.
	//
	// Guarded by mu, like projectSessions beside it: written on the event-loop
	// goroutine and read by the refresh ticker's.
	autonomyRecovered        map[string]outbound.AutonomySpan
	autonomyRecoveryDeadline int64

	// autonomyOpenSyncAt and autonomyOpenSyncKey throttle the open-run journal
	// rewrite on the refresh ticker: it happens when the set of open runs
	// CHANGED, or once every autonomyOpenSyncInterval to move their last-seen
	// instant forward. Also under mu.
	autonomyOpenSyncAt  int64
	autonomyOpenSyncKey string

	// deletedSessions tracks session IDs that were explicitly deleted (process
	// exit, /clear cleanup) with their deletion timestamp. Prevents late-
	// arriving transcript activity from re-creating a session that was
	// intentionally removed. The timestamp enables --continue detection:
	// activity arriving well after deletion (>10s) indicates a genuine
	// --continue, not ghost events from a dying process.
	deletedSessions map[string]int64

	// deletedStates caches the last known *session.SessionState for a session
	// removed via PIDManager.deleteSession (process exit, the ready-TTL/
	// liveness sweep), keyed the same as deletedSessions and cleared at the
	// same points. It exists so an authoritative turn-done hook (opencode's
	// session.idle, hermes' on_session_end — anything that sets
	// agent.Event.Terminal) that loses the race with that exact teardown
	// still has a session to classify against instead of a repo row that is
	// simply gone (issue #1772). Not populated for /clear or the dedup/
	// supersession reconciliation paths, which delete the repo row directly
	// without going through deleteSession — reviving those would be exactly
	// the ghost-session class deletedCooldown exists to prevent. See
	// cacheDeletedSnapshot and claimTombstone.
	deletedStates map[string]*session.SessionState

	// replacedSessions holds, for a root session deleted by the same-pid
	// cleanup (cleanupStalePIDHolders), the pid it lost and where it ran, so
	// its own hooks can revive it if that replacement was wrong (issue #2059).
	// Any deletion drops the entry (removeFromProjectSessions) before the
	// same-pid cleanup records a new one, and it is cleared wherever
	// deletedSessions is. See tryReviveReplacedSession.
	replacedSessions map[string]*replacedSession

	// hostGateRejected tracks session IDs the host-ancestry admission gate
	// (issue #784) has already rejected. No cooldown/expiry, unlike
	// deletedSessions — a rejected PID's process ancestry (e.g. CodexBar,
	// not a terminal) won't change for the life of that process, so there's
	// no legitimate retry case to allow. Exists specifically to close a gap
	// where the debounce-coalesce path re-enters onNewSession with an empty
	// Identity, which would otherwise bypass the gate on a same-window retry
	// (see the PID-manager AllowsSession call site in onNewSession).
	hostGateRejected map[string]struct{}

	// debounce coalesces rapid transcript activity events per session.
	debounceMu sync.Mutex
	debounce   map[string]*debounceEntry

	// debouncedEvents receives coalesced events from debounce timer callbacks.
	// Timer callbacks send here instead of calling processActivity directly,
	// so all processActivity calls run in the single event-loop goroutine
	// and never overlap for the same session.
	debouncedEvents chan agent.Event

	// deletedCooldown is the minimum time after deletion before a session
	// can be re-created from transcript activity (e.g. --continue). Prevents
	// ghost sessions from late-arriving writes of a dying process.
	deletedCooldown time.Duration

	// recorder captures lifecycle events for offline replay (optional).
	recorder    outbound.EventRecorder
	recorderSeq int64
	// tracer receives the per-pass decision trace (#2222). Wired with the
	// recorder under --record only; nil otherwise, and a nil tracer builds
	// and writes nothing.
	tracer outbound.DecisionTracer

	// signals holds the out-of-band state signals (hook-delivered today,
	// OTel/process/screen in the later phases of #1129) between arrival on
	// their own goroutine and the classify pass that consumes them. It
	// replaces the three hand-rolled per-signal overlay maps this struct
	// carried before #1288 — permissionPending, hookTurnDone and
	// idlePromptPending — plus compactPending, which #1297 folded in. Each had
	// its own lifecycle rule spelled out in its own overlay method. The
	// per-signal policy now lives in session.signalPolicies.
	//
	// editToolOpenSince, the last holdout — its rule fires only *after* a
	// threshold, which no policy row could express — folded in too once #1319
	// gave signalPolicy an arming predicate. No hand-rolled per-signal overlay
	// map is left on this struct.
	//
	// Carries its own lock (hooks arrive on HTTP handler goroutines, the
	// event loop classifies), so it is deliberately NOT guarded by idleMu.
	signals *session.SignalHolds

	// dwell is the grace timer state changes serve before they are published
	// (#1366). Like signals it carries its own lock and takes the pass clock
	// as an argument, so it is deliberately NOT guarded by mu. A nil value
	// disables hysteresis; see session.StateDwell.
	dwell *session.StateDwell

	// unlisted holds, per session, the transcript event types read but not
	// yet listed on a decision-trace line (#2222). Its own lock; the zero
	// value is ready to use. Empty unless a tracer is set.
	unlisted eventTypeStash

	// now is this detector's clock, read once per classify pass and threaded
	// into everything that reasons about elapsed time — the signal holds'
	// ceilings and ripeness rules (holdContext.Now) and the #1366 dwell. nil
	// means time.Now; tests replace it to drive both mechanisms on a virtual
	// timeline instead of sleeping. Read through nowFn, never directly.
	now func() time.Time

	// idleMu guards idleProjectRetryAttempts below. Written from HTTP handler
	// goroutines, read by processActivity (event-loop goroutine).
	idleMu sync.Mutex

	// idleProjectRetryAttempts tracks, per session, how many
	// refreshStaleSessions ticks have retried CWD/project resolution while
	// idle with an unresolved ProjectName. Guarded by idleMu. Capped at
	// maxIdleProjectResolveAttempts (#1021); cleared when the session is
	// removed (onRemoved).
	idleProjectRetryAttempts map[string]int // sessionID → attempts so far

	// hookTurnMu guards hookTurnEnds. The event loop writes it
	// (applyStateTransition, forceReadyToWorkingIfActive), and
	// forgetSessionScopedState deletes from it on PIDManager's teardown paths,
	// which run off the loop: SweepDeadPIDs in its own goroutine (Run) and the
	// process watcher's exit edge (HandleProcessExit).
	hookTurnMu sync.Mutex

	// hookTurnEnds holds, per session, the marker of the hook verdict that put
	// it in its current ready (#2109 P5-0). forceReadyToWorkingIfActive reads
	// it to tell the tail of that turn from new activity; see IsHookTurnTail.
	// In memory only: after a restart there is no entry and the force runs as
	// it did before.
	hookTurnEnds map[string]HookTurnEnd

	// statuslineSeenAt holds, per session, the time of the last quota reading that
	// Claude Code's statusline gave (sessionID → SampledAt, int64). An unchanged one
	// is not saved with the session, so a statusline without a quota finds here when
	// the last known reading was seen. In memory only.
	statuslineSeenAt sync.Map

	// bgLiveProbe answers "does this session still have a live background
	// process?" from its output-file paths. Defaults to anyLiveOutputWriter
	// (lsof); tests override it. See issue #445.
	bgLiveProbe backgroundProbe

	// bgPIDProbe is the alternate liveness path for adapters that report a
	// backgrounded command's PID rather than an output file (Gemini CLI).
	// Defaults to anyLivePID (kill(pid, 0)); tests override it. See issue #661.
	bgPIDProbe backgroundPIDProbe

	// bgMu guards bgLive / bgProbing. The probe (lsof) runs off the event-loop
	// goroutine so a slow filesystem can't stall every other session's
	// processing; processActivity reads the last-known liveness from bgLive
	// (optimistically alive on first sight) and a completed probe nudges the
	// event loop to re-classify. bgProbing is the per-session in-flight guard.
	// See issue #445.
	bgMu      sync.Mutex
	bgLive    map[string]bool
	bgProbing map[string]bool
	// bgInconclusive counts consecutive inconclusive probe verdicts per
	// session, so holding the previous verdict through a slow lsof stays
	// bounded (issue #1299). Reset by any conclusive verdict.
	bgInconclusive map[string]int

	// consentGate (optional) reports whether an adapter's transcripts may
	// be read (#570). Gates the two paths that read PERSISTED sessions'
	// transcripts outside the (already consent-gated) watcher pipeline:
	// the startup seed and the stale-working refresh. Nil = allow all —
	// tests and replay tooling that construct detectors directly are not
	// consent-managed.
	consentGate func(adapter string) bool

	// currentTranscripts holds the opt-in rolling-segment resolvers (#2187),
	// keyed by adapter name. Dependency-supplied and only ever read, so nil
	// means no adapter opted in. See rollsSegments.
	currentTranscripts map[string]agent.CurrentTranscriptFunc
}

// SessionDetectorDeps bundles NewSessionDetector's dependencies beyond the
// watcher list. PW and Broadcaster may be nil (optional).
type SessionDetectorDeps struct {
	PW              outbound.ProcessWatcher
	Repo            outbound.SessionRepository
	Log             outbound.Logger
	Git             outbound.GitResolver
	Metrics         outbound.MetricsCollector
	Broadcaster     outbound.PushBroadcaster
	Version         string
	ReadyTTL        time.Duration
	PIDDiscovers    map[string]agent.PIDDiscoverFunc
	SharedPIDOwners map[string]agent.SharedPIDOwnerFunc
	ReleasedPIDs    map[string]agent.ReleasedPIDFunc
	PIDClaims       map[string]agent.PIDClaimFunc
	// CurrentTranscripts maps an adapter name to its rolling-segment
	// resolver (#2187). Only adapters whose FilesUnderRoot declares one
	// appear; nil means none did.
	CurrentTranscripts map[string]agent.CurrentTranscriptFunc
	ProcessNames       map[string]string
	LiveCWDs           LiveCWDsFunc
}

// newSessionDetector is the one function in this package allowed to write a
// SessionDetector composite literal, and it owns every field whose zero value
// is unusable. Callers assign dependencies onto the result.
//
// Three kinds of field live here, and only the first is what "nil maps" would
// suggest (#1450, the sibling of #1400):
//
//   - The maps, every one of which TestNewSessionDetectorInitialisesEveryOwnedMap
//     finds by reflection. A write to a nil map panics — and it panics in the
//     writer, several frames from the literal that caused it: the reproduced
//     stack for a bare literal bottoms out at removeFromProjectSessions, which
//     tells you nothing about where the detector was built.
//   - The two channels. A nil channel never panics, which is worse. The
//     sender that carries a `default` arm (debouncedEvents) drops every event
//     silently and forever, and Run's receive on a nil `merged` parks for the
//     life of the process, so the detector processes nothing and reports no
//     error.
//   - Five fields that are neither. deletedCooldown at zero disables the
//     ghost-session guard it exists to be; a nil signals is dereferenced
//     without a guard (session.SignalHolds has no nil-receiver arms); dwell,
//     bgLiveProbe and bgPIDProbe are nil-guarded but their nil silently
//     disables state hysteresis and background-process liveness. A reflection
//     walk over map/chan kinds cannot see any of these, which is exactly why
//     the allocator, and not a test, is what owns them.
func newSessionDetector() *SessionDetector {
	return &SessionDetector{
		merged:                   make(chan identifiedEvent, 16),
		projectSessions:          make(map[string]string),
		deletedSessions:          make(map[string]int64),
		deletedStates:            make(map[string]*session.SessionState),
		replacedSessions:         make(map[string]*replacedSession),
		hostGateRejected:         make(map[string]struct{}),
		debounce:                 make(map[string]*debounceEntry),
		debouncedEvents:          make(chan agent.Event, 64),
		deletedCooldown:          10 * time.Second,
		signals:                  session.NewSignalHolds(),
		dwell:                    session.NewStateDwell(),
		idleProjectRetryAttempts: make(map[string]int),
		hookTurnEnds:             make(map[string]HookTurnEnd),
		autonomyRecovered:        make(map[string]outbound.AutonomySpan),
		bgLiveProbe:              anyLiveOutputWriter,
		bgPIDProbe:               anyLivePID,
		bgLive:                   make(map[string]bool),
		bgProbing:                make(map[string]bool),
		bgInconclusive:           make(map[string]int),
	}
}

// NewSessionDetector creates a SessionDetector with all required
// dependencies.
//
// Panics if any supplied watcher has a zero-value Identity. Every
// downstream session created from that watcher's events would otherwise
// have an empty Adapter field — a silent partial-failure mode (the
// adapter-aware code paths fall back gracefully, but logs and the
// /api/v1/agents endpoint surface "" instead of the real name).
func NewSessionDetector(watchers []inbound.Watcher, deps SessionDetectorDeps) *SessionDetector {
	for i, w := range watchers {
		if w.Identity() == (agent.Identity{}) {
			panic(fmt.Sprintf("session_detector: watchers[%d] (%T) has no Identity — call .WithIdentity() before passing it to NewSessionDetector", i, w))
		}
	}
	det := newSessionDetector()
	det.watchers = watchers
	det.repo = deps.Repo
	det.log = deps.Log
	det.broadcaster = deps.Broadcaster
	det.version = deps.Version
	det.enricher = newMetadataEnricher(deps.Git, deps.Metrics)
	det.enricher.rollsSegments = det.rollsSegments
	det.metrics = deps.Metrics
	det.currentTranscripts = deps.CurrentTranscripts
	det.pidMgr = NewPIDManager(PIDManagerDeps{
		PW:                deps.PW,
		Repo:              deps.Repo,
		Log:               deps.Log,
		Broadcaster:       deps.Broadcaster,
		ReadyTTL:          deps.ReadyTTL,
		PIDDiscovers:      deps.PIDDiscovers,
		SharedPIDOwners:   deps.SharedPIDOwners,
		ReleasedPIDs:      deps.ReleasedPIDs,
		PIDClaims:         deps.PIDClaims,
		ProcessNames:      deps.ProcessNames,
		LiveCWDs:          deps.LiveCWDs,
		OnSessionDeleted:  det.removeFromProjectSessions,
		OnSessionRemoved:  det.onSessionRemoved,
		OnSessionReplaced: det.recordReplacement,
	})
	det.pidMgr.SetChildDeletedHandler(det.reevaluateParent)
	return det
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
// threshold (session_detector_helpers.go / session_detector_seed.go), and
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

// handleTranscriptEvent dispatches a transcript event to the appropriate handler.
