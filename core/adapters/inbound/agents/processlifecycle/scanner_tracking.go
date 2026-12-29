package processlifecycle

import (
	"fmt"
	"path/filepath"
	"strings"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// trackedProc holds the pre-session metadata for a running process.
type trackedProc struct {
	sessionID         string
	projectDir        string
	superseded        bool   // real transcript exists; keep tracking to prevent re-creation
	cwd               string // captured at first sight; needed for TranscriptFilename probe
	transcriptEmitted bool   // dedupe per-PID transcript_new emissions for CWD-resident transcripts
	transcriptSize    int64  // last-seen size of the CWD-resident transcript; drives EventActivity emission
}

// HasRealSessionForPID reports whether sessions contains a real
// (transcript-backed, non-proc) session that belongs to the given PID and
// project directory. It matches by transcript path (Claude Code layout:
// ~/.claude/projects/<projectDir>/) or by CWD (codex/pi layouts where the
// transcript path doesn't encode the project directory). It is the canonical
// predicate the Scanner's sessionChecker should delegate to — encoding the
// "is a proc- pre-session redundant?" policy in one place so production
// callers and tests cannot drift apart.
func HasRealSessionForPID(sessions []*session.SessionState, projectDir string, pid int) bool {
	for _, s := range sessions {
		if strings.HasPrefix(s.SessionID, "proc-") {
			continue
		}
		if s.PID != pid {
			continue
		}
		if s.TranscriptPath == "" {
			continue
		}
		if filepath.Base(filepath.Dir(s.TranscriptPath)) == projectDir {
			return true
		}
		if s.CWD != "" && CWDToProjectDir(s.CWD) == projectDir {
			return true
		}
	}
	return false
}

// handleMatchedPID processes one PID from the current poll's matched set:
// applying the argv exclusion filter, then either updating its already-tracked
// pre-session or considering it for a brand-new one. live is mutated to drop
// argv-excluded PIDs so they aren't later treated as "exited".
func (s *Scanner) handleMatchedPID(pid int, live map[int]bool) {
	// Per-adapter argv exclusion: a matched binary that is the agent's
	// background infrastructure (daemon/wrapper) rather than a session.
	// Drop it from the live set too so it isn't treated as a tracked PID
	// that "exited" on the next poll. A nil argv (unreadable) is passed
	// through; the predicate must default to not-excluding in that case.
	if s.argvFilter != nil && s.argvExcluded(pid) {
		delete(live, pid)
		return
	}
	if s.pidFilter != nil && s.pidFiltered(pid) {
		delete(live, pid)
		return
	}

	s.mu.Lock()
	_, alreadyTracked := s.tracked[pid]
	s.mu.Unlock()

	cwd, err := osProc.CWDOf(pid)
	if err != nil || cwd == "" || cwd == "/" {
		return
	}
	projectDir := CWDToProjectDir(cwd)

	if alreadyTracked {
		s.updateTrackedPID(pid, projectDir)
		return
	}

	s.maybeTrackNewPID(pid, cwd, projectDir)
}

// updateTrackedPID checks whether a real transcript has since appeared for an
// already-tracked pre-session and, if so, marks it superseded and emits its
// removal. Kept in the tracked map (rather than deleted) so the pre-session
// isn't recreated on the next poll.
func (s *Scanner) updateTrackedPID(pid int, projectDir string) {
	s.mu.Lock()
	proc := s.tracked[pid]
	s.mu.Unlock()

	// Already superseded — real transcript took over; nothing to do.
	if proc.superseded {
		return
	}

	// Check whether a real transcript has appeared since we last looked.
	if !s.hasActiveSession(projectDir, pid) {
		return
	}

	s.mu.Lock()
	proc.superseded = true
	s.tracked[pid] = proc
	s.mu.Unlock()
	s.broadcast(agent.Event{
		Type:       agent.EventRemoved,
		SessionID:  proc.sessionID,
		ProjectDir: projectDir,
	})
}

// maybeTrackNewPID starts tracking a freshly-seen PID and emits its
// EventNewSession, unless a real session already covers it or no subscriber
// is attached yet to receive the event.
func (s *Scanner) maybeTrackNewPID(pid int, cwd, projectDir string) {
	// Skip if an active transcript was recently modified in this project
	// dir (the file watcher handles those). Old transcripts from previous
	// sessions are ignored so new processes are still detected.
	if s.hasActiveSession(projectDir, pid) {
		return
	}

	sessionID := fmt.Sprintf("proc-%d", pid)
	ev := agent.Event{
		Type:       agent.EventNewSession,
		SessionID:  sessionID,
		ProjectDir: projectDir,
		CWD:        cwd,
	}

	// Track the PID and emit atomically — but only if subscribers exist.
	// If no subscribers yet (startup race with SessionDetector.Run), skip
	// tracking so the next poll retries rather than silently losing the event.
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.subs) == 0 {
		return
	}
	s.tracked[pid] = trackedProc{sessionID: sessionID, projectDir: projectDir, cwd: cwd}
	for _, ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// handleExitedPIDs removes tracked pre-sessions whose PID is no longer live
// and broadcasts their removal. A PID missing from this poll's matched set is
// confirmed dead via IsAlive before it's reaped (issue #906): findMatchingPIDs
// is a single pgrep/process-name snapshot that can transiently miss a
// genuinely live process (e.g. a brief cmdline mismatch during interpreter
// startup), and treating that snapshot alone as proof of exit tore down the
// pre-session — and its transcript_removed record — long before the real
// session ever appeared, with no promotion/supersession path ever getting a
// chance to run. A false "not matched" now just leaves the PID tracked for
// the next poll to re-confirm.
func (s *Scanner) handleExitedPIDs(live map[int]bool) {
	s.mu.Lock()
	var exited []trackedProc
	for pid, proc := range s.tracked {
		if live[pid] || IsAlive(pid) {
			continue
		}
		exited = append(exited, proc)
		delete(s.tracked, pid)
	}
	s.mu.Unlock()

	for _, proc := range exited {
		s.broadcast(agent.Event{
			Type:       agent.EventRemoved,
			SessionID:  proc.sessionID,
			ProjectDir: proc.projectDir,
		})
	}
}

// hasActiveSession returns true iff the injected sessionChecker reports a
// real session already exists for this projectDir and PID. The per-PID
// discrimination is what prevents GH #113 (historical sessions on disk) and
// the neighbour-session supersession bug.
func (s *Scanner) hasActiveSession(projectDir string, pid int) bool {
	if projectDir == "" {
		return false
	}
	if s.sessionChecker == nil {
		return false
	}
	return s.sessionChecker(projectDir, pid)
}
