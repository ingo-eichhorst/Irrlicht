package main

import (
	"fmt"
	"time"

	"irrlicht/core/domain/session"
)

// endedStates turns the daemon's records of sessions that ended in a herdr pane
// (#2374) back into sessions, in the same order: most recently ended first.
// UpdatedAt is when the session ended.
func endedStates(finished []session.FinishedSession) []*session.SessionState {
	states := make([]*session.SessionState, len(finished))
	for i, f := range finished {
		states[i] = &session.SessionState{
			SessionID: f.SessionID,
			Adapter:   f.Adapter,
			FirstSeen: f.FirstSeen,
			UpdatedAt: f.FinishedAt,
			Metrics:   f.Usage,
			Launcher:  &session.Launcher{HerdrPaneID: f.HerdrPaneID, HerdrSocketPath: f.HerdrSocketPath},
		}
	}
	return states
}

// endedUsageFor maps a session that ended, with its subagents, to schema 1.
func endedUsageFor(s *session.SessionState, childrenOf map[string][]*session.SessionState) harnessUsage {
	u := harnessUsageFor(s, descendants(s, childrenOf))
	u.EndedAt = strPtr(rfc3339(s.UpdatedAt))
	return u
}

// whyMissing is why s has no value of what: reason, unless s comes from the record
// of a session or subagent that has ended, which does not hold it. Such a record
// has no state (endedStates, withFinishedSubagents), and a running session always
// has one.
func whyMissing(s *session.SessionState, what, reason string) string {
	if s.State == "" {
		return "the session has ended, and Irrlicht does not keep its " + what
	}
	return reason
}

// noSessionReason says why a document lists no session, given the sessions that
// ended in the pane. Those that still have their id are in the document, so
// what is here has expired.
func noSessionReason(ended []*session.SessionState) string {
	if len(ended) == 0 {
		return "Irrlicht knows of no agent session in this pane"
	}
	return fmt.Sprintf("the last session in this pane ended at %s, and Irrlicht keeps a session's usage for %d minutes after its end",
		rfc3339(ended[0].UpdatedAt), int(session.FinishedSessionRetention/time.Minute))
}

func rfc3339(unix int64) string {
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}
