package main

import (
	"encoding/json"
	"fmt"
	"net/http"

	"irrlicht/core/domain/session"
)

// fetchSessions reads the daemon's live session list and flattens its group
// tree. The live endpoint, not the on-disk state files, because the handler
// applies the rate-limit inheritance pass the files never see. finished are the
// daemon's records of sessions that ended in a herdr pane (#2374).
func fetchSessions(env herdrUsageEnv) (all []*session.SessionState, finished []session.FinishedSession, err error) {
	// #nosec G107 -- the URL is the local daemon's, from daemonaddr.ClientURL.
	resp, err := env.client.Get(env.url) //nolint:noctx
	if err != nil {
		return nil, nil, fmt.Errorf("daemon unreachable at %s: %v", env.url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("daemon at %s answered %s", env.url, resp.Status)
	}
	var payload struct {
		Groups            []*session.AgentGroup      `json:"groups"`
		FinishedSubagents []session.FinishedSubagent `json:"finished_subagents"`
		FinishedSessions  []session.FinishedSession  `json:"finished_sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, nil, fmt.Errorf("unreadable answer from daemon at %s: %v", env.url, err)
	}
	return withFinishedSubagents(flattenGroups(nil, payload.Groups), payload.FinishedSubagents), payload.FinishedSessions, nil
}

// withFinishedSubagents adds the daemon's records of removed child sessions
// (#2061) to the live list, as sessions with their final usage, so a parent's
// subagents are still found after the daemon has deleted them. A record for a
// session that is still live is skipped: the live session is the newer
// answer, and a subagent is listed once. A record never carries a launcher,
// so it can be a subagent but never a pane's root.
func withFinishedSubagents(live []*session.SessionState, finished []session.FinishedSubagent) []*session.SessionState {
	seen := make(map[string]bool, len(live)+len(finished))
	for _, s := range live {
		seen[s.SessionID] = true
	}
	out := live
	for _, f := range finished {
		if f.SessionID == "" || seen[f.SessionID] {
			continue
		}
		seen[f.SessionID] = true
		out = append(out, &session.SessionState{
			SessionID:       f.SessionID,
			ParentSessionID: f.ParentSessionID,
			Adapter:         f.Adapter,
			FirstSeen:       f.FirstSeen,
			Metrics:         f.Usage,
		})
	}
	return out
}

// flattenGroups appends every session in a dashboard group tree — nested
// groups and agents' children included — to out.
func flattenGroups(out []*session.SessionState, groups []*session.AgentGroup) []*session.SessionState {
	for _, g := range groups {
		if g != nil {
			out = flattenGroups(flattenAgents(out, g.Agents), g.Groups)
		}
	}
	return out
}

func flattenAgents(out []*session.SessionState, agents []*session.Agent) []*session.SessionState {
	for _, a := range agents {
		if a == nil {
			continue
		}
		if a.SessionState != nil {
			out = append(out, a.SessionState)
		}
		out = flattenAgents(out, a.Children)
	}
	return out
}
