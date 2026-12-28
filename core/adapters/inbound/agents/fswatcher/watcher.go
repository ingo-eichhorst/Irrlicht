// Package fswatcher implements a generic fsnotify-based watcher for agent
// transcript files. It watches a directory tree recursively, to unbounded depth
// (root/<project>/<id>.jsonl is the common shape, but nested layouts — Claude
// Code's subagents/, gemini's chats/<uuid>/, vibe's agents/, antigravity's
// 3-deep tree — are covered by the same recursion), and emits TranscriptEvents
// tagged with the adapter name.
package fswatcher

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"irrlicht/core/adapters/inbound/agents/agentpaths"
	"irrlicht/core/domain/agent"
	"irrlicht/core/ports/outbound"
)

// transcriptExt is the file extension for agent transcript files.
const transcriptExt = ".jsonl"

// defaultReconcileInterval is how often Watch re-walks the tree to catch
// anything fsnotify never reported. It bounds the blind spot left by a
// dropped kernel notification (issue #1248) without turning the watcher into
// a poller: notifications remain the fast path and this is the safety net.
//
// The cost of one sweep is a ReadDir per directory plus a stat per transcript
// file — every transcript ever written, not just the recent ones, because
// maxAge is applied after the stat rather than pruning the walk. On a
// heavily-used machine three of the eight roots alone hold ~794 directories
// and ~1541 transcripts, of which only ~101 are inside the 5-day window; treat
// that as a lower bound on the per-sweep cost, not a total. It is cheap enough
// at this interval, but it scales with total history rather than with active
// sessions, so pruning the descent (skipping directories whose mtime hasn't
// moved, and stat-ing only known paths for growth) is the prerequisite for
// shortening this.
const defaultReconcileInterval = 15 * time.Second

// maxLoggedWatchFailures caps how many rejected watch registrations one tree
// scan reports individually before addWatch falls back to counting them for
// the summary line. The failure modes worth reporting at all are mostly
// process-global — FD exhaustion, Linux's fs.inotify.max_user_watches — so
// once one trips mid-scan every remaining Add fails too. One line per
// directory would then be tens of thousands of lines per boot across every
// adapter's watcher, rotating the log out from under the first few lines:
// exactly the ones naming where the budget ran out. Capping keeps the trace
// this reporting exists to leave (#1255).
const maxLoggedWatchFailures = 10

// Watcher watches a directory tree for transcript file events. The default
// path rule accepts .jsonl files. A custom session-ID callback owns the rule
// for adapters that use another suffix.
// It implements inbound.Watcher.
type Watcher struct {
	root     string          // resolved absolute path to the watched directory
	adapter  string          // adapter name set on emitted events
	identity agent.Identity  // populated via WithIdentity
	maxAge   time.Duration   // ignore files older than this (0 = no limit)
	logger   outbound.Logger // reports failed watch registrations (may be nil)

	// sessionID, when non-nil, overrides how a transcript file's session ID is
	// derived from its path (set via WithSessionID). The default uses the
	// filename stem. Returning "" skips the file — adapters whose transcript
	// filename is constant use this both to source the ID from a path component
	// and to ignore sibling files (e.g. Antigravity's transcript_full.jsonl).
	sessionID func(path string) string
	// parentSessionID, when non-nil, derives a child transcript's parent from
	// its contents before the event is emitted. The callback is only enabled
	// for adapters that persist an authoritative header relationship.
	parentSessionID func(path string) string
	// pendingNew holds zero-byte Create events for header-linked adapters.
	// Deferring them until the first Write lets the adapter read the metadata
	// header and prevents a child from briefly appearing as a top-level row.
	pendingNew map[string]struct{}

	// reconcileInterval overrides how often the reconcile sweep runs (see
	// WithReconcileInterval). Zero means defaultReconcileInterval; negative
	// disables the sweep.
	reconcileInterval time.Duration
	// emitted records the size last DELIVERED to a subscriber for each
	// transcript path, so the
	// reconcile sweep can distinguish state fsnotify already reported from
	// state it missed. Delivered rather than merely broadcast: broadcast drops
	// on a full subscriber buffer, and an entry written for a dropped event
	// tells the sweep the state was reported when nothing downstream ever saw
	// it (#1679 — see emit). Entries are removed when a file is deleted, so a
	// recreated path is reported as a new session again. It is otherwise
	// bounded by the number of transcript files this run has reported on —
	// the same order as the tree the watcher already walks — so it is not
	// pruned on any other schedule.
	emitted map[string]int64
	// emittedSessionID records the ID delivered for each emitted path. Removal
	// events arrive after a header-backed transcript no longer exists, so its
	// ID must come from the prior delivered event rather than re-reading it.
	emittedSessionID map[string]string
	// watched records directories already registered with fsnotify, so the
	// reconcile sweep re-arms only the ones that are genuinely new — and
	// retries any whose earlier Add failed.
	watched map[string]struct{}
	// watchFailed records directories whose rejected registration has already
	// been reported, so the sweep's retry doesn't re-log the same blind spot
	// every interval.
	//
	// pendingNew, emitted, emittedSessionID, watched and watchFailed are all confined to Watch's
	// goroutine (handleEvent, the backlog scan and reconcile all run on it), so
	// none of them take a lock.
	watchFailed map[string]struct{}
	// watchFailures counts directories fsnotify refused to watch;
	// loggedWatchFailures is how many of those were reported individually
	// before maxLoggedWatchFailures capped them. Both are touched only from
	// the Watch goroutine — addExistingDirs directly, addSubtree via
	// handleEvent — so, like the maps above, they need no lock.
	watchFailures       int
	loggedWatchFailures int

	// rearmQueue holds the directories handleDirCreate armed at runtime, in
	// arm order, each with the time its re-registration falls due (see
	// rearmSettle). rearmTimer fires for the head of the queue and is nil
	// while the queue is empty. Both are touched only from the Watch
	// goroutine, like the maps above.
	rearmQueue []pendingRearm
	rearmTimer *time.Timer

	subMu sync.Mutex
	subs  []chan agent.Event

	readyMu   sync.Mutex
	readyOnce sync.Once
	ready     chan struct{} // closed once the root watch is attached

	// onBacklogScanComplete, when non-nil, is invoked on Watch's OWN goroutine
	// at the instant the historical backlog scan has finished — after
	// addExistingDirs returns, before signalReady, and before the main select
	// loop has dispatched anything. It is a test seam; nothing in the daemon
	// sets it, so the zero value is the production watcher.
	//
	// It exists because issue #998's property is an ORDERING — a brand-new
	// top-level directory is discovered BEFORE the backlog scan completes, not
	// within some number of milliseconds — and no exported API can express
	// that. Ready() closes at this same instant, but observing a channel close
	// from another goroutine is not ordered against this goroutine's
	// broadcasts, and the regression #998 fixed delivers its event
	// MICROSECONDS after the scan ends: a test comparing the two through
	// Ready() would report the regression as a pass roughly as often as not.
	// Every broadcast Watch makes happens on this goroutine in program order,
	// so a hook here can be ordered against them exactly.
	//
	// See TestWatch_NewTopLevelDir_DiscoveredDuringBacklogScan, and
	// TestWatch_ScanBoundaryReportsALateDiscoveryAsLate for the evidence that
	// the boundary it exposes actually discriminates.
	onBacklogScanComplete func()

	// onDirArmed, when non-nil, is invoked on Watch's own goroutine right
	// after handleDirCreate has armed a directory created at runtime (and its
	// subtree). It is a test seam, unset in the daemon, like
	// onBacklogScanComplete. A test can then write into the directory strictly
	// after its watch exists, which is the case a guessed sleep only made
	// likely (#2098).
	onDirArmed func(dir string)

	// onRearmed, when non-nil, is invoked on Watch's own goroutine after
	// rearmDue has re-registered a queued subtree. It is a test seam, unset in
	// the daemon. It lets a Watch-driven test observe that Watch's select
	// really runs the re-arm (TestWatch_RunsTheQueuedRearm, #2098).
	onRearmed func(dir string)
}

// Ready returns a channel that is closed once Watch has attached the
// underlying fsnotify watch to the root (and every pre-existing subdir, with
// every pre-existing transcript file already emitted). After it is readable,
// file mutations under the tree are guaranteed to be observed — tests and
// wiring can wait on it instead of sleeping a guessed interval to dodge the
// attach race. The channel never sends; it is only closed. Safe to call
// before, during, or after Watch.
//
// This is unchanged from before issue #998's fix: the root directory itself
// is actually watched earlier still — see Watch — specifically so a
// brand-new top-level directory created while the (potentially slow, large)
// historical backlog scan is still running is never silently missed,
// independent of how big that backlog is. Ready() deliberately continues to
// wait for the full scan too (rather than firing at that earlier point), so
// every existing caller's guarantee — including writing into a pre-existing
// subdirectory right after Ready() fires — is preserved exactly as before.
//
// The guarantee is bounded by what could actually be armed. Arming the root
// is a hard precondition — Watch returns an error if it fails — but an
// individual pre-existing subdir can still be rejected by fsnotify (FD
// exhaustion, a permissions change, Linux's inotify watch limit). The scan
// then continues and Ready() still fires: one unreadable directory must not
// strand the whole watcher. What that costs is a blind spot under that one
// subtree, so addWatch reports every rejection through the Logger set by
// WithLogger rather than discarding it (#1255), and the reconcile sweep
// retries the registration so the blind spot closes on its own if whatever
// rejected it clears (#1248).
func (w *Watcher) Ready() <-chan struct{} { return w.readyChan() }

// readyChan lazily creates the ready channel so the literal constructors
// (New, NewWithRoot) don't each have to initialize it.
func (w *Watcher) readyChan() chan struct{} {
	w.readyMu.Lock()
	defer w.readyMu.Unlock()
	if w.ready == nil {
		w.ready = make(chan struct{})
	}
	return w.ready
}

// signalReady closes the ready channel exactly once.
func (w *Watcher) signalReady() {
	w.readyOnce.Do(func() { close(w.readyChan()) })
}

// WithIdentity sets the full agent.Identity for this watcher so it
// satisfies inbound.Watcher. Returns the watcher for chaining. Callers
// in cmd/irrlichd/wiring.go invoke this immediately after New(); test
// callers (e2e) may omit it because they don't consume the new port.
func (w *Watcher) WithIdentity(id agent.Identity) *Watcher {
	w.identity = id
	return w
}

// Identity returns the agent.Identity supplied via WithIdentity, or the
// zero value if WithIdentity was never called.
func (w *Watcher) Identity() agent.Identity {
	return w.identity
}

// WithLogger sets the logger used to report watch registrations that fail
// during the tree scan. Returns the watcher for chaining. cmd/irrlichd/
// wiring.go supplies the daemon's logger; test and e2e callers may leave it
// nil, in which case a failure stays non-fatal but goes unreported.
func (w *Watcher) WithLogger(l outbound.Logger) *Watcher {
	w.logger = l
	return w
}

// Logger returns the logger supplied via WithLogger, or nil if it was never
// called. Exported so cmd/irrlichd's wiring test can assert the daemon
// actually attaches one: without it, dropping the WithLogger call keeps the
// whole suite green while production silently reverts to discarding watch
// failures — the same invisible regression #1255 was filed about.
func (w *Watcher) Logger() outbound.Logger { return w.logger }

// WithSessionID sets a custom session-ID extractor (see the sessionID field).
// Returns the watcher for chaining. Callers in cmd/irrlichd/wiring.go invoke
// this for FilesUnderRoot adapters that declare SessionIDFromPath.
func (w *Watcher) WithSessionID(fn func(path string) string) *Watcher {
	w.sessionID = fn
	return w
}

// WithParentSessionID sets a transcript-header parent-ID extractor. A
// zero-byte Create is deferred until the first Write so the callback can read
// the header before the new-session event reaches the session detector.
func (w *Watcher) WithParentSessionID(fn func(path string) string) *Watcher {
	w.parentSessionID = fn
	return w
}

// WithReconcileInterval overrides how often Watch runs the reconcile sweep
// that catches transcript files fsnotify never reported. Zero (the default)
// uses defaultReconcileInterval; a negative value disables the sweep entirely,
// leaving fsnotify as the only source of events. Returns the watcher for
// chaining. Tests use it to pull the safety net inside their own deadline;
// production wiring leaves it at the default.
func (w *Watcher) WithReconcileInterval(d time.Duration) *Watcher {
	w.reconcileInterval = d
	return w
}

// idFor derives a transcript file's session ID using the custom extractor when
// one is set, otherwise the default filename-stem rule. Returning "" means the
// file should be skipped.
func (w *Watcher) idFor(path string) string {
	if w.sessionID != nil {
		return w.sessionID(path)
	}
	return extractSessionID(path)
}

// rejectsDefaultSuffix rejects non-.jsonl files only when no adapter-specific
// session-ID callback owns transcript selection.
func (w *Watcher) rejectsDefaultSuffix(path string) bool {
	return w.sessionID == nil && !strings.HasSuffix(path, transcriptExt)
}

func (w *Watcher) parentIDFor(path string) string {
	if w.parentSessionID == nil {
		return ""
	}
	return w.parentSessionID(path)
}

func (w *Watcher) eventFor(typ agent.EventType, sessionID, projectDir, path string, size int64) agent.Event {
	return agent.Event{
		Type:            typ,
		SessionID:       sessionID,
		ProjectDir:      projectDir,
		TranscriptPath:  path,
		Size:            size,
		ParentSessionID: w.parentIDFor(path),
		// Stamped here because eventFor is evaluated as broadcast's argument,
		// so this is the emit instant (#2222's first hop).
		ObservedAt: time.Now(),
	}
}

// New creates a Watcher for the given directory. If dir is absolute, it is
// used as-is; otherwise it is resolved relative to $HOME. Absolute paths let
// adapters honor upstream env-var overrides (e.g. PI_CODING_AGENT_SESSION_DIR,
// CLAUDE_CONFIG_DIR, CODEX_HOME) without coupling fswatcher to any specific
// agent's environment conventions.
//
// adapter is the name set on all emitted TranscriptEvents (e.g. "claude-code").
// maxAge controls the maximum file age — transcript files not modified within
// this window are silently ignored. A zero value disables the filter.
func New(dir, adapter string, maxAge time.Duration) *Watcher {
	// agentpaths.AbsRoot owns the absolute-or-$HOME-relative rule. The hook
	// receivers confine caller-supplied paths against the same declared roots
	// (issue #1361), and a second copy of this resolution here would let the
	// guarded tree drift from the watched one.
	root, err := agentpaths.AbsRoot(dir)
	if err != nil {
		return &Watcher{adapter: adapter, maxAge: maxAge}
	}
	return &Watcher{root: root, adapter: adapter, maxAge: maxAge}
}

// NewWithRoot creates a Watcher targeting a custom absolute root, bypassing
// the $HOME-relative resolution New() applies. Intended for tests (including
// cross-package e2e tests) that need to drive the watcher against a temp dir.
func NewWithRoot(root, adapter string, maxAge time.Duration) *Watcher {
	return &Watcher{root: root, adapter: adapter, maxAge: maxAge}
}

// Root returns the watched directory path.
func (w *Watcher) Root() string { return w.root }

// Adapter returns the adapter name.
func (w *Watcher) Adapter() string { return w.adapter }

// Watch begins watching the directory tree for transcript changes using
// fsnotify (kqueue on macOS). It blocks until ctx is cancelled.
//
// The watcher dynamically adds subdirectories as they appear, so it catches
// new project directories created after Watch starts.
func (w *Watcher) Watch(ctx context.Context) error {
	if w.root == "" {
		<-ctx.Done()
		return ctx.Err()
	}

	// Wait for the root directory to exist.
	if err := w.waitForRoot(ctx); err != nil {
		return err
	}

	w.resetRunState()

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()
	// The rearm queue names directories armed through this watcher, so it
	// lives exactly as long. drainPendingEvents can queue entries during the
	// startup scan below, before the select loop exists.
	defer w.stopRearm()

	// Watch the root itself first — before scanning any pre-existing
	// subdirectories below — so the kernel starts queuing Create events for
	// brand-new top-level directories immediately, rather than only once the
	// historical scan finishes. Arming the root is O(1), unlike the scan
	// below, so this alone bounds how long a brand-new top-level directory
	// can go unnoticed independent of backlog size (issue #998). This does
	// NOT move signalReady() earlier — see Ready()'s doc comment for why
	// that guarantee is deliberately left where it was.
	if err := watcher.Add(w.root); err != nil {
		return err
	}

	// Recursively add watches for pre-existing subdirectories and emit
	// EventNewSession for transcript files that were already on disk.
	// Newest-first (see addExistingDirs) so a directory that already existed
	// when this scan started, but sorts last lexically (e.g. a
	// timestamp-prefixed session dir), is still processed near the front
	// rather than dead last. Any Create event queued by the kernel for a
	// directory made after the scan started — caught by the root watch
	// armed above — is drained between each directory instead of waiting
	// for the whole backlog to finish (see drainPendingEvents), so a
	// brand-new top-level directory's discovery latency doesn't scale with
	// backlog size (issue #998).
	if err := w.addExistingDirs(ctx, watcher); err != nil {
		return err
	}

	// The historical scan is over. Report the boundary before signalReady and
	// before the select loop below can dispatch anything, so a test can order
	// it exactly against the broadcasts above (see onBacklogScanComplete).
	if w.onBacklogScanComplete != nil {
		w.onBacklogScanComplete()
	}

	// The watch is now live for the root and every pre-existing subdir, and
	// every pre-existing transcript file has been emitted; unblock anyone
	// waiting on Ready() before mutating files.
	w.signalReady()

	reconcileC, stopReconcile := w.reconcileTicker()
	defer stopReconcile()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-reconcileC:
			w.reconcile(ctx, watcher)
		case <-w.rearmC():
			w.rearmDue(watcher)
		case ev, ok := <-watcher.Events:
			if !w.dispatchEvent(watcher, ev, ok) {
				return nil
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			// Transient errors — continue watching.
		}
	}
}

// resetRunState starts a Watch run's bookkeeping from empty, so a Watcher
// driven twice doesn't inherit the previous run's view of what was already
// emitted or already armed. pendingNew is left nil because its write sites
// allocate it lazily. The rearm queue is emptied as well: its directories
// were armed through the previous run's fsnotify watcher, which is closed.
func (w *Watcher) resetRunState() {
	w.emitted = make(map[string]int64)
	w.emittedSessionID = make(map[string]string)
	w.watched = make(map[string]struct{})
	w.watchFailed = make(map[string]struct{})
	w.pendingNew = nil
	w.stopRearm()
}
