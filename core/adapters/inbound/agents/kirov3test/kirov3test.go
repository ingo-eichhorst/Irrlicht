// Package kirov3test holds the test fixtures the kirov3, kiroide and services
// tests share: a copy of the fixture Kiro home, a lease writer, and a live
// stand-in for Kiro IDE's extension host. It does not import kirov3, so kirov3's
// own in-package tests can use it without an import cycle.
package kirov3test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/internal/fakeproc"
)

// Session directories in the fixture home, relative to it. kirov3's
// testdata/kirohome is laid out as a Kiro home directory. Public repository,
// so every local path was replaced and the 11.8k-character session_start
// system prompt was trimmed to its first sentence.
//
//   - CLISessionRel: REAL. The only V3 session ever observed with rows,
//     written by `kiro-cli --v3` on 2026-07-15 (8 rows: user, turn_start,
//     assistant, session_metadata, usage_summary, session_event, turn_end,
//     session_start).
//   - EmptySessionRel: REAL. A session Kiro IDE 1.5.49 created on launch
//     (2026-11-30): session.json, no messages.jsonl. Its lease, under
//     session-leases/, is the one Kiro IDE held while it ran; token and host
//     id redacted.
//   - IDESessionRel: SYNTHESIZED, before any IDE chat had been observed (no
//     Kiro sign-in at the time; the real IDE rows are the approval sessions
//     below). The real CLI rows re-keyed to a new id, with the IDE
//     system-prompt sentence from the 1.5.49 extension bundle; its
//     session.json carries a "_fixture" note saying so.
//
// The workspace-hash directory names are sha256(workspace path)[:16] of the
// replacement paths, the rule checked against both real directories.
const (
	CLISessionRel   = "sessions/03a978027c5dc65f/sess_2ddd0b2b-37be-451c-b05a-d0d64be12d6c"
	EmptySessionRel = "sessions/f54c48de88ec6a0d/sess_cb09459b-195e-44f1-9272-7e3a8139e06f"
	IDESessionRel   = "sessions/f54c48de88ec6a0d/sess_5e1f0513-0000-4000-8000-000000000513"
)

// Tool-approval sessions, one directory each under kirov3's
// testdata/approval/. REAL: written by Kiro IDE in a live acceptance run on
// 2026-11-30, Supervised mode, each turn asking to approve one shell command.
// They were copied from ~/.kiro/sessions/ while the approval was pending and
// again after the turn ended, then anonymized for this public repository: the
// workspace path became /Users/user/project and the agent_note and
// session_start content was trimmed to a stub. Each directory holds the full
// messages.jsonl, session.json as it stood after the turn, and
// DuringWaitMetaFilename.
//
//   - ApprovalAccept: Kiro IDE 1.5.49, two turns. The second asked for
//     approval and the user allowed it (interaction_resolved outcome
//     selected, selectedOption accept).
//   - ApprovalDeny: Kiro IDE 1.6.2, denied (selectedOption reject).
//   - ApprovalCancel: Kiro IDE 1.6.2, the turn cancelled while the approval
//     was pending (outcome cancelled, then turn_end stopReason cancelled).
const (
	ApprovalAccept = "accept"
	ApprovalDeny   = "deny"
	ApprovalCancel = "cancel"
)

// DuringWaitMetaFilename is the copy of session.json taken while the approval
// was pending. Its status is in_progress in all three sessions; the
// session.json taken after the turn says idle.
const DuringWaitMetaFilename = "session.during-wait.json"

// approvalFiles is what every approval directory must hold.
var approvalFiles = []string{"messages.jsonl", "session.json", DuringWaitMetaFilename}

// fixtureFiles is how many files the fixture home holds; CopyHome fails when
// it copied fewer, so a missing tree is loud rather than an empty home.
const fixtureFiles = 6

// testdataDir returns kirov3's testdata directory.
func testdataDir(t testing.TB) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("kirov3test: cannot locate kirov3's testdata")
	}
	return filepath.Join(filepath.Dir(here), "..", "kirov3", "testdata")
}

// CopyApproval copies one tool-approval session (ApprovalAccept, ApprovalDeny
// or ApprovalCancel) into a temp dir and returns it. It fails when a file the
// directory must hold did not arrive, so a missing fixture is loud.
func CopyApproval(t testing.TB, ending string) string {
	t.Helper()
	dst := t.TempDir()
	if err := os.CopyFS(dst, os.DirFS(filepath.Join(testdataDir(t), "approval", ending))); err != nil {
		t.Fatal(err)
	}
	for _, name := range approvalFiles {
		if _, err := os.Stat(filepath.Join(dst, name)); err != nil {
			t.Fatalf("approval fixture %q: %v", ending, err)
		}
	}
	return dst
}

// CopyHome copies the fixture Kiro home into a temp dir, so a test can add or
// rewrite files, and returns its path.
func CopyHome(t testing.TB) string {
	t.Helper()
	src := filepath.Join(testdataDir(t), "kirohome")
	dst := t.TempDir()
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	copied := 0
	_ = filepath.WalkDir(dst, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			copied++
		}
		return err
	})
	if copied < fixtureFiles {
		t.Fatalf("copied %d fixture files from %s, want at least %d; the fixture tree is missing", copied, src, fixtureFiles)
	}
	return dst
}

// Lease is what a test lease names.
type Lease struct {
	SessionID  string
	ClientName string
	PID        int
	// Host is the host id; "" is this host's name, which is what Kiro writes.
	Host string
	// Beat is the lease file's mtime; the zero value leaves it at now.
	Beat time.Time
}

// WriteLease writes l under home's session-leases directory in the shape
// Kiro IDE 1.5.49 wrote it (token redacted), replacing an earlier one.
func WriteLease(t testing.TB, home string, l Lease) {
	t.Helper()
	if l.Host == "" {
		host, err := os.Hostname()
		if err != nil {
			t.Fatal(err)
		}
		l.Host = host
	}
	dir := filepath.Join(home, "session-leases")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"v":1,"pid":` + strconv.Itoa(l.PID) + `,"parentPid":1,"instanceId":"i","hostId":"` + l.Host + `",` +
		`"acquiredAt":"2026-11-29T23:49:53.013Z","token":"<redacted>","clientName":"` + l.ClientName + `"}`
	path := filepath.Join(dir, l.SessionID+".lease")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if !l.Beat.IsZero() {
		if err := os.Chtimes(path, l.Beat, l.Beat); err != nil {
			t.Fatal(err)
		}
	}
}

// commandLimit bounds a system program a test starts, also when the test does
// not get to end it.
const commandLimit = 60 * time.Second

func command(t testing.TB, name string, args ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), commandLimit)
	t.Cleanup(cancel)
	return exec.CommandContext(ctx, name, args...)
}

// ExitedPID returns the id of a process that has run and exited.
func ExitedPID(t testing.TB) int {
	t.Helper()
	cmd := command(t, "true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// StartOtherProgram starts a live program that is no Kiro and returns its pid:
// the process an old lease names once the OS has reused its id. It is the
// system sleep under its own name, because the test binary's path or flags can
// carry the word kiro. It returns once the process table reports its argv.
func StartOtherProgram(t testing.TB) int {
	t.Helper()
	cmd := command(t, "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	awaitArgv(t, cmd.Process.Pid, "sleep")
	return cmd.Process.Pid
}

// fakeHelperDeadline bounds the wait for a started process's argv to read back.
const fakeHelperDeadline = 5 * time.Second

// StartFakeHelper starts a live stand-in under a path shaped like Kiro IDE's
// extension host (…/Kiro.app/Contents/Frameworks/Kiro Helper (Plugin).app/…,
// the shape `ps` showed holding the leases on 1.5.49) and returns its pid once
// the process table reports that argv, polled to a deadline.
func StartFakeHelper(t testing.TB) int {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "Kiro.app", "Contents", "Frameworks",
		"Kiro Helper (Plugin).app", "Contents", "MacOS", "Kiro Helper (Plugin)")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := fakeproc.Command(t, bin)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	awaitArgv(t, cmd.Process.Pid, "/Kiro.app/Contents/")
	return cmd.Process.Pid
}

// awaitArgv polls the process table until pid's program name contains want.
func awaitArgv(t testing.TB, pid int, want string) {
	t.Helper()
	start := time.Now()
	for {
		argv := processlifecycle.ReadArgv(pid)
		if len(argv) > 0 && strings.Contains(argv[0], want) {
			return
		}
		if time.Since(start) > fakeHelperDeadline {
			t.Fatalf("after %v the argv of pid %d reads %q, want %q in its first word",
				time.Since(start).Round(time.Millisecond), pid, argv, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
