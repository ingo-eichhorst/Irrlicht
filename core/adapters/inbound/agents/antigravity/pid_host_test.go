package antigravity

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/internal/fakeproc"
)

// startStandIn runs a stand-in process as argv dir/name args... in project.
func startStandIn(t *testing.T, project, bin string, args ...string) int {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := fakeproc.Command(t, bin, args...)
	cmd.Dir = project
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// waitForPID polls DiscoverPID until it names want, to a deadline: a process is
// not in the process table with its own argv until its exec completes.
func waitForPID(t *testing.T, project string, want int) {
	t.Helper()
	start := time.Now()
	for {
		got, err := DiscoverPID(project, "", nil)
		if err == nil && got == want {
			return
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("DiscoverPID = (%d, %v) after %s, want the CLI process %d", got, err, elapsed, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestDiscoverPID_FindsTheCLIUnderBothNames runs the host's real process
// observer against live stand-ins. The second row is #2330's defect: Homebrew's
// `agy` is a script that execs a binary called `antigravity`.
func TestDiscoverPID_FindsTheCLIUnderBothNames(t *testing.T) {
	for name, bin := range map[string]string{
		"agy":                     "bin/agy",
		"agy below a spaced path": "Application Support/agy",
		"the Homebrew cask":       "Caskroom/antigravity-cli/1.6.4,4620199824064512/antigravity",
	} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			waitForPID(t, project, startStandIn(t, project, filepath.Join(t.TempDir(), bin), "--model", "x"))
		})
	}
}

// TestDiscoverPID_LeavesOtherProcessesAlone: the IDE's binary is also called
// `antigravity` on Linux, and an editor may have a file called agy open. Both
// run in the project here, and the CLI beside them is the only match — which
// also proves the lookup ran.
func TestDiscoverPID_LeavesOtherProcessesAlone(t *testing.T) {
	project := t.TempDir()
	cli := startStandIn(t, project, filepath.Join(t.TempDir(), "bin/agy"))
	ide := startStandIn(t, project, filepath.Join(t.TempDir(), "antigravity/antigravity"), "--type=renderer")
	editor := startStandIn(t, project, filepath.Join(t.TempDir(), "bin/vim"), "/usr/local/bin/agy")
	waitForPID(t, project, cli)
	// Asked only when more than one process matched.
	pid, err := DiscoverPID(project, "", func(pids []int) int {
		t.Errorf("candidates %v, want only the CLI %d (the IDE is %d, the editor %d)", pids, cli, ide, editor)
		return 0
	})
	if err != nil || pid != cli {
		t.Errorf("DiscoverPID = (%d, %v), want the CLI %d", pid, err, cli)
	}
}
