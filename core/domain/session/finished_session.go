package session

import (
	"path/filepath"
	"time"
)

// FinishedSessionRetention is how long the usage of a session that ended in a
// herdr pane is kept (#2374).
const FinishedSessionRetention = 10 * time.Minute

// FinishedSession is a root session that ended in a herdr pane (#2374): what
// the herdr `usage` action answers with when it is asked just after the agent's
// process ended, when the session itself is already removed. It holds ids, the
// pane, times and UsageSnapshot's fields, and no prompt or response text.
type FinishedSession struct {
	HerdrPaneID     string `json:"herdr_pane_id"`
	HerdrSocketPath string `json:"herdr_socket_path,omitempty"`
	// FinishedAt is when the daemon removed the session (Unix seconds).
	FinishedAt int64 `json:"finished_at"`

	// SessionID and everything below it are empty once the record is older than
	// FinishedSessionRetention: what is left says only that a session ended in
	// this pane, and when.
	SessionID string `json:"session_id,omitempty"`
	Adapter   string `json:"adapter,omitempty"`
	// FirstSeen is the session's own FirstSeen.
	FirstSeen int64 `json:"first_seen,omitempty"`
	// Usage is UsageSnapshot of the session's final metrics; nil when it had
	// none.
	Usage *SessionMetrics `json:"usage,omitempty"`
}

// Expired is f without everything that is kept for FinishedSessionRetention.
func (f FinishedSession) Expired() FinishedSession {
	return FinishedSession{HerdrPaneID: f.HerdrPaneID, HerdrSocketPath: f.HerdrSocketPath, FinishedAt: f.FinishedAt}
}

// InPane reports whether f ended in the pane l names. Pane ids repeat across
// herdr servers, so the sockets must agree too when both are known.
func (f FinishedSession) InPane(l *Launcher) bool {
	if l == nil || l.HerdrPaneID == "" || l.HerdrPaneID != f.HerdrPaneID {
		return false
	}
	if l.HerdrSocketPath == "" || f.HerdrSocketPath == "" {
		return true
	}
	return filepath.Clean(l.HerdrSocketPath) == filepath.Clean(f.HerdrSocketPath)
}
