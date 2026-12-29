package session

import "time"

// subagentSummary tracks the aggregate state of all child sessions.
//
// Error joins the other three in #1801. Without it an errored child was
// counted in Total and in none of the buckets, so working+waiting+ready
// silently stopped summing to total and a red subagent was invisible in the
// parent's badge — the one place a user would look to find out why the parent
// is stuck. No `omitempty`: the existing three always serialize, and a bucket
// that vanishes at zero would make "no errored children" and "this daemon
// predates the field" the same wire value.
type subagentSummary struct {
	Total   int `json:"total"`
	Working int `json:"working"`
	Waiting int `json:"waiting"`
	Ready   int `json:"ready"`
	Error   int `json:"error"`
}

// Equal reports whether two summaries carry the same counts. Nil receivers
// and arguments are handled — two nils are equal. Used to skip redundant
// parent re-broadcasts when a child event didn't change the badge (#593).
func (s *subagentSummary) Equal(o *subagentSummary) bool {
	if s == nil || o == nil {
		return s == o
	}
	return *s == *o
}

// unifySubagents recomputes the Subagents summary for an agent by merging
// the adapter-reported in-process count (metrics.OpenSubagents) with the
// file-based children attached to the agent tree. It also refreshes the
// parent's subagent-derived task estimate (#622) so the REST-hydration
// path shows the same chip as the push path (refreshSubagentSummary).
func unifySubagents(a *Agent) {
	children := make([]*SessionState, 0, len(a.Children))
	for _, c := range a.Children {
		children = append(children, c.SessionState)
	}
	a.Subagents = ComputeSubagentSummary(a.SessionState, children)
	ApplySubagentTaskEstimate(a.SessionState, children, time.Now())
}

// ComputeSubagentSummary returns the unified subagent summary for a parent
// session. The "in-process" component comes from the adapter via
// parent.Metrics.OpenSubagents (e.g. claudecode counts open Agent tool calls);
// the "file-based" component comes from child sessions in childSessions whose
// ParentSessionID matches the parent. Returns nil when there are no subagents.
func ComputeSubagentSummary(parent *SessionState, childSessions []*SessionState) *subagentSummary {
	inProcess := 0
	if parent != nil && parent.Metrics != nil {
		inProcess = parent.Metrics.OpenSubagents
	}

	var fileChildren []*SessionState
	if parent != nil {
		for _, c := range childSessions {
			if c != nil && c.ParentSessionID == parent.SessionID {
				fileChildren = append(fileChildren, c)
			}
		}
	}

	if inProcess == 0 && len(fileChildren) == 0 {
		return nil
	}

	summary := &subagentSummary{
		Total:   inProcess + len(fileChildren),
		Working: inProcess,
	}
	// Tally by key, not by switch (#1801): Total already counts every file
	// child, so any state missing from the buckets breaks the invariant that
	// they sum to it. A map cannot go silently incomplete; the readout below
	// is the only place states are named, and a canonical state absent from it
	// is caught by TestComputeSubagentSummary_BucketsSumToTotal.
	byState := map[string]int{}
	for _, c := range fileChildren {
		byState[c.State]++
	}
	summary.Working += byState[StateWorking]
	summary.Waiting = byState[StateWaiting]
	summary.Ready = byState[StateReady]
	summary.Error = byState[StateError]
	return summary
}
