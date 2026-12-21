package fswatcher

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
)

// TestEmittedEventsCarryTheirEmitInstant (#2222): an event the watcher emits
// carries the instant it was emitted, the decision trace's first hop. The
// reconcile sweep is used because it emits through the same eventFor as the
// fsnotify path without depending on fsnotify delivering anything.
func TestEmittedEventsCarryTheirEmitInstant(t *testing.T) {
	root := setupFakeProjects(t)
	w := NewWithRoot(root, testAdapter, 0)
	ch := w.Subscribe()
	writeTranscript(t, filepath.Join(root, "-Users-test-myproject", "stamped.jsonl"), `{"type":"init"}`+"\n")

	before := time.Now()
	w.reconcile(context.Background(), newFsnotify(t))
	ev := expectEvent(t, ch, agent.EventNewSession, "stamped")
	if ev.ObservedAt.Before(before) || ev.ObservedAt.After(time.Now()) {
		t.Errorf("ObservedAt = %v, want the emit instant, between %v and now", ev.ObservedAt, before)
	}
}
