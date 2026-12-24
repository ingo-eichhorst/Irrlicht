// Package probetest hands the `of probe` tests executables that start at once.
//
// The first exec of a file can take seconds on macOS, and the more new files
// other processes start at that moment the longer. Measured on the Factory
// host with a two-line /bin/sh script: 0.3-2s idle and 5-9s while 16 to 24
// other processes were each starting scripts they had just written. The second
// exec of the same file, one through a symlink to it, and `/bin/sh <file>`
// took 0.01s or less in both cases. macOS's malware scan is the likely reason:
// XprotectService used 38% of a core in a ps sample taken under that load. A
// probe watches its agent for a few seconds, so a stub written for the test
// spent the whole start window, or the whole time limit of a tmux call, before
// its first line. CPU load alone did not do it: two of the tests that failed
// this way passed beside 54 busy loops on the host's 18 cores.
//
// So the first exec happens here, before the probe starts its clock.
package probetest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// firstRunEnv is set only for the exec firstRun makes. A script that reads it
// exits before it does anything.
const firstRunEnv = "OFP_FIRST_RUN"

// guard is the line that does so, for the scripts WriteScript writes. Those
// under cmd/of/testdata/probe carry the same line.
const guard = `[ -n "${` + firstRunEnv + `:-}" ] && exit 0`

// firstRunLimit bounds one first exec. It is there for a script without the
// guard, which may run for ever, and not to judge how slow the host is.
const firstRunLimit = 2 * time.Minute

// firstRun execs path once with firstRunEnv set.
func firstRun(path string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path) // #nosec G204 -- a test script, from testdata or written by the test itself
	cmd.Env = append(os.Environ(), firstRunEnv+"=1")
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("the first run of %s must exit 0 at once, which `%s` near its top makes it do: %w: %s", path, guard, err, out)
	}
	return nil
}

// WriteScript writes an executable script to path and execs it once, before
// it returns. The script starts with its #! line; the guard goes in below it.
func WriteScript(t testing.TB, path, script string) {
	t.Helper()
	shebang, body, ok := strings.Cut(script, "\n")
	if !ok || !strings.HasPrefix(shebang, "#!") {
		t.Fatalf("script for %s starts %q; want a #! line", path, shebang)
	}
	if err := os.WriteFile(path, []byte(shebang+"\n"+guard+"\n"+body), 0o755); err != nil { // #nosec G306 -- a test script that must be executable
		t.Fatal(err)
	}
	if err := firstRun(path, firstRunLimit); err != nil {
		t.Fatal(err)
	}
}

// linked holds the source files LinkScripts has already run in this process.
var (
	linkedMu sync.Mutex
	linked   = map[string]bool{}
)

// LinkScripts puts a symlink into dir for every script in src, under the same
// name, and execs each source file once per test process. A script finds its
// own directory from $0, which is the symlink, so it still reads and writes
// beside the link. The link leads to the committed file: a test that wants to
// change a script must write one of its own.
func LinkScripts(t testing.TB, src, dir string) {
	t.Helper()
	abs, err := filepath.Abs(src)
	if err != nil {
		t.Fatal(err)
	}
	scripts, err := filepath.Glob(filepath.Join(abs, "*.sh"))
	if err != nil || len(scripts) == 0 {
		t.Fatalf("no scripts in %s (%v)", abs, err)
	}
	linkedMu.Lock()
	defer linkedMu.Unlock()
	for _, s := range scripts {
		if !linked[s] {
			if err := firstRun(s, firstRunLimit); err != nil {
				t.Fatal(err)
			}
			linked[s] = true
		}
		if err := os.Symlink(s, filepath.Join(dir, filepath.Base(s))); err != nil {
			t.Fatal(err)
		}
	}
}
