package fswatcher

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"irrlicht/core/domain/agent"
)

// dispatchEvent handles a single value received from watcher.Events: ok
// false means the channel is closed (report that to the caller so it can
// stop), otherwise the event is passed to handleEvent. Shared by Watch's
// main loop and drainPendingEvents so the two dispatch paths can't drift
// apart.
func (w *Watcher) dispatchEvent(watcher *fsnotify.Watcher, ev fsnotify.Event, ok bool) bool {
	if !ok {
		return false
	}
	w.handleEvent(watcher, ev)
	return true
}

// subscriberBuffer is the capacity of the channel Subscribe returns. Named
// rather than inline so a test can quote the bound it is actually up against
// instead of carrying a second copy of the number that can drift from it.
//
// It is not large enough for a startup backlog and is not meant to be: measured
// against a real ~/.claude/projects with 128 transcripts inside the default
// 5-day maxAge, the scan emits all 128 in ~90ms and a consumer costing 1ms per
// event already receives only 75 (issue #1679). What makes that survivable is
// that a drop stays recoverable by the reconcile sweep — see emit — not that
// the buffer is big. Raising it, or making the send block, is a separate
// decision about the drop policy and is deliberately not made here.
const subscriberBuffer = 64

// Subscribe returns a channel that receives transcript events. The channel is
// buffered so a slow consumer doesn't block the watcher. The capacity must be
// large enough to absorb bursts from concurrent sessions and subagent
// transcripts — all files in the watched tree share this single channel, and
// broadcast silently drops events when the channel is full.
func (w *Watcher) Subscribe() <-chan agent.Event {
	ch := make(chan agent.Event, subscriberBuffer)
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

// handleEvent processes a single fsnotify event and broadcasts to subscribers.
func (w *Watcher) handleEvent(watcher *fsnotify.Watcher, ev fsnotify.Event) {
	name := ev.Name

	if ev.Op&fsnotify.Create != 0 && w.handleDirCreate(watcher, name) {
		return
	}

	if ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		// A path that goes away takes any fsnotify watch on it with it, so
		// forget it here: otherwise a directory recreated at the same path is
		// short-circuited by addWatch as already-watched and never re-armed,
		// leaving that subtree reachable only by the reconcile sweep. A
		// no-op for transcript files, which are never in these maps.
		delete(w.watched, name)
		delete(w.watchFailed, name)
	}

	if w.rejectsDefaultSuffix(name) {
		return
	}

	projectDir := filepath.Base(filepath.Dir(name))
	if ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		sessionID, known := w.emittedSessionID[name]
		// A header-linked file can be parked while it is still zero bytes. It
		// may disappear before a readable header establishes an emitted ID.
		// Clear all per-path bookkeeping in either case, so a later file at the
		// same path starts a new lifecycle.
		delete(w.pendingNew, name)
		delete(w.emitted, name)
		delete(w.emittedSessionID, name)
		if !known {
			return
		}
		w.broadcast(w.eventFor(agent.EventRemoved, sessionID, projectDir, name, 0))
		return
	}

	sessionID := w.idFor(name)
	if sessionID == "" {
		return
	}

	switch {
	case ev.Op&fsnotify.Create != 0:
		w.handleTranscriptCreate(name, sessionID, projectDir)

	case ev.Op&fsnotify.Write != 0:
		w.handleTranscriptWrite(name, sessionID, projectDir)

	}
}

// handleTranscriptCreate emits EventNewSession for a newly created transcript,
// unless it is stale or is the zero-byte create of a header-linked adapter — the
// latter is parked in pendingNew so the first Write can emit it once the
// metadata header is readable (see the pendingNew field comment).
func (w *Watcher) handleTranscriptCreate(name, sessionID, projectDir string) {
	size, mtime := fileSizeAndMtime(name)
	if w.isStale(mtime) {
		return
	}
	if size == 0 && w.parentSessionID != nil {
		if w.pendingNew == nil {
			w.pendingNew = make(map[string]struct{})
		}
		w.pendingNew[name] = struct{}{}
		return
	}
	w.emit(agent.EventNewSession, sessionID, projectDir, name, size)
}

// handleTranscriptWrite emits EventActivity for a write to a known transcript,
// or the EventNewSession deferred by handleTranscriptCreate when this is the
// first write to a parked zero-byte file.
func (w *Watcher) handleTranscriptWrite(name, sessionID, projectDir string) {
	size, mtime := fileSizeAndMtime(name)
	if w.isStale(mtime) {
		return
	}
	if _, pending := w.pendingNew[name]; pending {
		delete(w.pendingNew, name)
		w.emit(agent.EventNewSession, sessionID, projectDir, name, size)
		return
	}
	w.emit(agent.EventActivity, sessionID, projectDir, name, size)
}

// handleDirCreate handles a Create event that names a directory: starts
// watching it and any subdirectories it already contains, and reports
// whether the event was for a directory (in which case handleEvent should
// stop — directories are never transcript files). A recursive walk is
// required because the directory may already contain nested subdirectories
// by the time we process the event — e.g. Claude Code creates <session>/,
// <session>/subagents/, and the subagent files inside it in rapid
// succession, and our handler runs late enough that only <session>/ appears
// in the fsnotify event stream. Without the recursive walk, the nested
// subagents/ dir never gets a watch and every subagent transcript is
// silently missed. Split out of handleEvent (go:S3776).
func (w *Watcher) handleDirCreate(watcher *fsnotify.Watcher, name string) bool {
	info, err := os.Stat(name)
	if err != nil || !info.IsDir() {
		return false
	}
	if strings.HasPrefix(name, w.root) {
		w.addSubtree(watcher, name)
		w.queueRearm(name)
		if w.onDirArmed != nil {
			w.onDirArmed(name)
		}
	}
	return true
}

// isStale reports whether mtime is older than the watcher's maxAge cutoff.
// A non-positive maxAge disables the cutoff.
func (w *Watcher) isStale(mtime time.Time) bool {
	return w.maxAge > 0 && !mtime.IsZero() && time.Since(mtime) > w.maxAge
}

// emit broadcasts the event for path and records the size, in that order and
// only if the broadcast reached a subscriber.
// Every new-session and activity emission goes through here so the reconcile
// sweep can tell the state fsnotify already reported from the state it missed,
// and therefore never re-reports a file the normal event path handled.
// EventRemoved deliberately does not: it deletes the entry instead.
func (w *Watcher) emit(typ agent.EventType, sessionID, projectDir, path string, size int64) {
	// The guard is symmetric: the sweep skips what fsnotify already reported,
	// and this skips what the sweep already reported. Both directions matter,
	// because fsnotify's event channel is unbuffered — a Create can sit blocked
	// in the producer while a sweep runs, walks the same file and reports it,
	// and only then get delivered to the ordinary create path. Restricted to
	// new-session events: a repeated activity event is absorbed downstream by
	// the detector's debounce, and suppressing one could hide a real write.
	if prev, ok := w.emitted[path]; ok && prev == size && typ == agent.EventNewSession {
		return
	}
	// Record only what a subscriber actually received. broadcast drops when a
	// subscriber's buffer is full, and recording first made a dropped event
	// indistinguishable — to reconcileFile's `known && prev == size` early
	// return — from a delivered one, so the sweep that exists to recover a
	// notification fsnotify never delivered (#1248) was disarmed by the very
	// act that lost the event (#1679). Leaving the entry unwritten is what
	// keeps the sweep armed to re-report it on the next interval.
	//
	// "Delivered" is deliberately *any* subscriber rather than *every* one.
	// Requiring all of them would tie this map to the slowest consumer: one
	// wedged subscriber would make every sweep re-report the whole tree and
	// hand every healthy subscriber a duplicate. The cost of the weaker
	// predicate is that with more than one subscriber, a drop that hits only
	// some of them is recorded as reported and stays unrecoverable for those.
	// Production has exactly one subscriber per watcher — SessionDetector's
	// drainWatcher, one per registered Watcher — so the two predicates coincide
	// there today; the multi-subscriber case is tests and measurement rigs.
	if !w.broadcast(w.eventFor(typ, sessionID, projectDir, path, size)) {
		return
	}
	if w.emitted == nil {
		w.emitted = make(map[string]int64)
	}
	if w.emittedSessionID == nil {
		w.emittedSessionID = make(map[string]string)
	}
	w.emitted[path] = size
	w.emittedSessionID[path] = sessionID
}

// broadcast sends an event to all subscribers and reports whether at least one
// of them received it. Non-blocking: a subscriber whose buffer is full is
// skipped rather than waited on, so an unresponsive consumer can never wedge
// the watcher — see emit for what the return value is for, and Subscribe for
// why the drop policy itself is left alone. A watcher with no subscribers at
// all reports false for the same reason a full buffer does: nothing downstream
// learned anything.
func (w *Watcher) broadcast(ev agent.Event) bool {
	w.subMu.Lock()
	defer w.subMu.Unlock()
	deliveredToAny := false
	for _, ch := range w.subs {
		select {
		case ch <- ev:
			deliveredToAny = true
		default:
		}
	}
	return deliveredToAny
}

// drainPendingEvents processes any fsnotify events already queued on
// watcher's Events/Errors channels, without blocking if neither has one
// ready. Called between each directory of the historical backlog scan in
// addExistingDirs so a directory created elsewhere while that scan is still
// running — most importantly a brand-new top-level directory, since the
// root watch is armed before the scan starts — is handled promptly instead
// of waiting for the entire remaining backlog to finish (issue #998).
func (w *Watcher) drainPendingEvents(watcher *fsnotify.Watcher) {
	for {
		select {
		case ev, ok := <-watcher.Events:
			if !w.dispatchEvent(watcher, ev, ok) {
				return
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return
			}
			// Transient errors — the main loop handles them the same way
			// once this scan finishes; nothing more to do here.
		default:
			return
		}
	}
}

// --- helpers ----------------------------------------------------------------

// extractSessionID returns the UUID session ID from a .jsonl filename.
// Returns "" if the filename doesn't match the expected pattern.
func extractSessionID(path string) string {
	base := filepath.Base(path)
	if !strings.HasSuffix(base, transcriptExt) {
		return ""
	}
	return strings.TrimSuffix(base, transcriptExt)
}

// fileSizeAndMtime returns the size and modification time of a file.
// On stat failure it returns (0, zero time).
func fileSizeAndMtime(path string) (int64, time.Time) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, time.Time{}
	}
	return info.Size(), info.ModTime()
}
