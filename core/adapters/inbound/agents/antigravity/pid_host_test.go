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

// TestConversationEnded runs on stores SQLite itself opened and closed, because
// the rule is about what SQLite leaves beside a store.
func TestConversationEnded(t *testing.T) {
	const conv = "abc-123"
	for _, tc := range []struct {
		name     string
		running  bool          // agy has the store open
		typed    bool          // history.jsonl names the conversation
		written  time.Duration // the store's last write, after the last line
		readByUs bool          // the daemon read the closed store
		want     bool
	}{
		{name: "running", running: true},
		{name: "ended", want: true},
		{name: "not typed, closed as late as an idle one", written: 30 * time.Second, want: true},
		{name: "ended, then read by us", readByUs: true, want: true},
		{name: "typed, running", typed: true, running: true},
		{name: "typed, ended", typed: true, written: 2 * time.Second, want: true},
		{name: "typed, ended a little before an idle one is closed", typed: true, written: 14 * time.Second, want: true},
		{name: "typed, closed as late as an idle one: undecided", typed: true, written: 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tp := writeStore(t, t.TempDir(), conv, nil)
			db, err := sql.Open("sqlite", "file:"+storePathForTranscript(tp)+"?_pragma=journal_mode(WAL)")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.Exec(`CREATE TABLE t (x)`); err != nil {
				t.Fatal(err)
			}
			if !tc.running {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.readByUs {
				readStoreFolder(tp)
				if wal, err := os.Stat(storePathForTranscript(tp) + "-wal"); err != nil || wal.Size() != 0 {
					t.Fatalf("our own read left no empty -wal file (%v, %v): this row tests nothing", wal, err)
				}
			}
			if tc.typed {
				history := filepath.Join(filepath.Dir(filepath.Dir(storePathForTranscript(tp))), "history.jsonl")
				mustWrite(t, history, `{"conversationId":"`+conv+`","workspace":"/work/repo"}`+"\n")
			}
			mustWrite(t, tp, "{}\n")
			// An hour ago: the answer must not depend on when it is asked.
			last := time.Now().Add(-time.Hour)
			for path, at := range map[string]time.Time{tp: last, storePathForTranscript(tp): last.Add(tc.written)} {
				if err := os.Chtimes(path, at, at); err != nil {
					t.Fatal(err)
				}
			}
			if got := conversationEnded(tp); got != tc.want {
				t.Errorf("conversationEnded = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("no store", func(t *testing.T) {
		if conversationEnded(filepath.Join(t.TempDir(), "brain", conv, ".system_generated", "logs", transcriptFilename)) {
			t.Error("a conversation without a store was called ended")
		}
	})
	t.Run("not a transcript", func(t *testing.T) {
		if conversationEnded("/elsewhere/notes.txt") {
			t.Error("a file that is no transcript was called ended")
		}
	})
	t.Run("a -wal file that cannot be looked at", func(t *testing.T) {
		tp := writeStore(t, t.TempDir(), conv, nil)
		// A link to itself: stat fails, and not because nothing is there.
		wal := storePathForTranscript(tp) + "-wal"
		if err := os.Symlink(wal, wal); err != nil {
			t.Fatal(err)
		}
		if conversationEnded(tp) {
			t.Error("a store whose -wal file cannot be looked at was called closed")
		}
	})
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
