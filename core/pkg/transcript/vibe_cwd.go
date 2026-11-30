package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// vibeSegmentNameRegex matches a Vibe 3.x journal segment's file name: the
// zero-padded, 16-digit sequence number of its first record
// (0000000000000042.jsonl in #2188's 3.1.5 capture). Fixed width, so the names
// sort in sequence order.
var vibeSegmentNameRegex = regexp.MustCompile(`^[0-9]{16}\.jsonl$`)

// IsVibeSegmentName reports whether name is a Vibe 3.x journal segment's file
// name.
func IsVibeSegmentName(name string) bool {
	return vibeSegmentNameRegex.MatchString(name)
}

// vibeChildStorePrefix names a Vibe 3.x subagent's store, unified/child-<24
// hex>/. One sample plus the source constant, not a guarantee: the #2188
// orchestrator measured child-d21b4c8ff71a3c91b862ce47 (a journal that rolls
// like the parent's, no meta.json, the parent's id as its envelope's
// parentSessionId), and 3.1.5's vibe/app_server/_storage_usage/attribution.py:46
// sets _CHILD_PREFIX = "child-".
const vibeChildStorePrefix = "child-"

// The two folder names of the Vibe 3.x layout: every store sits in
// <root>/unified/, and keeps its journal segments in <store>/journal/.
const (
	vibeUnifiedDirName = "unified"
	vibeJournalDirName = "journal"
)

// VibeUnifiedSessionDir returns the unified/<session-id>/ folder of a Vibe 3.x
// top-level session's journal segment,
// <root>/unified/<session-id>/journal/<16 digits>.jsonl, and "" for any other
// path (#2188) — a subagent's unified/child-*/ store included: subagents are
// not tracked, and a child runs inside its parent's process, so as a session
// of its own it would carry no cwd or model and could take the parent's PID.
// It is the one statement of that path shape, with the folder-level helpers
// below: the mistral-vibe adapter derives its session ID, its rolling-segment
// resolver, its sidecar and its hook receiver's folder rule from them, and
// ExtractCWDFromVibeMetaJSON its cwd fallback, so they cannot drift apart.
func VibeUnifiedSessionDir(path string) string {
	if !IsVibeSegmentName(filepath.Base(path)) {
		return ""
	}
	journal := filepath.Dir(path)
	if filepath.Base(journal) != vibeJournalDirName {
		return ""
	}
	sessionDir := filepath.Dir(journal)
	if !IsVibeUnifiedSessionFolder(sessionDir) {
		return ""
	}
	return sessionDir
}

// IsVibeUnifiedStore reports whether dir is a store folder of the Vibe 3.x
// layout, <root>/unified/<name> — a top-level session's or a subagent's
// unified/child-*/ store alike. Vibe 3.x's post_agent hook names such a folder
// as its transcript_path (#2189), and fires for a subagent's turn too.
func IsVibeUnifiedStore(dir string) bool {
	return filepath.Base(filepath.Dir(dir)) == vibeUnifiedDirName
}

// IsVibeUnifiedSessionFolder reports whether sessionDir is a Vibe 3.x
// top-level session's folder, <root>/unified/<session-id>: a unified store
// that is not a subagent's child-* store (see VibeUnifiedSessionDir).
func IsVibeUnifiedSessionFolder(sessionDir string) bool {
	if !IsVibeUnifiedStore(sessionDir) {
		return false
	}
	if strings.HasPrefix(filepath.Base(sessionDir), vibeChildStorePrefix) {
		return false
	}
	return true
}

// VibeUnifiedJournalDir returns the folder a Vibe 3.x store keeps its journal
// segments in, <store>/journal.
func VibeUnifiedJournalDir(storeDir string) string {
	return filepath.Join(storeDir, vibeJournalDirName)
}

// ExtractCWDFromVibeMetaJSON resolves the working directory for a mistral-vibe
// transcript. Vibe never writes cwd into its transcript, and its sidecar
// (meta.json) doesn't follow the generic <transcript-basename>.json
// convention ExtractCWDFromSidecar guesses (Kiro CLI's shape) — it's a fixed
// filename in the session's folder, nesting cwd under
// environment.working_directory rather than a flat "cwd" key:
//
//	~/.vibe/logs/session/<id>/messages.jsonl                        (Vibe 2.x)
//	~/.vibe/logs/session/<id>/meta.json
//	~/.vibe/logs/session/unified/<id>/journal/<16 digits>.jsonl     (Vibe 3.x, #2188)
//	~/.vibe/logs/session/unified/<id>/meta.json
//	  meta.json → {"environment":{"working_directory":"/abs/cwd"}}
//
// Returns "" for any non-vibe transcript path or when meta.json is
// absent/unparseable — the caller falls through to its other resolution paths.
func ExtractCWDFromVibeMetaJSON(transcriptPath string) string {
	sessionDir := VibeUnifiedSessionDir(transcriptPath)
	if sessionDir == "" {
		if filepath.Base(transcriptPath) != "messages.jsonl" {
			return ""
		}
		sessionDir = filepath.Dir(transcriptPath)
	}
	data, err := os.ReadFile(filepath.Join(sessionDir, "meta.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		Environment struct {
			WorkingDirectory string `json:"working_directory"`
		} `json:"environment"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return ""
	}
	return meta.Environment.WorkingDirectory
}
