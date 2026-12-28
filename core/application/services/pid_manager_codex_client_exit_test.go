package services_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// Issue #2233: a codex root is bound to the shared app-server (#2077), so
// quitting codex ended the TUI's process and nothing else. In the calibration
// run of `session-end` on codex 0.179.0 (2026-12-23) TUI 88665 exited at
// 12:20:12 and its root, bound to app-server 88806, stayed `ready` until that
// server was killed at 12:20:30.

const codexClientRoot = "codex-client-root"

// codexClientFixture is a PIDManager with codex's session host declared, a live
// app-server, and a scripted list of the TUIs in the root's cwd. The list is
// codex.ClientPIDs' job, tested in the codex package.
type codexClientFixture struct {
	t       *testing.T
	repo    *mockRepo
	pw      *mockProcessWatcher
	rec     *mockRecorder
	cwd     string
	host    int
	argv    map[int][]string
	tuis    []int
	scanErr error
	scans   int
	denied  bool // observe consent withheld
	pm      *services.PIDManager
}

func newCodexClientFixture(t *testing.T) *codexClientFixture {
	t.Helper()
	f := &codexClientFixture{
		t: t, repo: newMockRepo(), pw: newMockProcessWatcher(), rec: &mockRecorder{},
		cwd: t.TempDir(), host: liveProcessForTest(t), argv: map[int][]string{},
	}
	f.argv[f.host] = codexManagedDaemonArgv
	f.pm = services.NewPIDManager(services.PIDManagerDeps{
		PW: f.pw, Repo: f.repo, Log: &mockLogger{}, ReadyTTL: 10 * time.Minute,
		OnSessionDeleted: func(string) {},
	})
	f.pm.SetRecorder(f.rec, nil)
	f.pm.SetSessionHosts(agents.SessionHosts([]agent.Agent{codex.Agent()}),
		func(pid int) []string { return f.argv[pid] })
	f.pm.SetClientPIDs(f.hooks())
	f.pm.SetConsentGate(func(string) bool { return !f.denied })
	return f
}

func (f *codexClientFixture) hooks() map[string]agent.ClientPIDsFunc {
	return map[string]agent.ClientPIDsFunc{
		codex.AdapterName: func(cwd string, hostPID int) ([]int, error) {
			f.scans++
			if cwd != f.cwd || hostPID != f.host {
				f.t.Errorf("clients asked for cwd %q and host %d, want %q and %d", cwd, hostPID, f.cwd, f.host)
			}
			return slices.Clone(f.tuis), f.scanErr
		},
	}
}

// tui starts a live TUI in the cwd.
func (f *codexClientFixture) tui() int {
	pid := liveProcessForTest(f.t)
	f.tuis = append(f.tuis, pid)
	return pid
}

// openTUIs starts n live TUIs in the cwd.
func (f *codexClientFixture) openTUIs(n int) []int {
	var pids []int
	for range n {
		pids = append(pids, f.tui())
	}
	return pids
}

// root adds a ready root bound to the app-server, first seen age ago, that
// retired the pre-session of offered (0 for none).
func (f *codexClientFixture) root(id string, age time.Duration, offered int) {
	transcript := filepath.Join(f.t.TempDir(), "rollout-"+id+".jsonl")
	writeTranscript(f.t, transcript, time.Now())
	now := time.Now()
	f.repo.states[id] = &session.SessionState{
		SessionID: id, Adapter: codex.AdapterName, State: session.StateReady,
		PID: f.host, CWD: f.cwd, TranscriptPath: transcript,
		FirstSeen: now.Add(-age).Unix(), UpdatedAt: now.Unix(),
	}
	if offered > 0 {
		f.pm.OfferPreSessionPID(id, offered)
	}
	f.pm.DiscoverPIDWithRetry(id, f.cwd, transcript, codex.AdapterName)
}

// quit takes pid out of the cwd's TUIs and reports its exit the way the
// process watcher does: under the id of the pre-session it was watched for.
func (f *codexClientFixture) quit(pid int) {
	f.tuis = slices.DeleteFunc(f.tuis, func(p int) bool { return p == pid })
	f.pm.HandleWatcherExit(pid, fmt.Sprintf("proc-%d", pid), "pid exited")
}

func (f *codexClientFixture) present(id string) bool {
	s, _ := f.repo.Load(id)
	return s != nil
}

func (f *codexClientFixture) requirePresent(id string, want bool, when string) {
	f.t.Helper()
	if got := f.present(id); got != want {
		f.t.Fatalf("%s: session %s present = %t, want %t", when, id, got, want)
	}
}

// exitsOf lists the pids recorded as process_exited for id.
func exitsOf(rec *mockRecorder, id string) []int {
	var pids []int
	for _, ev := range rec.snapshot() {
		if ev.Kind == lifecycle.KindProcessExited && ev.SessionID == id {
			pids = append(pids, ev.PID)
		}
	}
	return pids
}

// Red-first (#2233): the recorded order through the detector — the TUI's
// pre-session, its root bound to the app-server, the TUI's exit. The exit ends
// the root and is recorded on it.
func TestSessionDetector_HostedCodexRootEndsWhenItsTUIExits(t *testing.T) {
	f := newCodexClientFixture(t)
	tui := f.tui()
	transcript := filepath.Join(t.TempDir(), "rollout-"+codexClientRoot+".jsonl")
	writeTranscript(t, transcript, time.Now())
	tw := newMockAgentWatcher().withIdentity(agent.Identity{Name: codex.AdapterName})
	det := services.NewSessionDetector([]inbound.Watcher{tw}, services.SessionDetectorDeps{
		PW: f.pw, Repo: f.repo, Log: &mockLogger{}, Git: &mockGit{}, Metrics: &mockMetrics{}, Version: "test",
		PIDDiscovers: map[string]agent.PIDDiscoverFunc{
			codex.AdapterName: func(string, string, func([]int) int) (int, error) { return f.host, nil },
		},
	})
	det.SetRecorder(f.rec)
	det.SetSessionHosts(agents.SessionHosts([]agent.Agent{codex.Agent()}), func(pid int) []string { return f.argv[pid] })
	det.SetClientPIDs(f.hooks())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	pre := fmt.Sprintf("proc-%d", tui)
	tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: pre, ProjectDir: "p", CWD: f.cwd}
	if !pollUntil(2*time.Second, func() bool { return f.present(pre) }) {
		t.Fatal("the TUI's pre-session never appeared")
	}
	tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: codexClientRoot, ProjectDir: "p", CWD: f.cwd, TranscriptPath: transcript}
	if !pollUntil(2*time.Second, func() bool {
		s, _ := f.repo.Load(codexClientRoot)
		return s != nil && s.PID == f.host && !f.present(pre)
	}) {
		t.Fatal("the root was never bound to the app-server")
	}

	// The root's client is recorded on the discovery goroutine after the bind,
	// and nothing outside shows it, so the exit is reported until it lands.
	if !pollUntil(2*time.Second, func() bool {
		det.HandleProcessExit(tui, pre, "pid exited")
		return !f.present(codexClientRoot)
	}) {
		t.Fatalf("root %s survived the exit of its TUI (pid %d)", codexClientRoot, tui)
	}
	if got := exitsOf(f.rec, codexClientRoot); !slices.Equal(got, []int{tui}) {
		t.Errorf("process_exited on the root = %v, want the TUI's [%d]", got, tui)
	}
}

// Red-first (#2233): what the exit of a root's TUI does, by the root's state.
// A working root is kept, because its turn may still be running.
func TestHandleWatcherExit_HostedCodexRootByState(t *testing.T) {
	for _, state := range session.CanonicalStates() {
		t.Run(state, func(t *testing.T) {
			f := newCodexClientFixture(t)
			tui := f.tui()
			f.root(codexClientRoot, time.Hour, tui)
			f.repo.states[codexClientRoot].State = state

			f.quit(tui)

			f.requirePresent(codexClientRoot, state == session.StateWorking, "after the TUI's exit")
		})
	}
}

// Red-first (#2233): a root whose turn outlived its TUI ends on the first sweep
// after the turn, and so does one whose TUI's exit no watcher reported.
func TestCheckPIDLiveness_EndsAHostedCodexRootWhoseTUIIsGone(t *testing.T) {
	f := newCodexClientFixture(t)
	tui, stop := stoppableProcessForTest(t)
	f.tuis = []int{tui}
	f.root(codexClientRoot, time.Hour, tui)
	f.repo.states[codexClientRoot].State = session.StateWorking

	f.pm.CheckPIDLiveness()
	f.requirePresent(codexClientRoot, true, "sweep with the TUI alive")
	stop()
	f.tuis = nil
	f.pm.CheckPIDLiveness()
	f.requirePresent(codexClientRoot, true, "sweep during the turn")
	f.repo.states[codexClientRoot].State = session.StateReady
	if !f.pm.CheckPIDLiveness() {
		t.Error("the sweep that ended the root reported nothing found")
	}
	f.requirePresent(codexClientRoot, false, "sweep after the turn")
	if got := exitsOf(f.rec, codexClientRoot); !slices.Equal(got, []int{tui}) {
		t.Errorf("process_exited on the root = %v, want the TUI's [%d]", got, tui)
	}
}

// Lock (#2233): a root another live TUI may be showing is kept when its
// recorded TUI exits, also by the sweeps after it.
func TestHandleWatcherExit_KeepsAHostedCodexRootAnotherTUIMayShow(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration // of the root whose TUI quits
		// setup runs with that root recorded for its own TUI.
		setup func(f *codexClientFixture)
		want  bool
	}{
		{"alone in the directory", time.Hour, func(*codexClientFixture) {}, false},
		// It resumed the root, or it is the one that started it.
		{"a TUI with no session of its own", time.Hour, func(f *codexClientFixture) { f.tui() }, true},
		{"a TUI with its own session", time.Hour, func(f *codexClientFixture) { f.root("other", time.Hour, f.tui()) }, false},
		// That TUI may just have left "other" for this root with /new.
		{"a TUI with its own session, root just started", time.Minute, func(f *codexClientFixture) { f.root("other", time.Hour, f.tui()) }, true},
		{"a TUI whose session has ended", time.Hour, func(f *codexClientFixture) {
			f.root("other", time.Hour, f.tui())
			delete(f.repo.states, "other")
		}, true},
		{"observe consent withdrawn", time.Hour, func(f *codexClientFixture) { f.denied = true }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexClientFixture(t)
			tui := f.tui()
			f.root(codexClientRoot, tc.age, tui)
			tc.setup(f)

			f.quit(tui)
			f.requirePresent(codexClientRoot, tc.want, "after the TUI's exit")
			sweep(f.pm, 3)
			f.requirePresent(codexClientRoot, tc.want, "three sweeps later")
		})
	}
}

// Lock (#2233): not being able to list the TUIs is no answer. The root stays
// until a sweep can.
func TestHandleWatcherExit_FailedTUIScanKeepsAHostedCodexRootUntilASweepCanLook(t *testing.T) {
	f := newCodexClientFixture(t)
	tui, stop := stoppableProcessForTest(t)
	f.tuis = []int{tui}
	f.root(codexClientRoot, time.Hour, tui)
	f.scanErr = errors.New("lsof timed out")
	stop()

	f.quit(tui)
	f.requirePresent(codexClientRoot, true, "after the TUI's exit")
	f.pm.CheckPIDLiveness()
	f.requirePresent(codexClientRoot, true, "sweep that cannot look")
	f.scanErr = nil
	f.pm.CheckPIDLiveness()
	f.requirePresent(codexClientRoot, false, "sweep that can")
}

// Lock (#2233): which TUI a root is recorded for. Every row quits the first TUI
// and asks whether that ended the root.
func TestDiscoverPIDWithRetry_RecordsAHostedCodexRootsTUI(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tuis  int
		offer bool // the root retired the first TUI's pre-session
		setup func(f *codexClientFixture)
		scans bool // whether looking for TUIs is allowed
		ended bool
	}{
		{name: "retired its pre-session", tuis: 1, offer: true, scans: true, ended: true},
		{name: "new session in the only TUI", tuis: 1, scans: true, ended: true},
		{name: "new session with two TUIs", tuis: 2, scans: true},
		// What codex.ClientPIDs answers for the VS Code extension's app-server.
		{name: "the host has no TUIs", tuis: 1, offer: true, scans: true, setup: func(f *codexClientFixture) { f.tuis = nil }},
		{name: "the scan fails", tuis: 1, offer: true, scans: true, setup: func(f *codexClientFixture) { f.scanErr = errors.New("lsof timed out") }},
		{name: "observe consent withheld", tuis: 1, offer: true, setup: func(f *codexClientFixture) { f.denied = true }},
		{name: "bound to a process that hosts nothing", tuis: 1, offer: true, setup: func(f *codexClientFixture) { f.argv[f.host] = codexTUIArgv }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexClientFixture(t)
			tuis := f.openTUIs(tc.tuis)
			if tc.setup != nil {
				tc.setup(f)
			}
			offered := 0
			if tc.offer {
				offered = tuis[0]
			}
			f.root(codexClientRoot, time.Hour, offered)
			if !tc.scans && f.scans > 0 {
				t.Errorf("looked for TUIs %d times", f.scans)
			}
			watchedAs := f.pw.watched[tuis[0]]
			if want := fmt.Sprintf("proc-%d", tuis[0]); tc.ended && watchedAs != want {
				t.Errorf("the TUI is watched as %q, want its pre-session's %q", watchedAs, want)
			}
			// Whatever was withheld is given back, so that the exit is judged
			// by the record alone.
			f.scanErr, f.denied, f.argv[f.host], f.tuis = nil, false, codexManagedDaemonArgv, nil

			f.quit(tuis[0])

			f.requirePresent(codexClientRoot, !tc.ended, "after the TUI's exit")
		})
	}
}

// Lock (#2233): a record is not replaced by a guess. A root's TUI is still
// open, and a later look with no pre-session finds another one alone in the
// directory.
func TestDiscoverPIDWithRetry_KeepsAHostedCodexRootsLiveTUI(t *testing.T) {
	f := newCodexClientFixture(t)
	first, second := f.tui(), f.tui()
	f.root(codexClientRoot, time.Hour, first)
	f.tuis = []int{second}
	f.pm.DiscoverPIDWithRetry(codexClientRoot, f.cwd, "", codex.AdapterName)
	f.tuis = nil

	f.quit(second)
	f.requirePresent(codexClientRoot, true, "after the other TUI's exit")
	f.quit(first)
	f.requirePresent(codexClientRoot, false, "after its own TUI's exit")
}

// Lock (#2233): a root that ends takes its record along, so the same session
// opened again is not ended by the TUI it had before.
func TestCheckPIDLiveness_ReopenedCodexRootIsNotEndedByItsOldTUI(t *testing.T) {
	f := newCodexClientFixture(t)
	old, stop := stoppableProcessForTest(t)
	f.tuis = []int{old}
	f.root(codexClientRoot, time.Hour, old)
	f.pm.HandleProcessExit(f.host, codexClientRoot, "pid exited")
	f.requirePresent(codexClientRoot, false, "after its host's exit")
	stop()
	f.tuis = nil

	f.root(codexClientRoot, time.Hour, 0)
	f.pm.CheckPIDLiveness()

	f.requirePresent(codexClientRoot, true, "sweep after it was opened again")
}

// Lock (#2233): a subagent is not a client's root, and an adapter that declares
// no ClientPIDs records none.
func TestHandleWatcherExit_EndsOnlyRootsOfAdaptersWithClients(t *testing.T) {
	t.Run("subagent", func(t *testing.T) {
		f := newCodexClientFixture(t)
		tui := f.tui()
		f.repo.states[codexClientRoot] = &session.SessionState{
			SessionID: codexClientRoot, Adapter: codex.AdapterName, State: session.StateReady,
			PID: f.host, CWD: f.cwd, ParentSessionID: "parent", FirstSeen: time.Now().Add(-time.Hour).Unix(),
		}
		f.pm.OfferPreSessionPID(codexClientRoot, tui)
		f.pm.DiscoverPIDWithRetry(codexClientRoot, f.cwd, "", codex.AdapterName)

		f.quit(tui)

		f.requirePresent(codexClientRoot, true, "after the TUI's exit")
	})
	t.Run("no ClientPIDs", func(t *testing.T) {
		f := newCodexClientFixture(t)
		f.pm.SetClientPIDs(nil)
		tui := f.tui()
		f.root(codexClientRoot, time.Hour, tui)

		f.quit(tui)

		f.requirePresent(codexClientRoot, true, "after the TUI's exit")
	})
}
