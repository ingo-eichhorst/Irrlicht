package fswatcher

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"

	"irrlicht/core/domain/agent"
)

// reconcileTicker returns the channel Watch selects on to run the sweep that
// periodically re-walks the tree, plus the func to stop it.
//
// The sweep exists because fsnotify's macOS kqueue backend discovers new files
// by diffing a directory listing rather than receiving a per-file
// notification, so a creation can be missed outright — the failure mode behind
// issue #1248, where the symptom is an event that never arrives rather than
// one that arrives late. A dropped notification would otherwise leave that
// session invisible for the daemon's whole lifetime; this bounds it to one
// interval.
//
// When the sweep is disabled the channel is nil, which parks Watch's reconcile
// select case forever, and the stop func is a no-op — so the caller needs no
// conditional of its own.
func (w *Watcher) reconcileTicker() (<-chan time.Time, func()) {
	interval := w.effectiveReconcileInterval()
	if interval <= 0 {
		return nil, func() { /* no ticker was started, so there is nothing to stop */ }
	}
	ticker := time.NewTicker(interval)
	return ticker.C, ticker.Stop
}

// effectiveReconcileInterval resolves the configured sweep interval: zero
// means the default, negative means disabled (reported as zero).
func (w *Watcher) effectiveReconcileInterval() time.Duration {
	switch {
	case w.reconcileInterval == 0:
		return defaultReconcileInterval
	case w.reconcileInterval < 0:
		return 0
	default:
		return w.reconcileInterval
	}
}

// emitExistingFiles scans a newly-watched directory for transcript files that
// were created before the watch was added and emits EventNewSession for each.
func (w *Watcher) emitExistingFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	projectDir := filepath.Base(dir)
	for _, e := range entries {
		if e.IsDir() || w.rejectsDefaultSuffix(e.Name()) {
			continue
		}
		fullPath := filepath.Join(dir, e.Name())
		sessionID := w.idFor(fullPath)
		if sessionID == "" {
			continue
		}
		size, mtime := fileSizeAndMtime(fullPath)
		if w.isStale(mtime) {
			continue
		}
		w.emit(agent.EventNewSession, sessionID, projectDir, fullPath, size)
	}
}

// reconcile re-walks the tree and reports anything fsnotify never did: a
// transcript file with no emission recorded for it becomes an EventNewSession,
// and one whose size has moved since the last emission becomes an
// EventActivity. In the healthy case every file's recorded size already
// matches what is on disk and the sweep emits nothing at all, so this is
// invisible unless a notification was genuinely lost (issue #1248).
//
// Deletions are deliberately not reconciled. Inferring EventRemoved from a
// file's absence would turn any transient ReadDir failure into a spurious
// teardown of every session under that directory, and a lost Remove is far
// less costly than a lost creation — the session is stale rather than
// invisible.
//
// Like the backlog scan in addExistingDirs, this drains fsnotify's (unbuffered
// on kqueue) event channel between top-level directories so a live event isn't
// left blocked behind a long walk, and checks ctx there so cancellation isn't
// delayed by the rest of the sweep. It runs on Watch's goroutine, which is what
// makes its use of pendingNew/emitted/watched lock-free.
func (w *Watcher) reconcile(ctx context.Context, watcher *fsnotify.Watcher) {
	entries, err := os.ReadDir(w.root)
	if err != nil {
		return
	}
	// One pass over root's entries, handling its own transcript files inline
	// rather than only descending into subdirectories: a flat layout —
	// kiro-cli keeps <uuid>.jsonl directly under sessions/cli with no project
	// directory at all — would otherwise gain nothing from this sweep. This
	// deliberately does not sort via newestFirst: see its doc comment, the
	// ordering earns nothing here and costs an lstat per directory per sweep.
	for _, e := range entries {
		path := filepath.Join(w.root, e.Name())
		if !e.IsDir() {
			w.reconcileFile(path)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		w.reconcileSubtree(watcher, path, false)
		w.drainPendingEvents(watcher)
	}
}

// reconcileSubtree arms every directory under dir and reports, through
// reconcileFile, every transcript fsnotify never did. With reregister set,
// each directory is first dropped from watched, so addWatch registers it
// again even though it is recorded as armed. That second Add repairs a
// registration fsnotify downgraded behind our back (rearmSettle explains
// how). Without it, addWatch skips armed directories, as the periodic sweep
// wants.
func (w *Watcher) reconcileSubtree(watcher *fsnotify.Watcher, dir string, reregister bool) {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable dirs
		}
		if d.IsDir() {
			if reregister {
				delete(w.watched, p)
			}
			w.addWatch(watcher, p)
			return nil
		}
		w.reconcileFile(p)
		return nil
	})
}

// reconcileFile emits the event fsnotify should have delivered for path, if
// any. It mirrors handleTranscriptCreate/handleTranscriptWrite's rules — same
// session-ID extraction, same staleness cutoff, same zero-byte deferral for
// header-linked adapters — so a file recovered by the sweep is indistinguishable
// from one reported normally.
// The filters run cheapest-first, and that ordering is load-bearing rather
// than cosmetic. A stat plus two map lookups is a syscall; idFor can be far
// more than that — codex derives its session ID by opening the transcript and
// JSON-decoding its first record (codex.sessionIDFromPath), so hoisting it
// above the size compare made every sweep re-read every transcript in the tree
// to produce nothing. Measured on a real 301-file codex tree that is ~250ms
// per sweep versus ~3ms, spent on the goroutine that also dispatches fsnotify
// events — the sweep would have been delaying the fast path it exists to back
// up. Only files with a valid session ID are ever recorded in emitted, so
// consulting it before idFor cannot mask a file idFor would have skipped.
func (w *Watcher) reconcileFile(path string) {
	if w.rejectsDefaultSuffix(path) {
		return
	}
	size, mtime := fileSizeAndMtime(path)
	if w.isStale(mtime) {
		return
	}
	prev, known := w.emitted[path]
	if known && prev == size {
		return // fsnotify already reported this exact state
	}
	sessionID := w.idFor(path)
	if sessionID == "" {
		return
	}
	projectDir := filepath.Base(filepath.Dir(path))
	switch {
	case known:
		w.emit(agent.EventActivity, sessionID, projectDir, path, size)
	case size == 0 && w.parentSessionID != nil:
		// Same deferral as a zero-byte Create: park it so the header is
		// readable before the new-session event goes out.
		if w.pendingNew == nil {
			w.pendingNew = make(map[string]struct{})
		}
		w.pendingNew[path] = struct{}{}
	default:
		delete(w.pendingNew, path)
		w.emit(agent.EventNewSession, sessionID, projectDir, path, size)
	}
}
