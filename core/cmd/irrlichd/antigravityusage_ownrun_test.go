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
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/adapters/outbound/codexresets"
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

// agyRun and codexRun are the daemon's own runs, each of the program that find names.
func agyRun(find func() (string, error)) (outbound.AccountQuotaTransport, string) {
	return antigravityusage.Program{Find: find, Timeout: fakeproc.Lifetime}, antigravityusage.DestinationKey
}

func codexRun(find func() (string, error)) (outbound.AccountQuotaTransport, string) {
	return codexresets.Program{Find: find, Home: "/the/codex/home", Account: "account-one", Timeout: fakeproc.Lifetime}, codexresets.DestinationKey
}

// startOwnRun starts one of the runs above over a stand-in process with the given
// path that does not answer, and returns its process id once it runs under that path.
// HOME is where the runner starts it.
//
// The stand-in sits behind a script, as Homebrew's agy does, because the runner
// does not pass on the variable that makes it sleep.
func startOwnRun(t *testing.T, path string, run func(find func() (string, error)) (outbound.AccountQuotaTransport, string)) int {
	t.Helper()
	path = filepath.Join(t.TempDir(), path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	standIn := fakeproc.Command(t, path)
	sleep := standIn.Env[len(standIn.Env)-1]
	wrapper, pidFile := filepath.Join(t.TempDir(), "wrapper"), filepath.Join(t.TempDir(), "pid")
	script := fmt.Sprintf("#!/bin/sh\necho $$ > '%s'\nexport '%s'\nexec '%s' \"$@\"\n", pidFile, sleep, path)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner, key := run(func() (string, error) { return wrapper, nil })
		_, _ = runner.Fetch(ctx, outbound.AccountQuotaRequest{DestinationKey: key})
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

// startUser starts a stand-in for a program that somebody sits at, in folder.
func startUser(t *testing.T, program, folder string, args ...string) int {
	t.Helper()
	cmd := fakeproc.Command(t, filepath.Join(t.TempDir(), program), args...)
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
			own := startOwnRun(t, executable, agyRun)
			user := startUser(t, "agy", home)
			t.Run("the scanner", func(t *testing.T) {
				if seen := scannedBeside(t, antigravity.Agent(), "agy", user); slices.Contains(seen, own) {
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

// TestCodexLimitResets_OwnRunIsNoSession: the `codex app-server` that the daemon runs
// gets no row, and no session takes it for the terminal it runs in, although it was
// started in the same folder (issue #2380). A codex of the user there is found each
// time. Which process a session belongs to is not asked here: that is the one that
// holds its file open (codex.DiscoverPID), and this run opens none.
func TestCodexLimitResets_OwnRunIsNoSession(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	own := startOwnRun(t, "bin/codex", codexRun)
	user := startUser(t, "codex", home)
	if seen := scannedBeside(t, codex.Agent(), "codex", user); slices.Contains(seen, own) {
		t.Errorf("the scanner made a row for the daemon's own run %d", own)
	}
	// The shared app-server that hosts sessions runs elsewhere and is asked about home.
	host := startUser(t, "codex", t.TempDir(), "app-server", "--listen", "unix://")
	clients, err := codex.ClientPIDs(home, host)
	if err != nil || !slices.Equal(clients, []int{user}) {
		t.Errorf("the terminals in %s = %v, %v, want the user's codex %d alone, not the daemon's own run %d", home, clients, err, user, own)
	}
	if len(processlifecycle.ReadArgv(own)) == 0 {
		t.Error("vacuity: the daemon's own run ended before the lookups")
	}
}

// scannedBeside runs the daemon's scanner for the adapter a until it has made a row
// for user, and then until it has made one for another program of that name, started
// after that. So the pass that found user is over, and the answer is every process
// with a row.
func scannedBeside(t *testing.T, a agent.Agent, program string, user int) (seen []int) {
	t.Helper()
	watchers, _ := buildAgentWatchers(a, time.Hour, nil, nil, e2eLog{})
	var scanner *processlifecycle.Scanner
	for _, w := range watchers {
		if s, ok := w.(*processlifecycle.Scanner); ok {
			scanner = s
		}
	}
	if scanner == nil {
		t.Fatalf("the adapter %s has no scanner", a.Identity.Name)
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
				want, later = startUser(t, program, t.TempDir()), true
			}
		case <-ctx.Done():
			t.Fatalf("the scanner reported %v in 60s, want the user's %s %d among them", seen, program, want)
		}
	}
}
