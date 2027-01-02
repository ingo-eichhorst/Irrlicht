package services_test

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// Issue #2378: the quota reading a session carries goes to the quota log, both
// when the session is new and on each later pass over it.
func TestDetector_HandsQuotaReadingsToTheRecorder(t *testing.T) {
	var mu sync.Mutex
	used := 10.0
	var got []float64
	recorded := func() []float64 {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}

	tw, repo := newMockAgentWatcher(), newMockRepo()
	det := newDetectorWithMetrics(tw, newMockProcessWatcher(), repo, &funcMetrics{fn: func(path, _ string) (*session.SessionMetrics, error) {
		if path == "/no-quota.jsonl" {
			return &session.SessionMetrics{LastEventType: "user_message", UserTurns: 1}, nil
		}
		mu.Lock()
		defer mu.Unlock()
		return &session.SessionMetrics{LastEventType: "user_message", UserTurns: 1, RateLimit: metaSnap(used)}, nil
	}})
	det.SetQuotaRecorder(func(s *session.RateLimitSnapshot) {
		mu.Lock()
		defer mu.Unlock()
		if s == nil {
			t.Error("a session without a reading reached the recorder")
			return
		}
		got = append(got, s.Windows[0].UsedPercent)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	defer func() { cancel(); <-done }()

	// Events are handled one after the other, so once the second session is
	// stored the first one is done. Waiting for its reading instead would also
	// accept the one that the periodic refresh hands on seconds later.
	tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: "s", TranscriptPath: "/s.jsonl"}
	tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: "none", TranscriptPath: "/no-quota.jsonl"}
	stored := func() bool { st, err := repo.Load("none"); return err == nil && st != nil }
	if !pollUntil(5*time.Second, stored) {
		t.Fatal("the second session was not stored within 5s")
	}
	if !slices.Contains(recorded(), 10) {
		t.Fatalf("recorded %v after the session was found, want its reading of 10%%", recorded())
	}

	mu.Lock()
	used = 20
	mu.Unlock()
	st, err := repo.Load("s")
	if err != nil || st == nil {
		t.Fatalf("load the session: %v", err)
	}
	st.PID = os.Getpid() // activity of a session without a process is not counted
	if err := repo.Save(st); err != nil {
		t.Fatal(err)
	}
	tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: "s", TranscriptPath: "/s.jsonl"}
	if !pollUntil(5*time.Second, func() bool { return slices.Contains(recorded(), 20) }) {
		t.Errorf("recorded %v after the activity, want its reading of 20%%", recorded())
	}
}
