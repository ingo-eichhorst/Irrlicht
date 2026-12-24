package probe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"irrlicht/tools/onboarding-factory/internal/probe/probetest"
)

// These tests drive Run itself through the stub tmux and fake agents that
// cmd/of's tests use (cmd/of/testdata/probe). The stub models what real tmux
// did when measured: a pane whose process exits takes the session with it
// unless remain-on-exit is on, the pane's process leads its own process
// group, new-session -P prints its pid, a signal death leaves the exit
// status empty and names the signal, and an exit with status 130 is an exit,
// not a signal death. TestRunAgainstARealTmux and
// TestRunAgainstARealTmuxTearsDownWhatTheAgentLeft check the same against
// the real tmux.

// stubScripts is where the stub tmux and the fake agents live.
var stubScripts = filepath.Join("..", "..", "cmd", "of", "testdata", "probe")

func runStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	probetest.LinkScripts(t, stubScripts, dir)
	if err := os.Mkdir(filepath.Join(dir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// stubConfig's start window is generous for the reason cmd/of's
// TestProbeFakeAgent gives: under a loaded `go test ./...` the stub's chain of
// forks took 1.7s to reach the fake agent's first line, and an agent that has
// not run yet when the start window closes is sent keys it should never see.
// runStub keeps the scripts' first exec, which took up to 9s, out of it.
func stubConfig(stub, agent string) Config {
	return Config{
		Agent: "fake", Argv: []string{filepath.Join(stub, agent)}, Tmux: filepath.Join(stub, "tmux.sh"),
		Prompt: "PROBE-PROMPT", InterruptPrompt: "INTERRUPT-PROMPT",
		SubmitKey: "Enter", ApproveKey: "y", InterruptKey: "C-c", ExitText: "/exit",
		StartWindow: 4 * time.Second, Window: 300 * time.Millisecond, InterruptDelay: 10 * time.Millisecond,
		StartTimeout: 3 * time.Second, Poll: 100 * time.Millisecond,
	}
}

func writeState(t *testing.T, stub, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(stub, "state", name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func daemonPID(t *testing.T, stub string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stub, "state", "daemon.pid"))
	if err != nil {
		t.Fatalf("the fake agent never started its daemon: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		t.Fatalf("daemon.pid holds %q", b)
	}
	return pid
}

// waitGone polls until pid no longer exists, up to two seconds.
func waitGone(pid int) bool {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
	}
	return false
}

func actionNamed(t *testing.T, rep *Report, name string) Action {
	t.Helper()
	for _, a := range rep.Actions {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("report has no %q action; actions: %+v", name, rep.Actions)
	return Action{}
}

// TestRunKeepsThePaneOfAnAgentThatExitsAtStart: a CLI with no login or API key
// prints why and exits. That text is the finding, so it must reach the report,
// along with the exit status, and the keys of the later actions must not be
// typed into a pane that is gone.
func TestRunKeepsThePaneOfAnAgentThatExitsAtStart(t *testing.T) {
	stub := runStub(t)
	rep, err := Run(context.Background(), stubConfig(stub, "fake-exits.sh"))
	if err != nil {
		t.Fatalf("Run: %v; an agent that exits on its own is an observation, not a probe failure", err)
	}
	start := actionNamed(t, rep, "start")
	if !strings.Contains(start.PaneTail, "fatal: no API key configured") {
		t.Fatalf("start pane_tail = %q; the agent's last words are lost", start.PaneTail)
	}
	if rep.AgentExitedDuring != "start" || rep.AgentExitedMS == nil {
		t.Fatalf("agent exited during %q at %v; want during start", rep.AgentExitedDuring, rep.AgentExitedMS)
	}
	if rep.AgentExitStatus == nil || *rep.AgentExitStatus != 3 {
		t.Fatalf("agent_exit_status = %v; the fake agent exits 3", rep.AgentExitStatus)
	}
	if len(rep.Actions) != 5 {
		t.Fatalf("actions = %d; want all five listed", len(rep.Actions))
	}
	for _, a := range rep.Actions[1:] {
		if a.Skipped == "" || a.Polls != 0 {
			t.Errorf("action %s: skipped=%q polls=%d; an action after the agent exited must say it was not sent", a.Name, a.Skipped, a.Polls)
		}
	}
	if keys, _ := os.ReadFile(filepath.Join(stub, "state", "keys")); len(keys) != 0 {
		t.Fatalf("keys were typed into a dead pane: %q", keys)
	}
}

// TestRunTellsAnExit130FromAnInterruptDeath: many CLIs exit 130 on Ctrl-C.
// tmux 3.8a reports that as #{pane_dead_status} 130 with #{pane_dead_signal}
// empty (the review of 54a9d72a4 measured `/bin/sh -c 'exit 130'` reading
// `1:[]:[130]:[]`), and names the signal instead for a process SIGINT killed,
// although a shell's wait returns 130 for both. The report keeps them apart,
// and so must the stub that stands in for tmux here.
func TestRunTellsAnExit130FromAnInterruptDeath(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
		status              int // -1: none
		signal              string
	}{
		{"exits 130", "exit-status", "130\n", 130, ""},
		{"killed by SIGINT", "exit-signal", "INT\n", -1, "int"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := runStub(t)
			writeState(t, stub, tc.file, tc.content)
			rep, err := Run(context.Background(), stubConfig(stub, "fake-exits.sh"))
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if rep.AgentExitedDuring != "start" {
				t.Fatalf("agent exited during %q; want start", rep.AgentExitedDuring)
			}
			status := -1
			if rep.AgentExitStatus != nil {
				status = *rep.AgentExitStatus
			}
			if status != tc.status || rep.AgentExitSignal != tc.signal {
				t.Errorf("agent_exit_status=%d agent_exit_signal=%q; want status %d and signal %q (-1: none)", status, rep.AgentExitSignal, tc.status, tc.signal)
			}
		})
	}
}

// TestRunTearsDownAfterAnInterrupt: Ctrl-C is how an operator stops a probe of
// a hung agent, so an interrupted probe must still find and kill what the
// agent left running, and must not claim an agent that had exited was alive.
func TestRunTearsDownAfterAnInterrupt(t *testing.T) {
	stub := runStub(t)
	writeState(t, stub, "spawn-daemon", "")
	writeState(t, stub, "exit-after", "1.2")
	cfg := stubConfig(stub, "fake-exits.sh")
	cfg.StartWindow = 30 * time.Second
	// Interrupt once the agent has exited: the stub writes pane.status when
	// the agent's process ends, and the test polls for it rather than sleeping.
	// Whether a poll saw the exit before the interrupt does not matter to the
	// assertions: teardown reads it from tmux's dead pane either way.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(stub, "state", "pane.status")); err == nil {
				break
			}
		}
		cancel()
	}()
	rep, err := Run(ctx, cfg)
	if err == nil || !strings.Contains(rep.Error, "interrupted") {
		t.Fatalf("Run err=%v report error=%q; want an interrupted probe", err, rep.Error)
	}
	if rep.AgentExitedMS == nil || rep.AgentExitedDuring != "start" {
		t.Errorf("agent_exited_ms=%v during=%q; the agent exited 1.2s into start, before the interrupt", rep.AgentExitedMS, rep.AgentExitedDuring)
	}
	if md := Markdown(rep); strings.Contains(md, "still alive when the probe ended it") {
		t.Errorf("probe.md says the agent was still alive, but it had exited:\n%s", md)
	}
	daemon := daemonPID(t, stub)
	if !slices.ContainsFunc(rep.Leftover, func(l Leftover) bool { return l.PID == daemon && l.Killed }) {
		t.Errorf("leftover_processes = %+v; want the daemon (pid %d) listed as killed", rep.Leftover, daemon)
	}
	if !waitGone(daemon) {
		t.Errorf("the daemon (pid %d) is still running after an interrupted probe", daemon)
	}
}

// killOnCleanup SIGKILLs the pid in state/<name>, if the fake agent wrote
// one, when the test ends: a test that fails before teardown kills it must not
// leave its daemon running.
func killOnCleanup(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		if b, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

// TestRunListsADaemonLeftByAnAgentThatExitsAtOnce: an agent that starts a
// background helper and exits before the probe's first look at it (a CLI
// that gives up at start) must not leave the probe reporting no leftovers
// while the helper runs. The stub's pane, like a real one, leads its own
// process group, and the helper stays in it; exit-first makes the pane dead
// before the probe asks tmux for its pid, so the pid new-session printed is
// the only one there is.
func TestRunListsADaemonLeftByAnAgentThatExitsAtOnce(t *testing.T) {
	stub := runStub(t)
	writeState(t, stub, "spawn-daemon", "")
	writeState(t, stub, "exit-first", "")
	killOnCleanup(t, filepath.Join(stub, "state", "daemon.pid"))
	rep, err := Run(context.Background(), stubConfig(stub, "fake-exits.sh"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	daemon := daemonPID(t, stub)
	if !slices.ContainsFunc(rep.Leftover, func(l Leftover) bool { return l.PID == daemon && l.Killed }) {
		t.Errorf("leftover_processes = %+v; want the daemon (pid %d) the agent left, listed as killed", rep.Leftover, daemon)
	}
	if rep.AgentPID <= 1 {
		t.Errorf("agent_pid = %d; new-session printed the dead pane's pid", rep.AgentPID)
	}
	if !waitGone(daemon) {
		t.Errorf("the daemon (pid %d) is still running after the probe", daemon)
	}
}

// TestRunSendsNothingAfterAnInterrupt: Ctrl-C in the pause between a typed line
// and its submit key must stop the submit. A key sent after the interrupt
// reaches an agent the operator has just told the probe to stop, and what it
// starts lands after the probe's last process sample.
func TestRunSendsNothingAfterAnInterrupt(t *testing.T) {
	stub := runStub(t)
	cfg := stubConfig(stub, "fake-agent.sh")
	// A prompt the fake agent ignores, so it starts nothing whose cleanup
	// would depend on when the interrupt lands.
	cfg.Prompt = "IGNORED-PROMPT"
	// A wide pause, so the interrupt lands inside it on a loaded host too.
	defer func(d time.Duration) { submitPause = d }(submitPause)
	submitPause = 3 * time.Second
	keys := filepath.Join(stub, "state", "keys")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if b, _ := os.ReadFile(keys); strings.Contains(string(b), "IGNORED-PROMPT\n") {
				break
			}
		}
		cancel()
	}()
	rep, err := Run(ctx, cfg)
	if err == nil || !strings.Contains(rep.Error, "interrupted during prompt") {
		t.Fatalf("Run err=%v report error=%q; want a probe interrupted during the prompt", err, rep.Error)
	}
	if got, _ := os.ReadFile(keys); string(got) != "IGNORED-PROMPT\n" {
		t.Errorf("keys the agent received: %q; want only the prompt text, and no submit key after the interrupt", got)
	}
	if rep.StoppedDuring != "prompt" {
		t.Errorf("stopped_during = %q; want prompt", rep.StoppedDuring)
	}
	if md := Markdown(rep); !strings.Contains(md, "stopped early") {
		t.Errorf("probe.md does not say the probe stopped early:\n%s", md)
	}
}

// TestNothingIsSentOnceInterrupted: no line is typed and no key pressed once
// the probe has been interrupted, whichever send the interrupt precedes.
func TestNothingIsSentOnceInterrupted(t *testing.T) {
	stub := runStub(t)
	p := &prober{
		cfg:  Config{SubmitKey: "Enter"},
		sess: session{bin: filepath.Join(stub, "tmux.sh"), socket: filepath.Join(stub, "sock"), env: os.Environ()},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.typeAndSubmit(ctx, "LATE-LINE")
	p.press(ctx, "C-c")
	if keys, _ := os.ReadFile(filepath.Join(stub, "state", "keys")); len(keys) != 0 {
		t.Fatalf("keys sent after the interrupt: %q", keys)
	}
	if calls, _ := os.ReadFile(filepath.Join(stub, "state", "calls.log")); strings.Contains(string(calls), "send-keys") {
		t.Fatalf("tmux was asked to send keys after the interrupt:\n%s", calls)
	}
}

// TestTrackerAdoptsTheGroupAfterTheRootDies: a process the agent starts in its
// own process group and orphans as it exits (a flusher, an uploader, a
// server) belongs to the agent although no sample saw its parent, and so does
// one left by an agent that exited before any sample saw it at all.
func TestTrackerAdoptsTheGroupAfterTheRootDies(t *testing.T) {
	tr := newTracker(10)
	tr.update(map[int]psRow{10: {PID: 10, PPID: 9, PGID: 10, Start: "Thu Dec 17 10:00:00 2026", Args: "agent"}})
	got := tr.update(map[int]psRow{13: {PID: 13, PPID: 1, PGID: 10, Start: "Thu Dec 17 10:00:05 2026", Args: "flusher"}})
	if len(got) != 1 || got[0].PID != 13 {
		t.Errorf("rows after the root died: %+v; want the flusher left in the agent's group", got)
	}

	never := newTracker(20)
	got = never.update(map[int]psRow{23: {PID: 23, PPID: 1, PGID: 20, Start: "Thu Dec 17 10:00:05 2026", Args: "daemon"}})
	if len(got) != 1 || got[0].PID != 23 {
		t.Errorf("rows of a root no sample saw: %+v; want the daemon left in the group its pid names", got)
	}
}

// lstart formats t as readProcessTable keeps ps's lstart.
func lstart(t time.Time) string { return t.Format(lstartLayout) }

// TestTrackerRefusesARecycledLeadersChildren: once the pane process is gone,
// its pid, and with it its group's id, can be handed to a new process. What
// that process's group holds is not the agent's: a process joins through the
// group only if it started no later than the second of the sample that found
// the pane process gone (lstart's resolution), and only if that can be told.
func TestTrackerRefusesARecycledLeadersChildren(t *testing.T) {
	clock := time.Date(2026, 12, 17, 10, 0, 0, 500_000_000, time.Local)
	tr := newTracker(10)
	tr.now = func() time.Time { return clock }
	tr.update(map[int]psRow{10: {PID: 10, PPID: 9, PGID: 10, Start: lstart(clock.Add(-time.Minute)), Args: "agent"}})
	// The sample that finds the agent gone, at 10:00:00.5.
	tr.update(map[int]psRow{})
	later := map[int]psRow{
		// Started before that sample, in its second: the agent's.
		21: {PID: 21, PPID: 1, PGID: 10, Start: lstart(clock.Add(-300 * time.Millisecond)), Args: "flusher"},
		// Started in the second after the sample's: lstart reads 10:00:01,
		// later than the sample, so whose it is cannot be told.
		24: {PID: 24, PPID: 1, PGID: 10, Start: lstart(clock.Add(time.Second)), Args: "a second late"},
		// The pid handed out again 40 minutes on, leading a group of its own,
		// and that group's child.
		10: {PID: 10, PPID: 1, PGID: 10, Start: lstart(clock.Add(40 * time.Minute)), Args: "unrelated leader"},
		22: {PID: 22, PPID: 1, PGID: 10, Start: lstart(clock.Add(40 * time.Minute)), Args: "unrelated child"},
		// A start time that does not parse: nothing can be told.
		23: {PID: 23, PPID: 1, PGID: 10, Start: "not a time", Args: "unreadable"},
	}
	var pids []int
	for _, r := range tr.update(later) {
		pids = append(pids, r.PID)
	}
	if !slices.Contains(pids, 21) {
		t.Errorf("members = %v; the flusher started before the sample and must be adopted", pids)
	}
	if slices.Contains(pids, 24) {
		t.Errorf("members = %v; pid 24 started in the second after the sample's, into a group no member holds, and must not be adopted", pids)
	}
	for _, pid := range []int{10, 22} {
		if slices.Contains(pids, pid) {
			t.Errorf("members = %v; pid %d started 40 minutes after the agent was gone, in a group that reuses its pid", pids, pid)
		}
	}
	if slices.Contains(pids, 23) {
		t.Errorf("members = %v; pid 23's start time does not parse, and must not be adopted", pids)
	}
}

// TestTrackerAdoptsALateOrphanWhileAMemberHoldsTheGroup: after the pane
// process is gone, a process the tracker holds can still be in its group (an
// exit hook). While one is, the group cannot have been handed out again, so a
// process orphaned into it later, however late, is the agent's.
func TestTrackerAdoptsALateOrphanWhileAMemberHoldsTheGroup(t *testing.T) {
	clock := time.Date(2026, 12, 17, 10, 0, 0, 500_000_000, time.Local)
	tr := newTracker(10)
	tr.now = func() time.Time { return clock }
	hook := psRow{PID: 11, PPID: 10, PGID: 10, Start: lstart(clock.Add(-time.Minute)), Args: "exit-hook"}
	tr.update(map[int]psRow{
		10: {PID: 10, PPID: 9, PGID: 10, Start: lstart(clock.Add(-2 * time.Minute)), Args: "agent"},
		11: hook,
	})
	// The agent exits; the hook, reparented, stays in its group.
	hook.PPID = 1
	tr.update(map[int]psRow{11: hook})
	// Long after: the hook orphans an uploader into the group through a shell
	// that exits before any sample sees it.
	late := psRow{PID: 12, PPID: 1, PGID: 10, Start: lstart(clock.Add(5 * time.Second)), Args: "uploader"}
	var pids []int
	for _, r := range tr.update(map[int]psRow{11: hook, 12: late}) {
		pids = append(pids, r.PID)
	}
	if !slices.Equal(pids, []int{11, 12}) {
		t.Errorf("members = %v; want [11 12]: the uploader joined the group the hook still holds", pids)
	}
}

// TestTrackerHoldsTheGroupOnlyThroughAMemberInIt: a member still alive vouches
// for the agent's group only while it is in that group. A helper the agent
// started in a group of its own says nothing about the pane process's pid,
// which, with the group's id, can be handed out again once that group is
// empty. A recycled leader's child in the new group is not the agent's.
func TestTrackerHoldsTheGroupOnlyThroughAMemberInIt(t *testing.T) {
	clock := time.Date(2026, 12, 17, 10, 0, 0, 500_000_000, time.Local)
	tr := newTracker(10)
	tr.now = func() time.Time { return clock }
	helper := psRow{PID: 11, PPID: 10, PGID: 11, Start: lstart(clock.Add(-time.Minute)), Args: "helper in a group of its own"}
	tr.update(map[int]psRow{
		10: {PID: 10, PPID: 9, PGID: 10, Start: lstart(clock.Add(-2 * time.Minute)), Args: "agent"},
		11: helper,
	})
	// The sample that finds the agent gone; the helper, reparented, lives on.
	helper.PPID = 1
	tr.update(map[int]psRow{11: helper})
	// 40 minutes on, pid 10 leads a new group 10, with a child in it.
	var pids []int
	for _, r := range tr.update(map[int]psRow{
		11: helper,
		10: {PID: 10, PPID: 1, PGID: 10, Start: lstart(clock.Add(40 * time.Minute)), Args: "unrelated leader"},
		22: {PID: 22, PPID: 10, PGID: 10, Start: lstart(clock.Add(40 * time.Minute)), Args: "unrelated child"},
	}) {
		pids = append(pids, r.PID)
	}
	if !slices.Equal(pids, []int{11}) {
		t.Errorf("members = %v; want [11]: the helper, in group 11, cannot vouch for group 10, which a recycled leader now holds", pids)
	}
}

// TestTrackerTakesNoRootOnceItWasFoundGone: an agent that exits before the
// first sample leaves the tracker without its start time. Once a sample has
// found it gone, a process later listed under its pid is one the system handed
// that pid to. Taken for the root, it would be listed and killed, and its
// children adopted through the parent rule.
func TestTrackerTakesNoRootOnceItWasFoundGone(t *testing.T) {
	clock := time.Date(2026, 12, 17, 10, 0, 0, 500_000_000, time.Local)
	tr := newTracker(10)
	tr.now = func() time.Time { return clock }
	// The first sample: the agent has already exited.
	tr.update(map[int]psRow{})
	var pids []int
	for _, r := range tr.update(map[int]psRow{
		10: {PID: 10, PPID: 1, PGID: 10, Start: lstart(clock.Add(40 * time.Minute)), Args: "unrelated process"},
		22: {PID: 22, PPID: 10, PGID: 10, Start: lstart(clock.Add(40 * time.Minute)), Args: "its child"},
	}) {
		pids = append(pids, r.PID)
	}
	if len(pids) != 0 {
		t.Errorf("members = %v; want none: pid 10 was handed out again after a sample found the agent, which no sample saw, gone", pids)
	}
}

// TestObserveTakesItsLastSampleAfterAnInterruptedSend: a key already on its
// way when the probe is interrupted still lands, so the action's last process
// sample waits for the send and sees what it started.
func TestObserveTakesItsLastSampleAfterAnInterruptedSend(t *testing.T) {
	stub := runStub(t)
	root := t.TempDir()
	p := &prober{
		cfg:     Config{Poll: 50 * time.Millisecond},
		roots:   []Root{{"home", root}},
		sess:    session{bin: filepath.Join(stub, "tmux.sh"), socket: filepath.Join(stub, "sock"), env: os.Environ()},
		relArgs: func(s string) string { return s },
		// The test process stands in for the agent: what it starts is its child.
		track: newTracker(os.Getpid()),
		sys:   liveSystem("/bin/ps"),
	}
	var err error
	if p.prev, err = takeSnapshot(p.roots); err != nil {
		t.Fatal(err)
	}
	var started *exec.Cmd
	t.Cleanup(func() {
		if started != nil {
			_ = started.Process.Kill()
			_ = started.Wait()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := Action{Name: "exit"}
	t0 := time.Now()
	err = p.observe(ctx, &a, t0, t0.Add(time.Second), func() []string {
		// A send still in flight when the probe was interrupted.
		time.Sleep(300 * time.Millisecond)
		started = exec.Command("sleep", "30")
		if err := started.Start(); err != nil {
			return []string{err.Error()}
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("observe err = %v; want an interrupted action", err)
	}
	if started == nil || started.Process == nil {
		t.Fatalf("the send never started its process: errors=%q", a.Errors)
	}
	if !slices.ContainsFunc(a.Processes, func(pr Process) bool { return pr.PID == started.Process.Pid }) {
		t.Fatalf("processes = %+v; the last sample was taken before the send that started pid %d returned", a.Processes, started.Process.Pid)
	}
}

// TestTeardownRecordsASignalDeathAfterTheLastPoll: an agent a signal killed
// after the last poll is recorded as exited, and how: tmux leaves the status
// of such a pane empty and names the signal instead.
func TestTeardownRecordsASignalDeathAfterTheLastPoll(t *testing.T) {
	stub := runStub(t)
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	writeState(t, stub, "pane.pid", strconv.Itoa(gone.Process.Pid)+"\n")
	writeState(t, stub, "pane.signal", "kill\n")
	writeState(t, stub, "pane.status", "")
	writeState(t, stub, "remain", "")
	p := &prober{
		sess:      session{bin: filepath.Join(stub, "tmux.sh"), socket: filepath.Join(stub, "sock"), env: os.Environ()},
		lastStart: time.Now().Add(-50 * time.Millisecond), lastName: "exit",
	}
	rep := &Report{Actions: []Action{{Name: "exit"}}}
	if err := p.teardown(rep); err != nil {
		t.Fatal(err)
	}
	if rep.AgentExitedDuring != "exit" || rep.AgentExitedMS == nil {
		t.Errorf("a signal death after the last poll is not recorded: during=%q ms=%v", rep.AgentExitedDuring, rep.AgentExitedMS)
	}
	if rep.AgentExitSignal != "kill" || rep.AgentExitStatus != nil {
		t.Errorf("agent_exit_signal=%q agent_exit_status=%v; want the signal and no status", rep.AgentExitSignal, rep.AgentExitStatus)
	}
	md := Markdown(rep)
	if !strings.Contains(md, "killed by signal kill") || strings.Contains(md, "still alive") {
		t.Errorf("probe.md does not say the agent was killed by signal kill:\n%s", md)
	}
}

// TestRunDoesNotSpinWhileAKeyIsStillBeingSent: when an action's keys take
// longer to send than its window (here a 1.5s interrupt delay against a 300ms
// window), the polls must keep their cadence, and the effect of the last key
// must still land in its own action rather than the next one.
func TestRunDoesNotSpinWhileAKeyIsStillBeingSent(t *testing.T) {
	stub := runStub(t)
	writeState(t, stub, "react-to-interrupt", "")
	cfg := stubConfig(stub, "fake-agent.sh")
	// A prompt the fake agent ignores: no child, no daemon for teardown to
	// wait out, since this test asserts nothing about either.
	cfg.Prompt = "IGNORED-PROMPT"
	cfg.InterruptDelay = 1500 * time.Millisecond
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	intr := actionNamed(t, rep, "interrupt")
	if limit := intr.WindowMS/ms(cfg.Poll) + 5; int64(intr.Polls) > limit {
		t.Errorf("interrupt: %d polls in %dms; at one poll per %s that is at most %d — the loop ran without sleeping", intr.Polls, intr.WindowMS, cfg.Poll, limit)
	}
	has := func(a Action) bool {
		return slices.ContainsFunc(a.Writes, func(w Write) bool { return w.Root == "home" && w.Path == "interrupted" })
	}
	if !has(intr) {
		t.Errorf("interrupt writes = %+v; the agent's answer to C-c belongs to the interrupt action", intr.Writes)
	}
	if exit := actionNamed(t, rep, "exit"); has(exit) {
		t.Errorf("exit writes = %+v; the answer to the interrupt's C-c was counted in the next action", exit.Writes)
	}
}

// TestSessionCallsGiveUpOnAHungTmux: a tmux call that never returns must not
// hold the probe, or its teardown, with it.
func TestSessionCallsGiveUpOnAHungTmux(t *testing.T) {
	hung := filepath.Join(t.TempDir(), "tmux")
	probetest.WriteScript(t, hung, "#!/bin/sh\nexec sleep 30\n")
	s := session{bin: hung, socket: filepath.Join(t.TempDir(), "sock"), timeout: 300 * time.Millisecond}
	start := time.Now()
	_, err := s.run("display-message", "-p", "x")
	if took := time.Since(start); err == nil || took > 5*time.Second {
		t.Fatalf("a hung tmux call returned err=%v after %s; want an error within its 300ms timeout", err, took.Round(time.Millisecond))
	}
}

// TestTrackerRefusesARecycledParentsChildren: a member that exits leaves its
// pid in the tracker. If the system hands that pid to an unrelated process,
// neither that process nor its children are the agent's.
func TestTrackerRefusesARecycledParentsChildren(t *testing.T) {
	tr := newTracker(10)
	tr.update(map[int]psRow{
		10: {PID: 10, PPID: 5, PGID: 10, Start: "Thu Dec 17 10:00:00 2026", Comm: "agent", Args: "agent"},
		11: {PID: 11, PPID: 10, PGID: 10, Start: "Thu Dec 17 10:00:01 2026", Comm: "git", Args: "git status"},
	})
	later := map[int]psRow{
		11: {PID: 11, PPID: 1, PGID: 11, Start: "Thu Dec 17 10:40:00 2026", Comm: "unrelated", Args: "unrelated"},
		12: {PID: 12, PPID: 11, PGID: 12, Start: "Thu Dec 17 10:40:01 2026", Comm: "unrelated-child", Args: "unrelated-child"},
	}
	got := tr.update(later)
	if slices.ContainsFunc(got, func(r psRow) bool { return r.PID == 12 }) {
		t.Errorf("update adopted pid 12, the child of a recycled member pid: %+v", got)
	}
	for _, pid := range []int{11, 12} {
		if tr.stillOurs(later[pid]) {
			t.Errorf("stillOurs(%d) = true; it started after the probe's member of that pid", pid)
		}
	}
}

// TestTrackerKeepsAMemberThatExecs: a member that execs another program keeps
// its pid and its start time; it is still the agent's process.
func TestTrackerKeepsAMemberThatExecs(t *testing.T) {
	tr := newTracker(20)
	tr.update(map[int]psRow{
		20: {PID: 20, PPID: 5, PGID: 20, Start: "Thu Dec 17 10:00:00 2026", Comm: "bash", Args: "bash -i"},
		21: {PID: 21, PPID: 20, PGID: 21, Start: "Thu Dec 17 10:00:02 2026", Comm: "sh", Args: "sh -c sleep 1; exec sleep 349"},
	})
	execd := psRow{PID: 21, PPID: 1, PGID: 21, Start: "Thu Dec 17 10:00:02 2026", Comm: "sleep", Args: "sleep 349"}
	if !tr.stillOurs(execd) {
		t.Fatal("stillOurs = false for a member that exec'd: same pid, same start time")
	}
}

// scrubbedEnv drops a passEnv name the probe sets itself, so the operator's
// own HOME can never reach the agent beside the isolated one.
func TestScrubbedEnvKeepsItsOwnHome(t *testing.T) {
	t.Setenv("HOME", "/the/callers/home")
	t.Setenv("OFP_ENV_PASSED", "yes")
	env := scrubbedEnv("/iso/home", "/iso/tmp", append([]string{"OFP_ENV_PASSED"}, ReservedEnv...))
	var homes []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "HOME=") {
			homes = append(homes, kv)
		}
	}
	if !slices.Equal(homes, []string{"HOME=/iso/home"}) {
		t.Fatalf("HOME entries = %q; want only the isolated one (env %q)", homes, env)
	}
	if !slices.Contains(env, "OFP_ENV_PASSED=yes") {
		t.Fatalf("a passed variable was dropped: %q", env)
	}
}

// An agent that exits after the last poll of the last action is still
// recorded as exited: tmux's dead pane says so at teardown.
func TestTeardownRecordsAnExitAfterTheLastPoll(t *testing.T) {
	stub := runStub(t)
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	writeState(t, stub, "pane.pid", strconv.Itoa(gone.Process.Pid)+"\n")
	writeState(t, stub, "pane.status", "7\n")
	writeState(t, stub, "remain", "")
	p := &prober{
		sess:      session{bin: filepath.Join(stub, "tmux.sh"), socket: filepath.Join(stub, "sock"), env: os.Environ()},
		lastStart: time.Now().Add(-50 * time.Millisecond), lastName: "exit",
	}
	rep := &Report{}
	if err := p.teardown(rep); err != nil {
		t.Fatal(err)
	}
	if rep.AgentExitedDuring != "exit" || rep.AgentExitedMS == nil || *rep.AgentExitedMS < 50 {
		t.Fatalf("exit after the last poll not recorded: during=%q ms=%v", rep.AgentExitedDuring, rep.AgentExitedMS)
	}
	if rep.AgentExitStatus == nil || *rep.AgentExitStatus != 7 {
		t.Fatalf("agent_exit_status = %v; want 7", rep.AgentExitStatus)
	}
}

// An action that ends on a failure still carries what it saw before it, and
// the failure, so it never reads as a measured silence.
func TestObserveKeepsWhatItSawWhenTheTableFails(t *testing.T) {
	stub := runStub(t)
	root := t.TempDir()
	p := &prober{
		cfg:     Config{Poll: 50 * time.Millisecond},
		roots:   []Root{{"home", root}},
		sess:    session{bin: filepath.Join(stub, "tmux.sh"), socket: filepath.Join(stub, "sock"), env: os.Environ()},
		relArgs: func(s string) string { return s },
		track:   newTracker(os.Getpid()),
		sys: system{table: func() (map[int]psRow, error) {
			return nil, errors.New("ps could not run")
		}},
	}
	var err error
	if p.prev, err = takeSnapshot(p.roots); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seen-before-the-failure"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := Action{Name: "prompt"}
	t0 := time.Now()
	err = p.observe(context.Background(), &a, t0, t0.Add(300*time.Millisecond), func() []string { return nil })
	if err == nil || !strings.Contains(err.Error(), "ps could not run") {
		t.Fatalf("observe err = %v; want the table's failure", err)
	}
	if !slices.ContainsFunc(a.Writes, func(w Write) bool { return w.Path == "seen-before-the-failure" }) {
		t.Fatalf("the write seen before the failure was dropped: writes=%+v", a.Writes)
	}
	if !slices.ContainsFunc(a.Errors, func(e string) bool { return strings.Contains(e, "ps could not run") }) {
		t.Fatalf("the failure is not on the action: errors=%q", a.Errors)
	}
}
