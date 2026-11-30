package kiroide

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// The fixture store is kirov3test's; its session constants say which
// sessions are real and which are synthesized.
const (
	cliSessionRel   = kirov3test.CLISessionRel
	emptySessionRel = kirov3test.EmptySessionRel
	ideSessionRel   = kirov3test.IDESessionRel
)

// kiroHome copies the fixture home into a temp dir, points KIRO_HOME at it,
// and returns it.
func kiroHome(t *testing.T) string {
	t.Helper()
	home := kirov3test.CopyHome(t)
	t.Setenv(kiroHomeEnvVar, home)
	return home
}

// writeFile creates path (and its parents) with body.
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeLease leases the session in sessionDir, under home, to clientName/pid.
func writeLease(t *testing.T, home, sessionDir string, l kirov3test.Lease) {
	t.Helper()
	l.SessionID = filepath.Base(sessionDir)
	kirov3test.WriteLease(t, home, l)
}

// truncateToFirstRows keeps the first n rows of a session's messages.jsonl.
func truncateToFirstRows(t *testing.T, sessionDir string, n int) {
	t.Helper()
	path := filepath.Join(sessionDir, kirov3.TranscriptFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) < n {
		t.Fatalf("fixture has %d rows, want at least %d", len(lines), n)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines[:n], "")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestV3SessionID_PathPinning is the path rule alone, reading nothing from
// disk. kiro-cli's v2 root (cli/) is nested inside this adapter's root, and
// the watcher hands every file in the tree to the extractor, so everything
// but a session's messages.jsonl must be refused here.
func TestV3SessionID_PathPinning(t *testing.T) {
	root := "/Users/x/.kiro/sessions"
	cases := []struct {
		path string
		want string
	}{
		{root + "/f54c48de88ec6a0d/sess_5e1f0513-0000-4000-8000-000000000513/messages.jsonl", "sess_5e1f0513-0000-4000-8000-000000000513"},
		{root + "/_global/sess_abc/messages.jsonl", "sess_abc"},
		// kiro-cli v2 transcripts and sidecars (kirocli's root, nested here).
		{root + "/cli/0c3e2f8a-1b2c-4d5e-8f90-123456789abc.jsonl", ""},
		{root + "/cli/0c3e2f8a-1b2c-4d5e-8f90-123456789abc.json", ""},
		{root + "/cli/sess_abc/messages.jsonl", ""},
		// Sub-executions belong to their session, not to a session of their own.
		{root + "/f54c48de88ec6a0d/sess_abc/sub-executions/exec-1.jsonl", ""},
		{root + "/f54c48de88ec6a0d/sess_abc/sub-executions/messages.jsonl", ""},
		// Sibling files and the per-workspace index.
		{root + "/f54c48de88ec6a0d/sess_abc/session.json", ""},
		{root + "/f54c48de88ec6a0d/sess_abc/publish.cursor", ""},
		{root + "/f54c48de88ec6a0d/.index/index.json", ""},
		{root + "/f54c48de88ec6a0d/.index/messages.jsonl", ""},
		// A launch-created session has session.json and no transcript.
		{root + "/" + emptySessionRel[len("sessions/"):] + "/session.json", ""},
		// Wrong depth or wrong names.
		{root + "/sess_abc/messages.jsonl", ""},
		{root + "/F54C48DE88EC6A0D/sess_abc/messages.jsonl", ""},
		{root + "/f54c48de88ec6a0/sess_abc/messages.jsonl", ""},
		{root + "/f54c48de88ec6a0d/abc/messages.jsonl", ""},
		{"messages.jsonl", ""},
	}
	for _, c := range cases {
		if got := v3SessionID(c.path); got != c.want {
			t.Errorf("v3SessionID(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

// TestSessionIDFromPath_ClaimsOnlyIDESessions runs the full extractor over
// the fixture store: the IDE session is claimed, the real kiro-cli V3
// session in the same store is not.
func TestSessionIDFromPath_ClaimsOnlyIDESessions(t *testing.T) {
	home := kiroHome(t)
	ide := filepath.Join(home, ideSessionRel, kirov3.TranscriptFilename)
	if got := sessionIDFromPath(ide); got != filepath.Base(filepath.Dir(ide)) {
		t.Errorf("IDE session: sessionIDFromPath = %q, want its directory name", got)
	}
	cli := filepath.Join(home, cliSessionRel, kirov3.TranscriptFilename)
	if got := sessionIDFromPath(cli); got != "" {
		t.Errorf("kiro-cli V3 session: sessionIDFromPath = %q, want \"\" (never claimed)", got)
	}
}

// TestSessionIDFromPath_LeaseClaimsBeforeSessionStart: a live chat has a lease
// from its first row, long before session_start is written, so the lease
// alone must be enough to claim it.
func TestSessionIDFromPath_LeaseClaimsBeforeSessionStart(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	truncateToFirstRows(t, dir, 2) // user, turn_start
	writeLease(t, home, dir, kirov3test.Lease{ClientName: kirov3.ClientNameIDE, PID: 4242})
	if got := sessionIDFromPath(filepath.Join(dir, kirov3.TranscriptFilename)); got != filepath.Base(dir) {
		t.Fatalf("leased session without session_start: sessionIDFromPath = %q, want %q", got, filepath.Base(dir))
	}
}

// TestSessionIDFromPath_NoEvidenceIsNotClaimed: no lease and no session_start
// row yet — not claimed, and not cached as a refusal (kirov3's attributor
// test covers the later claim).
func TestSessionIDFromPath_NoEvidenceIsNotClaimed(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	truncateToFirstRows(t, dir, 2)
	if got := sessionIDFromPath(filepath.Join(dir, kirov3.TranscriptFilename)); got != "" {
		t.Fatalf("session with no evidence: sessionIDFromPath = %q, want \"\"", got)
	}
}

// TestDiscoverPID_FromLease binds a session to its IDE lease's pid while that
// process is a live Kiro process, and to nothing otherwise.
func TestDiscoverPID_FromLease(t *testing.T) {
	live := map[int]bool{4242: true}
	orig := isLiveKiroProcess
	isLiveKiroProcess = func(pid int) bool { return live[pid] }
	t.Cleanup(func() { isLiveKiroProcess = orig })

	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	transcript := filepath.Join(dir, kirov3.TranscriptFilename)

	if pid, err := DiscoverPID("", transcript, nil); pid != 0 || err != nil {
		t.Fatalf("no lease: DiscoverPID = %d, %v; want 0, nil", pid, err)
	}
	writeLease(t, home, dir, kirov3test.Lease{ClientName: kirov3.ClientNameIDE, PID: 4242})
	if pid, _ := DiscoverPID("", transcript, nil); pid != 4242 {
		t.Fatalf("live IDE lease: DiscoverPID = %d, want 4242", pid)
	}
	writeLease(t, home, dir, kirov3test.Lease{ClientName: kirov3.ClientNameIDE, PID: 5353})
	if pid, _ := DiscoverPID("", transcript, nil); pid != 0 {
		t.Fatalf("lease naming a dead or non-Kiro pid: DiscoverPID = %d, want 0", pid)
	}
	writeLease(t, home, dir, kirov3test.Lease{ClientName: "kiro-cli", PID: 4242})
	if pid, _ := DiscoverPID("", transcript, nil); pid != 0 {
		t.Fatalf("non-IDE lease: DiscoverPID = %d, want 0", pid)
	}
}

// TestOwnsSharedPID: a root keeps a shared PID only while its own IDE lease
// names that PID.
func TestOwnsSharedPID(t *testing.T) {
	home := kiroHome(t)
	dir := filepath.Join(home, ideSessionRel)
	transcript := filepath.Join(dir, kirov3.TranscriptFilename)
	if OwnsSharedPID("", transcript, 4242) {
		t.Fatal("no lease: OwnsSharedPID = true")
	}
	writeLease(t, home, dir, kirov3test.Lease{ClientName: kirov3.ClientNameIDE, PID: 4242})
	if !OwnsSharedPID("", transcript, 4242) {
		t.Fatal("IDE lease naming 4242: OwnsSharedPID(4242) = false")
	}
	if OwnsSharedPID("", transcript, 5353) {
		t.Fatal("IDE lease naming 4242: OwnsSharedPID(5353) = true")
	}
	writeLease(t, home, dir, kirov3test.Lease{ClientName: "kiro-cli", PID: 4242})
	if OwnsSharedPID("", transcript, 4242) {
		t.Fatal("non-IDE lease: OwnsSharedPID = true")
	}
}

// TestParentSessionIDFromPath reads a subagent child's parent from
// session.json; the field names come from the 1.5.49 bundle's schema.
func TestParentSessionIDFromPath(t *testing.T) {
	home := kiroHome(t)
	child := filepath.Join(home, "sessions/f54c48de88ec6a0d/sess_child")
	writeFile(t, filepath.Join(child, "session.json"),
		`{"id":"sess_child","parentSessionId":"sess_parent","createdReason":"subagent"}`)
	if got := parentSessionIDFromPath(filepath.Join(child, kirov3.TranscriptFilename)); got != "sess_parent" {
		t.Errorf("subagent child: parent = %q, want sess_parent", got)
	}
	if got := parentSessionIDFromPath(filepath.Join(home, ideSessionRel, kirov3.TranscriptFilename)); got != "" {
		t.Errorf("top-level session: parent = %q, want \"\"", got)
	}
}

func TestSessionsDir(t *testing.T) {
	tests := []struct {
		env  string
		want string
	}{
		{"", defaultRootDir},
		{"/tmp/kiro-home", "/tmp/kiro-home/sessions"},
		{"relative/home", defaultRootDir},
	}
	for _, tc := range tests {
		t.Setenv(kiroHomeEnvVar, tc.env)
		if got := sessionsDir(); got != tc.want {
			t.Errorf("KIRO_HOME=%q: sessionsDir() = %q, want %q", tc.env, got, tc.want)
		}
	}
	t.Setenv(kiroHomeEnvVar, "/tmp/kiro-home")
	if got := leaseDir(); got != "/tmp/kiro-home/session-leases" {
		t.Errorf("leaseDir() = %q, want /tmp/kiro-home/session-leases", got)
	}
}

// TestProcessCmdRegex: the matcher binds Kiro IDE's main process only. The
// accepted and rejected command lines are the ones `ps` showed while Kiro IDE
// 1.5.49 ran (2026-11-30), with the user's paths replaced.
func TestProcessCmdRegex(t *testing.T) {
	for _, cmd := range []string{
		"/Applications/Kiro.app/Contents/MacOS/Kiro",
		"/Applications/Kiro.app/Contents/MacOS/Kiro /Users/user/project",
	} {
		if !processCmdRegex.MatchString(cmd) {
			t.Errorf("processCmdRegex rejected %q", cmd)
		}
	}
	for _, cmd := range []string{
		"/Applications/Kiro.app/Contents/Frameworks/Kiro Helper (Plugin).app/Contents/MacOS/Kiro Helper (Plugin) --type=utility",
		"/Applications/Kiro.app/Contents/Frameworks/Kiro Helper (Renderer).app/Contents/MacOS/Kiro Helper (Renderer) --type=renderer",
		"/Applications/Kiro.app/Contents/Frameworks/Kiro Helper.app/Contents/MacOS/Kiro Helper --type=gpu-process",
		"/Applications/Kiro CLI.app/Contents/MacOS/kiro-cli",
		"/Applications/Kiro.app/Contents/MacOS/Electron --remote-debugging-port=9222",
		"kiro-cli chat",
		"tail -f /Users/user/.kiro/sessions/f54c48de88ec6a0d/sess_abc/messages.jsonl",
	} {
		if processCmdRegex.MatchString(cmd) {
			t.Errorf("processCmdRegex accepted %q", cmd)
		}
	}
	if !isKiroMainArgv([]string{"/Applications/Kiro.app/Contents/MacOS/Kiro", "/Users/user/project"}) {
		t.Error("isKiroMainArgv rejected the main process")
	}
	if isKiroMainArgv(nil) {
		t.Error("isKiroMainArgv(nil) = true; an unreadable argv must not match")
	}
}

func TestAgent_Identity(t *testing.T) {
	a := Agent()
	if a.Identity.Name != AdapterName || a.Identity.DisplayName != "Kiro IDE" {
		t.Errorf("Identity = %q / %q", a.Identity.Name, a.Identity.DisplayName)
	}
	if a.Identity.IconSVGLight == "" || a.Identity.IconSVGDark == "" {
		t.Error("expected both light and dark icons")
	}
}

func TestAgent_Source_FilesUnderRoot(t *testing.T) {
	t.Setenv(kiroHomeEnvVar, "")
	src, ok := Agent().Source.(agent.FilesUnderRoot)
	if !ok {
		t.Fatalf("Source is %T, want FilesUnderRoot", Agent().Source)
	}
	if src.Dir != defaultRootDir {
		t.Errorf("Dir = %q, want %q", src.Dir, defaultRootDir)
	}
	if src.SessionIDFromPath == nil {
		t.Error("expected SessionIDFromPath")
	}
	if src.ParentSessionIDFromPath == nil {
		t.Error("expected ParentSessionIDFromPath")
	}
	if _, ok := src.Parser.(agent.JSONLineParser); !ok {
		t.Errorf("Parser is %T, want JSONLineParser", src.Parser)
	}
}

// TestAgent_ObserveOnly is a lock: Kiro IDE has no hook system the daemon
// uses, so the adapter declares one observe permission and no effects.
func TestAgent_ObserveOnly(t *testing.T) {
	a := Agent()
	if len(a.Permissions) != 1 {
		t.Fatalf("len(Permissions) = %d, want 1", len(a.Permissions))
	}
	p := a.Permissions[0]
	if p.Key != PermissionKeyTranscripts {
		t.Errorf("Key = %q, want %q", p.Key, PermissionKeyTranscripts)
	}
	if p.Kind != permission.KindObserve {
		t.Errorf("Kind = %v, want KindObserve", p.Kind)
	}
	if hasEffects := p.Apply != nil || p.Remove != nil; hasEffects {
		t.Error("observe permission must carry no Apply/Remove effects")
	}
	if p.Writes != nil {
		t.Error("observe permission must declare no Writes")
	}
}

// TestAgent_PermissionNamesItsReads: the consent copy names both trees the
// adapter reads.
func TestAgent_PermissionNamesItsReads(t *testing.T) {
	touches := Agent().Permissions[0].Touches
	for _, read := range []string{"~/.kiro/sessions/", "~/.kiro/session-leases/"} {
		if !strings.Contains(touches, read) {
			t.Errorf("Touches does not name %s: %q", read, touches)
		}
	}
}

// TestAgent_Process locks the process declaration the PID manager reads.
func TestAgent_Process(t *testing.T) {
	p := Agent().Process
	if _, ok := p.Match.(agent.CommandPattern); !ok {
		t.Errorf("Match is %T, want CommandPattern", p.Match)
	}
	declared := map[string]bool{
		"PIDForSession":   p.PIDForSession != nil,
		"SharedPIDOwner":  p.SharedPIDOwner != nil,
		"SessionHostArgv": p.SessionHostArgv != nil,
		"ReleasedPID":     p.ReleasedPID != nil,
		"LauncherPID":     p.LauncherPID != nil,
	}
	want := map[string]bool{
		"PIDForSession": true, "SharedPIDOwner": true, "SessionHostArgv": true,
		"ReleasedPID": false, "LauncherPID": false,
	}
	for name, w := range want {
		if declared[name] != w {
			t.Errorf("Process.%s declared = %v, want %v", name, declared[name], w)
		}
	}
}
