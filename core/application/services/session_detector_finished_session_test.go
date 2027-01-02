package services_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// What the FinishedSessionStore (#2374) keeps of a root session that ends. The
// whole way from a pi process to the usage document is driven by
// core/cmd/irrlichd/herdr_usage_pi_live_daemon_test.go.

// endedPID is a process id no process has, and neither have the few below it.
const endedPID = 99_999_999

func endedFixture(t *testing.T) (*mockRepo, *filesystem.FinishedSessionStore, *services.SessionDetector, *mockLogger) {
	t.Helper()
	repo, log := newMockRepo(), &mockLogger{}
	store := filesystem.NewFinishedSessionStoreWithPath(filepath.Join(t.TempDir(), "f.json"))
	det := services.NewSessionDetector([]inbound.Watcher{newMockAgentWatcher()}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: log, Git: &mockGit{}, Metrics: &mockMetrics{}, Version: "test",
	})
	det.SetFinishedSessionStore(store)
	return repo, store, det, log
}

// endedRoot is a pi session in a herdr pane whose process is gone.
func endedRoot(t *testing.T, id string) *session.SessionState {
	now := time.Now().Unix()
	return &session.SessionState{
		SessionID: id, State: session.StateReady, Adapter: "pi", PID: endedPID,
		TranscriptPath: staleTranscript(t, t.TempDir(), id+".jsonl", 0), FirstSeen: now - 30, UpdatedAt: now,
		Launcher: &session.Launcher{HerdrPaneID: "w1:p1", HerdrSocketPath: "/tmp/h/herdr.sock", TTY: "/dev/ttys001"},
		Metrics: &session.SessionMetrics{
			LastEventType: "assistant", LastAssistantText: "secret prompt text",
			CumInputTokens: 42, CumOutputTokens: 7, EstimatedCostUSD: 0.02,
		},
	}
}

func TestSessionDetector_AnEndedSessionInAHerdrPaneIsRetained(t *testing.T) {
	repo, store, det, log := endedFixture(t)
	runDetector(t, det)
	if !waitForLogMessage(log, seedFromDiskStartedMsg, 5*time.Second) {
		t.Fatal("the detector did not start")
	}

	root := endedRoot(t, "root")
	noPane := endedRoot(t, "no-pane")
	noPane.Launcher.HerdrPaneID = ""
	noLauncher := endedRoot(t, "no-launcher")
	noLauncher.Launcher = nil
	child := endedRoot(t, "child")
	child.ParentSessionID = "root"
	// A process without a transcript yet: no session, and nothing to count.
	placeholder := endedRoot(t, "proc-99999995")
	all := []*session.SessionState{root, noPane, noLauncher, child, placeholder}
	for i, s := range all {
		s.PID = endedPID - i // or the same-PID cleanup removes all but one
		repo.Save(s)
	}
	det.RunPIDLivenessSweepForTest()
	for _, s := range all {
		waitForSessionDeleted(repo, s.SessionID, 5*time.Second)
		if got, _ := repo.Load(s.SessionID); got != nil {
			t.Fatalf("the sweep did not remove %s", s.SessionID)
		}
	}

	recs, err := store.List(nil)
	if err != nil || len(recs) != 1 {
		t.Fatalf("records = %+v (%v), want only root: the others have no pane, are a subagent, or never were a session", recs, err)
	}
	r := recs[0]
	where := []string{r.SessionID, r.Adapter, r.HerdrPaneID, r.HerdrSocketPath}
	if !slices.Equal(where, []string{"root", "pi", "w1:p1", "/tmp/h/herdr.sock"}) || r.FirstSeen != root.FirstSeen || r.FinishedAt < root.UpdatedAt {
		t.Errorf("record = %+v, want root in w1:p1 with its times", r)
	}
	if r.Usage == nil || r.Usage.CumInputTokens != 42 || r.Usage.CumOutputTokens != 7 || r.Usage.EstimatedCostUSD != 0.02 {
		t.Errorf("usage = %+v, want the final 42/7 tokens and $0.02", r.Usage)
	}
	if carriesNonUsageFields(r.Usage) {
		t.Errorf("the record carries the conversation: %+v", r.Usage)
	}
}

// A session keeps the pane it was seen in when the user turns the launcher
// permission off. Its end is not recorded then.
func TestSessionDetector_AnEndedSessionIsNotRetainedWithoutTheLauncherPermission(t *testing.T) {
	repo, store, det, log := endedFixture(t)
	det.SetLauncherReadGate(func() bool { return false })
	runDetector(t, det)
	if !waitForLogMessage(log, seedFromDiskStartedMsg, 5*time.Second) {
		t.Fatal("the detector did not start")
	}
	repo.Save(endedRoot(t, "root"))
	det.RunPIDLivenessSweepForTest()
	waitForSessionDeleted(repo, "root", 5*time.Second)
	if got, _ := repo.Load("root"); got != nil {
		t.Fatal("the sweep did not remove root")
	}
	if recs, _ := store.List(nil); len(recs) != 0 {
		t.Errorf("records = %+v, want none without the permission", recs)
	}
}

// The usage leaves the disk when its 10 minutes are over, also when nobody
// asks. The record expires 4 seconds into the test; the detector's tick is 5s.
func TestSessionDetector_AnEndedSessionsUsageLeavesTheDiskUnasked(t *testing.T) {
	t.Parallel()
	_, _, det, _ := endedFixture(t)
	path := filepath.Join(t.TempDir(), "f.json")
	store := filesystem.NewFinishedSessionStoreWithPath(path)
	det.SetFinishedSessionStore(store)
	if err := store.Retain(session.FinishedSession{
		SessionID: "ended-session", HerdrPaneID: "w1:p1",
		FinishedAt: time.Now().Add(4*time.Second - session.FinishedSessionRetention).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	onDisk := func() string { raw, _ := os.ReadFile(path); return string(raw) }
	if !strings.Contains(onDisk(), "ended-session") {
		t.Fatalf("the record is not on disk before the test: %s", onDisk())
	}
	runDetector(t, det)
	waitForCondition(func() bool { return !strings.Contains(onDisk(), "ended-session") }, 30*time.Second)
	if raw := onDisk(); strings.Contains(raw, "ended-session") || !strings.Contains(raw, "w1:p1") {
		t.Errorf("30s later the file holds %s, want the pane and no session", raw)
	}
}

// A session whose process is already gone when the daemon starts ended at a
// time nobody saw. A record would say it ended now. Both startup removals are
// run: the sweep before the daemon serves, and the seed's own.
func TestSessionDetector_ASessionThatEndedWithoutADaemonIsNotRetained(t *testing.T) {
	for name, before := range map[string]func(*services.SessionDetector) int{
		"startup sweep": (*services.SessionDetector).CleanupZombies,
		"seed":          func(*services.SessionDetector) int { return 1 },
	} {
		t.Run(name, func(t *testing.T) {
			repo, store, det, _ := endedFixture(t)
			repo.Save(endedRoot(t, "root"))
			if n := before(det); n != 1 {
				t.Fatalf("the startup sweep removed %d sessions, want 1", n)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- det.Run(ctx) }()
			waitForSessionDeleted(repo, "root", 5*time.Second)
			cancel()
			<-done
			if got, _ := repo.Load("root"); got != nil {
				t.Fatal("the dead session is still listed")
			}
			if recs, _ := store.List(nil); len(recs) != 0 {
				t.Errorf("records = %+v, want none", recs)
			}
		})
	}
}
