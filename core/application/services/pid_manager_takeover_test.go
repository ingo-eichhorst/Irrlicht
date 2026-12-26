package services_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// These tests pin who gets a process that a session's cwd lookup names while
// another session holds it, for an adapter that declares Process.SessionEnded
// (#2330), and which process the host gate judges for one that declares a
// HostGatePID. The daemon-level tests are in
// core/cmd/irrlichd/antigravity_live_daemon_test.go.

const takeoverAdapter = "antigravity"

// takeover is one claimant without a process whose lookup names the PID a
// holder has.
type takeover struct {
	claimant, holder *session.SessionState
	ended            bool // what SessionEnded answers for the claimant
	noProbe          bool // the adapter declares no SessionEnded
	noConsent        bool

	probed int // how often SessionEnded was asked
}

// newTakeover returns the defect of #2330: the claimant is the older session,
// has ended, and finds the process of the newer one. Each row below changes one
// fact of it, so a rule that stops reading that fact answers a row wrongly.
func newTakeover(t *testing.T) *takeover {
	t.Helper()
	row := func(id string, firstSeen int64, pid int) *session.SessionState {
		transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
		writeTranscript(t, transcript, time.Now())
		return &session.SessionState{
			SessionID: id, Adapter: takeoverAdapter, State: session.StateWorking, PID: pid,
			CWD: "/work/repo", TranscriptPath: transcript, FirstSeen: firstSeen, UpdatedAt: time.Now().Unix(),
		}
	}
	return &takeover{claimant: row("claimant", 100, 0), holder: row("holder", 200, os.Getpid()), ended: true}
}

func (c *takeover) manager(repo *mockRepo) *services.PIDManager {
	repo.states[c.claimant.SessionID] = c.claimant
	repo.states[c.holder.SessionID] = c.holder
	deps := services.PIDManagerDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: &mockLogger{}, ReadyTTL: 10 * time.Minute,
		PIDDiscovers: map[string]agent.PIDDiscoverFunc{
			takeoverAdapter: func(string, string, func([]int) int) (int, error) { return os.Getpid(), nil },
		},
		SessionEnded: map[string]agent.SessionEndedFunc{takeoverAdapter: func(path string) bool {
			c.probed++
			return c.ended && path == c.claimant.TranscriptPath
		}},
	}
	if c.noProbe {
		deps.SessionEnded = nil
	}
	pm := services.NewPIDManager(deps)
	pm.SetConsentGate(func(string) bool { return !c.noConsent })
	return pm
}

// TestTryDiscoverPID_WhoGetsAHeldPID holds the rule and, as rows, the mutations
// of what it protects. A LOCK row pins what happened before the rule too.
func TestTryDiscoverPID_WhoGetsAHeldPID(t *testing.T) {
	tests := []struct {
		name       string
		change     func(*takeover)
		taken      bool // the claimant gets the process
		holderGone bool // and the holder's row is deleted
		probed     int
	}{
		{"an older session leaves it", func(*takeover) {}, false, false, 0},
		{"an older session leaves it although it may still run", func(c *takeover) { c.ended = false }, false, false, 0},
		{"a newer session that ended leaves it", func(c *takeover) { c.claimant.FirstSeen = 300 }, false, false, 1},
		{"LOCK: a newer session that runs takes it", func(c *takeover) { c.claimant.FirstSeen, c.ended = 300, false }, true, true, 1},
		{"LOCK: so does one first seen in the same second", func(c *takeover) { c.claimant.FirstSeen, c.ended = 200, false }, true, true, 1},
		{"LOCK: without SessionEnded even an older one takes it", func(c *takeover) { c.noProbe = true }, true, true, 0},
		{"LOCK: from another adapter's session", func(c *takeover) { c.holder.Adapter = "gemini-cli" }, true, true, 0},
		{"LOCK: a subagent shares it", func(c *takeover) { c.claimant.ParentSessionID = "holder" }, true, false, 0},
		{"LOCK: a placeholder does not hold it", func(c *takeover) { c.holder.SessionID = "proc-1" }, true, false, 0},
		{"LOCK: a subagent does not hold it", func(c *takeover) { c.holder.ParentSessionID = "root" }, true, false, 0},
		{"LOCK: a free process goes to an ended session too", func(c *takeover) { c.holder.PID = 0 }, true, false, 0},
		{"without consent the files are not read", func(c *takeover) { c.claimant.FirstSeen, c.noConsent = 300, true }, true, true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, repo := newTakeover(t), newMockRepo()
			tc.change(c)
			pm := c.manager(repo)

			if got := pm.TryDiscoverPID("claimant", c.claimant.CWD, c.claimant.TranscriptPath, takeoverAdapter); got != tc.taken {
				t.Errorf("TryDiscoverPID = %v, want %v", got, tc.taken)
			}
			if got := repo.states["claimant"].PID == os.Getpid(); got != tc.taken {
				t.Errorf("claimant has the process: %v, want %v", got, tc.taken)
			}
			if got := repo.states[c.holder.SessionID] == nil; got != tc.holderGone {
				t.Errorf("holder's row deleted: %v, want %v", got, tc.holderGone)
			}
			if c.probed != tc.probed {
				t.Errorf("SessionEnded asked %d times, want %d", c.probed, tc.probed)
			}
		})
	}
}

// TestHandlePIDAssigned_AnOlderSessionNeverDeletesANewerHolder is the race the
// lookup cannot see: the newer session binds the process after the older one
// was told it is free. The newer row stays, and the next sweep removes the older.
func TestHandlePIDAssigned_AnOlderSessionNeverDeletesANewerHolder(t *testing.T) {
	c, repo := newTakeover(t), newMockRepo()
	pm := c.manager(repo)
	pm.HandlePIDAssigned(os.Getpid(), "claimant")
	if repo.states["holder"] == nil {
		t.Fatal("the newer holder's row was deleted")
	}
	pm.CheckPIDLiveness()
	if repo.states["holder"] == nil || repo.states["claimant"] != nil {
		t.Errorf("after a sweep: holder %v, claimant %v; want only the holder", repo.states["holder"], repo.states["claimant"])
	}

	t.Run("LOCK: it does for an adapter without SessionEnded", func(t *testing.T) {
		c, repo := newTakeover(t), newMockRepo()
		c.noProbe = true
		c.manager(repo).HandlePIDAssigned(os.Getpid(), "claimant")
		if repo.states["holder"] != nil {
			t.Error("the holder's row was kept")
		}
	})
	t.Run("LOCK: it does for another adapter's holder", func(t *testing.T) {
		c, repo := newTakeover(t), newMockRepo()
		c.holder.Adapter = "gemini-cli"
		c.manager(repo).HandlePIDAssigned(os.Getpid(), "claimant")
		if repo.states["holder"] != nil {
			t.Error("the holder's row was kept")
		}
	})
}

// TestAllowsSession_JudgesTheHostGatePID: with a HostGatePID the gate judges
// what that names and nothing else. The gate here rejects every process it is
// asked about, so an admitted session is one it was not asked about.
func TestAllowsSession_JudgesTheHostGatePID(t *testing.T) {
	const bound, native = 200, 100
	names := func(pid int, err error) agent.PIDDiscoverFunc {
		return func(string, string, func([]int) int) (int, error) { return pid, err }
	}
	for _, tc := range []struct {
		name     string
		gatePIDs map[string]agent.PIDDiscoverFunc
		judged   int // 0: the session is admitted unjudged
	}{
		{"it names none", map[string]agent.PIDDiscoverFunc{takeoverAdapter: names(0, nil)}, 0},
		{"it cannot look", map[string]agent.PIDDiscoverFunc{takeoverAdapter: names(native, errors.New("pgrep failed"))}, 0},
		{"it names one", map[string]agent.PIDDiscoverFunc{takeoverAdapter: names(native, nil)}, native},
		{"LOCK: none is declared", nil, bound},
		{"LOCK: only another adapter declares one", map[string]agent.PIDDiscoverFunc{"gemini-cli": names(0, nil)}, bound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := services.NewPIDManager(services.PIDManagerDeps{
				Repo: newMockRepo(), Log: &mockLogger{},
				PIDDiscovers: map[string]agent.PIDDiscoverFunc{takeoverAdapter: names(bound, nil)},
			})
			judged := 0
			pm.SetHostGate(map[string]bool{takeoverAdapter: true}, func(_ string, pid int) bool { judged = pid; return false })
			pm.SetHostGatePIDs(tc.gatePIDs)
			if got, want := pm.AllowsSession("s", takeoverAdapter, "/work/repo", "/t.jsonl"), tc.judged == 0; got != want {
				t.Errorf("AllowsSession = %v, want %v", got, want)
			}
			if judged != tc.judged {
				t.Errorf("the gate judged pid %d, want %d", judged, tc.judged)
			}
		})
	}
}
