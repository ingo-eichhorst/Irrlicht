// numbers_only.go decides which sessions are numbers-only (#2372) and makes
// them so. A covered session gives up the conversation's text before it is
// saved or sent, so nothing behind that point — repository, WebSocket, relay,
// push, recording — has to know about the mode.
package services

import (
	"fmt"
	"sync"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// NumbersOnlyGate applies the user's list of numbers-only folders to sessions.
// A nil gate means no folder is listed: it covers nothing and changes nothing.
type NumbersOnlyGate struct {
	folders outbound.NumbersOnlyFolders
	repo    outbound.SessionRepository

	mu sync.Mutex
	// last holds the last answer for each session, because a row can go
	// before those of its children, and can go and come back while its session
	// runs on.
	last map[string]string
}

// NewNumbersOnlyGate returns a gate over folders. repo is where a session's
// parent is looked up.
func NewNumbersOnlyGate(folders outbound.NumbersOnlyFolders, repo outbound.SessionRepository) *NumbersOnlyGate {
	return &NumbersOnlyGate{folders: folders, repo: repo, last: map[string]string{}}
}

// Apply judges state, stores the answer on it and, when it is covered, drops
// its text. alsoIn is another directory the session is known to have worked in,
// or "". It reports whether the session is covered.
func (g *NumbersOnlyGate) Apply(state *session.SessionState, alsoIn string) bool {
	if g == nil || state == nil {
		return false
	}
	state.NumbersOnly = g.judge(state, alsoIn)
	g.remember(state.SessionID, state.NumbersOnly)
	if state.NumbersOnly == "" {
		return false
	}
	state.DropText()
	return true
}

// CoversDir reports whether what is known only by its directory, such as a
// process, has to be treated as numbers-only.
func (g *NumbersOnlyGate) CoversDir(dir string) bool {
	return g != nil && g.folders.Judge(dir) != ""
}

func (g *NumbersOnlyGate) remember(sessionID, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.last[sessionID] = reason
}

func (g *NumbersOnlyGate) remembered(sessionID string) (reason string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	reason, ok = g.last[sessionID]
	return reason, ok
}

// judge returns the reason state is covered, or "". A settled reason is final.
// Otherwise a settled one found now wins over missing knowledge.
func (g *NumbersOnlyGate) judge(state *session.SessionState, alsoIn string) string {
	if session.NumbersOnlySettled(state.NumbersOnly) {
		return state.NumbersOnly
	}
	if state.TranscriptPath != "" {
		// Not for a process without one: its id is made of its PID, which
		// another process can get.
		if last, _ := g.remembered(state.SessionID); session.NumbersOnlySettled(last) {
			return last
		}
	}
	reasons := []string{g.folders.Judge(state.CWD)}
	if alsoIn != "" && alsoIn != state.CWD {
		reasons = append(reasons, g.folders.Judge(alsoIn))
	}
	if state.ParentSessionID != "" {
		reasons = append(reasons, g.parentReason(state.ParentSessionID))
	}
	if state.Metrics != nil {
		// The folders it went through since the last look. One that is gone
		// again and cannot be judged any more does not count: nothing would
		// ever clear the session then.
		for _, dir := range state.Metrics.PassCWDs {
			if dir == state.CWD {
				continue
			}
			if r := g.folders.Judge(dir); session.NumbersOnlySettled(r) {
				reasons = append(reasons, r)
			}
		}
	}
	found := ""
	for _, r := range reasons {
		if session.NumbersOnlySettled(r) {
			return r
		}
		if found == "" {
			found = r
		}
	}
	return found
}

// parentReason is what a child takes over from its parent.
func (g *NumbersOnlyGate) parentReason(parentID string) string {
	reason := session.NumbersOnlyUnknown
	if parent, err := g.repo.Load(parentID); err == nil && parent != nil {
		reason = parent.NumbersOnly
		g.remember(parentID, reason)
	} else if last, ok := g.remembered(parentID); ok {
		reason = last
	}
	if session.NumbersOnlySettled(reason) {
		return session.NumbersOnlyParent
	}
	return reason
}

// SettleStoredSessions brings the stored sessions in line with the list as it
// is now. It runs once at start, before anything is served: text stored before
// a folder was listed goes away here, and so does the mark of a session from a
// time when folders were listed and none is any more. dropLedgerText removes
// the text from a transcript's ledger.
func SettleStoredSessions(g *NumbersOnlyGate, repo outbound.SessionRepository, dropLedgerText func(transcriptPath string) error, log outbound.Logger) {
	states, err := repo.ListAll()
	if err != nil {
		log.LogError("numbers-only", "", fmt.Sprintf("stored sessions not read: %v", err))
		return
	}
	save := func(s *session.SessionState) {
		if err := repo.Save(s); err != nil {
			log.LogError("numbers-only", s.SessionID, fmt.Sprintf("stored session not updated: %v", err))
		}
	}
	if g == nil {
		for _, s := range states {
			if s.NumbersOnly != "" {
				s.NumbersOnly = ""
				save(s)
			}
		}
		return
	}
	// A child takes its parent's stored answer, so a pass that changed one is
	// followed by another. Each pass settles one more generation.
	for range states {
		changed := false
		for _, s := range states {
			before := s.NumbersOnly
			g.Apply(s, "")
			if s.NumbersOnly != before {
				changed = true
				save(s)
			}
		}
		if !changed {
			break
		}
	}
	covered := 0
	for _, s := range states {
		if s.NumbersOnly == "" {
			continue
		}
		covered++
		if s.TranscriptPath == "" {
			continue
		}
		if err := dropLedgerText(s.TranscriptPath); err != nil {
			log.LogError("numbers-only", s.SessionID, fmt.Sprintf("stored ledger not updated: %v", err))
		}
	}
	log.LogInfo("numbers-only", "", fmt.Sprintf("%d of %d stored sessions keep numbers only", covered, len(states)))
}
