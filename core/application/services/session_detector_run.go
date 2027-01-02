package services

import (
	"context"
	"fmt"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/ports/inbound"
)

// AddWatcher registers a watcher with the running (or not-yet-running)
// detector: a drain goroutine subscribes to the watcher's events and fans
// them into the merged channel until ctx is cancelled. The caller owns the
// watcher's Watch lifecycle and shares the same ctx, so cancelling it stops
// both the watcher and its drain — this is how the permission service
// starts/stops per-agent monitoring on grant/revoke (#570).
//
// Panics on a zero-value Identity, matching the NewSessionDetector contract.
func (d *SessionDetector) AddWatcher(ctx context.Context, w inbound.Watcher) {
	if w.Identity() == (agent.Identity{}) {
		panic(fmt.Sprintf("session_detector: AddWatcher(%T) has no Identity — call .WithIdentity() first", w))
	}
	go d.drainWatcher(ctx, w)
}

// drainWatcher subscribes to one watcher and forwards its events (tagged
// with the watcher's Identity) into the merged channel until ctx is
// cancelled or the watcher closes the subscription.
func (d *SessionDetector) drainWatcher(ctx context.Context, w inbound.Watcher) {
	ch := w.Subscribe()
	defer w.Unsubscribe(ch)
	id := w.Identity()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			select {
			case d.merged <- identifiedEvent{Identity: id, Event: ev}:
			case <-ctx.Done():
				return
			}
		}
	}
}

// Run subscribes to all Watcher event streams, fans them into the merged
// channel, and processes events until ctx is cancelled. It blocks for the
// lifetime of the detector.
//
// Each per-watcher drain goroutine captures the watcher's Identity once
// and tags every event with it as the event flows into the merged
// channel; this is how the adapter name reaches handleTranscriptEvent
// for lifecycle recording and SessionState bootstrap.
func (d *SessionDetector) Run(ctx context.Context) error {
	for _, w := range d.watchers {
		go d.drainWatcher(ctx, w)
	}

	// Seed project sessions map from existing sessions on disk.
	d.seedFromDisk()
	d.seeded.Store(true)

	// Periodic liveness sweep: detect dead PIDs that kqueue missed.
	go d.pidMgr.SweepDeadPIDs(ctx)

	d.log.LogInfo(logComponentSessionDetector, "", "started — listening for transcript events")

	// Periodic refresh catches missed fswatcher events. When the subscriber
	// channel overflows during concurrent bursts (multiple sessions + subagent
	// transcripts on the same watcher), events are silently dropped and the
	// tailer never sees the pending tool call. Re-reading the transcript on a
	// short interval recovers within seconds instead of stalling until the
	// next user action.
	refreshTicker := time.NewTicker(staleWorkingRefreshInterval)
	defer refreshTicker.Stop()
	d.pruneFinishedSubagents()
	pruneTicker := time.NewTicker(finishedSubagentPruneInterval)
	defer pruneTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case idEv := <-d.merged:
			d.handleTranscriptEvent(idEv.Identity, idEv.Event)
		case ev := <-d.debouncedEvents:
			// Coalesced events from debounce timers — process in the event
			// loop goroutine so processActivity never runs concurrently.
			res := d.processActivityWithoutIdentity(ev, debouncedOrigin(ev))
			d.noteHookPass(ev, res)
		case <-refreshTicker.C:
			d.refreshStaleSessions()
			d.expireFinishedSessions()
		case <-pruneTicker.C:
			d.pruneFinishedSubagents()
		}
	}
}

// CleanupZombies runs a one-shot startup sweep that deletes persisted
// sessions whose process is provably gone. Call before the daemon starts
// serving requests so the API never returns stale records inherited from a
// prior daemon run. Returns the number of sessions deleted.
func (d *SessionDetector) CleanupZombies() int {
	return d.pidMgr.CleanupZombies()
}

// RunPIDLivenessSweepForTest runs one iteration of the liveness sweep
// synchronously. Intended for tests that need to exercise the sweep's
// child-cleanup path without waiting for the real 5-second ticker.
func (d *SessionDetector) RunPIDLivenessSweepForTest() {
	d.pidMgr.CheckPIDLiveness()
}
