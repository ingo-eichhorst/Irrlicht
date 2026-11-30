// Package vibe provides an inbound adapter that watches Mistral Vibe
// transcript files under $VIBE_HOME/logs/session (default ~/.vibe/logs/session):
// <session-id>/messages.jsonl for Vibe 2.x, and
// unified/<session-id>/journal/<16 digits>.jsonl for Vibe 3.x (#2188).
//
// Mistral Vibe (https://github.com/mistralai/mistral-vibe) is Mistral AI's
// open-source CLI coding agent. Vibe 2.x appends one JSON object per line to a
// per-session messages.jsonl and keeps a sibling meta.json sidecar with the
// working directory, active model, and running token/cost stats — the JSONL
// itself carries no cwd, model, or usage, so those derive from the sidecar
// (mirroring kiro-cli and antigravity). Vibe 3.x writes a session journal in
// rolling segments instead (unified.go), whose records carry the session's
// state and token usage; its meta.json supplies only cwd and model.
package vibe

import (
	"path/filepath"
	"regexp"
	"strings"

	"irrlicht/core/adapters/inbound/agents/agentpaths"
)

// AdapterName identifies sessions originating from Mistral Vibe. It matches
// the onboarding-factory column slug (replaydata/agents/mistral-vibe/).
const AdapterName = "mistral-vibe"

// transcriptFilename is the constant basename Vibe writes for every session;
// the session ID therefore comes from the parent directory, not the filename.
const transcriptFilename = "messages.jsonl"

// defaultHomeDirName is Vibe's home directory relative to $HOME when
// $VIBE_HOME is unset (vibe/core/paths/_vibe_home.py: _DEFAULT_VIBE_HOME =
// Path.home()/".vibe"). Both the session root and config.toml hang off it.
const defaultHomeDirName = ".vibe"

// defaultRootDir is the path relative to $HOME where Vibe stores session
// directories when $VIBE_HOME is unset. Each session is a <session-id>/
// folder holding messages.jsonl (the conversation) and meta.json (the
// sidecar).
const defaultRootDir = defaultHomeDirName + "/logs/session"

// vibeHomeEnvVar is the upstream Vibe env var that relocates the agent's home
// directory (default: ~/.vibe). Verified against the installed package source
// at v2.19.1 — vibe/core/paths/_vibe_home.py resolves
//
//	SESSION_LOG_DIR = VIBE_HOME/"logs"/"session"
//	VIBE_HOME       = os.getenv("VIBE_HOME") or ~/.vibe
//
// so when it is set, sessions move to $VIBE_HOME/logs/session. It is honored
// in source but absent from Vibe's docs — the previous justification here
// ("Vibe documents no env var that relocates this root") read the docs, not
// the source, and was wrong: undocumented is not absent.
//
// Note a deliberate narrowing vs upstream: Vibe applies expanduser().resolve()
// to the value, so it also accepts "~/x" and cwd-relative paths. irrlicht
// honors absolute values only (agentpaths.FromEnv logs and ignores the rest),
// matching every sibling adapter rather than reimplementing shell expansion.
const vibeHomeEnvVar = "VIBE_HOME"

// sessionsDir returns the directory the Vibe adapter should watch, applying
// upstream's precedence (verified at v2.19.1 — see configuredSaveDir):
//
//	[session_logging].save_dir in $VIBE_HOME/config.toml   (replaces the root)
//	$VIBE_HOME/logs/session                                (when VIBE_HOME is set)
//	~/.vibe/logs/session                                   (default)
//
// It reads a file, so it is wired as FilesUnderRoot.DirFunc rather than called
// from Agent(): the resolver runs when the daemon builds Vibe's watchers,
// which happens only once the transcripts permission is granted. Calling it
// from Agent() would read the filesystem while that permission is still
// pending — and under --diagnose, before any consent machinery exists.
func sessionsDir() string {
	if dir := configuredSaveDir(); dir != "" {
		return dir
	}
	return agentpaths.FromEnv("vibe", vibeHomeEnvVar, defaultRootDir, "logs", "session")
}

// processCmdPattern recognizes a running Vibe process on the full command
// line. Vibe 2.x ships as a Python console-script (no setproctitle), so the
// OS process name is the interpreter, not "vibe" — an ExactName match on
// "vibe" would never fire. Its launched command line is
//
//	<uv-tools>/mistral-vibe/bin/python3 <prefix>/bin/vibe [args]
//
// so we anchor on either the uv tool-venv interpreter path or a `vibe`
// executable token bounded by "/" and a space/end. `/vibe/logs` (the
// transcript root) does not match — `/vibe` there is followed by "/", not a
// space or end — so the daemon's own watchers never self-trip the matcher.
//
// Vibe 3's `vibe` script execs the Rust binary vibe-rs in the same PID
// (vibe/cli/launcher.py:15, _BIN_NAME = "vibe-rs"), so its process reads
//
//	<site-packages>/vibe/_bin/vibe-rs [args]
//
// measured on 3.1.5 by the #2188 orchestrator (live `ps -axo command`). The
// third alternative anchors on that executable token alone. vibe-rs's
// children must not be taken for sessions: vibe-app-server shares the TUI's
// cwd (lsof), so it would be a second PID candidate per session, and
// vibe-background runs in VIBE_HOME. Under their process titles neither
// matches (TestProcessCmdRegex_Vibe3Processes); while they start, before the
// title is set, both are Python processes of this venv and the interpreter
// alternative does match them, so isHelperArgv excludes them by argv.
const processCmdPattern = `(^|/)vibe( |$)|mistral-vibe/bin/python|(^|/)vibe-rs( |$)`

// Vibe 3's helper processes, as their argv reads before and after each sets
// its process title.
const (
	appServerName        = "vibe-app-server"
	backgroundWorkerName = "vibe-background"
	// backgroundWorkerCode is the `-c` program vibe-rs's app-server runs the
	// background worker with (3.1.5 vibe/app_server/_background_worker.py,
	// _default_command; source-read).
	backgroundWorkerCode = "from vibe.app_server._background_worker_process import"
)

// isHelperArgv is the adapter's Process.ExcludeArgv: it reports whether argv
// is one of vibe-rs's helper processes rather than a session's own process —
// vibe-app-server, run as its console script and later titled so (measured
// title; launcher.py, source-read), or vibe-background, run as `python -P -c
// "<backgroundWorkerCode> …"` and later titled so (measured title). The
// launch forms are read only when argv[0] is a Python interpreter, which both
// are, because vibe-rs passes the user's arguments through (its prompt is
// positional), so vibe-rs's own argv is never excluded for naming a helper
// (TestExcludeArgv_Vibe3HelperProcesses). A Python-run session — 2.x, or 3.x
// before the exec — would still be excluded if one of its arguments were `-c`
// followed by the worker's import line; that is a contrived prompt, left as
// it is. Per the ExcludeArgv contract an unreadable (nil) argv is not
// excluded.
func isHelperArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if isHelperName(argv[0]) {
		return true
	}
	if !strings.HasPrefix(filepath.Base(argv[0]), "python") {
		return false
	}
	if len(argv) > 1 && filepath.Base(argv[1]) == appServerName {
		return true
	}
	for i := 1; i+1 < len(argv); i++ {
		if argv[i] == "-c" {
			return strings.HasPrefix(argv[i+1], backgroundWorkerCode)
		}
	}
	return false
}

func isHelperName(arg string) bool {
	name := filepath.Base(arg)
	return name == appServerName || name == backgroundWorkerName
}

var processCmdRegex = regexp.MustCompile(processCmdPattern)

// sessionIDFromPath derives the session ID from a transcript path, and
// reports "" for any file the adapter does not own so the watcher skips it.
// Vibe 2.x writes
//
//	~/.vibe/logs/session/<session-id>/messages.jsonl
//
// so the ID is the <session-id> directory one level above the file. Only the
// constant messages.jsonl is accepted; the sibling meta.json (and anything
// else) returns "" so exactly one session is minted per directory. Vibe 3.x
// writes ~/.vibe/logs/session/unified/<session-id>/journal/<16 digits>.jsonl
// instead, whose ID is the <session-id> folder (unifiedSessionID, #2188).
func sessionIDFromPath(path string) string {
	if id := unifiedSessionID(path); id != "" {
		return id
	}
	if filepath.Base(path) != transcriptFilename {
		return ""
	}
	id := filepath.Base(filepath.Dir(path))
	if isEmptyOrRootDirName(id) {
		return ""
	}
	return id
}

// isEmptyOrRootDirName reports whether filepath.Base/Dir bottomed out at the
// filesystem root instead of yielding a real directory name.
func isEmptyOrRootDirName(name string) bool {
	return name == "" || name == "." || name == string(filepath.Separator)
}
