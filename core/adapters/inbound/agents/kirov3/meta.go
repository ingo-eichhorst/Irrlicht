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

// Session status values from the 1.5.49 extension bundle's session.json
// schema. Read statically, not observed: the two real launch-created IDE
// sessions carry no status, and the real kiro-cli session carries "idle".
const (
	StatusInProgress    = "in_progress"
	StatusWaitingOnUser = "waiting_on_user"
	StatusCompleted     = "completed"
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
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	WorkspacePaths  []string `json:"workspacePaths"`
	ModelID         string   `json:"modelId"`
	Status          string   `json:"status"`
	ParentSessionID string   `json:"parentSessionId"`
	CreatedReason   string   `json:"createdReason"`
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

// MetaReader reads one session's session.json, memoized on the file's
// (mtime, size): the parser consults it on every row, and during a backfill
// of a long transcript the file does not change between rows (the kirocli
// sidecar_metrics.go precedent). The zero value reads nothing.
type MetaReader struct {
	dir   string
	mtime time.Time
	size  int64
	meta  *Meta
}

// NewMetaReader returns a reader for the session.json beside transcriptPath.
func NewMetaReader(transcriptPath string) MetaReader {
	if transcriptPath == "" {
		return MetaReader{}
	}
	return MetaReader{dir: filepath.Dir(transcriptPath)}
}

// Read returns the current session.json, re-reading only when its mtime or
// size changed. A file that vanishes or stops parsing yields nil.
func (r *MetaReader) Read() *Meta {
	if r.dir == "" {
		return nil
	}
	fi, err := os.Stat(filepath.Join(r.dir, MetaFilename))
	if err != nil {
		r.meta = nil
		return nil
	}
	if r.meta != nil && fi.ModTime().Equal(r.mtime) && fi.Size() == r.size {
		return r.meta
	}
	r.meta = ReadMeta(r.dir)
	r.mtime, r.size = fi.ModTime(), fi.Size()
	return r.meta
}
