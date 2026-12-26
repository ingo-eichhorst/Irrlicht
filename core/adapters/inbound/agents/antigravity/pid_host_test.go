package antigravity

import (
	"database/sql"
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

// TestHostGatePID_NamesOnlyTheNativeCLI: the host gate goes on judging the CLI
// called `agy` and no other. That DiscoverPID finds the Homebrew one in the same
// folder shows that it was there to be found.
func TestHostGatePID_NamesOnlyTheNativeCLI(t *testing.T) {
	project := t.TempDir()
	brew := startStandIn(t, project, filepath.Join(t.TempDir(), "Caskroom/antigravity-cli/1.6.4/antigravity"))
	waitForPID(t, project, brew)
	if pid, err := hostGatePID(project, "", nil); err != nil || pid != 0 {
		t.Errorf("hostGatePID = (%d, %v) beside the Homebrew CLI %d, want none", pid, err, brew)
	}
	native := t.TempDir()
	agy := startStandIn(t, native, filepath.Join(t.TempDir(), "bin/agy"))
	waitForPID(t, native, agy)
	if pid, err := hostGatePID(native, "", nil); err != nil || pid != agy {
		t.Errorf("hostGatePID = (%d, %v), want the native CLI %d", pid, err, agy)
	}
}

// conversation is one on disk, with a store SQLite itself opened and closed,
// because the rule is about what SQLite leaves beside a store.
type conversation struct {
	begun    string        // created_at of its first line, by default 12:00:00
	running  bool          // agy has the store open
	written  time.Duration // the store's last write, after the last line
	readByUs bool          // the daemon read the closed store
	noStore  bool
	ide      bool
	badWAL   bool // the -wal file cannot be looked at
}

func (c conversation) write(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	if c.ide {
		root = filepath.Join(t.TempDir(), ".gemini", "antigravity")
	}
	tp := writeStore(t, root, "abc-123", nil)
	dbPath := storePathForTranscript(tp)
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE t (x)`); err != nil {
		t.Fatal(err)
	}
	if !c.running {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if c.readByUs {
		readStoreFolder(tp)
		if wal, err := os.Stat(dbPath + "-wal"); err != nil || wal.Size() != 0 {
			t.Fatalf("our own read left no empty -wal file (%v, %v): this row tests nothing", wal, err)
		}
	}
	if c.badWAL { // a link to itself: stat fails, and not because nothing is there
		if err := os.Symlink(dbPath+"-wal", dbPath+"-wal"); err != nil {
			t.Fatal(err)
		}
	}
	if c.noStore {
		if err := os.Remove(dbPath); err != nil {
			t.Fatal(err)
		}
	}
	if c.begun == "" {
		c.begun = "2026-12-26T12:00:00Z"
	}
	line := `{"step_index":0,"created_at":"` + c.begun + `"}` + "\n{}\n"
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	// An hour ago: the answer must not depend on when it is asked.
	last := time.Now().Add(-time.Hour)
	if err := os.Chtimes(tp, last, last); err != nil {
		t.Fatal(err)
	}
	if !c.noStore {
		if err := os.Chtimes(dbPath, last.Add(c.written), last.Add(c.written)); err != nil {
			t.Fatal(err)
		}
	}
	return tp
}

func TestMayClaimPID(t *testing.T) {
	const earlier, later = "2026-12-26T11:59:59Z", "2026-12-26T12:00:01Z"
	const idle = 30 * time.Second // when a running agy closes an idle store
	for _, tc := range []struct {
		name       string
		claimant   conversation
		free, held bool // whether it may have a free process, and that of one begun at 12:00:00
	}{
		{"running and newer", conversation{running: true, begun: later}, true, true},
		{"running, begun in the same second", conversation{running: true}, true, true},
		{"running and older", conversation{running: true, begun: earlier}, true, false},
		{"ended", conversation{begun: later}, false, false},
		{"ended 2 s after its last line", conversation{begun: later, written: 2 * time.Second}, false, false},
		{"ended just before an idle one is closed", conversation{begun: later, written: idleClose - time.Second}, false, false},
		{"ended, then read by us", conversation{begun: later, readByUs: true}, false, false},
		{"idle, or ended after it was", conversation{begun: later, written: idle}, true, false},
		{"no store", conversation{begun: later, noStore: true}, true, true},
		{"no store, older", conversation{begun: earlier, noStore: true}, true, false},
		{"a -wal file that cannot be looked at", conversation{begun: later, badWAL: true}, true, true},
		{"a first line without a time", conversation{running: true, begun: "?"}, true, true},
		{"in the IDE", conversation{running: true, begun: later, ide: true}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tp, holder := tc.claimant.write(t), conversation{running: true}.write(t)
			if got := mayClaimPID(tp, ""); got != tc.free {
				t.Errorf("may have a free process: %v, want %v", got, tc.free)
			}
			if got := mayClaimPID(tp, holder); got != tc.held {
				t.Errorf("may have the process of another conversation: %v, want %v", got, tc.held)
			}
		})
	}
	t.Run("not a transcript", func(t *testing.T) {
		if !mayClaimPID("/elsewhere/notes.txt", "") || !mayClaimPID("/elsewhere/notes.txt", "/elsewhere/more.txt") {
			t.Error("a file that is no transcript decided something")
		}
	})
}
