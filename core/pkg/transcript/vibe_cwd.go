package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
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

// VibeUnifiedSessionDir returns the unified/<session-id>/ folder of a Vibe 3.x
// journal segment, <root>/unified/<session-id>/journal/<16 digits>.jsonl, and
// "" for any other path (#2188). It is the one statement of that path shape:
// the mistral-vibe adapter derives its session ID and sidecar from it, and
// ExtractCWDFromVibeMetaJSON its cwd fallback, so the two cannot drift apart.
func VibeUnifiedSessionDir(path string) string {
	if !IsVibeSegmentName(filepath.Base(path)) {
		return ""
	}
	journal := filepath.Dir(path)
	if filepath.Base(journal) != "journal" {
		return ""
	}
	sessionDir := filepath.Dir(journal)
	if filepath.Base(filepath.Dir(sessionDir)) != "unified" {
		return ""
	}
	return sessionDir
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
