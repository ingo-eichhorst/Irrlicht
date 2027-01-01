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

	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/domain/agent"
	"irrlicht/core/internal/fakeproc"
	"irrlicht/core/ports/outbound"
)

// The names agy's process can have (issue #2330): its own, and the one
// Homebrew's cask gives it.
var agyExecutables = map[string]string{
	"agy":               "bin/agy",
	"the Homebrew cask": "Caskroom/antigravity-cli/1.6.7/antigravity",
}

// startOwnRun starts `agy usage` with the daemon's own runner, over a stand-in
// process with the given path that does not answer, and returns its process id
// once it runs under that path. HOME is where the runner starts it.
//
// The stand-in sits behind a script, as Homebrew's agy does, because the runner
// does not pass on the variable that makes it sleep.
func startOwnRun(t *testing.T, path string) int {
	t.Helper()
	path = filepath.Join(t.TempDir(), path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	standIn := fakeproc.Command(t, path)
	sleep := standIn.Env[len(standIn.Env)-1]
	wrapper, pidFile := filepath.Join(t.TempDir(), "agy"), filepath.Join(t.TempDir(), "pid")
	script := fmt.Sprintf("#!/bin/sh\necho $$ > '%s'\nexport '%s'\nexec '%s' \"$@\"\n", pidFile, sleep, path)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner := antigravityusage.Program{Find: func() (string, error) { return wrapper, nil }, Timeout: fakeproc.Lifetime}
		_, _ = runner.Fetch(ctx, outbound.AccountQuotaRequest{DestinationKey: antigravityusage.DestinationKey})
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

// startUserAgy starts a stand-in for an agy that somebody sits at, in folder.
func startUserAgy(t *testing.T, folder string) int {
	t.Helper()
	cmd := fakeproc.Command(t, filepath.Join(t.TempDir(), "agy"))
	cmd.Dir = folder
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// TestAntigravityUsage_OwnRunIsNoSession: an `agy usage` that the daemon runs
// gets no row, and no conversation is bound to it, whatever its executable is
// called (issue #2366). An agy of the user in the same folder is found each time,
// which shows that the lookup ran and had the other one to choose.
func TestAntigravityUsage_OwnRunIsNoSession(t *testing.T) {
	for name, executable := range agyExecutables {
		t.Run(name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			own := startOwnRun(t, executable)
			user := startUserAgy(t, home)
			t.Run("the scanner", func(t *testing.T) {
				if seen := scannedBeside(t, user); slices.Contains(seen, own) {
					t.Errorf("the scanner made a row for the daemon's own run %d", own)
				}
			})
			for lookup, find := range map[string]agent.PIDDiscoverFunc{
				"the process of a conversation":    antigravity.DiscoverPID,
				"the process the host gate judges": antigravity.Agent().Process.HostGatePID,
			} {
				t.Run(lookup, func(t *testing.T) {
					pid, err := find(home, "", func(pids []int) int {
						t.Errorf("candidates %v: only the user's %d, not the daemon's own run %d, may be one", pids, user, own)
						return 0
					})
					if err != nil || (pid != user && !t.Failed()) {
						t.Errorf("found (%d, %v), want the user's agy %d", pid, err, user)
					}
				})
			}
			if len(processlifecycle.ReadArgv(own)) == 0 {
				t.Error("vacuity: the daemon's own run ended before the lookups")
			}
		})
	}
}

// scannedBeside runs the daemon's scanner for the Antigravity adapter until it has
// made a row for user, and then until it has made one for an agy started after
// that. So the pass that found user is over, and the answer is every process with a
// row.
func scannedBeside(t *testing.T, user int) (seen []int) {
	t.Helper()
	watchers, _ := buildAgentWatchers(antigravity.Agent(), time.Hour, nil, nil, e2eLog{})
	var scanner *processlifecycle.Scanner
	for _, w := range watchers {
		if s, ok := w.(*processlifecycle.Scanner); ok {
			scanner = s
		}
	}
	if scanner == nil {
		t.Fatal("the Antigravity adapter has no scanner")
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
				want, later = startUserAgy(t, t.TempDir()), true
			}
		case <-ctx.Done():
			t.Fatalf("the scanner reported %v in 60s, want the user's agy %d among them", seen, want)
		}
	}
}
