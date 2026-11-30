// Package kiroide provides an inbound adapter that watches Kiro IDE sessions
// in Kiro's unified V3 session store:
//
//	<kiro-home>/sessions/<workspace-hash>/<session-id>/messages.jsonl
//
// Kiro IDE 1.x writes that store, not only its older LevelDB/globalStorage
// state, and kiro-cli's V3 chat writes the same store (#513). The row format,
// session.json and lease reading live in the kirov3 package; this package
// decides which of the store's sessions belong to the IDE and binds them to
// a process.
//
// Two properties are load-bearing:
//
//   - kiro-cli's own v2 root, <kiro-home>/sessions/cli, is nested inside
//     this adapter's root. The path rule (v3SessionID) accepts only the V3
//     layout, so a kiro-cli v2 file mints no kiro-ide session — pinned by
//     TestV3SessionID_PathPinning and mutation 1 of
//     tools/lib/kiroide-mutations_test.sh.
//   - A V3 session is claimed only on positive IDE evidence (kirov3.Attributor):
//     a lease written by the IDE, or, without a lease, an IDE system prompt.
//     The real kiro-cli V3 session in the fixture store is not claimed
//     (TestSessionIDFromPath_ClaimsOnlyIDESessions, mutation 2).
package kiroide

import (
	"log"
	"path/filepath"
	"regexp"
	"sync"

	"irrlicht/core/adapters/inbound/agents/agentpaths"
	"irrlicht/core/adapters/inbound/agents/kirov3"
)

// AdapterName identifies sessions originating from Kiro IDE.
const AdapterName = "kiro-ide"

// defaultRootDir is the store root relative to $HOME.
const defaultRootDir = ".kiro/sessions"

// kiroHomeEnvVar relocates Kiro's home directory. The 1.5.49 extension
// bundle resolves the session store from it ({kiroHome: process.env.KIRO_HOME}),
// as kiro-cli does (kirocli/adapter.go).
const kiroHomeEnvVar = "KIRO_HOME"

// sessionsDir returns the store root: $KIRO_HOME/sessions when that override
// is set, else defaultRootDir.
func sessionsDir() string {
	return agentpaths.FromEnv("kiroide", kiroHomeEnvVar, defaultRootDir, "sessions")
}

// leaseDir returns the absolute lease directory beside the store root, or ""
// when $HOME cannot be resolved.
func leaseDir() string {
	root, err := agentpaths.AbsRoot(sessionsDir())
	if err != nil {
		return ""
	}
	return kirov3.LeaseDir(root)
}

// workspaceDirPattern matches the store's per-workspace directory: the first
// 16 hex digits of sha256 over the workspace paths (checked against both
// real directories with `printf %s <path> | shasum -a 256`), or _global for
// a session with no workspace (read from the 1.5.49 bundle).
var workspaceDirPattern = regexp.MustCompile(`^([0-9a-f]{16}|_global)$`)

// sessionDirPattern matches a session directory, sess_<uuid> on disk.
var sessionDirPattern = regexp.MustCompile(`^sess_[0-9A-Za-z-]+$`)

// attributors holds one Attributor per lease directory, so a test that
// relocates KIRO_HOME gets its own cache instead of a stale verdict.
var (
	attributorsMu sync.Mutex
	attributors   = map[string]*kirov3.Attributor{}
)

func attributorFor(dir string) *kirov3.Attributor {
	attributorsMu.Lock()
	defer attributorsMu.Unlock()
	a := attributors[dir]
	if a == nil {
		a = kirov3.NewAttributor(dir)
		attributors[dir] = a
	}
	return a
}

// unattributedLogged records the session directories already logged as
// carrying no client evidence, so each is logged once rather than per event.
var unattributedLogged sync.Map

// sessionIDFromPath returns the session ID for a Kiro IDE transcript and ""
// for every other file under the root, which the watcher then skips. It runs
// on every file event in the tree — the watcher applies no .jsonl filter to
// an adapter with its own extractor — so the cheap path check runs first.
func sessionIDFromPath(path string) string {
	id := v3SessionID(path)
	if id == "" {
		return ""
	}
	sessionDir := filepath.Dir(path)
	switch attributorFor(leaseDir()).Client(sessionDir) {
	case kirov3.ClientIDE:
		return id
	case kirov3.ClientUnknown:
		if _, seen := unattributedLogged.LoadOrStore(sessionDir, struct{}{}); !seen {
			log.Printf("kiroide: debug: not claiming %s yet: no IDE lease and no session_start prompt", id)
		}
	}
	return ""
}

// v3SessionID is the path rule alone: it returns the session directory's
// name for <root>/<workspace-hash|_global>/sess_<id>/messages.jsonl and ""
// for everything else — kiro-cli's cli/<uuid>.jsonl and its .json sidecars,
// sub-executions/*.jsonl, the .index/ files, session.json, and a
// messages.jsonl at any other depth. It reads nothing from disk.
func v3SessionID(path string) string {
	if filepath.Base(path) != kirov3.TranscriptFilename {
		return ""
	}
	sessionDir := filepath.Dir(path)
	id := filepath.Base(sessionDir)
	if !sessionDirPattern.MatchString(id) {
		return ""
	}
	if !workspaceDirPattern.MatchString(filepath.Base(filepath.Dir(sessionDir))) {
		return ""
	}
	return id
}

// parentSessionIDFromPath returns the parent of a subagent child session from
// its session.json (parentSessionId with createdReason subagent), else "".
// Read from the 1.5.49 bundle's schema; no child session has been observed.
func parentSessionIDFromPath(path string) string {
	return kirov3.ReadMeta(filepath.Dir(path)).ParentID()
}
