package services_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// A pass whose only new transcript content is a title record (issue #2210)
// arrives as NoSubstantiveActivity, like away_summary. The detector must keep
// the session's state (#329) and still save and broadcast the new title, so
// every renderer can relabel the row without waiting for the next turn.
func TestSessionDetector_TitleOnlyPass_KeepsStateAndBroadcastsTitle(t *testing.T) {
	const title = "Lanterns in fog haiku"
	tw := newMockAgentWatcher()
	repo := newMockRepo()
	path := filepath.Join(t.TempDir(), "title1.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	metrics := &funcMetrics{fn: func(_, _ string) (*session.SessionMetrics, error) {
		return &session.SessionMetrics{
			LastEventType:         "turn_done",
			NoSubstantiveActivity: true,
			SessionTitle:          title,
		}, nil
	}}
	bc := &mockBroadcaster{}
	deps := defaultSessionDetectorDeps(newMockProcessWatcher(), repo, nil)
	deps.Metrics = metrics
	deps.Broadcaster = bc
	det := services.NewSessionDetector([]inbound.Watcher{tw}, deps)

	// A live PID keeps the dead-PID sweep from reaping the session mid-test
	// (see TestSessionDetector_Activity_NoSubstantiveActivity_HoldsState).
	repo.states["title1"] = &session.SessionState{
		SessionID:      "title1",
		State:          session.StateReady,
		PID:            os.Getpid(),
		TranscriptPath: path,
		FirstSeen:      time.Now().Unix(),
		UpdatedAt:      time.Now().Add(-10 * time.Second).Unix(),
		EventCount:     5,
		Metrics:        &session.SessionMetrics{LastEventType: "turn_done"},
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(20 * time.Millisecond) // let seedFromDisk finish, as the #329 test does

	tw.ch <- agent.Event{
		Type:           agent.EventActivity,
		SessionID:      "title1",
		TranscriptPath: path,
	}
	waitFor(t, "the title-only activity pass (EventCount 5 -> 6)", func() bool {
		return repo.eventCountOf("title1") >= 6
	})

	state, _ := repo.Load("title1")
	if state.State != session.StateReady {
		t.Errorf("state = %q, want ready — a title-only pass must not re-classify", state.State)
	}
	if state.Metrics == nil || state.Metrics.SessionTitle != title {
		t.Errorf("saved metrics lack SessionTitle %q", title)
	}
	for _, msg := range bc.messages() {
		if msg.Session != nil && msg.Session.SessionID == "title1" &&
			msg.Session.Metrics != nil && msg.Session.Metrics.SessionTitle == title {
			return
		}
	}
	t.Errorf("no session update carried metrics.session_title %q", title)
}
