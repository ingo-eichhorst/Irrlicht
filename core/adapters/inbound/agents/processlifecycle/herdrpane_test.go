package processlifecycle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"irrlicht/core/domain/session"
	"irrlicht/core/internal/fakeherdr"
)

// startHerdr serves f on <dir>/<session>/herdr.sock and returns that path.
func startHerdr(t *testing.T, f *fakeherdr.Server, dir, sessionName string) string {
	t.Helper()
	sock := filepath.Join(dir, sessionName, "herdr.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatalf("mkdir session dir: %v", err)
	}
	f.Listen(t, sock)
	return sock
}

// shortTempDir returns a directory short enough to hold a unix socket path.
//
// Not t.TempDir(): a sockaddr_un's sun_path is 104 bytes on darwin, and
// t.TempDir() builds its path from the test's own name under a long
// /var/folders/... prefix, so a socket inside it fails to bind with EINVAL.
// The test name is exactly what makes it too long, so the limit is reached
// sooner the more descriptive the test is named.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "irrherdr")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// useSessionsDir points the production socket lookup at a fixture tree.
func useSessionsDir(t *testing.T, dir string) {
	t.Helper()
	prev := herdrSessionsDirFn
	herdrSessionsDirFn = func() string { return dir }
	t.Cleanup(func() { herdrSessionsDirFn = prev })
}

// #1934's defect test. Before adoptHerdrPane existed this returned no pane for
// a process whose environment could not be read, which is the whole bug.
func TestHerdrPaneForPIDResolvesByExactPID(t *testing.T) {
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		"w1:p1": {CWD: "/work/a", ForegroundCWD: "/work/a", ShellPID: 100, Foreground: []int{101}},
		"w1:p2": {CWD: "/work/b", ForegroundCWD: "/work/b", ShellPID: 200, Foreground: []int{201}},
	}}
	sock := startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	pane, gotSock, probed := herdrPaneForPID(context.Background(), 201, "/work/b")
	if !probed {
		t.Fatal("probed=false, but the fake socket answered")
	}
	if pane != "w1:p2" {
		t.Errorf("pane = %q, want w1:p2", pane)
	}
	if gotSock != sock {
		t.Errorf("socket = %q, want %q", gotSock, sock)
	}
}

// The pane must be decided by pid, never by the working directory used to
// narrow candidates. Two sessions in one directory is the case that made
// cwd-based correlation unusable in the first place.
func TestHerdrPaneForPIDDoesNotGuessFromCWD(t *testing.T) {
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		"w2:p1": {CWD: "/shared", ForegroundCWD: "/shared", ShellPID: 300, Foreground: []int{301}},
		"w2:p2": {CWD: "/shared", ForegroundCWD: "/shared", ShellPID: 400, Foreground: []int{401}},
	}}
	startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	for pid, want := range map[int]string{301: "w2:p1", 401: "w2:p2"} {
		pane, _, probed := herdrPaneForPID(context.Background(), pid, "/shared")
		if !probed {
			t.Fatalf("pid %d: probed=false", pid)
		}
		if pane != want {
			t.Errorf("pid %d resolved to %q, want %q", pid, pane, want)
		}
	}
}

// A pane whose agent has exited still belongs to the session observed in that
// instant, so the shell pid counts as a match.
func TestHerdrPaneForPIDMatchesTheShell(t *testing.T) {
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		"w3:p1": {CWD: "/work", ForegroundCWD: "/work", ShellPID: 500, Foreground: nil},
	}}
	startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	pane, _, probed := herdrPaneForPID(context.Background(), 500, "/work")
	if !probed || pane != "w3:p1" {
		t.Errorf("pane=%q probed=%v, want w3:p1 true", pane, probed)
	}
}

// "Nothing answered" and "answered, no match" must not look alike: the first is
// not evidence that the process has no pane. This is #1485's distinction, which
// this file inherits because the same consumers overwrite a known launcher.
func TestHerdrPaneForPIDUnansweredSocketIsNotEvidence(t *testing.T) {
	dir := shortTempDir(t)
	sessionDir := filepath.Join(dir, "dead")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// A socket file with nothing listening — what a stopped herdr leaves.
	if err := os.WriteFile(filepath.Join(sessionDir, "herdr.sock"), nil, 0o600); err != nil {
		t.Fatalf("write stale socket: %v", err)
	}
	useSessionsDir(t, dir)

	pane, _, probed := herdrPaneForPID(context.Background(), 999, "/work")
	if pane != "" {
		t.Errorf("pane = %q, want empty", pane)
	}
	if probed {
		t.Error("probed = true, but no socket answered — a failed probe is not evidence of absence")
	}
}

// A session that answered and genuinely has no pane must report probed=true,
// because that IS evidence, unlike the case above.
func TestHerdrPaneForPIDAnsweredWithNoMatchIsEvidence(t *testing.T) {
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		"w4:p1": {CWD: "/work", ForegroundCWD: "/work", ShellPID: 600, Foreground: []int{601}},
	}}
	startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	pane, _, probed := herdrPaneForPID(context.Background(), 77777, "/work")
	if pane != "" {
		t.Errorf("pane = %q, want empty", pane)
	}
	if !probed {
		t.Error("probed = false, but the socket answered — that is evidence of absence")
	}
}

// The cwd filter is what keeps the cost of this bounded. Without it every pane
// on the server would be asked for its process list.
func TestHerdrPaneForPIDAsksOnlyAboutMatchingDirectories(t *testing.T) {
	dir := shortTempDir(t)
	panes := map[string]fakeherdr.Pane{}
	for i := range 12 {
		id := string(rune('a'+i)) + ":p1"
		panes[id] = fakeherdr.Pane{CWD: "/elsewhere", ForegroundCWD: "/elsewhere", ShellPID: 1000 + i, Foreground: []int{2000 + i}}
	}
	panes["z:p1"] = fakeherdr.Pane{CWD: "/target", ForegroundCWD: "/target", ShellPID: 900, Foreground: []int{901}}
	f := &fakeherdr.Server{Panes: panes}
	startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	pane, _, _ := herdrPaneForPID(context.Background(), 901, "/target")
	if pane != "z:p1" {
		t.Fatalf("pane = %q, want z:p1", pane)
	}
	if got := f.Calls("pane.process_info"); got != 1 {
		t.Errorf("pane.process_info called %d times, want 1 — the cwd filter should have excluded the other 12 panes", got)
	}
}

// Many panes in one directory, with the agent in the newest: the filter cannot
// narrow them, and pane.list names the newest last (#2374).
func TestHerdrPaneForPIDFindsTheNewestOfManyPanesInOneDirectory(t *testing.T) {
	dir := shortTempDir(t)
	panes := map[string]fakeherdr.Pane{}
	for i := range 20 {
		panes[fmt.Sprintf("w1:p%02d", i)] = fakeherdr.Pane{CWD: "/work", ForegroundCWD: "/work", ShellPID: 1000 + i, Foreground: []int{2000 + i}}
	}
	f := &fakeherdr.Server{Panes: panes}
	startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	if pane, _, _ := herdrPaneForPID(context.Background(), 2019, "/work"); pane != "w1:p19" {
		t.Errorf("pane = %q, want w1:p19, the newest of 20 panes in one directory", pane)
	}
	if got := f.Calls("pane.process_info"); got != 1 {
		t.Errorf("%d panes asked, want 1: the newest is asked first", got)
	}
}

// The environment is the more direct evidence, so a launcher that already
// carries a pane must not be second-guessed — and must cost nothing.
func TestAdoptHerdrPaneLeavesAKnownPaneAlone(t *testing.T) {
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		"w5:p1": {CWD: "/work", ForegroundCWD: "/work", ShellPID: 700, Foreground: []int{701}},
	}}
	startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)

	l := &session.Launcher{HerdrPaneID: "from:env", HerdrSocketPath: "/env/sock"}
	adoptHerdrPane(l, 701)

	if l.HerdrPaneID != "from:env" || l.HerdrSocketPath != "/env/sock" {
		t.Errorf("launcher was overwritten: %+v", l)
	}
	if got := f.Calls("pane.list"); got != 0 {
		t.Errorf("pane.list called %d times for a launcher that already had a pane, want 0", got)
	}
}

// The liveness sweep reads a pane's launcher again every few seconds. The scan
// is for the first read only, and a tmux pane is not looked for at all.
func TestAdoptHerdrPaneScansOnce(t *testing.T) {
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		"w5:p1": {CWD: "/work", ForegroundCWD: "/work", ShellPID: 700, Foreground: []int{deadPID}},
	}}
	sock := startHerdr(t, f, dir, "factory")
	useSessionsDir(t, dir)
	t.Cleanup(func() { forgetHerdrPane(deadPID) })

	adoptHerdrPane(&session.Launcher{TmuxPane: "%1"}, deadPID)
	if got := f.Calls("pane.list"); got != 0 {
		t.Errorf("pane.list called %d times for a tmux pane, want 0", got)
	}
	for range 3 {
		l := &session.Launcher{}
		adoptHerdrPane(l, deadPID)
		if l.HerdrPaneID != "w5:p1" || l.HerdrSocketPath != sock {
			t.Fatalf("launcher = %+v, want pane w5:p1 on %s", l, sock)
		}
	}
	if got := f.Calls("pane.list"); got != 1 {
		t.Errorf("pane.list called %d times over 3 reads, want 1", got)
	}
}

func TestAdoptHerdrPaneTolerNilLauncher(t *testing.T) {
	useSessionsDir(t, shortTempDir(t))
	adoptHerdrPane(nil, 1) // must not panic
}

// Irrlicht offers the accounts permission (#2374) only where herdr is. A server
// has its socket in its session's directory, and the default one beside them.
func TestHerdrInstalled(t *testing.T) {
	for _, tc := range []struct {
		name, socket string
		want         bool
	}{
		{"nothing of herdr's", "", false},
		{"a named session", "sessions/work/herdr.sock", true},
		{"the default session", "herdr.sock", true},
		{"a session directory without a socket", "sessions/work/other", false},
	} {
		home := t.TempDir()
		prev := herdrSessionsDirFn
		herdrSessionsDirFn = func() string { return filepath.Join(home, "sessions") }
		if tc.socket != "" {
			path := filepath.Join(home, tc.socket)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := HerdrInstalled(); got != tc.want {
			t.Errorf("%s: HerdrInstalled = %v, want %v", tc.name, got, tc.want)
		}
		herdrSessionsDirFn = func() string { return "" }
		if HerdrInstalled() {
			t.Errorf("%s: installed without a home directory", tc.name)
		}
		herdrSessionsDirFn = prev
	}
}
