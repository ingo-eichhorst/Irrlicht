package services

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// pruneOnlyMetrics is emptyMetrics plus the PruneEntry switchSegment calls.
type pruneOnlyMetrics struct{ emptyMetrics }

func (pruneOnlyMetrics) PruneEntry(string) {}

// TestOnSegmentRotated_NeverOverwritesAConcurrentFollow is the #2161 shape
// (TestProcessActivity_NeverResurrectsAClearedProviderSnapshot) applied to the
// rotation path (#2187): a writer that saves under the session-state lock
// while onSegmentRotated holds a copy it loaded before that writer ran.
//
// The interleave it pins happens in the rotation window itself. The Remove of
// segment 1 reaches onSegmentRotated on the watcher loop while the debounce
// goroutine's processActivity, under the lock, follows the session to segment
// 2, reads the turn end and saves it ready. A copy loaded before that save
// still says segment 1 and working, so its "already followed" check passes
// and its Save puts working back over ready.
func TestOnSegmentRotated_NeverOverwritesAConcurrentFollow(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "s1", "journal")
	if err := os.MkdirAll(journal, 0o755); err != nil {
		t.Fatal(err)
	}
	seg1, seg2 := filepath.Join(journal, "1.jsonl"), filepath.Join(journal, "2.jsonl")
	if err := os.WriteFile(seg2, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	repo := newGatedLoadRepo()
	_ = repo.Save(&session.SessionState{
		SessionID: "s1", Adapter: "segmented", State: session.StateWorking,
		PID: os.Getpid(), TranscriptPath: seg1,
	})
	d := NewSessionDetector(nil, SessionDetectorDeps{
		Repo: repo, Log: bornLog{}, Git: lostUpdateGit{}, Metrics: pruneOnlyMetrics{},
		CurrentTranscripts: map[string]agent.CurrentTranscriptFunc{
			"segmented": func(string) string { return seg2 },
		},
	})

	repo.arm("s1")
	rotated := make(chan struct{})
	go func() {
		d.onSegmentRotated(agent.Event{SessionID: "s1", TranscriptPath: seg1}, seg2)
		close(rotated)
	}()
	waitClosed(t, repo.loaded, 5*time.Second, "the rotation's load")

	// The concurrent follow lands while the rotation holds its copy: the
	// session is on segment 2 and the turn end classified it ready.
	followed := make(chan struct{})
	go func() {
		d.pidMgr.WithSessionStateLock(func() {
			s, err := repo.Load("s1")
			if err != nil {
				return
			}
			s.TranscriptPath = seg2
			s.State = session.StateReady
			_ = repo.Save(s)
		})
		close(followed)
	}()
	// Give the follow every chance to finish first; it can only finish here
	// if the rotation is not holding the session-state lock.
	select {
	case <-followed:
	case <-time.After(500 * time.Millisecond):
	}
	close(repo.proceed)
	waitClosed(t, rotated, 5*time.Second, "the rotation")
	waitClosed(t, followed, 5*time.Second, "the follow")

	got, err := repo.Load("s1")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != session.StateReady {
		t.Fatalf("state = %q after the concurrent follow saved ready: a rotation that loaded the "+
			"session before that follow saved its older copy over it", got.State)
	}
	if got.TranscriptPath != seg2 {
		t.Fatalf("transcript = %q, want %q", got.TranscriptPath, seg2)
	}
}
