package services

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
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
