package services_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// Issue #513: Kiro IDE leases every chat of a window to that window's one
// extension host ("Kiro Helper (Plugin)", observed live on 1.5.49), so
// kiroide.DiscoverPID binds every open chat to the same PID, and the same-PID
// supersession of #169 would delete all but one of them. These tests wire the
// PIDManager's ownership probe from the real kiroide declaration through the
// projection startup.go uses (agents.SharedPIDOwners) — no fake probe.
//
// The shared PID is this test process's own: it is alive for the whole test,
// and the probe reads only the lease, never the process.

// kiroIDESharedPIDFixture is two Kiro IDE sessions in one store whose leases
// both name pid. first is the older root.
type kiroIDESharedPIDFixture struct {
	home          string
	first, second string // messages.jsonl paths
	pid           int
}

func newKiroIDESharedPIDFixture(t *testing.T) *kiroIDESharedPIDFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("KIRO_HOME", home)
	f := &kiroIDESharedPIDFixture{home: home, pid: os.Getpid()}
	f.first = f.writeSession(t, "sess_kiro-first")
	f.second = f.writeSession(t, "sess_kiro-second")
	f.lease(t, "sess_kiro-first")
	f.lease(t, "sess_kiro-second")
	for _, tr := range []string{f.first, f.second} {
		if !kiroide.OwnsSharedPID("", tr, f.pid) {
			t.Fatalf("fixture: %s does not own pid %d through its lease", tr, f.pid)
		}
	}
	return f
}

func (f *kiroIDESharedPIDFixture) writeSession(t *testing.T, id string) string {
	t.Helper()
	dir := filepath.Join(f.home, "sessions", "f54c48de88ec6a0d", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "messages.jsonl")
	row := `{"id":"r1","timestamp":"2026-11-30T10:00:00.000Z","payload":{"type":"turn_start","executionId":"e1"}}` + "\n"
	if err := os.WriteFile(path, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *kiroIDESharedPIDFixture) leasePath(id string) string {
	return filepath.Join(f.home, "session-leases", id+".lease")
}

func (f *kiroIDESharedPIDFixture) lease(t *testing.T, id string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.leasePath(id)), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"v":1,"pid":` + strconv.Itoa(f.pid) + `,"parentPid":1,"instanceId":"i","hostId":"<host>",` +
		`"acquiredAt":"2026-11-30T10:00:00.000Z","token":"<redacted>","clientName":"kiro-ide"}`
	if err := os.WriteFile(f.leasePath(id), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// seed stores both roots. pidOfSecond is 0 for the assignment path, where the
// newer root is not yet bound.
func (f *kiroIDESharedPIDFixture) seed(pidOfSecond int) (*mockRepo, *session.SessionState, *session.SessionState) {
	now := time.Now().Unix()
	first := &session.SessionState{
		SessionID: "sess_kiro-first", Adapter: kiroide.AdapterName, State: session.StateReady,
		PID: f.pid, TranscriptPath: f.first, FirstSeen: now - 1, UpdatedAt: now,
	}
	second := &session.SessionState{
		SessionID: "sess_kiro-second", Adapter: kiroide.AdapterName, State: session.StateReady,
		PID: pidOfSecond, TranscriptPath: f.second, FirstSeen: now, UpdatedAt: now,
	}
	repo := newMockRepo()
	repo.states[first.SessionID] = first
	repo.states[second.SessionID] = second
	return repo, first, second
}

func kiroIDESharedPIDOwners() map[string]agent.SharedPIDOwnerFunc {
	return agents.SharedPIDOwners([]agent.Agent{kiroide.Agent()})
}

func kiroIDERootsPresent(repo *mockRepo) (first, second bool) {
	_, errFirst := repo.Load("sess_kiro-first")
	_, errSecond := repo.Load("sess_kiro-second")
	return errFirst == nil, errSecond == nil
}

// TestKiroIDE_ConcurrentRootsKeepTheExtensionHostPID: two chats leased to one
// extension host both survive every same-PID path.
func TestKiroIDE_ConcurrentRootsKeepTheExtensionHostPID(t *testing.T) {
	for _, tc := range []struct {
		name        string
		secondBound bool
		act         func(pm *services.PIDManager, f *kiroIDESharedPIDFixture, first, second *session.SessionState)
	}{
		{name: "assignment", act: func(pm *services.PIDManager, f *kiroIDESharedPIDFixture, _, second *session.SessionState) {
			pm.HandlePIDAssigned(f.pid, second.SessionID)
		}},
		{name: "periodic", secondBound: true, act: func(pm *services.PIDManager, _ *kiroIDESharedPIDFixture, _, _ *session.SessionState) {
			pm.CheckPIDLiveness()
		}},
		{name: "seed", secondBound: true, act: func(pm *services.PIDManager, _ *kiroIDESharedPIDFixture, first, second *session.SessionState) {
			pm.SeedPIDs([]*session.SessionState{first, second})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKiroIDESharedPIDFixture(t)
			pidOfSecond := 0
			if tc.secondBound {
				pidOfSecond = f.pid
			}
			repo, first, second := f.seed(pidOfSecond)

			tc.act(newPIDManagerWithSharedPIDOwners(repo, kiroIDESharedPIDOwners()), f, first, second)

			if a, b := kiroIDERootsPresent(repo); !a || !b {
				t.Fatalf("%s path removed a Kiro IDE root leased to the shared extension host "+
					"(first present=%v, second present=%v)", tc.name, a, b)
			}
		})
	}
}

// TestKiroIDE_UnleasedRootIsRetiredFromTheSharedPID: shared ownership is not
// "kept forever". Once Kiro drops the older chat's lease, assigning the host
// PID to the newer root retires the older one.
func TestKiroIDE_UnleasedRootIsRetiredFromTheSharedPID(t *testing.T) {
	f := newKiroIDESharedPIDFixture(t)
	repo, _, second := f.seed(0)
	if err := os.Remove(f.leasePath("sess_kiro-first")); err != nil {
		t.Fatal(err)
	}

	newPIDManagerWithSharedPIDOwners(repo, kiroIDESharedPIDOwners()).HandlePIDAssigned(f.pid, second.SessionID)

	first, secondPresent := kiroIDERootsPresent(repo)
	if first {
		t.Fatal("a Kiro IDE root whose lease is gone kept the shared PID")
	}
	if !secondPresent {
		t.Fatal("removed the Kiro IDE root whose lease still names the PID")
	}
}
