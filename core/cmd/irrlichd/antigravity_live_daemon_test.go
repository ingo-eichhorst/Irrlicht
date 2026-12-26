//go:build darwin

package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver for database/sql

	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/fakeproc"
)

// These tests run a real irrlichd over a HOME laid out as agy 1.6.4 lays it
// out, with live stand-ins for the CLI process, and read what the sessions API
// answers. They use no seam of the fix, so they also run on the commit before
// it. Darwin only: the host gate (#784) exists only there.

// The CLI's two names (#2330): its own, and the one Homebrew's cask gives it.
const (
	nativeAgy = "bin/agy"
	brewAgy   = "Caskroom/antigravity-cli/1.6.4/antigravity"
)

// agyConversation is one conversation in the test's HOME.
type agyConversation struct {
	id, project, transcript string
	store                   *sql.DB // open while the conversation is
}

// startConversation writes what agy has on disk once a prompt was sent: the
// store, in WAL mode and held open as the running CLI holds it, and the prompt
// line. typed adds the history entry agy writes only for a prompt typed in its
// TUI, and like agy writes it before the transcript.
func startConversation(t *testing.T, home, project, id string, typed bool) *agyConversation {
	t.Helper()
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	logs := filepath.Join(root, "brain", id, ".system_generated", "logs")
	stores := filepath.Join(root, "conversations")
	for _, dir := range []string{logs, stores} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(stores, id+".db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE gen_metadata (idx integer primary key, data blob, size integer)`); err != nil {
		t.Fatal(err)
	}
	if typed {
		appendLine(t, filepath.Join(root, "history.jsonl"),
			fmt.Sprintf(`{"display":"hi","workspace":%q,"conversationId":%q}`, project, id))
	}
	c := &agyConversation{id: id, project: project, transcript: filepath.Join(logs, "transcript.jsonl"), store: db}
	appendLine(t, c.transcript, fmt.Sprintf(
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}`,
		time.Now().UTC().Format(time.RFC3339)))
	return c
}

// end closes the store as agy does when it ends by itself or by a signal it can
// handle: SQLite then removes the -wal file.
func (c *agyConversation) end(t *testing.T) {
	t.Helper()
	if err := c.store.Close(); err != nil {
		t.Fatal(err)
	}
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// startAgy runs a stand-in for the CLI in project and returns its pid.
func startAgy(t *testing.T, project, name string) int {
	t.Helper()
	cmd := agyCommand(t, project, name)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// startOrphanedAgy is startAgy with the parent gone, so that the process's
// parent chain ends at launchd and names no terminal: what the host gate sees
// below zellij, screen or any program it does not know. As a child of this test
// it would have the chain of whoever runs the test.
func startOrphanedAgy(t *testing.T, project, name string) int {
	t.Helper()
	cmd := agyCommand(t, project, name)
	sh := exec.Command("/bin/sh", append([]string{"-c", `"$@" >/dev/null 2>&1 & echo $!`, "sh"}, cmd.Args...)...)
	sh.Env, sh.Dir = cmd.Env, project
	out, err := sh.Output()
	if err != nil {
		t.Fatalf("start an orphan: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("orphan pid %q: %v", out, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !pollUntil(t, 10*time.Second, 20*time.Millisecond, func() bool {
		ppid, err := exec.Command("/bin/ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		return err == nil && strings.TrimSpace(string(ppid)) == "1"
	}) {
		t.Fatalf("pid %d was not reparented to launchd within 10s", pid)
	}
	return pid
}

func agyCommand(t *testing.T, project, name string) *exec.Cmd {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := fakeproc.Command(t, bin)
	cmd.Dir = project
	return cmd
}

// agyDaemonDirs returns the HOME and state dir for a daemon that may observe
// Antigravity and nothing else. The brain store exists before the daemon starts,
// as on a machine agy has run on: a daemon started without it did not see the
// conversations of this test within 15s.
func agyDaemonDirs(t *testing.T) (home, stateDir string) {
	t.Helper()
	home, stateDir = t.TempDir(), shortTempDir(t)
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli", "brain"), 0o755); err != nil {
		t.Fatal(err)
	}
	set := permission.Set{}
	set.Put(antigravity.AdapterName, antigravity.PermissionKeyTranscripts, permission.StateGranted)
	if err := filesystem.NewPermissionStore(stateDir).Save(set); err != nil {
		t.Fatal(err)
	}
	return home, stateDir
}

// rowPID is the pid the daemon reports for a session; -1 when it has no row.
func rowPID(t *testing.T, addr, sessionID string) int {
	t.Helper()
	row := liveSessionRow(t, addr, sessionID)
	if row == nil {
		return -1
	}
	pid, _ := row["pid"].(float64)
	return int(pid)
}

// TestAgyInAnUnlistedTerminal is the first defect of #2332's check. main finds
// no process for a Homebrew CLI, so the host gate never judges one and its
// session is shown in every terminal. The Homebrew row was red while the gate
// judged the process that binding finds.
//
// The native row is a LOCK: such a session is rejected on main too.
func TestAgyInAnUnlistedTerminal(t *testing.T) {
	home, stateDir := agyDaemonDirs(t)
	d := bootSmokeDaemonIn(t, buildIrrlichd(t), home, stateDir)
	defer d.shutdown(t)

	native := t.TempDir()
	startOrphanedAgy(t, native, nativeAgy)
	rejected := startConversation(t, home, native, "11111111-2330-4000-8000-000000000001", true)
	brew := t.TempDir()
	pid := startOrphanedAgy(t, brew, brewAgy)
	shown := startConversation(t, home, brew, "11111111-2330-4000-8000-000000000002", true)

	t.Run("LOCK: a native agy is rejected", func(t *testing.T) {
		// The gate's own line, so that an absent row cannot come from a daemon
		// that has not looked yet.
		var log []byte
		if !pollUntil(t, 15*time.Second, 50*time.Millisecond, func() bool {
			log, _ = os.ReadFile(d.eventsLog())
			for _, line := range bytes.Split(log, []byte("\n")) {
				if bytes.Contains(line, []byte(rejected.id)) && bytes.Contains(line, []byte("non-interactive host")) {
					return true
				}
			}
			return false
		}) {
			t.Fatalf("the host gate did not reject %s within 15s", rejected.id)
		}
		if got := rowPID(t, d.addr, rejected.id); got != -1 {
			t.Errorf("a rejected session has a row with pid %d", got)
		}
	})
	t.Run("a Homebrew agy keeps its row and shows its process", func(t *testing.T) {
		got := -1
		if !pollUntil(t, 15*time.Second, 50*time.Millisecond, func() bool {
			got = rowPID(t, d.addr, shown.id)
			return got == pid
		}) {
			t.Errorf("pid = %d after 15s, want %d (-1: the session has no row)", got, pid)
		}
	})
}

// TestEndedAgyConversationLeavesTheLiveOne is the second defect: a conversation
// that ended before its process was bound looked up the process of the live
// conversation in the same folder, got it as the only candidate, and the live
// row was deleted as the replaced one.
//
// Every pair starts from rows a previous daemon left, which fixes who was seen
// first and who holds the process. The last pair is a LOCK, and also shows that the
// daemon did look processes up while the others held still.
func TestEndedAgyConversationLeavesTheLiveOne(t *testing.T) {
	home, stateDir := agyDaemonDirs(t)
	seed := func(c *agyConversation, state string, pid int, age time.Duration) {
		seedPersistedSession(t, stateDir, &session.SessionState{
			SessionID: c.id, Adapter: antigravity.AdapterName, State: state, PID: pid,
			TranscriptPath: c.transcript, CWD: c.project,
			FirstSeen: time.Now().Add(-age).Unix(), UpdatedAt: time.Now().Unix(),
		})
	}
	const older, newer = time.Minute, 30 * time.Second

	type pair struct {
		name        string
		ended, live *agyConversation
		pid         int
	}
	var pairs []pair
	for i, tc := range []struct {
		name, bin         string
		endedAge, liveAge time.Duration
		typed             bool // the ended one
	}{
		{"an older conversation that ended", brewAgy, older, newer, false},
		{"a newer conversation that ended", nativeAgy, newer, older, false},
		{"a newer typed conversation that ended", brewAgy, newer, older, true},
	} {
		project := t.TempDir()
		p := pair{
			name:  tc.name,
			ended: startConversation(t, home, project, fmt.Sprintf("22222222-2330-4000-8000-00000000000%d", i), tc.typed),
			live:  startConversation(t, home, project, fmt.Sprintf("33333333-2330-4000-8000-00000000000%d", i), false),
			pid:   startAgy(t, project, tc.bin),
		}
		p.ended.end(t)
		seed(p.ended, session.StateWorking, 0, tc.endedAge)
		seed(p.live, session.StateReady, p.pid, tc.liveAge)
		pairs = append(pairs, p)
	}

	project := t.TempDir()
	before := startConversation(t, home, project, "44444444-2330-4000-8000-000000000000", false)
	after := startConversation(t, home, project, "55555555-2330-4000-8000-000000000000", true)
	pid := startAgy(t, project, brewAgy)
	seed(before, session.StateReady, pid, older)
	seed(after, session.StateWorking, 0, newer)

	d := bootSmokeDaemonIn(t, buildIrrlichd(t), home, stateDir)
	defer d.shutdown(t)

	t.Run("LOCK: a new conversation in the same process replaces the old one", func(t *testing.T) {
		if !pollUntil(t, 20*time.Second, 50*time.Millisecond, func() bool {
			return rowPID(t, d.addr, after.id) == pid && rowPID(t, d.addr, before.id) == -1
		}) {
			t.Fatalf("pids after 20s: new %d, old %d; want %d and no row", rowPID(t, d.addr, after.id), rowPID(t, d.addr, before.id), pid)
		}
	})
	// The refresh that looks a process up for a working session runs every 5s.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && !t.Failed() {
		for _, p := range pairs {
			if live, ended := rowPID(t, d.addr, p.live.id), rowPID(t, d.addr, p.ended.id); live != p.pid || ended != 0 {
				t.Errorf("%s: pids live %d, ended %d; want %d and 0 (-1: no row)", p.name, live, ended, p.pid)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}
