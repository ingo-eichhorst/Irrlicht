package opencode

import (
	"context"
	"slices"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
)

// TestWatch_AWriteInsideTheDebounceGapIsStillScanned is the red-first test
// for what #2106's final live run measured: an opencode2 TUI's turn ended
// (idle row at 1792958760804) while the dev daemon showed the session working
// until 1792958769.5, the next unrelated write. Watch drops a store write that
// arrives within minScanGap of the last scan, and nothing scanned again
// afterwards, so a turn end written inside that gap waited for some later
// write — for a quiet session, forever. A write inside the gap must still be
// scanned once the gap has passed.
//
// Runs the real Watch loop on a store in a temp dir: the writes reach it
// through fsnotify exactly as opencode's do.
func TestWatch_AWriteInsideTheDebounceGapIsStillScanned(t *testing.T) {
	const gap = time.Second
	w, db := newV2Store(t)
	w.minScanGap = gap
	// opencode's own journal mode: writes land in opencode.db-wal, and the
	// watcher's read connection never blocks this writer. One connection, so
	// the busy timeout holds for every statement.
	db.SetMaxOpenConns(1)
	execAll(t, db, `PRAGMA journal_mode=WAL`, `PRAGMA busy_timeout=5000`)
	loadV2Fixture(t, db, v2StoreRows)
	holdBackAfter(t, db, sesPermission, 4)
	ch := w.Subscribe()
	defer w.Unsubscribe(ch)

	startWatch(t, w, sesPermission, 10*time.Millisecond)

	// The step starts. Until it is admitted, poke the store every 200 ms
	// with a write that changes a row — SQLite wrote no WAL frame, so
	// fsnotify saw no event, for `SET title = title` when this test was
	// built — because Watch arms fsnotify only after its initial scan, and
	// on the base a scan only followed a write landing outside the gap.
	setToRunningTool(t, db, sesPermission)
	start := time.Now()
	for !sawAdmission(drainNow(ch), sesPermission) {
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("the step never admitted the session (%s); the watch loop is not scanning", elapsed)
		}
		execAll(t, db, `UPDATE session_v2 SET resume_attempts = resume_attempts + 1 WHERE id = '`+sesPermission+`'`)
		time.Sleep(200 * time.Millisecond)
	}

	// The scan that admitted it has just run, so this write — the step's
	// end and the idle row, one write and no other after it — lands inside
	// the gap.
	putBack(t, db, sesPermission, "seq > 5")
	ended := time.Now()
	for !sawTurnEnd(drainNow(ch), sesPermission) {
		if elapsed := time.Since(ended); elapsed > 3*gap {
			t.Fatalf("the turn end written inside the %s debounce gap was never scanned (waited %s)", gap, elapsed)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startWatch runs w's loop until the test ends. It returns once the initial scan
// has first-sighted sessionID, looking every poll: only a write after that is
// activity.
func startWatch(t *testing.T, w *Watcher, sessionID string, poll time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = w.Watch(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	start := time.Now()
	for !w.tracks(sessionID) {
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("Watch's initial scan never saw %s (%s)", sessionID, elapsed)
		}
		time.Sleep(poll)
	}
}

// sawAdmission reports whether evs announces sessionID as a new session.
func sawAdmission(evs []agent.Event, sessionID string) bool {
	return slices.ContainsFunc(evs, func(ev agent.Event) bool {
		return ev.Type == agent.EventNewSession && ev.SessionID == sessionID
	})
}

// sawTurnEnd reports whether evs carries sessionID's turn end.
func sawTurnEnd(evs []agent.Event, sessionID string) bool {
	return slices.ContainsFunc(evs, func(ev agent.Event) bool {
		return ev.Type == agent.EventActivity && ev.SessionID == sessionID && ev.Terminal
	})
}

// admittedWithin watches ch for up to d and returns the moment it saw
// sessionID's admission, or the zero time when none came.
func admittedWithin(ch <-chan agent.Event, sessionID string, d time.Duration) time.Time {
	var admitted time.Time
	until := time.Now().Add(d)
	for time.Now().Before(until) && admitted.IsZero() {
		if sawAdmission(drainNow(ch), sessionID) {
			admitted = time.Now()
		}
		time.Sleep(2 * time.Millisecond)
	}
	return admitted
}

// tracks reports whether the watcher holds a cursor for sessionID.
func (w *Watcher) tracks(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.cursors[sessionID]
	return ok
}

// TestWatch_AWriteAfterAnImmediateScanIsStillScanned pins the single scan
// timer (#2106). Its first form kept an immediate scan beside a trailing
// timer armed by a dropped write, and lost the write sequence below: a timer
// armed by W1 fired inside the gap of the immediate scan W2 caused, so
// scanSessions returned early, and W3 — the idle row, landing between them —
// was never scanned. Seen red against that loop (c32186fc5's watcher.go via
// `go test -overlay`) in 3 of 3 runs, by this PR's final reviewer at a 1 s gap
// and again at the 2 s gap below, which widens the windows the old loop's
// race needs.
//
// The writes are placed relative to the admitting scan S1, read off the
// EventNewSession at 2 ms resolution. If a loaded host oversleeps the
// windows, the old loop scans W3 too and this passes without catching it —
// it never fails the single-timer loop, which scans any write within one
// minScanGap of the scan before it.
func TestWatch_AWriteAfterAnImmediateScanIsStillScanned(t *testing.T) {
	const gap = 2 * time.Second
	w, db := newV2Store(t)
	w.minScanGap = gap
	db.SetMaxOpenConns(1)
	execAll(t, db, `PRAGMA journal_mode=WAL`, `PRAGMA busy_timeout=5000`)
	loadV2Fixture(t, db, v2StoreRows)
	holdBackAfter(t, db, sesPermission, 4)
	ch := w.Subscribe()
	defer w.Unsubscribe(ch)

	startWatch(t, w, sesPermission, 5*time.Millisecond)
	setToRunningTool(t, db, sesPermission)
	poke := `UPDATE session_v2 SET resume_attempts = resume_attempts + 1 WHERE id = '` + sesPermission + `'`

	var s1 time.Time
	start := time.Now()
	for s1.IsZero() {
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("the step never admitted the session (%s)", elapsed)
		}
		execAll(t, db, poke)
		s1 = admittedWithin(ch, sesPermission, gap+200*time.Millisecond)
	}
	drainNow(ch)

	at := func(d time.Duration) { time.Sleep(time.Until(s1.Add(d))) }
	// The old loop's timer, armed by W1, fires at S1+2.5 s: W2 must land
	// after S1's gap and before that (a 500 ms window), W3 between W2 and
	// that (200 ms).
	at(500 * time.Millisecond) // W1, inside S1's gap
	execAll(t, db, poke)
	at(2200 * time.Millisecond) // W2, past S1's gap
	execAll(t, db, poke)
	at(2300 * time.Millisecond) // W3, the idle row, inside W2's scan's gap
	putBack(t, db, sesPermission, "seq > 5")
	ended := time.Now()
	for !sawTurnEnd(drainNow(ch), sesPermission) {
		if elapsed := time.Since(ended); elapsed > 4*gap {
			t.Fatalf("the idle row written after an immediate scan was never scanned (waited %s)", elapsed)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
