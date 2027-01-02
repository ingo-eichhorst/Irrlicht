package session

import "sort"

// PaneRoots returns those of matched, the sessions in one pane, that are not a
// subagent of another of them, most recently active first. Sessions of the same
// second are in the order of their ids, so the first one is the same every time.
func PaneRoots(matched []*SessionState) []*SessionState {
	inPane := make(map[string]bool, len(matched))
	for _, s := range matched {
		inPane[s.SessionID] = true
	}
	var roots []*SessionState
	for _, s := range matched {
		// A child whose parent is in this pane is that parent's subagent.
		if s.ParentSessionID == "" || !inPane[s.ParentSessionID] {
			roots = append(roots, s)
		}
	}
	sort.SliceStable(roots, func(i, j int) bool {
		if roots[i].UpdatedAt != roots[j].UpdatedAt {
			return roots[i].UpdatedAt > roots[j].UpdatedAt
		}
		return roots[i].SessionID < roots[j].SessionID
	})
	return roots
}
