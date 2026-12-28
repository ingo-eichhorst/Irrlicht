package kirov3

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Files inside one session directory.
const (
	// TranscriptFilename is the append-only row log.
	TranscriptFilename = "messages.jsonl"
	// MetaFilename is the session's metadata document, rewritten in place.
	MetaFilename = "session.json"
)

// Session status values the monitor acts on, from the 1.5.49 extension
// bundle's session.json schema (in_progress, waiting_on_user, completed,
// idle, failed). What has been seen on disk: the two real launch-created IDE
// sessions carry no status, the real kiro-cli session carries "idle", and
// the three real IDE tool-approval sessions (testdata/approval/, Kiro IDE
// 1.5.49 and 1.6.2, 2026-11-30) said "in_progress" in the copy taken while
// the approval was pending and "idle" in the copy taken after the turn.
// waiting_on_user and failed have never been observed; an approval wait is
// read from its pending_interaction row instead (Parser).
const (
	StatusWaitingOnUser = "waiting_on_user"
	StatusIdle          = "idle"
	StatusFailed        = "failed"
)

// CreatedReasonSubagent is the createdReason a child session carries. The
// bundle's schema also names human, rewind and tangent; only subagent makes a
// session a child.
const CreatedReasonSubagent = "subagent"

// Meta is the slice of session.json the monitor reads. Every field is
// optional on disk; unknown fields are ignored.
type Meta struct {
	WorkspacePaths  []string `json:"workspacePaths"`
	ModelID         string   `json:"modelId"`
	Status          string   `json:"status"`
	ParentSessionID string   `json:"parentSessionId"`
	CreatedReason   string   `json:"createdReason"`
	// Window is the context window beside the model it belongs to. Kiro IDE
	// 1.7.76 and kiro-cli 3.14.0 write it; the 1.5.49 and 1.6.2 sessions in
	// testdata/ have none, and a session on "auto" names the model only.
	Window struct {
		ModelID string `json:"modelId"`
		Tokens  int64  `json:"tokens"`
	} `json:"skillCatalogueContextWindow"`
}

// ContextWindow returns the window of the session's model in tokens, or 0 when
// Kiro wrote none or wrote it for another model. Kiro divides by this number:
// in the six recordings of replaydata/agents/kiro-ide that carry session.json,
// each contextUsage percentage of it is a whole number of tokens.
func (m *Meta) ContextWindow() int64 {
	if m.Window.ModelID != m.ModelID {
		return 0
	}
	return m.Window.Tokens
}

// ParentID returns the session's parent when it is a subagent child, else "".
// A rewind or tangent session also names a parent, but it is the user's own
// fork rather than work the parent delegated, so it stays top-level.
func (m *Meta) ParentID() string {
	if m == nil || m.CreatedReason != CreatedReasonSubagent {
		return ""
	}
	return m.ParentSessionID
}

// ReadMeta reads and decodes session.json from a session directory. It
// returns nil when the file is absent or unreadable as JSON.
func ReadMeta(sessionDir string) *Meta {
	data, err := os.ReadFile(filepath.Join(sessionDir, MetaFilename))
	if err != nil {
		return nil
	}
	var m Meta
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	return &m
}

// metaReader reads one session's session.json, memoized on the file's
// (mtime, size): the parser consults it on every row, and during a backfill
// of a long transcript the file does not change between rows (the kirocli
// sidecar_metrics.go precedent). The zero value reads nothing.
type metaReader struct {
	dir   string
	mtime time.Time
	size  int64
	meta  *Meta
}

// newMetaReader returns a reader for the session.json beside transcriptPath.
func newMetaReader(transcriptPath string) metaReader {
	if transcriptPath == "" {
		return metaReader{}
	}
	return metaReader{dir: filepath.Dir(transcriptPath)}
}

// unchanged reports whether fi is the session.json last read.
func (r *metaReader) unchanged(fi os.FileInfo) bool {
	return fi.ModTime().Equal(r.mtime) && fi.Size() == r.size
}

// Read returns the current session.json, re-reading only when its mtime or
// size changed. A file that vanishes or stops parsing yields nil.
func (r *metaReader) Read() *Meta {
	if r.dir == "" {
		return nil
	}
	fi, err := os.Stat(filepath.Join(r.dir, MetaFilename))
	if err != nil {
		r.meta = nil
		return nil
	}
	if r.meta != nil && r.unchanged(fi) {
		return r.meta
	}
	r.meta = ReadMeta(r.dir)
	r.mtime, r.size = fi.ModTime(), fi.Size()
	return r.meta
}
