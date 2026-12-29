package gastown

import (
	"path/filepath"

	"irrlicht/core/domain/session"
)

// sessionLister provides read access to active sessions for CWD matching.
type sessionLister interface {
	ListAll() ([]*session.SessionState, error)
}

// sessionInfo is the session id/state pair a sessionIndex maps a CWD to.
type sessionInfo struct {
	sessionID string
	state     string
}

// sessionIndex maps a cleaned session CWD to its session info, for fast
// CWD-under-path matching via match.
type sessionIndex map[string]sessionInfo

// buildSessionIndex builds a CWD → session lookup from all active sessions.
func buildSessionIndex(sessions []*session.SessionState) sessionIndex {
	idx := make(sessionIndex)
	for _, s := range sessions {
		if s.CWD == "" {
			continue
		}
		idx[filepath.Clean(s.CWD)] = sessionInfo{
			sessionID: s.SessionID,
			state:     s.State,
		}
	}
	return idx
}

// match checks if any indexed session has a CWD under basePath.
func (idx sessionIndex) match(basePath string) (string, string) {
	basePath = filepath.Clean(basePath)
	for cwd, info := range idx {
		rel, err := filepath.Rel(basePath, cwd)
		if err != nil {
			continue
		}
		if len(rel) > 0 && rel[0] != '.' {
			return info.sessionID, info.state
		}
		if rel == "." {
			return info.sessionID, info.state
		}
	}
	return "", ""
}
