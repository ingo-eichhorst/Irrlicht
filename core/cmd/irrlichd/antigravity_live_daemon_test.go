//go:build darwin

package main

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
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
// out, with live stand-ins for the CLI process that have the files open which it
// has open, and read what the sessions API answers. They use no seam of the fix,
// so they also run on the commit before it. Darwin only: the host gate (#784)
// exists only there.

// The CLI's two names (#2330): its own, and the one Homebrew's cask gives it.
const (
	nativeAgy = "bin/agy"
	brewAgy   = "Caskroom/antigravity-cli/1.6.4/antigravity"
)

// agyConversation is one conversation in the test's HOME.
type agyConversation struct {
	id, project, transcript string
	store, lock             string
}

// startConversation is a conversation whose first prompt was sent age ago. Which
// process has its files open is startAgy's to say.
func startConversation(t *testing.T, home, project, id string, typed bool, age time.Duration) *agyConversation {
	t.Helper()
	c := newConversation(t, home, project, id)
	c.prompt(t, typed, age)
	return c
}

// newConversation writes what agy has on disk before the first transcript line:
// the presence lock, and the store with the folder in it and with a -wal file, as
// while the CLI runs.
func newConversation(t *testing.T, home, project, id string) *agyConversation {
	t.Helper()
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	logs := filepath.Join(root, "brain", id, ".system_generated", "logs")
	c := &agyConversation{
		id: id, project: project, transcript: filepath.Join(logs, "transcript.jsonl"),
		store: filepath.Join(root, "conversations", id+".db"),
		lock:  filepath.Join(root, "presence", id+".lock"),
	}
	for _, dir := range []string{logs, filepath.Dir(c.store), filepath.Dir(c.lock)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Written elsewhere and copied while it is open: the -wal file is there then,
	// and this test's process is not one that has the store open.
	written := filepath.Join(t.TempDir(), "store.db")
	db := openStore(t, written)
	if _, err := db.Exec(`CREATE TABLE gen_metadata (idx integer primary key, data blob, size integer);
		CREATE TABLE trajectory_metadata_blob (id text primary key, data blob)`); err != nil {
		t.Fatal(err)
	}
	folder := protoField1(protoField1([]byte("file://" + project))) // see storefolder.go
	if _, err := db.Exec(`INSERT INTO trajectory_metadata_blob VALUES ('main', ?)`, folder); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(written + suffix)
		if err != nil || len(data) == 0 {
			t.Fatalf("store%s: %d bytes, %v; a running agy's is not empty", suffix, len(data), err)
		}
		if err := os.WriteFile(c.store+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return c
}

// prompt writes the line of a prompt sent age ago. typed adds the history entry
// agy writes only for a prompt typed in its TUI, and like agy writes it first.
func (c *agyConversation) prompt(t *testing.T, typed bool, age time.Duration) {
	t.Helper()
	if typed {
		appendLine(t, filepath.Join(filepath.Dir(c.store), "..", "history.jsonl"),
			fmt.Sprintf(`{"display":"hi","workspace":%q,"conversationId":%q}`, c.project, c.id))
	}
	appendLine(t, c.transcript, fmt.Sprintf(
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}`,
		time.Now().Add(-age).UTC().Format(time.RFC3339)))
}

func openStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// protoField1 encodes data as protobuf field 1, length-delimited.
func protoField1(data []byte) []byte {
	return append(binary.AppendUvarint([]byte{0x0a}, uint64(len(data))), data...)
}

// end closes the store as agy does when it ends by itself or by a signal it can
// handle: SQLite then removes the -wal file.
func (c *agyConversation) end(t *testing.T) {
	t.Helper()
	db := openStore(t, c.store)
	if _, err := db.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.store + "-wal"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the closed store still has a -wal file (%v)", err)
	}
}

// onScreen is what an agy has open for the conversation it shows, and offScreen
// for one it showed until less than 30 s ago (see runsIn in the adapter).
func (c *agyConversation) onScreen() []string  { return []string{c.lock, c.store} }
func (c *agyConversation) offScreen() []string { return []string{c.store} }

// endAfterIdling is end for a conversation that sat idle first: agy had closed
// the store by itself, 30 s after the last transcript line.
func (c *agyConversation) endAfterIdling(t *testing.T) {
	t.Helper()
	c.end(t)
	closed := time.Now()
	for path, at := range map[string]time.Time{c.store: closed, c.transcript: closed.Add(-30 * time.Second)} {
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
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

// startAgy runs a stand-in for the CLI in project, with the files it has open for
// reading and writing, and returns its pid.
func startAgy(t *testing.T, project, name string, open ...string) int {
	t.Helper()
	cmd := agyCommand(t, project, name, open)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	closeOwn(cmd)
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// startOrphanedAgy is startAgy with the parent gone, so that the process's
// parent chain ends at launchd and names no terminal: what the host gate sees
// below zellij, screen or any program it does not know. As a child of this test
// it would have the chain of whoever runs the test.
func startOrphanedAgy(t *testing.T, project, name string, open ...string) int {
	t.Helper()
	cmd := agyCommand(t, project, name, open)
	sh := exec.Command("/bin/sh", append([]string{"-c", `"$@" >/dev/null 2>&1 & echo $!`, "sh"}, cmd.Args...)...)
	sh.Env, sh.Dir, sh.ExtraFiles = cmd.Env, project, cmd.ExtraFiles
	out, err := sh.Output()
	closeOwn(cmd)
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

// closeOwn closes this process's copies of the files a started stand-in has open.
func closeOwn(cmd *exec.Cmd) {
	for _, f := range cmd.ExtraFiles {
		_ = f.Close()
	}
}

func agyCommand(t *testing.T, project, name string, open []string) *exec.Cmd {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := fakeproc.Command(t, bin)
	cmd.Dir = project
	for _, path := range open {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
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

// watchedRow is the row of a session that must show the process pid and must not
// go away.
type watchedRow struct {
	id         string
	pid        int
	seen, gone bool
}

// look reads the row once and reports whether it shows pid.
func (r *watchedRow) look(t *testing.T, addr string) bool {
	t.Helper()
	got := rowPID(t, addr, r.id)
	if got == -1 {
		r.gone = r.gone || r.seen
		return false
	}
	r.seen = true
	return got == r.pid
}

// watchRows looks at the rows until all of them show their process, at most for
// timeout, and then for another 6 s.
func watchRows(t *testing.T, addr string, rows []*watchedRow, timeout, every time.Duration) {
	t.Helper()
	allBound := func() bool {
		bound := 0
		for _, r := range rows {
			if r.look(t, addr) {
				bound++
			}
		}
		return bound == len(rows)
	}
	pollUntil(t, timeout, every, allBound)
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		allBound()
	}
}

// hostGateRejected reports whether the daemon's log says that the host gate
// rejected the session.
func hostGateRejected(d *smokeDaemon, sessionID string) bool {
	log, _ := os.ReadFile(d.eventsLog())
	for _, line := range bytes.Split(log, []byte("\n")) {
		if bytes.Contains(line, []byte(sessionID)) && bytes.Contains(line, []byte("non-interactive host")) {
			return true
		}
	}
	return false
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

	rejected := newConversation(t, home, t.TempDir(), "11111111-2330-4000-8000-000000000001")
	startOrphanedAgy(t, rejected.project, nativeAgy, rejected.onScreen()...)
	rejected.prompt(t, true, 0)
	shown := newConversation(t, home, t.TempDir(), "11111111-2330-4000-8000-000000000002")
	pid := startOrphanedAgy(t, shown.project, brewAgy, shown.onScreen()...)
	shown.prompt(t, true, 0)

	t.Run("LOCK: a native agy is rejected", func(t *testing.T) {
		// The gate's own line, so that an absent row cannot come from a daemon
		// that has not looked yet.
		if !pollUntil(t, 15*time.Second, 50*time.Millisecond, func() bool { return hostGateRejected(d, rejected.id) }) {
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
		typed, killed     bool // the ended one
	}{
		{"an older conversation that ended", brewAgy, older, newer, false, false},
		{"a newer conversation that ended", nativeAgy, newer, older, false, false},
		{"a newer typed conversation that ended", brewAgy, newer, older, true, false},
		{"a newer conversation that was killed", brewAgy, newer, older, false, true}, // its -wal file stays
	} {
		project := t.TempDir()
		p := pair{
			name:  tc.name,
			ended: startConversation(t, home, project, fmt.Sprintf("22222222-2330-4000-8000-00000000000%d", i), tc.typed, tc.endedAge),
			live:  startConversation(t, home, project, fmt.Sprintf("33333333-2330-4000-8000-00000000000%d", i), false, tc.liveAge),
		}
		p.pid = startAgy(t, project, tc.bin, p.live.onScreen()...)
		if !tc.killed {
			p.ended.end(t)
		}
		seed(p.ended, session.StateWorking, 0, tc.endedAge)
		seed(p.live, session.StateReady, p.pid, tc.liveAge)
		pairs = append(pairs, p)
	}

	project := t.TempDir()
	before := startConversation(t, home, project, "44444444-2330-4000-8000-000000000000", false, older)
	after := startConversation(t, home, project, "55555555-2330-4000-8000-000000000000", true, newer)
	// The name main finds too, so that this holds there as well.
	pid := startAgy(t, project, nativeAgy, append(after.onScreen(), before.offScreen()...)...)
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
	reported := map[string]bool{}
	for time.Now().Before(deadline) && len(reported) < len(pairs) {
		for _, p := range pairs {
			live, ended := rowPID(t, d.addr, p.live.id), rowPID(t, d.addr, p.ended.id)
			if (live != p.pid || ended != 0) && !reported[p.name] {
				reported[p.name] = true
				t.Errorf("%s: pids live %d, ended %d; want %d and 0 (-1: no row)", p.name, live, ended, p.pid)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestEndedAgyConversationAfterAColdStart is the same defect without rows of an
// earlier daemon: at its first start, or when Antigravity is first allowed. The
// daemon then sees both conversations of a pair for the first time at about the
// same moment, the newest first, and looks them up in no fixed order. Hence
// several pairs of each kind; a rule that goes by who was seen first, or that
// is not asked again when the process is assigned, fails some of them.
func TestEndedAgyConversationAfterAColdStart(t *testing.T) {
	home, stateDir := agyDaemonDirs(t)
	const older, newer = time.Minute, 30 * time.Second
	type pair struct {
		name  string
		ended *agyConversation
		live  *watchedRow
	}
	var pairs []pair
	var liveRows []*watchedRow
	for i, tc := range []struct {
		name              string
		typed, idled      bool // the ended one
		endedAge, liveAge time.Duration
	}{
		{"an older conversation that ended", false, false, older, newer},
		{"an older conversation that ended after idling", true, true, older, newer},
		{"a newer conversation that ended", false, false, newer, older},
	} {
		for n := range 4 {
			project := t.TempDir()
			ended := startConversation(t, home, project, fmt.Sprintf("66666666-2330-4000-8000-0000000000%d%d", i, n), tc.typed, tc.endedAge)
			live := startConversation(t, home, project, fmt.Sprintf("77777777-2330-4000-8000-0000000000%d%d", i, n), true, tc.liveAge)
			liveRow := &watchedRow{id: live.id, pid: startAgy(t, project, brewAgy, live.onScreen()...)}
			if tc.idled {
				ended.endAfterIdling(t)
			} else {
				ended.end(t)
			}
			pairs = append(pairs, pair{name: fmt.Sprintf("%s, pair %d", tc.name, n), ended: ended, live: liveRow})
			liveRows = append(liveRows, liveRow)
		}
	}
	d := bootSmokeDaemonIn(t, buildIrrlichd(t), home, stateDir)
	defer d.shutdown(t)

	// The refresh that looks a process up for a working session runs every 5s.
	watchRows(t, d.addr, liveRows, 20*time.Second, 100*time.Millisecond)
	for _, p := range pairs {
		if pid := rowPID(t, d.addr, p.live.id); p.live.gone || pid != p.live.pid {
			t.Errorf("%s: live row deleted: %v, pid %d; want it kept with pid %d (ended row: pid %d)", p.name, p.live.gone, pid, p.live.pid, rowPID(t, d.addr, p.ended.id))
		}
	}
}

// TestResumedAgyConversationTakesTheProcessBack: in one running agy, conversation
// A, /new, conversation B, /resume A and a prompt. A is on the screen again and
// takes the process, and B's row goes, although A is the older one. The rows are
// those from before A's lookup. While a claim was judged by the conversations'
// first lines, A got no process and B kept it.
func TestResumedAgyConversationTakesTheProcessBack(t *testing.T) {
	home, stateDir := agyDaemonDirs(t)
	now := time.Now()
	type resumed struct {
		name string
		a, b *agyConversation
		pid  int
	}
	var all []resumed
	for i, tc := range []struct {
		name, bin string
		leftOpen  bool // B's store: /resume came less than 30 s after its last line
	}{
		{"native, soon after", nativeAgy, true},
		{"native, later", nativeAgy, false},
		{"Homebrew, soon after", brewAgy, true},
		{"Homebrew, later", brewAgy, false},
	} {
		project := t.TempDir()
		r := resumed{
			name: tc.name,
			a:    startConversation(t, home, project, fmt.Sprintf("88888888-2330-4000-8000-00000000000%d", i), true, time.Minute),
			b:    startConversation(t, home, project, fmt.Sprintf("99999999-2330-4000-8000-00000000000%d", i), true, 40*time.Second),
		}
		r.a.prompt(t, true, 0)
		open := r.a.onScreen()
		if tc.leftOpen {
			open = append(open, r.b.offScreen()...)
		} else {
			r.b.end(t)
		}
		r.pid = startAgy(t, project, tc.bin, open...)
		seedPersistedSession(t, stateDir, &session.SessionState{
			SessionID: r.a.id, Adapter: antigravity.AdapterName, State: session.StateWorking,
			TranscriptPath: r.a.transcript, CWD: project, FirstSeen: now.Unix(), UpdatedAt: now.Unix(),
		})
		seedPersistedSession(t, stateDir, &session.SessionState{
			SessionID: r.b.id, Adapter: antigravity.AdapterName, State: session.StateReady, PID: r.pid,
			TranscriptPath: r.b.transcript, CWD: project, FirstSeen: now.Unix() - 40, UpdatedAt: now.Unix(),
		})
		all = append(all, r)
	}
	d := bootSmokeDaemonIn(t, buildIrrlichd(t), home, stateDir)
	defer d.shutdown(t)

	// The refresh that looks a process up for a working session runs every 5s.
	deadline := time.Now().Add(20 * time.Second)
	for _, r := range all {
		if !pollUntil(t, time.Until(deadline), 50*time.Millisecond, func() bool {
			return rowPID(t, d.addr, r.a.id) == r.pid && rowPID(t, d.addr, r.b.id) == -1
		}) {
			t.Errorf("%s: pids resumed %d, left %d; want %d and no row (-1)", r.name, rowPID(t, d.addr, r.a.id), rowPID(t, d.addr, r.b.id), r.pid)
		}
	}
}

// TestTwoAgyStartedTogetherKeepTheirProcesses: two agy in one folder, started in
// the same second. Each row gets its own process and none is ever deleted. While
// the process was looked up by folder alone, both lookups named the same one and
// the second deleted the first one's row. Several pairs, because the lookups run
// in no fixed order. All under Homebrew's name: the host gate would judge a native
// one by whoever runs this test, and reject it where that is no terminal, as in CI.
func TestTwoAgyStartedTogetherKeepTheirProcesses(t *testing.T) {
	home, stateDir := agyDaemonDirs(t)
	d := bootSmokeDaemonIn(t, buildIrrlichd(t), home, stateDir)
	defer d.shutdown(t)
	var conversations []*agyConversation
	var rows []*watchedRow
	for i := range 4 {
		project := t.TempDir()
		for n := range 2 {
			c := newConversation(t, home, project, fmt.Sprintf("aaaaaaaa-2330-4000-8000-0000000000%d%d", i, n))
			conversations = append(conversations, c)
			rows = append(rows, &watchedRow{id: c.id, pid: startAgy(t, project, brewAgy, c.onScreen()...)})
		}
	}
	for _, c := range conversations {
		c.prompt(t, true, 0)
	}
	watchRows(t, d.addr, rows, 15*time.Second, 50*time.Millisecond)
	for i, r := range rows {
		if pid := rowPID(t, d.addr, r.id); r.gone || pid != r.pid {
			t.Errorf("pair %d: row deleted: %v, pid %d; want it kept with its own process %d", i/2, r.gone, pid, r.pid)
		}
	}
}
