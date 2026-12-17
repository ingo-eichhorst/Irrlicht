package probe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The reap tests hand teardown a made-up process table and a kill that only
// records, so no test here can signal a real process whatever reap decides.

type fakeMachine struct {
	table    map[int]psRow
	tableErr error
	killed   []int
	// stubborn pids survive their SIGKILL.
	stubborn map[int]bool
}

func (m *fakeMachine) system() system {
	return system{
		table: func() (map[int]psRow, error) { return m.table, m.tableErr },
		kill: func(pid int) error {
			m.killed = append(m.killed, pid)
			return nil
		},
		alive: func(pid int) bool {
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
	tr.members[self] = member{start: "s-self", args: "the probe"}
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
	if err := os.WriteFile(agent, []byte(script), 0o755); err != nil { // #nosec G306 -- a test agent that must be executable
		t.Fatal(err)
	}
	cfg := Config{
		Agent: "real-tmux", Argv: []string{agent}, Tmux: tmux, PassEnv: []string{"OFP_ENV_OUT"},
		Prompt: "x", SubmitKey: "Enter", ApproveKey: "y", InterruptKey: "C-c", ExitText: "/exit",
		// A long start window: in a loaded full-suite run the agent had not run
		// its first line 1s in, and the interrupt's C-c then killed it.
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
