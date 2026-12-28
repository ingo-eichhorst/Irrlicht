package opencode

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	_ "modernc.org/sqlite" // pure-Go SQLite driver; no CGo required

	"irrlicht/core/domain/agent"
)

const defaultMinScanGap = 500 * time.Millisecond

// sessionQueryParam is the query-string key appended to the WAL path so
// MetricsProvider (opencode/metrics.go ComputeMetrics) can recover the
// session ID via parseTranscriptPath.
const sessionQueryParam = "?session="

// Watcher monitors the OpenCode SQLite database for new and updated sessions.
// It implements inbound.Watcher.
//
// Detection strategy:
//  1. Watch the database WAL file (opencode.db-wal) via fsnotify — every
//     write by OpenCode flushes to the WAL, triggering a Write event.
//  2. On each WAL event, read the store's schema (storeSchema): an opencode
//     2.x store carrying `session_v2` is read by scanV2 (watcher_v2.go), and
//     everything below describes the 1.x reader.
//  3. Query the `session` table for rows updated since the last poll to
//     discover new sessions.
//  4. For each known session, query the `part` table for rows updated since
//     the last cursor to derive activity events and state transitions.
//  5. Query for recently archived sessions (time_archived IS NOT NULL) to
//     emit EventRemoved for sessions that were closed by the user.
//
// The watcher emits the same agent.Event types as the fswatcher:
//   - EventNewSession  — a new session row appeared in the DB
//   - EventActivity    — new/updated part rows in a known session
//   - EventRemoved     — a session row was archived or deleted
//
// TranscriptPath in all emitted events is set to the WAL file path
// (opencode.db-wal) rather than the main DB file. This ensures
// isStaleTranscript() checks the WAL — which is updated on every OpenCode
// write — rather than the main DB file which is only updated on checkpoint.
// The session ID is the OpenCode session UUID (ses_...).
type Watcher struct {
	dbPath   string         // absolute path to opencode.db
	adapter  string         // always "opencode"
	identity agent.Identity // populated via WithIdentity
	maxAge   time.Duration  // ignore sessions older than this (0 = no limit)

	subMu sync.Mutex
	subs  []chan agent.Event

	// per-session cursor: last part.time_updated and set of already-seen part
	// IDs at that timestamp. Using seenIDs alongside >= avoids missing parts
	// that share the same millisecond timestamp (cursor race condition).
	mu      sync.Mutex
	cursors map[string]*sessionCursor // session_id → cursor state

	// lastScan tracks when we last ran scanSessions so we can debounce
	// the fsnotify feedback loop: opening the DB read-only touches the
	// shared-memory file (.db-shm) which can trigger spurious Write events.
	lastScan   time.Time
	scanMu     sync.Mutex
	minScanGap time.Duration // minimum time between scans

	// lastArchivedCheck is the cut-off for querying newly archived sessions.
	lastArchivedCheck time.Time

	// liveCWDs returns the set of directories currently owned by a live
	// opencode client. Defaults to LiveClientCWDs; overridable from tests.
	liveCWDs func() map[string]struct{}

	// serviceUp reports whether an opencode 2.x service (`serve --service`)
	// is running — the host of every session no client runs (#2107).
	// Defaults to defaultServiceUp; overridable from tests.
	serviceUp func() bool

	// sawV2Store is the schema the previous scan saw: true once the store
	// carries `session_v2` (#2105). Read and written only by storeSchema, on
	// scanSessions' goroutine, so the reader switch is logged on a transition
	// rather than on every scan.
	sawV2Store bool
}

// sessionCursor tracks the last-seen part timestamp and deduplicates parts
// at that timestamp to prevent a same-millisecond cursor race.
type sessionCursor struct {
	lastTS  int64
	seenIDs map[string]struct{} // part IDs already processed at lastTS

	// emitted is true once EventNewSession has been broadcast for this
	// session. Sessions tracked but not emitted are awaiting a live
	// opencode process to own their CWD.
	emitted bool

	// lastObserved is the wall-clock time of the most recent scan that saw
	// this session. Drives gcExpiredCursors independently of lastTS, which
	// only advances on new parts (a session bumped without new parts would
	// otherwise look stale).
	lastObserved time.Time
}

// transcriptPathFor renders this watcher's own spelling of a session key.
//
// A method on the watcher rather than a call to the package-level
// transcriptPathFor, because a watcher built with NewWithDBPath points at a
// scratch database and must key sessions on THAT one; the package-level
// function is what a caller with no watcher in hand (the hook receiver) uses,
// and New() below makes the two agree by resolving through the same StorePath.
func (w *Watcher) transcriptPathFor(sessionID string) string {
	return w.dbPath + "-wal" + sessionQueryParam + sessionID
}

// New creates a Watcher for the OpenCode database relative to $HOME.
func New(maxAge time.Duration) *Watcher {
	return &Watcher{
		dbPath:            StorePath(),
		adapter:           AdapterName,
		maxAge:            maxAge,
		cursors:           make(map[string]*sessionCursor),
		minScanGap:        defaultMinScanGap,
		lastArchivedCheck: time.Now(),
		liveCWDs:          defaultLiveCWDs,
		serviceUp:         defaultServiceUp,
	}
}

// NewWithDBPath creates a Watcher targeting a specific DB path.
// Intended for tests.
func NewWithDBPath(dbPath string, maxAge time.Duration) *Watcher {
	return &Watcher{
		dbPath:            dbPath,
		adapter:           AdapterName,
		maxAge:            maxAge,
		cursors:           make(map[string]*sessionCursor),
		minScanGap:        defaultMinScanGap,
		lastArchivedCheck: time.Now(),
		liveCWDs:          defaultLiveCWDs,
		serviceUp:         defaultServiceUp,
	}
}

// defaultLiveCWDs returns the set of CWDs currently held by live opencode
// clients. Failures are logged and treated as "no live processes" — the
// scan continues but won't surface ghost sessions.
func defaultLiveCWDs() map[string]struct{} {
	set, err := LiveClientCWDs()
	if err != nil {
		log.Printf("opencode: LiveCWDs: %v", err)
		return nil
	}
	return set
}

// defaultServiceUp reports whether at least one opencode 2.x service is
// running. A failed lookup is logged and reads as none, as defaultLiveCWDs'
// does: a session it would have admitted waits for its next write.
func defaultServiceUp() bool {
	pids, err := ServicePIDs()
	if err != nil {
		log.Printf("opencode: ServicePIDs: %v", err)
		return false
	}
	return len(pids) > 0
}

// Root returns the watched database path (satisfies the interface used in
// main.go for logging the watcher roots).
func (w *Watcher) Root() string { return w.dbPath }

// Adapter returns the adapter name.
func (w *Watcher) Adapter() string { return w.adapter }

// WithIdentity sets the full agent.Identity for this watcher so it
// satisfies inbound.Watcher. Returns the watcher for chaining.
func (w *Watcher) WithIdentity(id agent.Identity) *Watcher {
	w.identity = id
	return w
}

// Identity returns the agent.Identity supplied via WithIdentity, or the
// zero value if WithIdentity was never called.
func (w *Watcher) Identity() agent.Identity {
	return w.identity
}

// Watch begins monitoring the OpenCode database. It blocks until ctx is
// cancelled.
func (w *Watcher) Watch(ctx context.Context) error {
	// Wait for the DB to exist before starting fsnotify.
	if err := w.waitForDB(ctx); err != nil {
		return err
	}

	// Initial scan: emit EventNewSession for existing sessions so the daemon
	// picks up sessions that were created before it started.
	// By the time Watch() is called, Subscribe() has already been called by
	// the detector, so the inline scan safely reaches registered subscribers.
	w.scanSessions()

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("opencode watcher: create fsnotify watcher: %w", err)
	}
	defer watcher.Close()

	// Watch the parent directory rather than the DB file directly. SQLite WAL
	// writes update opencode.db-wal; fsnotify on the directory catches both
	// the WAL and the main DB file for checkpoint events.
	dbDir := filepath.Dir(w.dbPath)
	if err := watcher.Add(dbDir); err != nil {
		return fmt.Errorf("opencode watcher: watch %s: %w", dbDir, err)
	}

	// Every scan after the initial one goes through `next`, a timer armed by
	// the first store write after a scan to fire once minScanGap has passed
	// since that scan (at once when it already has). Writes landing while it
	// is armed are covered by it, so the last write of a burst is always
	// scanned and scans stay at most one per minScanGap.
	//
	// Before #2106 a write within the gap was dropped and nothing scanned
	// again until some later write — measured live: an opencode2 TUI's idle
	// row (1792958760804) reached the daemon only with the next unrelated
	// write, 8.7 s later. A first fix kept the immediate scan beside a
	// separate trailing timer; a debug-logged live run then showed an
	// immediate scan and the timer both firing at 21:36:37 and the turn's
	// Terminal activity only at 21:36:54, 17 s after its idle row — which is
	// what a timer firing within the gap of the immediate scan does, since
	// scanSessions returns early inside the gap. One timer for every scan
	// leaves no second path to race. TestWatch_AWriteInsideTheDebounceGapIsStillScanned
	// pins the dropped write.
	var next <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if w.isStoreWrite(ev) && next == nil {
				next = time.After(w.untilNextScan())
			}
		case <-next:
			next = nil
			if w.shouldScan() {
				w.scanSessions()
			} else {
				next = time.After(w.untilNextScan())
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
		}
	}
}

// untilNextScan is how long until minScanGap has passed since the last scan,
// or 0 when it already has.
func (w *Watcher) untilNextScan() time.Duration {
	w.scanMu.Lock()
	defer w.scanMu.Unlock()
	if d := w.minScanGap - time.Since(w.lastScan); d > 0 {
		return d
	}
	return 0
}

// isStoreWrite reports whether ev is a write to the database or its WAL.
func (w *Watcher) isStoreWrite(ev fsnotify.Event) bool {
	if ev.Op&fsnotify.Write == 0 {
		return false
	}
	name, dbFile := filepath.Base(ev.Name), filepath.Base(w.dbPath)
	return name == dbFile || name == dbFile+"-wal"
}

// Subscribe returns a channel that receives agent events.
func (w *Watcher) Subscribe() <-chan agent.Event {
	ch := make(chan agent.Event, 64)
	w.subMu.Lock()
	w.subs = append(w.subs, ch)
	w.subMu.Unlock()
	return ch
}

// Unsubscribe removes a previously subscribed channel and closes it.
func (w *Watcher) Unsubscribe(ch <-chan agent.Event) {
	w.subMu.Lock()
	defer w.subMu.Unlock()
	for i, s := range w.subs {
		if s == ch {
			w.subs = append(w.subs[:i], w.subs[i+1:]...)
			close(s)
			return
		}
	}
}

// broadcast sends an event to all subscribers (non-blocking, drops on full).
func (w *Watcher) broadcast(ev agent.Event) {
	w.subMu.Lock()
	defer w.subMu.Unlock()
	for _, ch := range w.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// waitForDB blocks until the OpenCode database file exists or ctx is cancelled.
func (w *Watcher) waitForDB(ctx context.Context) error {
	if fileExists(w.dbPath) {
		return nil
	}

	// Watch the parent directory for the DB file to appear.
	dbDir := filepath.Dir(w.dbPath)
	if _, err := os.Stat(dbDir); err != nil {
		// XDG data dir doesn't exist yet — poll with a ticker.
		return w.pollForDB(ctx)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	if err := watcher.Add(dbDir); err != nil {
		return err
	}
	if fileExists(w.dbPath) {
		return nil
	}

	return w.watchForDBCreate(ctx, watcher)
}

// fileExists reports whether path currently exists.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// pollForDB ticks every 5s until w.dbPath exists or ctx is cancelled. Used
// when the parent XDG data dir doesn't exist yet, so there's nothing for
// fsnotify to watch.
func (w *Watcher) pollForDB(ctx context.Context) error {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if fileExists(w.dbPath) {
				return nil
			}
		}
	}
}

// watchForDBCreate blocks on fsnotify events until w.dbPath is created or ctx
// is cancelled.
func (w *Watcher) watchForDBCreate(ctx context.Context, watcher *fsnotify.Watcher) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if isDBCreateEvent(ev, w.dbPath) {
				return nil
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
		}
	}
}

// isDBCreateEvent reports whether ev is a Create event for dbPath's basename.
func isDBCreateEvent(ev fsnotify.Event, dbPath string) bool {
	return ev.Op&fsnotify.Create != 0 && filepath.Base(ev.Name) == filepath.Base(dbPath)
}
