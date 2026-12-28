package fswatcher

import (
	"time"

	"github.com/fsnotify/fsnotify"
)

// rearmSettle is how long after handleDirCreate arms a directory created at
// runtime Watch waits before re-registering that subtree and reconciling its
// files (see rearmDue).
//
// The re-registration works around fsnotify/fsnotify#783 (open, unfixed in
// v1.10.1 and on its main). On kqueue, fsnotify's reader goroutine registers
// a new subdirectory itself right after it delivers the Create. It reads the
// subdirectory's flags before our Add stores NOTE_WRITE, and can then
// re-register the same knote with only NOTE_DELETE|NOTE_RENAME. EV_ADD
// replaces fflags, so the directory silently stops reporting the files
// created inside it. addWatch's watched short-circuit keeps the periodic
// sweep from registering it again. The directory therefore stays blind for
// the rest of the run, and its transcripts surface only through the sweep's
// file reconcile, every defaultReconcileInterval. A second Add after the
// reader has finished restores the flags.
//
// The settle only has to outlast that reader's re-registration. Measured on
// macOS for #2098 with TestWatch_RuntimeDirStress at
// FSWATCHER_STRESS_ROUNDS=2400 under -race (12 parallel watchers):
//   - with no repair, 8 of 28,800 transcripts were lost;
//   - with this settle, 0 of 28,800 were lost.
//
// A file written during the blind window is still reported, because the
// re-arm reconciles the directory's files.
const rearmSettle = 100 * time.Millisecond

// pendingRearm is one rearmQueue entry: a directory armed at runtime and the
// time its re-registration falls due.
type pendingRearm struct {
	dir string
	due time.Time
}

// queueRearm schedules dir's subtree for one re-registration after
// rearmSettle (see that constant for why). Entries are appended in arm order
// with a fixed settle, so the queue is sorted by due time and the timer only
// ever needs to track its head.
func (w *Watcher) queueRearm(dir string) {
	w.rearmQueue = append(w.rearmQueue, pendingRearm{dir: dir, due: time.Now().Add(rearmSettle)})
	if w.rearmTimer == nil {
		w.rearmTimer = time.NewTimer(rearmSettle)
	}
}

// rearmC returns the channel Watch selects on for the next due re-arm. It is
// nil while nothing is queued, which parks that select case.
func (w *Watcher) rearmC() <-chan time.Time {
	if w.rearmTimer == nil {
		return nil
	}
	return w.rearmTimer.C
}

// rearmDue re-registers every queued subtree whose settle has elapsed. It
// then re-arms the timer for the next entry, if there is one.
func (w *Watcher) rearmDue(watcher *fsnotify.Watcher) {
	w.rearmTimer = nil
	now := time.Now()
	for len(w.rearmQueue) > 0 && !w.rearmQueue[0].due.After(now) {
		dir := w.rearmQueue[0].dir
		w.rearmQueue = w.rearmQueue[1:]
		w.reconcileSubtree(watcher, dir, true)
		if w.onRearmed != nil {
			w.onRearmed(dir)
		}
	}
	if len(w.rearmQueue) == 0 {
		w.rearmQueue = nil // release the drained backing array
		return
	}
	w.rearmTimer = time.NewTimer(time.Until(w.rearmQueue[0].due))
}

// stopRearm drops every queued re-arm and stops its timer.
func (w *Watcher) stopRearm() {
	if w.rearmTimer != nil {
		w.rearmTimer.Stop()
		w.rearmTimer = nil
	}
	w.rearmQueue = nil
}
