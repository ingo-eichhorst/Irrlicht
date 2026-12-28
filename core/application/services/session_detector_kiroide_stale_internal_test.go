package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/adapters/outbound/git"
	"irrlicht/core/domain/agent"
)

// Lock (#513) for the per-session-probe obligation agent.Process.SharedPIDOwner
// states, as kiro-ide meets it: its PIDForSession reads the session's lease, so
// stale-transcript admission (#2081) admits a stale Kiro IDE transcript only
// while a live Kiro process leases that session, and never on a bare
// directory match. The leasing process is a fakeproc stand-in run under a Kiro
// IDE extension-host path, the argv kiroide checks before trusting a lease.
func TestAdmitStaleTranscript_KiroIDELeaseIsAPerSessionProbe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KIRO_HOME", home)
	transcript := filepath.Join(home, "sessions", "f54c48de88ec6a0d", "sess_stale", "messages.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"id":"r","timestamp":"2026-11-30T10:00:00.000Z","payload":{"type":"turn_end"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * orphanTranscriptAge)
	if err := os.Chtimes(transcript, old, old); err != nil {
		t.Fatal(err)
	}
	if !isStaleTranscript(transcript) {
		t.Fatalf("control: a transcript aged %v is not stale, so the check below proves nothing", 2*orphanTranscriptAge)
	}

	d := NewSessionDetector(nil, SessionDetectorDeps{
		Repo: &diagFakeRepo{}, Log: bornLog{}, Git: bornGit{},
		PIDDiscovers:    map[string]agent.PIDDiscoverFunc{kiroide.AdapterName: kiroide.DiscoverPID},
		SharedPIDOwners: agents.SharedPIDOwners([]agent.Agent{kiroide.Agent()}),
	})
	admit := func() bool {
		ev := agent.Event{Type: agent.EventNewSession, SessionID: "sess_stale", TranscriptPath: transcript, CWD: t.TempDir()}
		return d.admitStaleTranscript(agent.Identity{Name: kiroide.AdapterName}, &ev)
	}

	if admit() {
		t.Fatal("admitted a stale Kiro IDE transcript that no process leases")
	}

	pid := kirov3test.StartFakeHelper(t)
	kirov3test.WriteLease(t, home, kirov3test.Lease{SessionID: "sess_stale", ClientName: "kiro-ide", PID: pid})
	if !admit() {
		t.Fatalf("declined a stale Kiro IDE transcript whose session a live Kiro process (pid %d) leases", pid)
	}
}

// TestAdmitStaleTranscript_KiroIDEKilledChatIsNotRescuedByItsFolder: a chat
// killed longer ago than orphanTranscriptAge is not listed because Kiro was
// opened again in its folder (#2192). The cwd rescue (isLiveStaleSession) never
// applies to kiro-ide, for two reasons, and each is checked with the other out
// of the way: Kiro's rows carry no working directory, and the process lookup
// asks for a name no Kiro process has. It is a lock: it was so before #2192.
func TestAdmitStaleTranscript_KiroIDEKilledChatIsNotRescuedByItsFolder(t *testing.T) {
	home, folder := t.TempDir(), t.TempDir()
	t.Setenv("KIRO_HOME", home)
	transcript := filepath.Join(home, "sessions", "f54c48de88ec6a0d", "sess_killed", "messages.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	row, err := os.ReadFile(filepath.Join(kirov3test.CopyApproval(t, kirov3test.ApprovalDeny), "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * orphanTranscriptAge)
	if err := os.WriteFile(transcript, row, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(transcript, old, old); err != nil {
		t.Fatal(err)
	}
	kirov3test.WriteLease(t, home, kirov3test.Lease{SessionID: "sess_killed", ClientName: "kiro-ide", PID: kirov3test.ExitedPID(t), Beat: old})

	if cwd := git.New().GetCWDFromTranscript(transcript); cwd != "" {
		t.Fatalf("the transcript names the working directory %q; the rescue could reach a killed chat", cwd)
	}
	names := agents.ProcessNames([]agent.Agent{kiroide.Agent()})
	if name := names[kiroide.AdapterName]; name == "" || name == "Kiro" || strings.HasPrefix(name, "Kiro Helper") {
		t.Fatalf("the process lookup asks for %q, a name a Kiro process can have", name)
	}
	logged := &recordingLog{}
	d := NewSessionDetector(nil, SessionDetectorDeps{
		Repo: &diagFakeRepo{}, Log: logged, Git: git.New(),
		PIDDiscovers:    map[string]agent.PIDDiscoverFunc{kiroide.AdapterName: kiroide.DiscoverPID},
		SharedPIDOwners: agents.SharedPIDOwners([]agent.Agent{kiroide.Agent()}),
		ProcessNames:    names,
		// The lookup finds a process in the folder all the same.
		LiveCWDs: func(string) (map[string]struct{}, error) { return map[string]struct{}{folder: {}}, nil },
	})
	ev := agent.Event{Type: agent.EventNewSession, SessionID: "sess_killed", TranscriptPath: transcript}
	if d.admitStaleTranscript(agent.Identity{Name: kiroide.AdapterName}, &ev) {
		t.Error("listed a killed chat because a process works in its folder")
	}
	for _, line := range logged.lines {
		if strings.Contains(line, "could not ask") {
			t.Errorf("logged %q; the lookup did run, and found the owner gone", line)
		}
	}
}

// recordingLog keeps the info lines.
type recordingLog struct {
	bornLog
	lines []string
}

func (l *recordingLog) LogInfo(_, _, msg string) { l.lines = append(l.lines, msg) }
