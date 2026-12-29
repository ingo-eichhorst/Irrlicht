package processlifecycle

import (
	"fmt"

	"irrlicht/core/domain/agent"
)

// pruneArgvVerdicts drops cached argv-filter verdicts for PIDs that no longer
// matched this poll (process exited). Compares against the full matched set,
// not live — excluded PIDs were dropped from live but are still running and
// must keep their cached verdict.
func (s *Scanner) pruneArgvVerdicts(pids []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.argvVerdicts) == 0 {
		return
	}
	matched := make(map[int]bool, len(pids))
	for _, pid := range pids {
		matched[pid] = true
	}
	for pid := range s.argvVerdicts {
		if !matched[pid] {
			delete(s.argvVerdicts, pid)
		}
	}
}

func (s *Scanner) prunePIDExcluded(pids []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	matched := make(map[int]bool, len(pids))
	for _, pid := range pids {
		matched[pid] = true
	}
	for pid := range s.pidExcluded {
		if !matched[pid] {
			delete(s.pidExcluded, pid)
		}
	}
}

func (s *Scanner) pidFiltered(pid int) bool {
	excluded := s.pidFilter(pid)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !excluded {
		delete(s.pidExcluded, pid)
		return false
	}
	if s.pidExcluded[pid] {
		return true
	}
	proc := s.tracked[pid]
	if len(s.subs) == 0 {
		return true
	}
	ev := agent.Event{
		Type:       agent.EventRemoved,
		SessionID:  fmt.Sprintf("proc-%d", pid),
		ProjectDir: proc.projectDir,
	}
	delivered := true
	for _, ch := range s.subs {
		select {
		case ch <- ev:
		default:
			delivered = false
		}
	}
	if delivered {
		delete(s.tracked, pid)
		s.pidExcluded[pid] = true
	}
	return true
}

// argvExcluded reports whether pid's argv marks it as agent infrastructure
// per s.argvFilter. Verdicts are cached — argv is immutable for a process's
// lifetime — so each PID pays at most one ArgvOf read. A nil argv
// (unreadable, possibly transiently) is never cached: the predicate sees nil
// (and must not exclude on it) and the read is retried on the next poll.
//
// The first excluded verdict also retires any pre-session already minted for
// this PID — by an earlier poll that couldn't read argv, or persisted by a
// daemon predating the argv filter (issue #644) — with a single
// EventRemoved. The detector deletes pre-sessions on removal and treats a
// removal for an unknown session as a no-op, so the emission is safe when no
// pre-session exists. When no subscriber is attached yet (startup race with
// SessionDetector.Run), the excluded verdict is left uncached so the next
// poll retries the emission instead of silently dropping it.
func (s *Scanner) argvExcluded(pid int) bool {
	s.mu.Lock()
	excluded, cached := s.argvVerdicts[pid]
	s.mu.Unlock()
	if cached {
		return excluded
	}

	argv, _ := osProc.ArgvOf(pid)
	excluded = s.argvFilter(argv)

	s.mu.Lock()
	proc := s.tracked[pid]
	if excluded {
		delete(s.tracked, pid)
	}
	hasSubs := len(s.subs) > 0
	if argv != nil && (!excluded || hasSubs) {
		s.argvVerdicts[pid] = excluded
	}
	s.mu.Unlock()

	if excluded && hasSubs {
		s.broadcast(agent.Event{
			Type:       agent.EventRemoved,
			SessionID:  fmt.Sprintf("proc-%d", pid),
			ProjectDir: proc.projectDir,
		})
	}
	return excluded
}
