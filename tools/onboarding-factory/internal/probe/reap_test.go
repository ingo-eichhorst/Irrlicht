package probe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"irrlicht/tools/onboarding-factory/internal/probe/probetest"
)

// The reap tests hand teardown a made-up process table and a kill that only
// records, so no test here can signal a real process whatever reap decides.

type fakeMachine struct {
	table    map[int]psRow
	tableErr error
	killed   []int
	// stubborn pids survive their SIGKILL.
	stubborn map[int]bool
	// exited pids are gone by the time of their SIGKILL, which finds no such
	// process.
	exited map[int]bool
}

func (m *fakeMachine) system() system {
	return system{
		table: func() (map[int]psRow, error) { return m.table, m.tableErr },
		kill: func(pid int) error {
			if m.exited[pid] {
				return syscall.ESRCH
			}
			m.killed = append(m.killed, pid)
			return nil
		},
		alive: func(pid int) bool {
			if m.exited[pid] {
				return false
			}
			if m.stubborn[pid] {
				return true
			}
			if slices.Contains(m.killed, pid) {
				return false
			}
			_, ok := m.table[pid]
			return ok
		},
	}
}

func same(s string) string { return s }

func leftoverByPID(left []Leftover, pid int) (Leftover, bool) {
	for _, l := range left {
		if l.PID == pid {
			return l, true
		}
	}
	return Leftover{}, false
}

// TestReapKillsOnlyWhatIsStillTheAgents: of the agent's members still around
// after its session, a leftover daemon is killed; a member pid the system
// handed to another process, and that process's child, are neither listed nor
// signalled; and the probe's own pid is never signalled even as a member.
func TestReapKillsOnlyWhatIsStillTheAgents(t *testing.T) {
	tr := newTracker(100)
	tr.update(map[int]psRow{
		100: {PID: 100, PPID: 5, PGID: 100, Start: "s100", Args: "agent"},
		101: {PID: 101, PPID: 100, PGID: 100, Start: "s101", Args: "daemon"},
		102: {PID: 102, PPID: 100, PGID: 100, Start: "s102", Args: "helper"},
	})
	self := os.Getpid()
	tr.members[self] = "s-self"
	m := &fakeMachine{table: map[int]psRow{
		101:  {PID: 101, PPID: 1, PGID: 100, Start: "s101", Args: "daemon"},
		102:  {PID: 102, PPID: 1, PGID: 102, Start: "s102-reused", Args: "someone else"},
		103:  {PID: 103, PPID: 102, PGID: 102, Start: "s103", Args: "someone else's child"},
		self: {PID: self, PPID: 1, PGID: self, Start: "s-self", Args: "the probe"},
	}}
	left, err := reap(tr, m.system(), same)
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if !slices.Equal(m.killed, []int{101}) {
		t.Fatalf("killed %v; want only the daemon, 101", m.killed)
	}
	if l, ok := leftoverByPID(left, 101); !ok || !l.Killed {
		t.Errorf("daemon leftover = %+v (listed %v); want it listed as killed", l, ok)
	}
	if l, ok := leftoverByPID(left, self); !ok || l.Killed || !strings.Contains(l.NotKilled, "the probe itself") {
		t.Errorf("the probe's own pid as a leftover = %+v (listed %v); want it listed, not killed, and why", l, ok)
	}
	for _, pid := range []int{102, 103} {
		if _, ok := leftoverByPID(left, pid); ok {
			t.Errorf("pid %d is listed as the agent's leftover; it is a reused pid or the child of one", pid)
		}
	}
}

// TestReapRefusesAnOversizedSet: more members alive than a probed agent
// plausibly leaves means the tracker adopted what is not the agent's; teardown
// kills none of them and says so loudly.
func TestReapRefusesAnOversizedSet(t *testing.T) {
	table := map[int]psRow{100: {PID: 100, PPID: 5, PGID: 100, Start: "s100", Args: "agent"}}
	for pid := 1000; pid < 1000+maxLeftoverKills+1; pid++ {
		table[pid] = psRow{PID: pid, PPID: 100, PGID: 100, Start: "s", Args: "child"}
	}
	tr := newTracker(100)
	tr.update(table)
	m := &fakeMachine{table: table}
	left, err := reap(tr, m.system(), same)
	if err == nil {
		t.Fatal("reap returned no error after refusing to kill an oversized set")
	}
	if len(m.killed) != 0 {
		t.Fatalf("killed %d processes; a set over the cap must be left alone", len(m.killed))
	}
	if len(left) != maxLeftoverKills+2 {
		t.Fatalf("listed %d leftovers; want all %d", len(left), maxLeftoverKills+2)
	}
	for _, l := range left {
		if l.Killed || !strings.Contains(l.NotKilled, "killed none") {
			t.Fatalf("leftover %+v; want each one marked not killed, naming the cap", l)
		}
	}
}

// TestReapFailsLoudlyWhenItCannotRead: a teardown that cannot read the
// process table cannot say nothing was left, so it must not report an empty
// list as if it could.
func TestReapFailsLoudlyWhenItCannotRead(t *testing.T) {
	tr := newTracker(100)
	tr.update(map[int]psRow{100: {PID: 100, PPID: 5, PGID: 100, Start: "s100", Args: "agent"}})
	m := &fakeMachine{tableErr: errors.New("ps: not found")}
	left, err := reap(tr, m.system(), same)
	if err == nil || left != nil {
		t.Fatalf("reap = %+v, %v; want no list and an error", left, err)
	}
}

// TestReapNamesAKillThatDidNotTake: a leftover that survives its SIGKILL is
// reported as still running, not as killed.
func TestReapNamesAKillThatDidNotTake(t *testing.T) {
	tr := newTracker(100)
	tr.update(map[int]psRow{
		100: {PID: 100, PPID: 5, PGID: 100, Start: "s100", Args: "agent"},
		101: {PID: 101, PPID: 100, PGID: 100, Start: "s101", Args: "stubborn"},
	})
	m := &fakeMachine{
		table:    map[int]psRow{101: {PID: 101, PPID: 1, PGID: 100, Start: "s101", Args: "stubborn"}},
		stubborn: map[int]bool{101: true},
	}
	left, err := reap(tr, m.system(), same)
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if l, ok := leftoverByPID(left, 101); !ok || l.Killed || !strings.Contains(l.NotKilled, "still existed") {
		t.Fatalf("leftover = %+v (listed %v); want it marked not killed, still running", l, ok)
	}
}

// TestReapLeavesOutALeftoverThatExitsBeforeItsKill: a process can exit
// between reap's last sample and its SIGKILL, which then finds no such
// process. That is a process gone on its own, as those the samples saw go
// are, and not one teardown failed to kill. TestProbeFakeAgent/leftovers
// failed in CI on just that, `leftover 50105 "(sleep)" not killed: SIGKILL
// failed: no such process` (#2260), and on this host under load with the fake
// daemon's `sleep 1`.
func TestReapLeavesOutALeftoverThatExitsBeforeItsKill(t *testing.T) {
	tr := newTracker(100)
	tr.update(map[int]psRow{
		100: {PID: 100, PPID: 5, PGID: 100, Start: "s100", Args: "agent"},
		101: {PID: 101, PPID: 100, PGID: 100, Start: "s101", Args: "daemon"},
		102: {PID: 102, PPID: 101, PGID: 100, Start: "s102", Args: "sleep 1"},
	})
	m := &fakeMachine{
		table: map[int]psRow{
			101: {PID: 101, PPID: 1, PGID: 100, Start: "s101", Args: "daemon"},
			102: {PID: 102, PPID: 101, PGID: 100, Start: "s102", Args: "sleep 1"},
		},
		exited: map[int]bool{102: true},
	}
	left, err := reap(tr, m.system(), same)
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if l, ok := leftoverByPID(left, 101); !ok || !l.Killed {
		t.Errorf("daemon leftover = %+v (listed %v); want it listed as killed", l, ok)
	}
	if l, ok := leftoverByPID(left, 102); ok {
		t.Errorf("pid 102 exited before its SIGKILL, yet is listed as %+v; want it left out, as a process the samples saw exit is", l)
	}
}

// TestRunAgainstARealTmux checks against the real tmux what the stub only
// models: a pane whose agent exits at once keeps its text and exit status,
// and the agent's environment is exactly the scrubbed one plus --pass-env.
// It skips only when no tmux is on PATH.
func TestRunAgainstARealTmux(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skipf("no tmux on PATH (%v); the stub-driven Run tests model it", err)
	}
	dir := t.TempDir()
	envOut := filepath.Join(dir, "env.txt")
	t.Setenv("OFP_ENV_OUT", envOut)
	t.Setenv("CLAUDE_CONFIG_DIR", "/must/not/reach/the/agent")
	agent := filepath.Join(dir, "agent.sh")
	script := "#!/bin/sh\nenv | sort > \"$OFP_ENV_OUT\"\necho 'fatal: no API key configured'\nexit 3\n"
	probetest.WriteScript(t, agent, script)
	cfg := Config{
		Agent: "real-tmux", Argv: []string{agent}, Tmux: tmux, PassEnv: []string{"OFP_ENV_OUT"},
		Prompt: "x", SubmitKey: "Enter", ApproveKey: "y", InterruptKey: "C-c", ExitText: "/exit",
		// A long start window: in a loaded full-suite run the agent had not run
		// its first line 1s in, and the interrupt's C-c then killed it. It does
		// not cover the script's first exec, which WriteScript has made by now.
		StartWindow: 5 * time.Second, Window: 200 * time.Millisecond, InterruptDelay: 10 * time.Millisecond,
		StartTimeout: 3 * time.Second, Poll: 100 * time.Millisecond,
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	defer func() {
		if t.Failed() {
			for _, a := range rep.Actions {
				t.Logf("action %s skipped=%q alive_at_end=%v pane:\n%s", a.Name, a.Skipped, a.AgentAliveAtEnd, a.PaneTail)
			}
		}
	}()
	if start := actionNamed(t, rep, "start"); !strings.Contains(start.PaneTail, "fatal: no API key configured") {
		t.Errorf("start pane_tail = %q; want the agent's last line", start.PaneTail)
	}
	if rep.AgentExitStatus == nil || *rep.AgentExitStatus != 3 {
		t.Errorf("agent_exit_status = %v; want 3", rep.AgentExitStatus)
	}
	if rep.AgentExitedDuring != "start" {
		t.Errorf("agent exited during %q; want start", rep.AgentExitedDuring)
	}
	env, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatalf("the agent never wrote its environment: %v", err)
	}
	if !strings.Contains(string(env), "OFP_ENV_OUT="+envOut) {
		t.Errorf("the --pass-env variable did not reach the agent:\n%s", env)
	}
	if strings.Contains(string(env), "/must/not/reach/the/agent") {
		t.Errorf("a caller variable not named by --pass-env reached the agent:\n%s", env)
	}
	if !strings.Contains(string(env), "HOME=/tmp/ofp-") && !strings.Contains(string(env), "HOME=/private/tmp/ofp-") {
		t.Errorf("the agent's HOME is not the isolated one:\n%s", env)
	}
}

// TestRunAgainstARealTmuxTearsDownWhatTheAgentLeft checks against the real
// tmux what the stub only models: the pane's process leads its own process
// group, so a helper the agent leaves in that group is listed and killed
// whether or not a sample saw the agent alive, and an agent a signal killed
// is recorded as such. Only the "before the first look" case makes sure no
// sample saw it: in the review of 54a9d72a4 the first sample saw the agent in
// 6 of 6 runs of the "at once" case. Each agent ignores SIGHUP before it
// starts its helper, as a daemonising CLI does, so the helper outlives the
// pane's hangup. It skips only when no tmux is on PATH.
func TestRunAgainstARealTmuxTearsDownWhatTheAgentLeft(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skipf("no tmux on PATH (%v); the stub-driven Run tests model it", err)
	}
	scripts := t.TempDir()
	probetest.LinkScripts(t, stubScripts, scripts)
	daemon := filepath.Join(scripts, "fake-daemon.sh")
	atOnce := "#!/bin/sh\ntrap '' HUP\n\"$OFP_DAEMON\" >/dev/null 2>&1 </dev/null &\necho $! > \"$OFP_DAEMON_PID\"\necho 'fatal: not logged in'\nexit 1\n"
	for _, tc := range []struct {
		name, script string
		// late runs tmux through lateTmux: new-session returns only once the
		// pane is dead, so the probe's first look finds no pid.
		late bool
	}{
		// Exits at once. Whether the probe's first process sample still sees
		// it alive is a race (on the Factory host it did, 61 ms in); the group
		// rule must find the helper either way.
		{"daemon, then exit at once", atOnce, false},
		// The same agent, dead before the probe's first look: the probe takes
		// its pid from new-session's output, and no sample ever sees it.
		{"daemon, then exit before the first look", atOnce, true},
		// Lives long enough to be sampled, then orphans the helper as it exits.
		{"daemon, then exit later", "#!/bin/sh\ntrap '' HUP\nsleep 1\n\"$OFP_DAEMON\" >/dev/null 2>&1 </dev/null &\necho $! > \"$OFP_DAEMON_PID\"\necho 'fatal: not logged in'\nexit 1\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "daemon.pid")
			killOnCleanup(t, pidFile)
			t.Setenv("OFP_DAEMON", daemon)
			t.Setenv("OFP_DAEMON_PID", pidFile)
			bin, printedFile := tmux, ""
			if tc.late {
				bin, printedFile = lateTmux(t, tmux, dir)
			}
			rep := runRealTmux(t, bin, dir, tc.script, "OFP_DAEMON", "OFP_DAEMON_PID")
			if tc.late {
				assertNeverSampled(t, rep, printedFile)
			}
			assertHelperReaped(t, rep, pidFile)
		})
	}
	// A CLI that exits 130 on Ctrl-C exited: tmux records the status and no
	// signal, which TestRunTellsAnExit130FromAnInterruptDeath has the stub
	// model.
	t.Run("exits 130", func(t *testing.T) {
		rep := runRealTmux(t, tmux, t.TempDir(), "#!/bin/sh\necho 'interrupted'\nexit 130\n")
		if rep.AgentExitStatus == nil || *rep.AgentExitStatus != 130 || rep.AgentExitSignal != "" {
			t.Errorf("agent_exit_status=%v agent_exit_signal=%q; want status 130 and no signal", rep.AgentExitStatus, rep.AgentExitSignal)
		}
	})
	t.Run("killed by a signal", func(t *testing.T) {
		rep := runRealTmux(t, tmux, t.TempDir(), "#!/bin/sh\necho 'about to die'\nkill -KILL $$\n")
		assertKilledDuringStart(t, rep)
	})
}

// assertHelperReaped checks that the helper whose pid the agent wrote to
// pidFile is listed as killed and is gone.
func assertHelperReaped(t *testing.T, rep *Report, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the agent never started its helper: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		t.Fatalf("daemon.pid holds %q", b)
	}
	if !slices.ContainsFunc(rep.Leftover, func(l Leftover) bool { return l.PID == pid && l.Killed }) {
		t.Errorf("leftover_processes = %+v; want the helper (pid %d) listed as killed", rep.Leftover, pid)
	}
	if !waitGone(pid) {
		t.Errorf("the helper (pid %d) is still running after the probe", pid)
	}
}

// assertKilledDuringStart checks the record of an agent that SIGKILL ended
// during the start action, in the report and in its Markdown.
func assertKilledDuringStart(t *testing.T, rep *Report) {
	t.Helper()
	if rep.AgentExitedDuring != "start" || rep.AgentExitedMS == nil {
		t.Errorf("agent exited during %q at %v; want during start", rep.AgentExitedDuring, rep.AgentExitedMS)
	}
	if rep.AgentExitStatus != nil {
		t.Errorf("agent_exit_status = %d; a signal death has no exit status", *rep.AgentExitStatus)
	}
	if md := Markdown(rep); !strings.Contains(md, "killed by signal") {
		t.Errorf("probe.md does not say a signal killed the agent:\n%s", md)
	}
	// tmux 3.8a on macOS named it "kill" (measured). A tmux built where
	// the system has no signal names may print a number instead; only the
	// measured platform pins the spelling.
	if rep.AgentExitSignal == "" || (runtime.GOOS == "darwin" && rep.AgentExitSignal != "kill") {
		t.Errorf("agent_exit_signal = %q; want the signal tmux named (kill on macOS)", rep.AgentExitSignal)
	}
}

// lateTmux writes a wrapper for the real tmux whose new-session returns only
// once the pane reads dead, as for an agent that exits before the probe's
// first look at it, and copies what new-session printed to the returned file.
// It waits for #{pane_dead} on the probe's own socket (session.run passes
// -S <socket> first), and fails by name if that never comes.
func lateTmux(t *testing.T, tmux, dir string) (shim, printed string) {
	t.Helper()
	shim, printed = filepath.Join(dir, "late-tmux.sh"), filepath.Join(dir, "printed")
	script := `#!/bin/sh
real='` + tmux + `'
case " $* " in
*" new-session "*) ;;
*) exec "$real" "$@" ;;
esac
[ "$1" = -S ] || { echo "late tmux: want -S <socket> first, got $1" >&2; exit 1; }
out=$("$real" "$@") || exit $?
n=0
until [ "$("$real" -S "$2" display-message -p -t ofp '#{pane_dead}')" = 1 ]; do
  n=$((n + 1))
  if [ "$n" -ge 200 ]; then
    echo "late tmux: the pane was still alive 4s after new-session" >&2
    exit 1
  fi
  sleep 0.02
done
printf '%s\n' "$out" > '` + printed + `'
printf '%s\n' "$out"
`
	probetest.WriteScript(t, shim, script)
	return shim, printed
}

// assertNeverSampled checks that a probe run through lateTmux reached the
// dead-pane path: the agent's pid is the one new-session printed, and no
// process sample listed it, so the probe never read it from #{pane_pid}.
func assertNeverSampled(t *testing.T, rep *Report, printedFile string) {
	t.Helper()
	b, err := os.ReadFile(printedFile)
	if err != nil {
		t.Fatalf("the late tmux never recorded what new-session printed: %v", err)
	}
	printed, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || printed <= 1 {
		t.Fatalf("new-session printed %q; want the pane's pid", b)
	}
	if rep.AgentPID != printed {
		t.Errorf("agent_pid = %d; want %d, the pid new-session printed for a pane already dead", rep.AgentPID, printed)
	}
	for _, a := range rep.Actions {
		if slices.ContainsFunc(a.Processes, func(p Process) bool { return p.PID == printed }) {
			t.Fatalf("action %s listed the agent (pid %d): a sample saw it alive, so this case did not reach the dead-pane path", a.Name, printed)
		}
	}
}

// runRealTmux runs the probe against the real tmux with an agent made of
// script, handing it the named variables.
func runRealTmux(t *testing.T, tmux, dir, script string, passEnv ...string) *Report {
	t.Helper()
	agent := filepath.Join(dir, "agent.sh")
	probetest.WriteScript(t, agent, script)
	cfg := Config{
		Agent: "real-tmux", Argv: []string{agent}, Tmux: tmux, PassEnv: passEnv,
		Prompt: "x", SubmitKey: "Enter", ApproveKey: "y", InterruptKey: "C-c", ExitText: "/exit",
		// TestRunAgainstARealTmux's long start window, for its reason: keys
		// sent before the agent ran would reach it, and C-c would kill it.
		StartWindow: 4 * time.Second, Window: 200 * time.Millisecond, InterruptDelay: 10 * time.Millisecond,
		StartTimeout: 3 * time.Second, Poll: 100 * time.Millisecond,
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("agent_pid %d exited during %q; leftovers %+v", rep.AgentPID, rep.AgentExitedDuring, rep.Leftover)
			for _, a := range rep.Actions {
				t.Logf("action %s skipped=%q processes=%+v pane:\n%s", a.Name, a.Skipped, a.Processes, a.PaneTail)
			}
		}
	})
	return rep
}
