package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The `of probe` tests (#2226) drive a fake agent through a stub tmux, both
// shell scripts under testdata/probe. The report is decoded into the structs
// below rather than the probe package's own types, so the tests pin the JSON a
// reader of probe.json depends on, field name by field name.

type probeReportT struct {
	Schema         string           `json:"schema"`
	Agent          string           `json:"agent"`
	Argv           []string         `json:"argv"`
	ArgvSource     string           `json:"argv_source"`
	PollIntervalMS int              `json:"poll_interval_ms"`
	Error          string           `json:"error"`
	AgentPID       int              `json:"agent_pid"`
	AgentExitedMS  *int64           `json:"agent_exited_ms"`
	Base           string           `json:"base"`
	BlindSpots     []string         `json:"blind_spots"`
	Actions        []probeActionT   `json:"actions"`
	Smoke          *probeSmokeT     `json:"smoke"`
	Leftover       []probeLeftoverT `json:"leftover_processes"`
}

type probeLeftoverT struct {
	PID       int    `json:"pid"`
	Args      string `json:"args"`
	Killed    bool   `json:"killed"`
	NotKilled string `json:"not_killed"`
}

type probeActionT struct {
	Name            string          `json:"name"`
	StartedAt       string          `json:"started_at"`
	Polls           int             `json:"polls"`
	MaxPollGapMS    int64           `json:"max_poll_gap_ms"`
	Writes          []probeWriteT   `json:"writes"`
	Processes       []probeProcessT `json:"processes"`
	AgentAliveAtEnd bool            `json:"agent_alive_at_end"`
}

type probeWriteT struct {
	Root       string `json:"root"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	EarliestMS int64  `json:"earliest_ms"`
	LatencyMS  int64  `json:"latency_ms"`
	Events     int    `json:"events"`
}

type probeProcessT struct {
	PID  int    `json:"pid"`
	PPID int    `json:"ppid"`
	Args string `json:"args"`
}

type probeSmokeT struct {
	Driver     string            `json:"driver"`
	Elicits    []string          `json:"elicits"`
	Skipped    string            `json:"skipped"`
	Primitives []probePrimitiveT `json:"primitives"`
}

type probePrimitiveT struct {
	Name       string `json:"name"`
	Result     string `json:"result"`
	Reason     string `json:"reason"`
	Ran        bool   `json:"ran"`
	ExitCode   int    `json:"exit_code"`
	ExitReason string `json:"exit_reason"`
	LogExcerpt string `json:"log_excerpt"`
}

// probeStub copies testdata/probe into a fresh directory and returns it. The
// scripts keep their bookkeeping in <dir>/state, which no probe watches.
func probeStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// Registered after t.TempDir's own cleanup (go1.27.1's makeTempDir adds
	// the RemoveAll when it first creates the test's temp parent), so it runs
	// before that RemoveAll: t.Cleanup runs the last one registered first.
	t.Cleanup(func() {
		if err := settleProbeStub(dir); err != nil {
			t.Error(err)
		}
	})
	// CopyFS keeps each script's execute bit.
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "probe"))); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// probeStubSettle bounds settleProbeStub's wait. The monitor records a pane's
// end once the pane is gone and no record-churn holds it; the bound is there
// for a loaded runner.
const probeStubSettle = 10 * time.Second

// settleProbeStub waits until the pane the stub tmux in dir started can no
// longer write into dir: the pane's monitor has made its last write,
// pane.status, and the process group the pane led is empty. A pane whose end
// is not yet recorded gets SIGKILL, sent to its group, first, so a pane the
// probe left running is ended rather than waited for. A monitor that
// state/record-churn holds is let go after the first look. fake-child.sh,
// which fake-agent.sh starts in a group of its own, is not waited for; it
// writes nothing. The error names what was still running at the deadline.
//
// A file that appears in state/ between RemoveAll's listing of it and its
// rmdir fails t.TempDir's cleanup with "directory not empty", #2260's CI
// failure. The likely writers are the monitor's two writes after the probe's
// kill-server, or fake-agent.sh's first line, `env > state/agent.env`, in a
// child the stub's SIGTERM to the pane does not reach; waiting for
// pane.status and the group covers both.
func settleProbeStub(dir string) error {
	state := filepath.Join(dir, "state")
	// A pane exists once new-session has run. pane.pid alone would miss one
	// whose monitor has not written that file yet: the stub starts the
	// monitor in the background, and the monitor writes it after the fork.
	if calls, err := os.ReadFile(filepath.Join(state, "calls.log")); err != nil || !strings.Contains(string(calls), "new-session") {
		return nil
	}
	start := time.Now()
	deadline := start.Add(probeStubSettle)
	killed, released := false, false
	for {
		pid := 0
		if b, err := os.ReadFile(filepath.Join(state, "pane.pid")); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		_, err := os.Stat(filepath.Join(state, "pane.status"))
		recorded := err == nil
		// The monitor reaps the pane and only then writes pane.signal (for a
		// signal death) and pane.status (tmux.sh's pane_monitor), so while
		// pane.status is absent the pid, and the group it leads, are still
		// the pane's, bar the moment between the reap and those writes.
		// pid > 1 keeps the negation away from kill(-1), which signals every
		// process this user owns.
		if pid > 1 && !recorded && !killed {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			killed = true
		}
		emptied := pid > 1 && errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
		if recorded && emptied {
			return nil
		}
		if time.Now().After(deadline) {
			var left []string
			switch {
			case pid <= 1:
				left = append(left, "the stub never wrote a pid to state/pane.pid")
			case !recorded:
				left = append(left, fmt.Sprintf("the monitor of pane %d has not written state/pane.status, its last write", pid))
			}
			if pid > 1 && !emptied {
				left = append(left, fmt.Sprintf("process group %d still has members", pid))
			}
			return fmt.Errorf("the stub tmux's pane had not settled %s after the test ended: %s; t.TempDir's RemoveAll would race what is still running (#2260)",
				time.Since(start).Round(time.Millisecond), strings.Join(left, "; "))
		}
		// Let a monitor record-churn holds go, only now: the look above then
		// found it still at work, so a cleanup that stopped waiting would
		// report it rather than pass by luck (probe-mutations row 34).
		if !released {
			_ = os.Remove(filepath.Join(state, "record-churn"))
			released = true
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readProbeReport(t *testing.T, out string) probeReportT {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "probe.json"))
	if err != nil {
		t.Fatalf("no probe.json in --out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "probe.md")); err != nil {
		t.Fatalf("no probe.md in --out: %v", err)
	}
	var r probeReportT
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("probe.json does not parse: %v\n%s", err, b)
	}
	return r
}

func probeAction(t *testing.T, r probeReportT, name string) probeActionT {
	t.Helper()
	for _, a := range r.Actions {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("report has no %q action; actions: %+v", name, r.Actions)
	return probeActionT{}
}

type writeKey struct{ root, path, kind string }

func writeKeys(ws []probeWriteT) []writeKey {
	keys := make([]writeKey, 0, len(ws))
	for _, w := range ws {
		keys = append(keys, writeKey{w.Root, w.Path, w.Kind})
	}
	return keys
}

// TestProbeFakeAgent runs the whole probe script once against fake-agent.sh and
// checks what the report says each action did. The agent writes b on start, a
// 0.2 s after the prompt, and deletes b on exit; it forks a child and starts a
// daemon it never stops on the prompt. The report must list exactly those
// writes, each in its own action, and teardown must kill the daemon.
func TestProbeFakeAgent(t *testing.T) {
	stub := probeStub(t)
	out := filepath.Join(t.TempDir(), "probe-out")
	t.Setenv("OFP_PROBE_PASS", "pass-marker-2226")
	t.Setenv("OFP_PROBE_UNPASSED", "unpassed-marker-2226")
	code, stdout, stderr := runOf("probe", "fakeagent",
		"--pass-env", "OFP_PROBE_PASS",
		"--argv", filepath.Join(stub, "fake-agent.sh"),
		"--tmux", filepath.Join(stub, "tmux.sh"),
		"--prompt", "PROBE-PROMPT",
		"--interrupt-prompt", "INTERRUPT-PROMPT",
		// Generous windows: under a loaded `go test ./...` the stub's chain of
		// forks took 1.7s to reach the fake agent's first write.
		"--start-window", "4s",
		"--window", "2s",
		"--interrupt-delay", "100ms",
		"--skip-smoke",
		"--out", out)
	if code != exitOK {
		t.Fatalf("of probe exit=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	calls, _ := os.ReadFile(filepath.Join(stub, "state", "calls.log"))
	if !strings.Contains(string(calls), "new-session") {
		t.Fatalf("the probe never asked the stub tmux for a session; calls.log=%q", calls)
	}
	r := readProbeReport(t, out)

	t.Run("actions", func(t *testing.T) {
		var names []string
		for _, a := range r.Actions {
			names = append(names, a.Name)
		}
		want := []string{"start", "prompt", "approve", "interrupt", "exit"}
		if !slices.Equal(names, want) {
			t.Fatalf("actions = %v; want %v", names, want)
		}
		keys, _ := os.ReadFile(filepath.Join(stub, "state", "keys"))
		wantKeys := "PROBE-PROMPT\nEnter\ny\nINTERRUPT-PROMPT\nEnter\nC-c\n/exit\nEnter\n"
		if string(keys) != wantKeys {
			t.Fatalf("keys the agent received:\n%s\nwant:\n%s", keys, wantKeys)
		}
	})

	t.Run("writes", func(t *testing.T) {
		want := map[string][]writeKey{
			"start":     {{"home", "b", "created"}},
			"prompt":    {{"cwd", "a", "created"}},
			"approve":   {},
			"interrupt": {},
			"exit":      {{"home", "b", "deleted"}},
		}
		for _, a := range r.Actions {
			got := writeKeys(a.Writes)
			if !slices.Equal(got, want[a.Name]) {
				t.Errorf("action %s: writes = %+v; want exactly %+v", a.Name, got, want[a.Name])
			}
		}
	})

	t.Run("latency", func(t *testing.T) {
		prompt := probeAction(t, r, "prompt")
		if len(prompt.Writes) != 1 {
			t.Fatalf("prompt writes = %+v; want one", prompt.Writes)
		}
		w := prompt.Writes[0]
		start, err := time.Parse(time.RFC3339Nano, prompt.StartedAt)
		if err != nil {
			t.Fatalf("prompt started_at %q: %v", prompt.StartedAt, err)
		}
		st, err := os.Stat(filepath.Join(stub, "state", "a.marker"))
		if err != nil {
			t.Fatalf("the fake agent never stamped its write: %v", err)
		}
		wrote := st.ModTime().Sub(start).Milliseconds()
		// The write happened between the last poll that missed it and the
		// poll that saw it; the report's bracket must hold the real time.
		const slack = 15
		if wrote < w.EarliestMS-slack || wrote > w.LatencyMS+slack {
			t.Fatalf("a was written at +%dms; the report brackets it in [%d, %d]ms", wrote, w.EarliestMS, w.LatencyMS)
		}
		if wrote < 150 {
			t.Fatalf("a was written at +%dms; the fake agent waits 200ms after the prompt, so this is not its prompt write", wrote)
		}
		// The probe pauses 300ms between typing the prompt and submitting it.
		// Polls must keep running through that pause; a gap that long means
		// the keys were sent before polling began, which widens the bracket
		// of exactly the write that answers the prompt.
		if prompt.MaxPollGapMS >= 300 {
			t.Fatalf("prompt max_poll_gap_ms = %d; the polls stopped while the keys were sent", prompt.MaxPollGapMS)
		}
		if width := w.LatencyMS - w.EarliestMS; width > 2*prompt.MaxPollGapMS+1 {
			t.Fatalf("bracket [%d, %d]ms is wider than two poll gaps (%dms each)", w.EarliestMS, w.LatencyMS, prompt.MaxPollGapMS)
		}
		if r.PollIntervalMS != 100 {
			t.Fatalf("poll_interval_ms = %d; want the 100ms default", r.PollIntervalMS)
		}
	})

	t.Run("process tree", func(t *testing.T) {
		if r.AgentPID <= 0 {
			t.Fatalf("agent_pid = %d", r.AgentPID)
		}
		start := probeAction(t, r, "start")
		if !slices.ContainsFunc(start.Processes, func(p probeProcessT) bool {
			return p.PID == r.AgentPID && strings.Contains(p.Args, "fake-agent.sh")
		}) {
			t.Fatalf("start processes %+v do not include the agent (pid %d)", start.Processes, r.AgentPID)
		}
		prompt := probeAction(t, r, "prompt")
		if !slices.ContainsFunc(prompt.Processes, func(p probeProcessT) bool {
			return p.PPID == r.AgentPID && strings.Contains(p.Args, "fake-child.sh")
		}) {
			t.Fatalf("prompt processes %+v do not include the child the agent forked (ppid %d)", prompt.Processes, r.AgentPID)
		}
	})

	t.Run("environment", func(t *testing.T) {
		// A --pass-env value goes to the agent through the environment, never
		// on a command line, where every user's `ps` can read it.
		if strings.Contains(string(calls), "pass-marker-2226") {
			t.Fatalf("a --pass-env value is on a tmux command line:\n%s", calls)
		}
		env, err := os.ReadFile(filepath.Join(stub, "state", "agent.env"))
		if err != nil {
			t.Fatalf("the fake agent never dumped its environment: %v", err)
		}
		if !strings.Contains(string(env), "OFP_PROBE_PASS=pass-marker-2226") {
			t.Fatalf("the agent did not receive the --pass-env variable:\n%s", env)
		}
		if strings.Contains(string(env), "unpassed-marker-2226") {
			t.Fatalf("a caller variable not named by --pass-env reached the agent:\n%s", env)
		}
	})

	t.Run("log", func(t *testing.T) {
		// The probe narrates each action on stderr, teardown's "left pid
		// running" line among them, only if of probe hands it a log.
		if !strings.Contains(stderr, "[probe] prompt: typed") {
			t.Fatalf("stderr carries no [probe] progress lines:\n%s", stderr)
		}
	})

	t.Run("leftovers", func(t *testing.T) {
		b, err := os.ReadFile(filepath.Join(stub, "state", "daemon.pid"))
		if err != nil {
			t.Fatalf("the fake agent never started its daemon: %v", err)
		}
		daemon, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || daemon <= 1 {
			t.Fatalf("daemon.pid holds %q", b)
		}
		if !slices.ContainsFunc(r.Leftover, func(l probeLeftoverT) bool { return l.PID == daemon && l.Killed }) {
			t.Fatalf("leftover_processes = %+v; want the daemon (pid %d) listed as killed", r.Leftover, daemon)
		}
		for _, l := range r.Leftover {
			if !l.Killed {
				t.Errorf("leftover %d %q not killed: %s", l.PID, l.Args, l.NotKilled)
			}
		}
		gone := false
		for deadline := time.Now().Add(2 * time.Second); !gone && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			gone = errors.Is(syscall.Kill(daemon, 0), syscall.ESRCH)
		}
		if !gone {
			t.Fatalf("the daemon (pid %d) is still running after the probe", daemon)
		}
	})

	t.Run("exit", func(t *testing.T) {
		if r.AgentExitedMS == nil {
			t.Fatal("agent_exited_ms is null; the fake agent exits on /exit")
		}
		if !probeAction(t, r, "interrupt").AgentAliveAtEnd {
			t.Fatal("agent_alive_at_end is false before the exit action")
		}
		if probeAction(t, r, "exit").AgentAliveAtEnd {
			t.Fatal("agent_alive_at_end is true after the agent exited")
		}
		if r.Smoke == nil || r.Smoke.Skipped == "" {
			t.Fatalf("smoke = %+v; --skip-smoke must say it was skipped", r.Smoke)
		}
	})
}

// TestProbeFailsLoudlyWhenThePaneNeverStarts: a probe that never found the
// agent's process has observed nothing, and must not read as a probe whose
// agent wrote nothing.
func TestProbeFailsLoudlyWhenThePaneNeverStarts(t *testing.T) {
	stub := probeStub(t)
	if err := os.WriteFile(filepath.Join(stub, "state", "no-pane"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The pane's monitor goes on writing into state/ after the probe's
	// kill-server ends the pane, until probeStub's cleanup lets it go (5s at
	// most). This test failed in CI with "directory not empty" (#2260's
	// comments count the runs), most likely its monitor's own two writes
	// landing inside t.TempDir's RemoveAll. The churn makes that collision
	// happen on every run: with the cleanup's registration removed, `go test
	// ./tools/onboarding-factory/cmd/of/ -run
	// 'TestProbeFailsLoudlyWhenThePaneNeverStarts$' -race -count=10` failed
	// 10 runs in 10 with it (the PR for #2260 carries that run).
	if err := os.WriteFile(filepath.Join(stub, "state", "record-churn"), []byte("5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "probe-out")
	code, _, stderr := runOf("probe", "fakeagent",
		"--argv", filepath.Join(stub, "fake-agent.sh"),
		"--tmux", filepath.Join(stub, "tmux.sh"),
		"--start-timeout", "500ms",
		// Short windows, so a mutation that lets this probe carry on past the
		// missing pane fails in seconds rather than after the defaults' 42s.
		"--start-window", "300ms",
		"--window", "300ms",
		"--interrupt-delay", "10ms",
		"--skip-smoke",
		"--out", out)
	if code != exitFail {
		t.Fatalf("exit=%d; want %d\nstderr=%s", code, exitFail, stderr)
	}
	if !strings.Contains(stderr, "pane") {
		t.Fatalf("stderr does not say the pane never started: %s", stderr)
	}
	if r := readProbeReport(t, out); r.Error == "" || len(r.Actions) != 0 {
		t.Fatalf("report error=%q actions=%d; want an error and no actions", r.Error, len(r.Actions))
	}
	// A probe that gives up still ends the session it started; with a real
	// tmux the agent would otherwise keep running. probeStub's cleanup ends a
	// pane left running, so without this check a probe that stopped doing so
	// would pass here.
	calls, _ := os.ReadFile(filepath.Join(stub, "state", "calls.log"))
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if last := lines[len(lines)-1]; !strings.HasSuffix(last, " kill-server") {
		t.Fatalf("the probe gave up without ending its tmux session: its last tmux call was %q\ncalls.log:\n%s", last, calls)
	}
}

// TestProbeSmokeClassifiesEachPrimitive runs phase B against the stub driver.
// Each primitive the driver declares is run once, through the driver, under an
// isolated HOME; the two it does not declare are reported without a run.
func TestProbeSmokeClassifiesEachPrimitive(t *testing.T) {
	stub := probeStub(t)
	root := t.TempDir()
	driverDir := filepath.Join(root, "replaydata", "agents", "fakeagent")
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(stub, "stub-driver.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(driverDir, "driver-interactive.sh"), b, 0o755); err != nil { // #nosec G306 -- a test stub that must be executable
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "probe-out")
	code, stdout, stderr := runOf("probe", "fakeagent",
		"--repo-root", root,
		"--tmux", filepath.Join(stub, "tmux.sh"),
		"--smoke-only",
		"--smoke-timeout", "30s",
		"--out", out)
	if code != exitOK {
		t.Fatalf("of probe exit=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	r := readProbeReport(t, out)
	if r.Smoke == nil {
		t.Fatal("report has no smoke section")
	}
	if len(r.Actions) != 0 {
		t.Fatalf("--smoke-only ran %d probe actions", len(r.Actions))
	}

	type want struct {
		result string
		ran    bool
	}
	wants := map[string]want{
		"slash":         {"works", true},
		"resume":        {"not_implemented", true},
		"restart":       {"failed", true},
		"sigkill":       {"not_implemented", false},
		"exit_clean":    {"failed", true},
		"start_session": {"not_implemented", false},
	}
	var order []string
	for _, p := range r.Smoke.Primitives {
		order = append(order, p.Name)
		w, ok := wants[p.Name]
		if !ok {
			t.Errorf("unexpected primitive %q", p.Name)
			continue
		}
		if p.Result != w.result || p.Ran != w.ran {
			t.Errorf("%s: result=%s ran=%v (exit %d, reason %q, %s); want result=%s ran=%v",
				p.Name, p.Result, p.Ran, p.ExitCode, p.ExitReason, p.Reason, w.result, w.ran)
		}
	}
	if wantOrder := []string{"slash", "resume", "restart", "sigkill", "exit_clean", "start_session"}; !slices.Equal(order, wantOrder) {
		t.Fatalf("primitives = %v; want %v", order, wantOrder)
	}
	for _, p := range r.Smoke.Primitives {
		if p.Name == "resume" && !strings.Contains(p.LogExcerpt, "STUB") {
			t.Errorf("resume log excerpt does not carry the driver's STUB line: %q", p.LogExcerpt)
		}
	}

	log, err := os.ReadFile(filepath.Join(driverDir, "invocations.log"))
	if err != nil {
		t.Fatalf("the stub driver never ran: %v", err)
	}
	var recipes, homes []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(log)), "\n") {
		switch {
		case strings.HasPrefix(line, "RECIPE="):
			recipes = append(recipes, line)
		case strings.HasPrefix(line, "HOME="):
			homes = append(homes, strings.TrimPrefix(line, "HOME="))
		}
	}
	if len(recipes) != 4 {
		t.Fatalf("the driver ran %d times; want 4, one per declared primitive:\n%s", len(recipes), log)
	}
	realHome, _ := os.UserHomeDir()
	for _, h := range homes {
		if !strings.HasPrefix(h, "/tmp/ofp-") || h == realHome {
			t.Fatalf("the driver ran under HOME=%q; want an isolated /tmp/ofp-* home", h)
		}
	}
}

func TestProbeArgvFromPrecheck(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "tools", "onboarding-factory", "scripts", "precheck.sh"),
		"case \"$ADAPTER\" in\n  fakeagent)   CLI_BIN=\"fake\";   VER_FIELD=1 ;;\n  fake)        CLI_BIN=\"other\";  VER_FIELD=1 ;;\n  storeagent) CLI_BIN=\"@store\"; VER_FIELD=0 ;;\nesac\n")
	argv, src, err := probeArgv(root, "fakeagent", "")
	if err != nil || !slices.Equal(argv, []string{"fake"}) || src != "precheck.sh CLI_BIN" {
		t.Fatalf("argv=%v src=%q err=%v", argv, src, err)
	}
	if argv, src, _ := probeArgv(root, "fakeagent", "fake --flag"); !slices.Equal(argv, []string{"fake", "--flag"}) || src != "--argv" {
		t.Fatalf("--argv did not win: %v %q", argv, src)
	}
	if _, _, err := probeArgv(root, "storeagent", ""); err == nil || !strings.Contains(err.Error(), "names no binary") {
		t.Fatalf("@store: err=%v", err)
	}
	if _, _, err := probeArgv(root, "newagent", ""); err == nil || !strings.Contains(err.Error(), "pass --argv") {
		t.Fatalf("unknown column: err=%v", err)
	}
	// A table this probe can no longer read says so, rather than telling the
	// operator their column is missing.
	write(t, filepath.Join(root, "tools", "onboarding-factory", "scripts", "precheck.sh"), "declare -A CLI_BIN=([fakeagent]=fake)\n")
	if _, _, err := probeArgv(root, "fakeagent", ""); err == nil || !strings.Contains(err.Error(), "format may have changed") {
		t.Fatalf("moved table: err=%v", err)
	}
}

func TestProbeUsageErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no agent":    {args: []string{"probe"}},
		"not a slug":  {args: []string{"probe", "Bad/Agent"}},
		"both phases": {args: []string{"probe", "x", "--skip-smoke", "--smoke-only"}},
		"extra arg":   {args: []string{"probe", "x", "y"}},
		// Everything else this call needs is given, so only the refusal of a
		// name the probe sets itself can stop it; were that refusal gone, the
		// probe would fail on the missing tmux, with exit 1, launching nothing.
		"own env": {args: []string{"probe", "x", "--pass-env", "HOME", "--argv", "/bin/true", "--skip-smoke",
			"--tmux", filepath.Join(t.TempDir(), "no-tmux"), "--out", t.TempDir()},
			want: "--pass-env HOME: the probe sets that variable itself"},
		"unknown column": {args: []string{"probe", "newagent", "--repo-root", t.TempDir(), "--skip-smoke"}},
	} {
		code, _, stderr := runOf(tc.args...)
		if code != exitUsage {
			t.Errorf("%s: exit=%d; want %d (%s)", name, code, exitUsage, stderr)
		}
		if !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: stderr = %q; want it to say %q", name, stderr, tc.want)
		}
	}
}

// TestProbeSignalsLeaveAnIgnoredHangupIgnored: a probe started under nohup
// must not be ended by a hangup, so SIGHUP is caught only when it is not
// already ignored. The test hands probeSignals its answer rather than ignore
// SIGHUP in this process: with go1.27.1, signal.Reset after signal.Ignore left
// SIGHUP ignored (runtime sigdisable reinstalls no handler), and
// TestProbeTearsDownOnAHangup's child then inherited the ignore.
func TestProbeSignalsLeaveAnIgnoredHangupIgnored(t *testing.T) {
	never := func(os.Signal) bool { return false }
	if !slices.Contains(probeSignals(never), os.Signal(syscall.SIGHUP)) {
		t.Errorf("probeSignals = %v; a closed terminal's SIGHUP must end the probe as an interrupt does", probeSignals(never))
	}
	nohup := func(s os.Signal) bool { return s == syscall.SIGHUP }
	if slices.Contains(probeSignals(nohup), os.Signal(syscall.SIGHUP)) {
		t.Errorf("probeSignals = %v with SIGHUP ignored; catching it would undo nohup", probeSignals(nohup))
	}
}

// TestProbeHangupHelper is `of probe` run as a child process by
// TestProbeTearsDownOnAHangup, which signals it. It does nothing otherwise.
func TestProbeHangupHelper(t *testing.T) {
	args := os.Getenv("OF_PROBE_HELPER_ARGS")
	if args == "" {
		t.Skip("runs only as TestProbeTearsDownOnAHangup's child")
	}
	os.Exit(run(strings.Split(args, "\x1f"), os.Stdout, os.Stderr))
}

// TestProbeTearsDownOnAHangup: a closed terminal or a dropped SSH session sends
// the probe SIGHUP. It must end the probe as an interrupt does: teardown kills
// what the agent left, the report is written, and the isolated base is
// removed. The probe runs as a child process, so the signal cannot reach this
// test binary.
func TestProbeTearsDownOnAHangup(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("this test process started with SIGHUP ignored (nohup); its child inherits that, and the probe rightly leaves it ignored")
	}
	stub := probeStub(t)
	state := filepath.Join(stub, "state")
	out := filepath.Join(t.TempDir(), "probe-out")
	args := []string{"probe", "fakeagent",
		"--argv", filepath.Join(stub, "fake-agent.sh"),
		"--tmux", filepath.Join(stub, "tmux.sh"),
		"--prompt", "PROBE-PROMPT",
		"--start-window", "4s",
		// Long enough that the hangup lands inside the prompt action, which
		// starts the daemon this test waits for 0.2s in.
		"--window", "8s",
		"--skip-smoke",
		"--out", out}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProbeHangupHelper$") // #nosec G204 -- this test binary, re-run as the probe's process
	cmd.Env = append(os.Environ(), "OF_PROBE_HELPER_ARGS="+strings.Join(args, "\x1f"))
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stderr, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Should the probe die of the signal, nothing of its own cleans up: kill
	// its agent and daemon, and remove the base named in the stub's call log.
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		for _, name := range []string{"pane.pid", "daemon.pid"} {
			if b, err := os.ReadFile(filepath.Join(state, name)); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
		if calls, err := os.ReadFile(filepath.Join(state, "calls.log")); err == nil {
			if f := strings.Fields(string(calls)); len(f) > 1 && f[0] == "-S" && strings.HasPrefix(f[1], "/tmp/ofp-") {
				_ = os.RemoveAll(filepath.Dir(f[1]))
			}
		}
	})
	daemonFile := filepath.Join(state, "daemon.pid")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(daemonFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake agent never started its daemon within 30s\n%s", stderr.String())
		}
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitFail {
		t.Fatalf("of probe after SIGHUP: %v; want exit %d, a probe that tore down and reported\n%s", err, exitFail, stderr.String())
	}
	r := readProbeReport(t, out)
	if !strings.Contains(r.Error, "interrupted") {
		t.Errorf("report error = %q; want an interrupted probe", r.Error)
	}
	b, err := os.ReadFile(daemonFile)
	if err != nil {
		t.Fatal(err)
	}
	daemon, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if !slices.ContainsFunc(r.Leftover, func(l probeLeftoverT) bool { return l.PID == daemon && l.Killed }) {
		t.Errorf("leftover_processes = %+v; want the daemon (pid %d) listed as killed", r.Leftover, daemon)
	}
	if _, err := os.Stat(r.Base); r.Base == "" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the isolated base %q is still there (stat: %v)", r.Base, err)
	}
}
