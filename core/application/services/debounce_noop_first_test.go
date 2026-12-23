package services_test

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// TestDebounce_NoOpFirstRecordDoesNotDelayWorking: codex 0.147.0 opens a
// follow-up turn with records the parser skips (thread_settings_applied,
// task_started) before the user message. The first one used to open the
// debounce window, which held back the record that proves the turn began: each
// further write restarted the 2s timer, and the 6s dwell followed, so a quick
// reply went from waiting to ready without ever showing working (#2233).
func TestDebounce_NoOpFirstRecordDoesNotDelayWorking(t *testing.T) {
	tw := newMockAgentWatcher()
	repo := newMockRepo()

	var turnBegan atomic.Bool
	metrics := &funcMetrics{fn: func(path, adapter string) (*session.SessionMetrics, error) {
		if !turnBegan.Load() {
			return &session.SessionMetrics{LastEventType: "turn_done", LastAssistantText: "Which file?", NoSubstantiveActivity: true}, nil
		}
		return &session.SessionMetrics{LastEventType: "user_message", UserTurns: 1}, nil
	}}
	const path = "/home/.codex/sessions/2026/12/22/rollout-q.jsonl"
	now := time.Now().Unix()
	repo.states["q"] = &session.SessionState{
		SessionID: "q", Adapter: "codex", State: session.StateWaiting,
		TranscriptPath: path, FirstSeen: now, UpdatedAt: now, EventCount: 1,
		PID: os.Getpid(), // activity of a session without a process is not counted
	}

	det := newDetectorWithMetrics(tw, newMockProcessWatcher(), repo, metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	defer func() { cancel(); <-done }()

	send := func() {
		tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: "q", TranscriptPath: path}
	}
	events := func() int { s, _ := repo.Load("q"); return s.EventCount }
	send()
	waitForCondition(func() bool { return events() == 2 }, time.Second)
	if s, _ := repo.Load("q"); events() != 2 || s.State != session.StateWaiting {
		t.Fatalf("after the skipped record: %d events, state = %q; want 2 and waiting", events(), s.State)
	}

	// Well inside the 2s window the skipped record would have opened.
	turnBegan.Store(true)
	send()
	working := func() bool { s, _ := repo.Load("q"); return s.State == session.StateWorking }
	waitForCondition(working, time.Second)
	if !working() {
		s, _ := repo.Load("q")
		t.Errorf("1s after the turn began: state = %q, want working", s.State)
	}
}

// TestDebounce_SteadyWritesDoNotPostponeThePass: an agent that writes more
// often than every 2s used to restart the debounce timer each time, so no pass
// ran until it paused. In one live codex 0.147.0 run a new session showed ready
// for the whole 5s it was working (#2233).
func TestDebounce_SteadyWritesDoNotPostponeThePass(t *testing.T) {
	tw := newMockAgentWatcher()
	repo := newMockRepo()
	var turnBegan atomic.Bool
	metrics := &funcMetrics{fn: func(path, adapter string) (*session.SessionMetrics, error) {
		if !turnBegan.Load() {
			return &session.SessionMetrics{NoSubstantiveActivity: true}, nil
		}
		return &session.SessionMetrics{LastEventType: "user_message", UserTurns: 1}, nil
	}}
	const path = "/home/.codex/sessions/2026/12/22/rollout-s.jsonl"
	now := time.Now().Unix()
	repo.states["s"] = &session.SessionState{
		SessionID: "s", Adapter: "codex", State: session.StateReady,
		TranscriptPath: path, FirstSeen: now, UpdatedAt: now, EventCount: 1, PID: os.Getpid(),
	}
	det := newDetectorWithMetrics(tw, newMockProcessWatcher(), repo, metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	defer func() { cancel(); <-done }()

	send := func() {
		tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: "s", TranscriptPath: path}
	}
	state := func() string { s, _ := repo.Load("s"); return s.State }
	send()
	waitForCondition(func() bool { s, _ := repo.Load("s"); return s.EventCount == 2 }, time.Second)
	turnBegan.Store(true)

	// A write every 200ms. The stale-session ticker (5s) skips ready sessions,
	// so only the debounce window can run the pass that sees the turn.
	start := time.Now()
	for time.Since(start) < 3500*time.Millisecond && state() != session.StateWorking {
		send()
		time.Sleep(200 * time.Millisecond)
	}
	if got := state(); got != session.StateWorking {
		t.Errorf("after %v of steady writes: state = %q, want working", time.Since(start).Round(100*time.Millisecond), got)
	}
}

// TestDebounce_WorkingSessionKeepsExtendingTheWindow is a lock, not a defect
// test: it passed before #2233 too. While a session is working each write
// extends the window, so an unfinished reply that reads as a finished turn is
// not published until the agent pauses.
func TestDebounce_WorkingSessionKeepsExtendingTheWindow(t *testing.T) {
	tw := newMockAgentWatcher()
	repo := newMockRepo()
	var looksDone atomic.Bool
	metrics := &funcMetrics{fn: func(path, adapter string) (*session.SessionMetrics, error) {
		if looksDone.Load() {
			return &session.SessionMetrics{LastEventType: "turn_done"}, nil
		}
		return &session.SessionMetrics{LastEventType: "user_message"}, nil
	}}
	const path = "/home/.codex/sessions/2026/12/22/rollout-s.jsonl"
	now := time.Now().Unix()
	repo.states["s"] = &session.SessionState{
		SessionID: "s", Adapter: "codex", State: session.StateWorking,
		TranscriptPath: path, FirstSeen: now, UpdatedAt: now, EventCount: 1, PID: os.Getpid(),
	}
	det := newDetectorWithMetrics(tw, newMockProcessWatcher(), repo, metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	defer func() { cancel(); <-done }()

	state := func() string { s, _ := repo.Load("s"); return s.State }
	last := time.Now()
	send := func() {
		tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: "s", TranscriptPath: path}
		if gap := time.Since(last); gap > 1500*time.Millisecond {
			t.Skipf("host too loaded: %v between writes, so the window may have closed on its own", gap)
		}
		last = time.Now()
	}
	send()
	waitForCondition(func() bool { s, _ := repo.Load("s"); return s.EventCount == 2 }, time.Second)
	looksDone.Store(true)

	for start := time.Now(); time.Since(start) < 3*time.Second; time.Sleep(200 * time.Millisecond) {
		send()
		if got := state(); got != session.StateWorking {
			t.Fatalf("%v into steady writes: state = %q, want working", time.Since(start).Round(100*time.Millisecond), got)
		}
	}
	// The pause closes the window. Without this the loop above would also pass
	// on a detector that never reads the transcript again.
	waitForCondition(func() bool { return state() == session.StateReady }, 4*time.Second)
	if got := state(); got != session.StateReady {
		t.Errorf("after the writes stopped: state = %q, want ready", got)
	}
}
