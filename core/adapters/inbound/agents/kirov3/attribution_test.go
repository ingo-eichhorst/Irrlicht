package kirov3

import (
	"os"
	"path/filepath"
	"testing"
)

// writeLease writes a lease naming clientName for the session in sessionDir.
func writeLease(t *testing.T, home, sessionDir, clientName string) {
	t.Helper()
	dir := filepath.Join(home, LeaseDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"v":1,"pid":4242,"parentPid":4241,"instanceId":"i","hostId":"<host>","acquiredAt":"2026-11-29T23:49:53.013Z","token":"<redacted>","clientName":"` + clientName + `"}`
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(sessionDir)+leaseSuffix), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAttribution_PromptFallback_SessionStartLast attributes the two
// fixtures without a lease. In both, session_start is the LAST row — after
// the turn it introduces, as the real session wrote it — so a scan that
// stopped at the first turn boundary would never decide.
func TestAttribution_PromptFallback_SessionStartLast(t *testing.T) {
	home := kiroHome(t)
	a := NewAttributor(filepath.Join(home, LeaseDirName))
	if got := a.Client(filepath.Join(home, cliSessionRel)); got != ClientCLI {
		t.Errorf("real kiro-cli session: Client = %v, want ClientCLI", got)
	}
	if got := a.Client(filepath.Join(home, ideSessionRel)); got != ClientIDE {
		t.Errorf("IDE-prompt session: Client = %v, want ClientIDE", got)
	}
}

// TestAttribution_UndecidedUntilSessionStart: a session with no lease and no
// session_start row yet is unknown, and is decided once the row is appended —
// the scan resumes from where it stopped rather than giving up.
func TestAttribution_UndecidedUntilSessionStart(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	all := rows(t, dir)
	path := writeRows(t, dir, all[:7]) // everything but session_start
	a := NewAttributor(filepath.Join(home, LeaseDirName))
	if got := a.Client(dir); got != ClientUnknown {
		t.Fatalf("before session_start: Client = %v, want ClientUnknown", got)
	}
	appendRows(t, path, all[7:])
	if got := a.Client(dir); got != ClientIDE {
		t.Fatalf("after session_start: Client = %v, want ClientIDE", got)
	}
}

// TestAttribution_PartialLastLine: a session_start row still being written
// (no trailing newline yet) is not consumed, so it is read in full later.
func TestAttribution_PartialLastLine(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	all := rows(t, dir)
	last := all[7]
	path := filepath.Join(dir, TranscriptFilename)
	partial := []byte(joinLines(all[:7]) + last[:len(last)/2])
	if err := os.WriteFile(path, partial, 0o644); err != nil {
		t.Fatal(err)
	}
	a := NewAttributor(filepath.Join(home, LeaseDirName))
	if got := a.Client(dir); got != ClientUnknown {
		t.Fatalf("half-written session_start: Client = %v, want ClientUnknown", got)
	}
	if err := os.WriteFile(path, []byte(joinLines(all)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := a.Client(dir); got != ClientIDE {
		t.Fatalf("completed session_start: Client = %v, want ClientIDE", got)
	}
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

// TestAttribution_LeaseIsPrimary: an IDE lease decides before any
// session_start exists, and a lease naming another client is never overruled
// by an IDE prompt.
func TestAttribution_LeaseIsPrimary(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	writeRows(t, dir, rows(t, dir)[:2]) // user, turn_start: no session_start yet
	writeLease(t, home, dir, ClientNameIDE)
	if got := NewAttributor(filepath.Join(home, LeaseDirName)).Client(dir); got != ClientIDE {
		t.Fatalf("IDE lease, no session_start: Client = %v, want ClientIDE", got)
	}

	home = kiroHome(t)
	dir = filepath.Join(home, ideSessionRel)
	writeLease(t, home, dir, "kiro-cli")
	if got := NewAttributor(filepath.Join(home, LeaseDirName)).Client(dir); got != ClientOther {
		t.Fatalf("non-IDE lease over an IDE prompt: Client = %v, want ClientOther", got)
	}
}

// TestAttribution_RealLeaseShape reads the lease captured from a running
// Kiro IDE 1.5.49.
func TestAttribution_RealLeaseShape(t *testing.T) {
	home := kiroHome(t)
	l := ReadLease(filepath.Join(home, LeaseDirName), filepath.Base(emptySessionRel))
	if l == nil {
		t.Fatal("real lease did not parse")
	}
	if l.ClientName != ClientNameIDE || l.PID != 57826 || l.ParentPID != 57475 {
		t.Fatalf("lease = %+v, want the captured kiro-ide / 57826 / 57475", *l)
	}
}

// TestAttribution_Sticky: a decided session keeps its client when the lease
// later disappears — Kiro removes leases on quit, and a session already
// shown must not go dark because of it.
func TestAttribution_Sticky(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	writeRows(t, dir, rows(t, dir)[:2])
	writeLease(t, home, dir, ClientNameIDE)
	a := NewAttributor(filepath.Join(home, LeaseDirName))
	if got := a.Client(dir); got != ClientIDE {
		t.Fatalf("Client = %v, want ClientIDE", got)
	}
	if err := os.RemoveAll(filepath.Join(home, LeaseDirName)); err != nil {
		t.Fatal(err)
	}
	if got := a.Client(dir); got != ClientIDE {
		t.Fatalf("after the lease went away: Client = %v, want ClientIDE", got)
	}
}

func TestClientFromPrompt(t *testing.T) {
	cases := map[string]Client{
		"You are Kiro, an agentic AI software engineer working inside the Kiro IDE.":       ClientIDE,
		"You are Kiro CLI, an agentic AI software engineer that runs in the command line.": ClientCLI,
		"You are a helpful assistant.": ClientOther,
	}
	for prompt, want := range cases {
		if got := ClientFromPrompt(prompt); got != want {
			t.Errorf("ClientFromPrompt(%q) = %v, want %v", prompt, got, want)
		}
	}
}
