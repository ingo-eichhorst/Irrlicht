package services_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// observedChange is one call of a TransitionObserver.
type observedChange struct{ id, state, rule string }

// watchTransitions runs a detector over events until settled says it is done,
// and returns what its transition observer was told. An event that only needs to
// have passed goes first: later sessions then miss the check at the start.
func watchTransitions(t *testing.T, repo *mockRepo, metrics *funcMetrics, events []agent.Event, stored []*session.SessionState, settled func() bool) []observedChange {
	t.Helper()
	tw := newMockAgentWatcher()
	det := newDetectorWithMetrics(tw, newMockProcessWatcher(), repo, metrics)
	var mu sync.Mutex
	var seen []observedChange
	det.SetTransitionObserver(func(id, state, rule string, _ time.Time) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, observedChange{id, state, rule})
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	for i, ev := range events {
		if i == len(events)-1 {
			for _, st := range stored {
				_ = repo.Save(st)
			}
		}
		tw.ch <- ev
		if ev.Type == agent.EventNewSession && !pollUntil(5*time.Second, func() bool { s, _ := repo.Load(ev.SessionID); return s != nil }) {
			t.Errorf("no session %s after its event", ev.SessionID)
		}
	}
	if !pollUntil(3*time.Second, settled) {
		t.Error("the sessions did not settle")
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	return seen
}

// asked are the metrics of a turn that ended in a question.
func asked() *session.SessionMetrics {
	return &session.SessionMetrics{LastEventType: "turn_done", LastAssistantText: "Shall I merge it?"}
}

// TestTransitionObserverIsToldWhyASessionWaits: the same question must have the
// same rule whether the turn's own pass found it, the session was first seen
// with it, or the parent had to wait for its last subagent.
func TestTransitionObserverIsToldWhyASessionWaits(t *testing.T) {
	dir := t.TempDir()
	transcript := func(name string) string {
		path := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	waits := func(repo *mockRepo, id string) func() bool {
		return func() bool { s, _ := repo.Load(id); return s != nil && s.State == session.StateWaiting }
	}
	metrics := &funcMetrics{fn: func(path, _ string) (*session.SessionMetrics, error) {
		switch filepath.Base(path) {
		case ".":
			return nil, nil
		case "child.jsonl":
			return &session.SessionMetrics{LastEventType: "turn_done"}, nil
		}
		return asked(), nil
	}}

	t.Run("first seen waiting", func(t *testing.T) {
		repo := newMockRepo()
		seen := watchTransitions(t, repo, metrics, []agent.Event{
			{Type: agent.EventNewSession, SessionID: "first", ProjectDir: "p", TranscriptPath: transcript("first")},
		}, nil, waits(repo, "first"))
		if !slices.Contains(seen, observedChange{"first", session.StateWaiting, "agent_done"}) {
			t.Errorf("told %v, want first to wait by agent_done", seen)
		}
	})
	t.Run("first seen waiting, after a pre-session", func(t *testing.T) {
		repo := newMockRepo()
		seen := watchTransitions(t, repo, metrics, []agent.Event{
			{Type: agent.EventNewSession, SessionID: "proc-77", ProjectDir: "p"},
			{Type: agent.EventNewSession, SessionID: "late", ProjectDir: "p", TranscriptPath: transcript("late")},
		}, nil, func() bool { s, _ := repo.Load("proc-77"); return s == nil && waits(repo, "late")() })
		if !slices.Contains(seen, observedChange{"late", session.StateWaiting, "agent_done"}) {
			t.Errorf("told %v, want late to wait by agent_done", seen)
		}
		if !slices.Contains(seen, observedChange{"proc-77", "", ""}) {
			t.Errorf("told %v, want the end of proc-77 too", seen)
		}
	})
	t.Run("after the last subagent", func(t *testing.T) {
		repo := newMockRepo()
		now := time.Now().Unix()
		child := transcript("child")
		seen := watchTransitions(t, repo, metrics, []agent.Event{
			{Type: agent.EventNewSession, SessionID: "proc-79", ProjectDir: "elsewhere"},
			{Type: agent.EventActivity, SessionID: "child", ProjectDir: "p", TranscriptPath: child},
		}, []*session.SessionState{
			{SessionID: "parent", State: session.StateWorking, TranscriptPath: transcript("parent"), FirstSeen: now, UpdatedAt: now, Metrics: asked()},
			{SessionID: "child", ParentSessionID: "parent", State: session.StateWorking, TranscriptPath: child, FirstSeen: now, UpdatedAt: now,
				Metrics: &session.SessionMetrics{LastEventType: "assistant_streaming"}},
		}, waits(repo, "parent"))
		if !slices.Contains(seen, observedChange{"parent", session.StateWaiting, "agent_done"}) {
			t.Errorf("told %v, want parent to wait by agent_done", seen)
		}
	})
	t.Run("a pre-session that goes away", func(t *testing.T) {
		repo := newMockRepo()
		seen := watchTransitions(t, repo, metrics, []agent.Event{
			{Type: agent.EventNewSession, SessionID: "proc-78", ProjectDir: "p"},
			{Type: agent.EventRemoved, SessionID: "proc-78", ProjectDir: "p"},
		}, nil, func() bool { s, _ := repo.Load("proc-78"); return s == nil })
		if !slices.Contains(seen, observedChange{"proc-78", "", ""}) {
			t.Errorf("told %v, want the end of proc-78", seen)
		}
	})
}
