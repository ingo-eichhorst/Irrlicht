package services_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// killedChatDeadline bounds the wait for a killed chat's row to go. The looks
// for its process end 3.5 s after it is listed (retryDiscoverPID); the rest is
// room for a loaded runner. The ready TTL of these detectors is 10 minutes, so
// the idle reap cannot satisfy it.
const killedChatDeadline = 10 * time.Second

// TestSessionDetector_KiroIDE_ChatKilledInMidTurnIsRemoved is the defect test
// of #2192's killed chat: Kiro was killed in the middle of a turn, and the
// daemon starts after that. The turn_end row is missing for good, so the chat
// is listed as working, and its lease names a process that is gone. The row
// must go, instead of reading working until the ready TTL.
//
// The reused case is the same chat after the OS gave the process id to another
// program. Only on macOS is it known what a Kiro process looks like, so
// elsewhere the row stays (kiroide.DiscoverPID).
func TestSessionDetector_KiroIDE_ChatKilledInMidTurnIsRemoved(t *testing.T) {
	home := kiroIDEHomeForKill(t)
	want := map[string]bool{"sess_dead": true, "sess_reused": runtime.GOOS == "darwin"}
	kirov3test.WriteLease(t, home, kirov3test.Lease{SessionID: "sess_dead", ClientName: "kiro-ide", PID: kirov3test.ExitedPID(t)})
	kirov3test.WriteLease(t, home, kirov3test.Lease{SessionID: "sess_reused", ClientName: "kiro-ide", PID: kirov3test.StartOtherProgram(t)})

	tw := newMockAgentWatcher().withIdentity(agent.Identity{Name: kiroide.AdapterName})
	repo, rec := newMockRepo(), &mockRecorder{}
	reg := []agent.Agent{kiroide.Agent()}
	det := services.NewSessionDetector([]inbound.Watcher{tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: &mockLogger{}, Git: &mockGit{},
		Metrics:         metrics.New(metrics.Registry{Parsers: agents.Parsers(reg)}),
		Version:         "test",
		ReadyTTL:        10 * time.Minute,
		PIDDiscovers:    agents.PIDDiscoverers(reg),
		SharedPIDOwners: agents.SharedPIDOwners(reg),
	})
	det.SetRecorder(rec)
	runDetector(t, det)

	for id := range want {
		tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: id, TranscriptPath: writeOpenKiroTurn(t, home, id)}
	}
	start := time.Now()
	for id, goes := range want {
		if !pollUntil(rotationDeadline, func() bool { return len(transitionsFor(rec, id)) > 0 }) {
			t.Fatalf("%s was never listed", id)
		}
		if got := transitionsFor(rec, id)[0].NewState; got != session.StateWorking {
			t.Fatalf("control: %s was listed as %q, want working (its turn never ended)", id, got)
		}
		if !goes {
			continue
		}
		if !pollUntil(killedChatDeadline-time.Since(start), func() bool { s, _ := repo.Load(id); return s == nil }) {
			s, _ := repo.Load(id)
			t.Errorf("%s: Kiro is gone, and after %v the chat is still listed (%s)",
				id, time.Since(start).Round(time.Second), describeApprovalExit(s))
			continue
		}
		if reasons := removalReasons(rec, id); !slices.ContainsFunc(reasons, func(r string) bool {
			return strings.Contains(r, "owner process is gone")
		}) {
			t.Errorf("%s: removal recorded as %q, want the owner process named as the reason", id, reasons)
		}
	}
}

// kiroIDEHomeForKill is an empty Kiro home that KIRO_HOME points at.
func kiroIDEHomeForKill(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // the metrics ledgers land under $HOME
	home := t.TempDir()
	t.Setenv("KIRO_HOME", home)
	return home
}

// writeOpenKiroTurn writes session id under home with a turn that has begun and
// not ended, the first rows of a REAL Kiro IDE chat (kirov3test.ApprovalDeny)
// through its turn_start, and returns the transcript's path.
func writeOpenKiroTurn(t *testing.T, home, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(kirov3test.CopyApproval(t, kirov3test.ApprovalDeny), kirov3.TranscriptFilename))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.SplitAfter(string(data), "\n")
	last := slices.IndexFunc(rows, func(row string) bool { return strings.Contains(row, `"type":"turn_start"`) })
	if last < 0 {
		t.Fatal("fixture has no turn_start row")
	}
	path := filepath.Join(home, "sessions", "f54c48de88ec6a0d", id, kirov3.TranscriptFilename)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(rows[:last+1], "")), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// removalReasons lists the reasons recorded for the removals of session id.
func removalReasons(rec *mockRecorder, id string) []string {
	var out []string
	for _, ev := range rec.snapshot() {
		if ev.Kind == lifecycle.KindTranscriptRemoved && ev.SessionID == id {
			out = append(out, ev.Reason)
		}
	}
	return out
}

// TestDiscoverPIDWithRetry_KiroIDE_KeepsALiveChat runs the looks for a process
// to their end, for chats that must not go, beside a killed one that must
// (#2192). They share a folder, so a live Kiro there neither saves the killed
// chat nor falls with it. The reopened chat is the one the retries leave room
// for: its lease names the dead process at the first look and the new one later.
func TestDiscoverPIDWithRetry_KiroIDE_KeepsALiveChat(t *testing.T) {
	home := kiroIDEHomeForKill(t)
	dead, live := kirov3test.ExitedPID(t), kirov3test.StartFakeHelper(t)
	lease := func(id string, pid int) {
		kirov3test.WriteLease(t, home, kirov3test.Lease{SessionID: id, ClientName: "kiro-ide", PID: pid})
	}
	repo := newMockRepo()
	want := map[string]int{"sess_live": live, "sess_reopened": live, "sess_no-lease": 0, "sess_child": 0}
	for _, id := range append(slices.Collect(maps.Keys(want)), "sess_killed") {
		repo.states[id] = &session.SessionState{
			SessionID: id, Adapter: kiroide.AdapterName, State: session.StateWorking,
			TranscriptPath: writeOpenKiroTurn(t, home, id), CWD: home, FirstSeen: time.Now().Unix(),
		}
	}
	repo.states["sess_child"].ParentSessionID = "sess_live"
	lease("sess_live", live)
	lease("sess_reopened", dead)
	lease("sess_child", dead)
	lease("sess_killed", dead)

	reg := []agent.Agent{kiroide.Agent()}
	reopenedLooks := 0
	pm := services.NewPIDManager(services.PIDManagerDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: &mockLogger{}, ReadyTTL: 10 * time.Minute,
		SharedPIDOwners: agents.SharedPIDOwners(reg),
		PIDDiscovers: map[string]agent.PIDDiscoverFunc{kiroide.AdapterName: func(cwd, path string, pick func([]int) int) (int, error) {
			pid, err := kiroide.DiscoverPID(cwd, path, pick)
			if strings.Contains(path, "sess_reopened") {
				if reopenedLooks++; reopenedLooks == 3 { // only the last look sees the new process
					lease("sess_reopened", live)
				}
			}
			return pid, err
		}},
	})
	paths := map[string]string{} // read before a look writes to the repo
	for id, s := range repo.states {
		paths[id] = s.TranscriptPath
	}
	var wg sync.WaitGroup
	for id, path := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pm.DiscoverPIDWithRetry(id, home, path, kiroide.AdapterName)
		}()
	}
	wg.Wait()

	if s, _ := repo.Load("sess_killed"); s != nil {
		t.Error("control: the killed chat is still listed, so the chats that stayed prove nothing")
	}
	for id, pid := range want {
		s, _ := repo.Load(id)
		if s == nil {
			t.Errorf("%s was removed, and its Kiro may be alive", id)
			continue
		}
		if s.PID != pid {
			t.Errorf("%s is bound to pid %d, want %d", id, s.PID, pid)
		}
	}
}

// TestDiscoverPIDWithRetry_OnlyOwnerGoneEndsASession is a lock for every other
// agent: a lookup that finds nobody or fails removes nothing. Several have
// sessions that work for minutes without a process the daemon knows. The last
// answer does not remove a session either that another path has bound meanwhile.
func TestDiscoverPIDWithRetry_OnlyOwnerGoneEndsASession(t *testing.T) {
	answers := map[string]error{"nobody": nil, "failed": errors.New("lsof timed out"), "gone": agent.ErrOwnerGone}
	repo, discovers := newMockRepo(), map[string]agent.PIDDiscoverFunc{}
	for name, err := range answers {
		repo.states[name] = &session.SessionState{SessionID: name, Adapter: name, State: session.StateWorking}
		discovers[name] = func(string, string, func([]int) int) (int, error) { return 0, err }
	}
	answers["bound"], repo.states["bound"] = nil, &session.SessionState{SessionID: "bound", Adapter: "bound", State: session.StateWorking}
	looks := 0
	discovers["bound"] = func(string, string, func([]int) int) (int, error) {
		if looks++; looks < 4 { // the last look; one before it would end the retries
			return 0, nil
		}
		s, _ := repo.Load("bound")
		s.PID = os.Getpid()
		return 0, errors.Join(agent.ErrOwnerGone, repo.Save(s))
	}
	pm := services.NewPIDManager(services.PIDManagerDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: &mockLogger{}, PIDDiscovers: discovers,
	})
	var wg sync.WaitGroup
	for name := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pm.DiscoverPIDWithRetry(name, "", "", name)
		}()
	}
	wg.Wait()
	if looks != 4 {
		t.Fatalf("control: %d looks, want 4, the last of which binds the session", looks)
	}
	for name := range answers {
		if s, _ := repo.Load(name); (s == nil) != (name == "gone") {
			t.Errorf("lookup answering %q: session present = %v", name, s != nil)
		}
	}
}
