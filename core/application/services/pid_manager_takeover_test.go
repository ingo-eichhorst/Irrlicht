package services_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// These tests pin who gets a process that a session's cwd lookup names, for an
// adapter that declares Process.MayClaimPID (#2330), and which process the host
// gate judges for one that declares a HostGatePID. The daemon-level tests are in
// core/cmd/irrlichd/antigravity_live_daemon_test.go.

const takeoverAdapter = "antigravity"

// takeover is one claimant without a process whose lookup names the PID a
// holder has.
type takeover struct {
	claimant, holder *session.SessionState
	allowed          bool // what MayClaimPID answers for the claimant
	noRule           bool // the adapter declares no MayClaimPID
	noConsent        bool
	// toldFree, when set: the claimant may have a free process, and the holder's
	// lookup returns once it was told so.
	toldFree chan struct{}

	mu    sync.Mutex
	asked []string // the holder of each question about the claimant, "" for none
}

// newTakeover returns the defect of #2330: the claimant may not have the process
// its lookup names, because it is the holder's. Each row below changes one fact of
// it, so a rule that stops reading that fact answers a row wrongly.
func newTakeover(t *testing.T) *takeover {
	t.Helper()
	row := func(id string, pid int) *session.SessionState {
		transcript := filepath.Join(t.TempDir(), id+".jsonl")
		writeTranscript(t, transcript, time.Now())
		return &session.SessionState{
			SessionID: id, Adapter: takeoverAdapter, State: session.StateWorking, PID: pid,
			CWD: "/work/repo", TranscriptPath: transcript, FirstSeen: 100, UpdatedAt: time.Now().Unix(),
		}
	}
	return &takeover{claimant: row("claimant", 0), holder: row("holder", os.Getpid())}
}

func (c *takeover) manager(t *testing.T, repo *mockRepo) *services.PIDManager {
	repo.states[c.claimant.SessionID] = c.claimant
	repo.states[c.holder.SessionID] = c.holder
	deps := services.PIDManagerDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: &mockLogger{}, ReadyTTL: 10 * time.Minute,
		PIDDiscovers: map[string]agent.PIDDiscoverFunc{
			takeoverAdapter: func(_, path string, _ func([]int) int) (int, error) {
				if c.toldFree != nil && path == c.holder.TranscriptPath {
					select {
					case <-c.toldFree:
					case <-time.After(2 * time.Second):
						return 0, errors.New("the claimant was not told within 2s that the process is free")
					}
				}
				return os.Getpid(), nil
			},
		},
		PIDClaims: map[string]agent.PIDClaimFunc{takeoverAdapter: func(pid int, path, holderPath string) bool {
			if pid != os.Getpid() {
				t.Errorf("MayClaimPID asked about pid %d, want the one the lookup named", pid)
			}
			if path != c.claimant.TranscriptPath {
				return true
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			c.asked = append(c.asked, strings.TrimSuffix(filepath.Base(holderPath), ".jsonl"))
			if c.toldFree != nil && holderPath == "" && len(c.asked) == 1 {
				close(c.toldFree)
				time.Sleep(20 * time.Millisecond) // time in which the holder must not get it
				return true
			}
			return c.allowed
		}},
	}
	if c.noRule {
		deps.PIDClaims = nil
	}
	pm := services.NewPIDManager(deps)
	pm.SetConsentGate(func(string) bool { return !c.noConsent })
	return pm
}

// assertClaimantHasPID checks whether the claimant has the process, on its row
// and as a PID pending for it.
func assertClaimantHasPID(t *testing.T, pm *services.PIDManager, repo *mockRepo, want bool) {
	t.Helper()
	if got := repo.states["claimant"].PID == os.Getpid(); got != want {
		t.Errorf("claimant has the process: %v, want %v", got, want)
	}
	// The event loop would bind a pending PID without asking again.
	if _, got := pm.ConsumePendingPID("claimant"); got != want {
		t.Errorf("a PID is pending for the claimant: %v, want %v", got, want)
	}
}

// TestTryDiscoverPID_WhoGetsThePID holds the rule and, as rows, the mutations of
// what it protects. A LOCK row pins what happened before the rule too.
func TestTryDiscoverPID_WhoGetsThePID(t *testing.T) {
	const nobody = "." // filepath.Base("")
	tests := []struct {
		name       string
		change     func(*takeover)
		taken      bool     // the claimant gets the process
		holderGone bool     // and the holder's row is deleted
		asked      []string // the holders MayClaimPID was asked about
	}{
		{"it may not have the holder's", func(*takeover) {}, false, false, []string{"holder"}},
		{"it may not have a free one", func(c *takeover) { c.holder.PID = 0 }, false, false, []string{nobody}},
		{"LOCK: it may have the holder's", func(c *takeover) { c.allowed = true }, true, true, []string{"holder"}},
		{"LOCK: it may have a free one", func(c *takeover) { c.allowed, c.holder.PID = true, 0 }, true, false, []string{nobody}},
		{"LOCK: without MayClaimPID it takes the holder's", func(c *takeover) { c.noRule = true }, true, true, nil},
		{"LOCK: without MayClaimPID it takes a free one", func(c *takeover) { c.noRule, c.holder.PID = true, 0 }, true, false, nil},
		{"LOCK: a subagent shares it", func(c *takeover) { c.claimant.ParentSessionID = "holder" }, true, false, nil},
		{"another adapter's session is no holder", func(c *takeover) { c.holder.Adapter = "gemini-cli" }, false, false, []string{nobody}},
		{"a placeholder is no holder", func(c *takeover) { c.holder.SessionID = "proc-1" }, false, false, []string{nobody}},
		{"a subagent is no holder", func(c *takeover) { c.holder.ParentSessionID = "root" }, false, false, []string{nobody}},
		{"without consent the files are not read", func(c *takeover) { c.noConsent = true }, true, true, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, repo := newTakeover(t), newMockRepo()
			tc.change(c)
			pm := c.manager(t, repo)

			if got := pm.TryDiscoverPID("claimant", c.claimant.CWD, c.claimant.TranscriptPath, takeoverAdapter); got != tc.taken {
				t.Errorf("TryDiscoverPID = %v, want %v", got, tc.taken)
			}
			assertClaimantHasPID(t, pm, repo, tc.taken)
			if got := repo.states[c.holder.SessionID] == nil; got != tc.holderGone {
				t.Errorf("holder's row deleted: %v, want %v", got, tc.holderGone)
			}
			if !slices.Equal(c.asked, tc.asked) {
				t.Errorf("MayClaimPID asked about holders %q, want %q", c.asked, tc.asked)
			}
		})
	}
}

// TestTryDiscoverPID_TwoLookupsAtOnce: the claimant may only have a free process,
// and while it is told that this one is, the holder looks it up too. The holder
// ends up with it, because the claim is judged in the same step that assigns the
// process. The daemon does this at a start, when it looks up every working session.
func TestTryDiscoverPID_TwoLookupsAtOnce(t *testing.T) {
	c, repo := newTakeover(t), newMockRepo()
	c.holder.PID, c.toldFree = 0, make(chan struct{})
	pm := c.manager(t, repo)
	var done sync.WaitGroup
	for _, s := range []*session.SessionState{c.holder, c.claimant} {
		id, path := s.SessionID, s.TranscriptPath
		done.Go(func() { pm.TryDiscoverPID(id, "/work/repo", path, takeoverAdapter) })
	}
	done.Wait()
	if holder := repo.states["holder"]; holder == nil || holder.PID != os.Getpid() {
		t.Fatalf("holder %+v; want its row, with the process", holder)
	}
}

// TestDiscoverPIDWithRetry_APreSessionsPIDIsJudgedToo: a process inherited from a
// retired pre-session was matched by folder as well.
func TestDiscoverPIDWithRetry_APreSessionsPIDIsJudgedToo(t *testing.T) {
	c, repo := newTakeover(t), newMockRepo()
	pm := c.manager(t, repo)
	pm.OfferPreSessionPID("claimant", os.Getpid())
	pm.DiscoverPIDWithRetry("claimant", c.claimant.CWD, c.claimant.TranscriptPath, takeoverAdapter)
	if repo.states["holder"] == nil || repo.states["claimant"].PID != 0 {
		t.Errorf("holder %v, claimant pid %d; want the holder's row and no process for the claimant", repo.states["holder"], repo.states["claimant"].PID)
	}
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
