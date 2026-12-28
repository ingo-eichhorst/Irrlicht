package kiroide

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/domain/agent"
)

// TestIsLiveKiroProcess exercises the real predicate DiscoverPID trusts a lease
// PID through: alive AND a Kiro IDE argv. A lease left by a crash can name a
// PID the OS has since given to an unrelated process.
func TestIsLiveKiroProcess(t *testing.T) {
	if pid := kirov3test.StartFakeHelper(t); !isLiveKiroProcess(pid) {
		t.Errorf("a live process with a Kiro IDE argv (pid %d): isLiveKiroProcess = false", pid)
	}
	if isLiveKiroProcess(os.Getpid()) {
		t.Error("the test binary itself (alive, no Kiro argv): isLiveKiroProcess = true")
	}
	if dead := kirov3test.ExitedPID(t); isLiveKiroProcess(dead) {
		t.Errorf("an exited process (pid %d): isLiveKiroProcess = true", dead)
	}
}

// ownerGoneCase is one chat of TestDiscoverPID_OwnerGone: what its lease, its
// transcript and the process the lease names look like, and whether they prove
// that its Kiro is gone.
type ownerGoneCase struct {
	name       string
	lease      *kirov3test.Lease // nil: none
	transcript time.Time         // mtime; zero: now
	argv       func(int) []string
	elsewhere  bool // not on macOS
	unread     bool // the transcript is not there
	want       bool
}

// setUp puts the chat in place, for the rest of t, and returns the path of its
// transcript.
func (tc ownerGoneCase) setUp(t *testing.T, now time.Time) string {
	t.Helper()
	origKnown, origArgv := kiroProcessesKnown, readArgv
	t.Cleanup(func() { kiroProcessesKnown, readArgv = origKnown, origArgv })
	kiroProcessesKnown = !tc.elsewhere
	if tc.argv != nil {
		readArgv = tc.argv
	}
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	transcript := filepath.Join(dir, kirov3.TranscriptFilename)
	if tc.transcript.IsZero() {
		tc.transcript = now
	}
	if err := os.Chtimes(transcript, tc.transcript, tc.transcript); err != nil {
		t.Fatal(err)
	}
	if tc.unread {
		if err := os.Remove(transcript); err != nil {
			t.Fatal(err)
		}
	}
	if tc.lease != nil {
		if tc.lease.ClientName == "" {
			tc.lease.ClientName = kirov3.ClientNameIDE
		}
		writeLease(t, home, dir, *tc.lease)
	}
	return transcript
}

// TestDiscoverPID_OwnerGone pins when a lease proves that the chat's Kiro is
// gone (#2192). The daemon removes the chat on that answer, so every row that
// wants false is a chat that may be alive. Real processes and lease files; only
// the unreadable and the renamed command line are put in place of the real one.
func TestDiscoverPID_OwnerGone(t *testing.T) {
	dead, other := kirov3test.ExitedPID(t), kirov3test.StartOtherProgram(t)
	argv := func(words ...string) func(int) []string { return func(int) []string { return words } }
	now := time.Now()
	for _, tc := range []ownerGoneCase{
		{name: "the process has ended", lease: &kirov3test.Lease{PID: dead}, want: true},
		{name: "its id is another program's", lease: &kirov3test.Lease{PID: other}, want: true},
		{name: "written just within two beats", lease: &kirov3test.Lease{PID: dead, Beat: now.Add(-2*kirov3.BeatInterval + time.Second)}, want: true},
		{name: "ended long ago", lease: &kirov3test.Lease{PID: dead, Beat: now.Add(-time.Hour)}, transcript: now.Add(-time.Hour), want: true},

		{name: "no lease"},
		{name: "a live Kiro", lease: &kirov3test.Lease{PID: kirov3test.StartFakeHelper(t)}},
		{name: "a lease of another client", lease: &kirov3test.Lease{PID: dead, ClientName: kirov3.ClientNameCLI}},
		{name: "a lease of another host", lease: &kirov3test.Lease{PID: dead, Host: "some-other-host"}},
		{name: "a lease without a process id", lease: &kirov3test.Lease{PID: 0}},
		{name: "written just after two beats", lease: &kirov3test.Lease{PID: dead, Beat: now.Add(-2*kirov3.BeatInterval - time.Second)}},
		{name: "a transcript that cannot be read", lease: &kirov3test.Lease{PID: dead}, unread: true},
		{name: "a command line that cannot be read", lease: &kirov3test.Lease{PID: other}, argv: argv()},
		{name: "a renamed Kiro", lease: &kirov3test.Lease{PID: other}, argv: argv("/Applications/Kiro 2.app/Contents/Frameworks/Kiro Helper (Plugin)")},
		{name: "another program, not on macOS", lease: &kirov3test.Lease{PID: other}, elsewhere: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transcript := tc.setUp(t, now)

			pid, err := DiscoverPID("", transcript, nil)
			if got := errors.Is(err, agent.ErrOwnerGone); got != tc.want {
				t.Fatalf("DiscoverPID = %d, %v; owner gone = %v, want %v", pid, err, got, tc.want)
			}
			if tc.want && pid != 0 || !tc.want && err != nil {
				t.Errorf("DiscoverPID = %d, %v; want a pid of 0 with ErrOwnerGone, and no other error", pid, err)
			}
		})
	}
}

// TestDiscoverPID_UnreadableLeaseProvesNothing: a lease cut short, as a read in
// the middle of Kiro's write sees it, and one that cannot be opened.
func TestDiscoverPID_UnreadableLeaseProvesNothing(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	transcript := filepath.Join(dir, kirov3.TranscriptFilename)
	writeLease(t, home, dir, kirov3test.Lease{ClientName: kirov3.ClientNameIDE, PID: kirov3test.ExitedPID(t)})
	if _, err := DiscoverPID("", transcript, nil); !errors.Is(err, agent.ErrOwnerGone) {
		t.Fatalf("control: the whole lease answers %v, want ErrOwnerGone", err)
	}
	lease := filepath.Join(home, kirov3.LeaseDirName, filepath.Base(dir)+".lease")
	whole, err := os.ReadFile(lease)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, lease, string(whole[:len(whole)-10]))
	if pid, err := DiscoverPID("", transcript, nil); pid != 0 || err != nil {
		t.Errorf("a lease cut short: DiscoverPID = %d, %v; want 0, nil", pid, err)
	}
	// A directory in its place fails the read for every user, root included.
	if err := os.Remove(lease); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lease, 0o755); err != nil {
		t.Fatal(err)
	}
	if pid, err := DiscoverPID("", transcript, nil); pid != 0 || err != nil {
		t.Errorf("a lease that cannot be read: DiscoverPID = %d, %v; want 0, nil", pid, err)
	}
}
