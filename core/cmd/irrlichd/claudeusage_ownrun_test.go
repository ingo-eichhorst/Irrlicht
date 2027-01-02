package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/domain/agent"
	"irrlicht/core/internal/fakeproc"
	"irrlicht/core/ports/outbound"
)

// startOwnClaudeRun starts claude with the daemon's own runner in folder, over a
// stand-in process called claude that does not answer, and returns its process id once
// it runs. The stand-in sits behind a script, because the runner does not pass on the
// variable that makes it sleep.
func startOwnClaudeRun(t *testing.T, folder string) int {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	standIn := fakeproc.Command(t, path)
	sleep := standIn.Env[len(standIn.Env)-1]
	wrapper, pidFile := filepath.Join(t.TempDir(), "claude"), filepath.Join(t.TempDir(), "pid")
	script := fmt.Sprintf("#!/bin/sh\necho $$ > '%s'\nexport '%s'\nexec '%s' \"$@\"\n", pidFile, sleep, path)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner := claudeusage.Program{Find: func() (string, error) { return wrapper, nil }, WorkDir: folder, Timeout: fakeproc.Lifetime}
		_, _ = runner.Fetch(ctx, outbound.AccountQuotaRequest{DestinationKey: claudeusage.DestinationKey})
	}()
	t.Cleanup(func() { cancel(); <-done })
	var pid int
	var argv []string
	if !pollUntil(t, 20*time.Second, 20*time.Millisecond, func() bool {
		raw, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		argv = processlifecycle.ReadArgv(pid)
		return pid > 0 && len(argv) > 0 && argv[0] == path
	}) {
		t.Fatalf("the runner's stand-in is not running after 20s: process %d, argv %q", pid, argv)
	}
	return pid
}

// startUserClaude starts a stand-in for a claude that somebody sits at, in folder.
func startUserClaude(t *testing.T, folder string) int {
	t.Helper()
	cmd := fakeproc.Command(t, filepath.Join(t.TempDir(), "claude"))
	cmd.Dir = folder
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// TestClaudeModelLimits_OwnRunIsNoSession: the claude that the daemon runs gets no row,
// and no session is bound to it (issue #2410). A claude of the user in the same folder
// is found each time, which shows that the lookup ran and had the other one to choose.
func TestClaudeModelLimits_OwnRunIsNoSession(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	own := startOwnClaudeRun(t, folder)
	user := startUserClaude(t, folder)
	if seen := claudesScannedBeside(t, user); slices.Contains(seen, own) {
		t.Errorf("the scanner made a row for the daemon's own run %d", own)
	}
	pid, err := claudecode.DiscoverPID(folder, "", func(pids []int) int {
		t.Errorf("candidates %v: only the user's %d, not the daemon's own run %d, may be one", pids, user, own)
		return 0
	})
	if err != nil || (pid != user && !t.Failed()) {
		t.Errorf("found (%d, %v), want the user's claude %d", pid, err, user)
	}
	if len(processlifecycle.ReadArgv(own)) == 0 {
		t.Error("vacuity: the daemon's own run ended before the lookups")
	}
}

// claudesScannedBeside runs the daemon's scanner for the Claude Code adapter until it
// has made a row for user, and then until it has made one for a claude started after
// that. So the pass that found user is over, and the answer is every process with a
// row.
func claudesScannedBeside(t *testing.T, user int) (seen []int) {
	t.Helper()
	watchers, _ := buildAgentWatchers(claudecode.Agent(), time.Hour, nil, nil, e2eLog{})
	var scanner *processlifecycle.Scanner
	for _, w := range watchers {
		if s, ok := w.(*processlifecycle.Scanner); ok {
			scanner = s
		}
	}
	if scanner == nil {
		t.Fatal("the Claude Code adapter has no scanner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	events := scanner.Subscribe()
	go func() { _ = scanner.Watch(ctx) }()
	for want, later := user, false; ; {
		select {
		case ev := <-events:
			if ev.Type != agent.EventNewSession {
				continue // also sent for a process the scanner leaves out
			}
			pid, err := strconv.Atoi(strings.TrimPrefix(ev.SessionID, "proc-"))
			if err != nil {
				t.Fatalf("session id %q names no process", ev.SessionID)
			}
			seen = append(seen, pid)
			if pid == want && later {
				return seen
			}
			if pid == want {
				want, later = startUserClaude(t, t.TempDir()), true
			}
		case <-ctx.Done():
			t.Fatalf("the scanner reported %v in 60s, want the user's claude %d among them", seen, want)
		}
	}
}
