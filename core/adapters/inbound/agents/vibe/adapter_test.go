package vibe

import (
	"path/filepath"
	"runtime"
	"testing"

	"irrlicht/core/domain/agent"
)

// TestSessionsDir pins the $VIBE_HOME seam. Upstream honors the override in
// source (v2.19.1, vibe/core/paths/_vibe_home.py) though not in its docs, so
// a hardcoded root would make every session of a $VIBE_HOME user invisible.
// Absolute-only, matching the sibling adapters: irrlicht performs no shell
// expansion, so a relative or "~"-prefixed value is logged and ignored.
//
// Both $HOME and the $VIBE_HOME values are pinned to empty temp dirs, because
// sessionsDir now reads $VIBE_HOME/config.toml rather than only an env var:
// a real ~/.vibe/config.toml (every Vibe install has one) or a stray
// config.toml under a hardcoded scratch path would otherwise supply a save_dir
// where these cases expect the plain path arithmetic — green in CI, red on a
// developer's machine.
func TestSessionsDir(t *testing.T) {
	// An empty temp dir stands in for $VIBE_HOME, so no case names a real
	// filesystem path that could hold a config.toml.
	vibeHome := t.TempDir()
	tests := []struct {
		name string
		env  string
		want string
	}{
		{"empty falls back to default", "", defaultRootDir},
		{"absolute override produces $VIBE_HOME/logs/session", vibeHome, filepath.Join(vibeHome, "logs", "session")},
		{"trailing slash is cleaned", vibeHome + "/", filepath.Join(vibeHome, "logs", "session")},
		{"relative override is rejected (falls back to default)", "relative/home", defaultRootDir},
		{"tilde-prefixed override is rejected (no shell expansion)", "~/custom", defaultRootDir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv(vibeHomeEnvVar, tc.env)
			if got := sessionsDir(); got != tc.want {
				t.Errorf("sessionsDir() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSessionsDir_SaveDirOverridesRoot pins upstream's precedence: a set
// [session_logging].save_dir REPLACES the session root rather than layering
// under $VIBE_HOME (v2.19.1, vibe/core/config/models.py:58-63), so it must
// outrank both the env override and the default. Issue #1115: without this,
// a user who edits the key — which Vibe writes into every config on first run
// — has every session silently invisible.
func TestSessionsDir_SaveDirOverridesRoot(t *testing.T) {
	t.Run("save_dir beats $VIBE_HOME", func(t *testing.T) {
		setVibeHome(t, "[session_logging]\nsave_dir = \"/srv/vibe-logs\"\n")

		if got := sessionsDir(); got != "/srv/vibe-logs" {
			t.Errorf("sessionsDir() = %q, want %q", got, "/srv/vibe-logs")
		}
	})

	// No save_dir to apply ⇒ the env override still decides. The reasons a
	// save_dir yields nothing (unset, unresolvable, absent config) are pinned
	// on configuredSaveDir itself; this only pins the composition.
	t.Run("no usable save_dir leaves $VIBE_HOME/logs/session", func(t *testing.T) {
		home := setVibeHome(t, "[session_logging]\nenabled = true\n")

		want := filepath.Join(home, "logs", "session")
		if got := sessionsDir(); got != want {
			t.Errorf("sessionsDir() = %q, want %q", got, want)
		}
	})
}

func TestAgent_Identity(t *testing.T) {
	a := Agent()
	if a.Identity.Name != AdapterName {
		t.Errorf("Name = %q, want %q", a.Identity.Name, AdapterName)
	}
	if a.Identity.DisplayName != "Mistral Vibe" {
		t.Errorf("DisplayName = %q", a.Identity.DisplayName)
	}
	if a.Identity.IconSVGLight == "" || a.Identity.IconSVGDark == "" {
		t.Error("expected both light and dark icons")
	}
}

func TestAgent_Source_FilesUnderRoot(t *testing.T) {
	// Pin the default root explicitly: the resolver reads both $VIBE_HOME and
	// $VIBE_HOME/config.toml, so the developer's own env and config would
	// otherwise leak into this assertion.
	t.Setenv("HOME", t.TempDir())
	t.Setenv(vibeHomeEnvVar, "")

	src, ok := Agent().Source.(agent.FilesUnderRoot)
	if !ok {
		t.Fatalf("Source is %T, want FilesUnderRoot", Agent().Source)
	}
	// The root is resolved lazily, at watcher-build time (post-consent), so it
	// arrives via DirFunc rather than the static Dir — Agent() must not read
	// config.toml while the transcripts permission is still pending.
	if src.Dir != "" {
		t.Errorf("Dir = %q, want \"\" (root resolves through DirFunc)", src.Dir)
	}
	if src.DirFunc == nil {
		t.Fatal("expected DirFunc (root depends on config.toml, which may only be read post-consent)")
	}
	if got := src.RootDirFor(runtime.GOOS); got != defaultRootDir {
		t.Errorf("RootDirFor() = %q, want %q", got, defaultRootDir)
	}
	if src.SessionIDFromPath == nil {
		t.Error("expected SessionIDFromPath (filename is the constant messages.jsonl)")
	}
	if _, ok := src.Parser.(agent.JSONLineParser); !ok {
		t.Errorf("Parser is %T, want JSONLineParser", src.Parser)
	}
}

func TestAgent_Process_CommandPattern(t *testing.T) {
	// Vibe is a Python console-script, so it must match on the command line,
	// not an exact process name.
	if _, ok := Agent().Process.Match.(agent.CommandPattern); !ok {
		t.Errorf("Match is %T, want CommandPattern", Agent().Process.Match)
	}
	if Agent().Process.PIDForSession == nil {
		t.Error("expected PIDForSession")
	}
}

func TestSessionIDFromPath(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/Users/x/.vibe/logs/session/session_20260706_101952_48e134e3/messages.jsonl", "session_20260706_101952_48e134e3"},
		{"/Users/x/.vibe/logs/session/session_abc/meta.json", ""}, // sidecar rejected
		{"/Users/x/.vibe/logs/session/session_abc/other.jsonl", ""},
		{"messages.jsonl", ""}, // no parent dir
	}
	for _, c := range cases {
		if got := sessionIDFromPath(c.path); got != c.want {
			t.Errorf("sessionIDFromPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestProcessCmdRegex(t *testing.T) {
	assertCmdRegexMatches(t, true, []string{
		"/Users/x/.local/share/uv/tools/mistral-vibe/bin/python3 /Users/x/.local/bin/vibe --yolo",
		"/Users/x/.local/bin/vibe",
		"/usr/bin/vibe --model devstral",
	})
	assertCmdRegexMatches(t, false, []string{
		"irrlichd --watch /Users/x/.vibe/logs/session", // the watcher must not self-trip
		"vim /Users/x/notes-about-vibe.md",
		"grep vibe README.md",
	})
}

func assertCmdRegexMatches(t *testing.T, want bool, cmds []string) {
	t.Helper()
	for _, cmd := range cmds {
		if got := processCmdRegex.MatchString(cmd); got != want {
			t.Errorf("processCmdRegex.MatchString(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// Red-first (#2188, measured by the orchestrator on Vibe 3.1.5, 2026-11-30):
// Vibe 3's `vibe` entry point is a Python script that execs the Rust binary
// vibe-rs in the same PID (vibe/cli/launcher.py:15, _BIN_NAME = "vibe-rs"), so
// the running process's command line is vibe-rs's. Its two children are
// vibe-app-server, which shares the TUI's cwd (lsof), and vibe-background,
// whose cwd is VIBE_HOME. Only vibe-rs may match: a second match in the same
// cwd would give PID discovery two candidates per session. The live `ps -axo
// command` lines below are the capture's, with the install path replaced by
// /opt/uv. The old pattern matched none of them, so no 3.x session was ever
// bound to a PID and the ghost reaper deleted it about 2 min after each turn.
func TestProcessCmdRegex_Vibe3Processes(t *testing.T) {
	assertCmdRegexMatches(t, true, []string{
		"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs --trust --approval-policy ask",
		"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs",
	})
	assertCmdRegexMatches(t, false, []string{
		"vibe-app-server",
		"vibe-background",
		"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs-helper",
	})
}

// Red-first (#2188 third review): vibe-rs's two helper processes are Python
// processes from the same uv venv, and until each sets its process title
// (setproctitle, after argument parsing and imports) its command line matches
// the pattern's interpreter alternative, mistral-vibe/bin/python. The scanner
// would mint a pre-session for one caught in that window — vibe-app-server's
// in the project's own cwd — and PID discovery would see it as a second
// candidate there. ExcludeArgv rejects both helpers, in their launch form
// (source-read: launcher.py runs the vibe-app-server console script, and
// _background_worker.py:_default_command runs `python -P -c "from
// vibe.app_server._background_worker_process import main; main()"`) and in
// their titled form (measured: `vibe-app-server`, `vibe-background`).
// Sessions' own processes — 3.x vibe-rs, 2.x python running bin/vibe or
// bin/vibe-acp — and an unreadable argv are never excluded.
func TestExcludeArgv_Vibe3HelperProcesses(t *testing.T) {
	exclude := Agent().Process.ExcludeArgv
	if exclude == nil {
		t.Fatal("the vibe adapter declares no ExcludeArgv, so vibe-rs's helpers can be taken for sessions while they start")
	}
	py := "/opt/uv/mistral-vibe/bin/python"
	for _, tc := range []struct {
		argv []string
		want bool
	}{
		{[]string{py, "/opt/uv/mistral-vibe/bin/vibe-app-server"}, true},
		{[]string{py, "-P", "-c", "from vibe.app_server._background_worker_process import main; main()"}, true},
		{[]string{"vibe-app-server"}, true},
		{[]string{"vibe-background"}, true},
		{[]string{"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs", "--trust"}, false},
		{[]string{py + "3", "/Users/x/.local/bin/vibe", "--yolo"}, false},
		{[]string{py, "/opt/uv/mistral-vibe/bin/vibe-acp"}, false},
		{[]string{"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs", "explain vibe-app-server to me"}, false},
		{[]string{"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs", "fix scripts/vibe-app-server"}, false},
		{[]string{"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs", "-c", backgroundWorkerCode + " main; main()"}, false},
		{nil, false},
	} {
		if got := exclude(tc.argv); got != tc.want {
			t.Errorf("ExcludeArgv(%q) = %v, want %v", tc.argv, got, tc.want)
		}
	}
}

// Red-first (#2188 fourth review): DiscoverPID drops vibe-rs's helpers too,
// not only the scanner. vibe-app-server shares the session's cwd, and while it
// starts its command line matches the pattern; with two candidates there,
// the caller's disambiguator (highest PID wins in this stand-in, as the
// claim-aware one falls back to) would bind the session to the helper.
func TestDiscoverPID_DropsHelperCandidates(t *testing.T) {
	candidates := map[int][]string{
		100: {"/opt/uv/mistral-vibe/lib/python3.12/site-packages/vibe/_bin/vibe-rs", "--trust"},
		200: {"/opt/uv/mistral-vibe/bin/python", "/opt/uv/mistral-vibe/bin/vibe-app-server"},
	}
	orig := discoverByCWDAndCmdLine
	t.Cleanup(func() { discoverByCWDAndCmdLine = orig })
	discoverByCWDAndCmdLine = func(_, _ string, disambiguate func([]int) int, excludeArgv func([]string) bool) (int, error) {
		var kept []int
		for pid, argv := range candidates {
			if excludeArgv == nil || !excludeArgv(argv) {
				kept = append(kept, pid)
			}
		}
		return disambiguate(kept), nil
	}
	highest := func(pids []int) int {
		best := 0
		for _, p := range pids {
			best = max(best, p)
		}
		return best
	}
	if got, err := DiscoverPID("/p", "", highest); err != nil || got != 100 {
		t.Fatalf("DiscoverPID = %d, %v; want vibe-rs (100), with the app-server helper (200) dropped", got, err)
	}
}
