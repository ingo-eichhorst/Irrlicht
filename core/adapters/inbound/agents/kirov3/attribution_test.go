package kirov3

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/kirov3test"
)

// writeLease leases the session in sessionDir to clientName.
func writeLease(t *testing.T, home, sessionDir, clientName string) {
	t.Helper()
	kirov3test.WriteLease(t, home, kirov3test.Lease{SessionID: filepath.Base(sessionDir), ClientName: clientName, PID: 4242})
}

// TestAttribution_PromptFallback_SessionStartLast attributes the two
// fixtures without a lease. In both, session_start is the LAST row — after
// the turn it introduces, as the real session wrote it — so a scan that
// stopped at the first turn boundary would never decide.
func TestAttribution_PromptFallback_SessionStartLast(t *testing.T) {
	home := kirov3test.CopyHome(t)
	a, leases := NewAttributor(), filepath.Join(home, LeaseDirName)
	if got := a.Client(leases, filepath.Join(home, cliSessionRel)); got != ClientCLI {
		t.Errorf("real kiro-cli session: Client = %v, want ClientCLI", got)
	}
	if got := a.Client(leases, filepath.Join(home, ideSessionRel)); got != ClientIDE {
		t.Errorf("IDE-prompt session: Client = %v, want ClientIDE", got)
	}
}

// TestAttribution_UndecidedUntilSessionStart: a session with no lease and no
// session_start row yet is unknown, and is decided once the row is appended —
// the scan resumes from where it stopped rather than giving up.
func TestAttribution_UndecidedUntilSessionStart(t *testing.T) {
	home := kirov3test.CopyHome(t)
	dir := filepath.Join(home, ideSessionRel)
	all := rows(t, dir)
	path := writeRows(t, dir, all[:7]) // everything but session_start
	a, leases := NewAttributor(), filepath.Join(home, LeaseDirName)
	if got := a.Client(leases, dir); got != ClientUnknown {
		t.Fatalf("before session_start: Client = %v, want ClientUnknown", got)
	}
	appendRows(t, path, all[7:])
	if got := a.Client(leases, dir); got != ClientIDE {
		t.Fatalf("after session_start: Client = %v, want ClientIDE", got)
	}
}

// TestAttribution_PartialLastLine: a session_start row still being written
// (no trailing newline yet) is not consumed, so it is read in full later.
func TestAttribution_PartialLastLine(t *testing.T) {
	home := kirov3test.CopyHome(t)
	dir := filepath.Join(home, ideSessionRel)
	all := rows(t, dir)
	last := all[7]
	path := filepath.Join(dir, TranscriptFilename)
	partial := []byte(strings.Join(all[:7], "\n") + "\n" + last[:len(last)/2])
	if err := os.WriteFile(path, partial, 0o644); err != nil {
		t.Fatal(err)
	}
	a, leases := NewAttributor(), filepath.Join(home, LeaseDirName)
	if got := a.Client(leases, dir); got != ClientUnknown {
		t.Fatalf("half-written session_start: Client = %v, want ClientUnknown", got)
	}
	if err := os.WriteFile(path, []byte(strings.Join(all, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := a.Client(leases, dir); got != ClientIDE {
		t.Fatalf("completed session_start: Client = %v, want ClientIDE", got)
	}
}

// TestAttribution_LeaseIsPrimary: an IDE lease decides before any
// session_start exists, and a lease naming another client is never overruled
// by an IDE prompt.
func TestAttribution_LeaseIsPrimary(t *testing.T) {
	home := kirov3test.CopyHome(t)
	dir := filepath.Join(home, ideSessionRel)
	writeRows(t, dir, rows(t, dir)[:2]) // user, turn_start: no session_start yet
	writeLease(t, home, dir, ClientNameIDE)
	if got := NewAttributor().Client(filepath.Join(home, LeaseDirName), dir); got != ClientIDE {
		t.Fatalf("IDE lease, no session_start: Client = %v, want ClientIDE", got)
	}

	for name, want := range map[string]Client{ClientNameCLI: ClientCLI, "another-client": ClientOther} {
		home = kirov3test.CopyHome(t)
		dir = filepath.Join(home, ideSessionRel)
		writeLease(t, home, dir, name)
		if got := NewAttributor().Client(filepath.Join(home, LeaseDirName), dir); got != want {
			t.Errorf("%s lease over an IDE prompt: Client = %v, want %v", name, got, want)
		}
	}
}

// TestAttribution_RealLeaseShape reads the lease captured from a running
// Kiro IDE 1.5.49.
func TestAttribution_RealLeaseShape(t *testing.T) {
	home := kirov3test.CopyHome(t)
	l := ReadLease(filepath.Join(home, LeaseDirName), filepath.Base(kirov3test.EmptySessionRel))
	if l == nil {
		t.Fatal("real lease did not parse")
	}
	if l.Beat.IsZero() {
		t.Error("the lease carries no last beat")
	}
	l.Beat = time.Time{}
	// Its host id is redacted, so it is no lease of this host.
	if want := (Lease{PID: 57826, ClientName: ClientNameIDE}); *l != want {
		t.Fatalf("lease = %+v, want the captured %+v", *l, want)
	}
}

func TestSameHost(t *testing.T) {
	for _, tc := range []struct {
		hostID, host string
		want         bool
	}{
		{"mac.local", "mac.local", true},
		{"other.local", "mac.local", false},
		{"", "mac.local", false},
		{"", "", false},
	} {
		if got := sameHost(tc.hostID, tc.host); got != tc.want {
			t.Errorf("sameHost(%q, %q) = %v, want %v", tc.hostID, tc.host, got, tc.want)
		}
	}
}

// TestAttribution_Sticky: a decided session keeps its client when the lease
// later disappears — Kiro removes leases on quit, and a session already
// shown must not go dark because of it.
func TestAttribution_Sticky(t *testing.T) {
	home := kirov3test.CopyHome(t)
	dir := filepath.Join(home, ideSessionRel)
	writeRows(t, dir, rows(t, dir)[:2])
	writeLease(t, home, dir, ClientNameIDE)
	a, leases := NewAttributor(), filepath.Join(home, LeaseDirName)
	if got := a.Client(leases, dir); got != ClientIDE {
		t.Fatalf("Client = %v, want ClientIDE", got)
	}
	if err := os.RemoveAll(filepath.Join(home, LeaseDirName)); err != nil {
		t.Fatal(err)
	}
	if got := a.Client(leases, dir); got != ClientIDE {
		t.Fatalf("after the lease went away: Client = %v, want ClientIDE", got)
	}
}

// sessionBlock is the end of a session_start row's prompt as Kiro IDE 1.7.76
// and kiro-cli 3.14.0 write it, after a line that names both products in both.
func sessionBlock(client string) string {
	return "Products: Kiro CLI, Kiro IDE.\n\n## Session\n\nClient: " + client + "\nSession ID: sess_x\n"
}

func TestClientFromPrompt(t *testing.T) {
	cases := map[string]Client{
		"You are Kiro, an agentic AI software engineer working inside the Kiro IDE.":       ClientIDE,
		"You are Kiro CLI, an agentic AI software engineer that runs in the command line.": ClientCLI,
		"You are a helpful assistant.":  ClientOther,
		sessionBlock("Kiro IDE"):        ClientIDE,
		sessionBlock("Kiro CLI"):        ClientCLI,
		sessionBlock("Kiro IDEAL"):      ClientOther,
		"Ask for Client: Kiro IDE here": ClientOther,
	}
	for prompt, want := range cases {
		if got := clientFromPrompt(prompt); got != want {
			t.Errorf("clientFromPrompt(%q) = %v, want %v", prompt, got, want)
		}
	}
}
