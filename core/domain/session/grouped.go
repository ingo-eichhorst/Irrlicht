package session

import "irrlicht/core/domain/orchestrator"

// AgentGroup is a recursive container for agents and sub-groups.
// A group may contain direct agents and/or nested sub-groups.
type AgentGroup struct {
	Name   string        `json:"name"`
	Type   string        `json:"type,omitempty"`   // "gastown" for orchestrator groups
	Status string        `json:"status,omitempty"` // codebase status (e.g. "operational")
	Agents []*Agent      `json:"agents,omitempty"`
	Groups []*AgentGroup `json:"groups,omitempty"` // nested sub-groups (e.g. rigs)

	// Costs holds per-time-frame cost totals (USD) accrued within the
	// trailing window for each key. Keys: "day", "week", "month", "year".
	// Populated by the HTTP handler from the CostTracker; zero values are
	// omitted by the tracker but present keys may still be 0 when no data
	// exists in the window.
	Costs map[string]float64 `json:"costs,omitempty"`

	// PlanCosts is Costs with the share of the plan's price in place of the
	// API token cost wherever a session has one (issue #2369). Absent while no
	// plan price is known.
	PlanCosts map[string]float64 `json:"plan_costs,omitempty"`

	// UnattachedWorkers are the named orchestrator workers in this group
	// that no session is attached to — a free polecat, an idle pool slot
	// (#2140). They are kept out of Agents on purpose: an older macOS app
	// decodes every Agents entry as a session and requires session_id and
	// state, so one session-less entry there would fail its whole hydrate.
	UnattachedWorkers []*UnattachedWorker `json:"unattached_workers,omitempty"`
}

// Agent is a session with optional orchestrator role and nested children.
type Agent struct {
	*SessionState
	Role        string   `json:"role,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	Description string   `json:"description,omitempty"`
	WorkerName  string   `json:"worker_name,omitempty"`
	WorkerID    string   `json:"worker_id,omitempty"`
	Children    []*Agent `json:"children,omitempty"`
}

// BuildDashboard creates a recursive group hierarchy from a flat list of
// sessions and the states of zero or more orchestrators (#2148). nil and
// not-running states are skipped, so BuildDashboard(sessions, nil) means "no
// orchestrator".
//
// Each running orchestrator that has sessions or unattached workers gets one
// top-level group — global agents directly, rig agents in nested sub-groups —
// in argument order, ahead of the project groups. A session belongs to the
// first orchestrator whose worker map claims it; the rest are grouped by
// ProjectName.
func BuildDashboard(sessions []*SessionState, orchs ...*orchestrator.State) []*AgentGroup {
	running := runningOrchestrators(orchs)

	// 1. Build the session-to-worker map across every running orchestrator.
	workerMap := buildWorkerMaps(running, sessions)

	// 2. Index sessions and identify parent-child relationships.
	childIDs, parentChildren := indexParentChildren(sessions)

	// 3. Partition top-level sessions into each orchestrator's vs regular.
	partition := partitionSessions(sessions, workerMap, parentChildren, childIDs, len(running))

	// 4. Assemble result: one group per orchestrator, then the projects.
	var result []*AgentGroup
	taken := make(map[string]bool, len(partition.regularOrder))
	for _, key := range partition.regularOrder {
		taken[key] = true
	}
	for i, orch := range running {
		unattached := unattachedWorkersByRig(orch, i, sessions, workerMap)
		if orchGroup := buildOrchGroup(orch, partition.orchs[i], unattached); orchGroup != nil {
			orchGroup.Name = uniqueOrchGroupName(orch, orchGroup.Name, taken)
			result = append(result, orchGroup)
		}
	}
	for _, key := range partition.regularOrder {
		result = append(result, partition.regularGroupMap[key])
	}

	return result
}

// indexParentChildren identifies parent-child relationships among sessions:
// childIDs marks sessions whose ParentSessionID resolves to another session
// in the input, and parentChildren maps each such parent's SessionID to its
// children (in input order).
func indexParentChildren(sessions []*SessionState) (childIDs map[string]bool, parentChildren map[string][]*SessionState) {
	byID := make(map[string]*SessionState, len(sessions))
	for _, s := range sessions {
		byID[s.SessionID] = s
	}

	childIDs = make(map[string]bool)
	parentChildren = make(map[string][]*SessionState)
	for _, s := range sessions {
		if s.ParentSessionID != "" {
			if _, ok := byID[s.ParentSessionID]; ok {
				childIDs[s.SessionID] = true
				parentChildren[s.ParentSessionID] = append(parentChildren[s.ParentSessionID], s)
			}
		}
	}
	return childIDs, parentChildren
}

// dashboardPartition accumulates BuildDashboard's split of top-level
// sessions into each orchestrator's agents and regular project groups,
// preserving first-seen order for deterministic output.
type dashboardPartition struct {
	orchs           []*orchPartition // one per running orchestrator, by index
	regularGroupMap map[string]*AgentGroup
	regularOrder    []string
}

// partitionSessions builds an Agent tree for each top-level (non-child)
// session and buckets it into its orchestrator's partition (one of nOrchs)
// or the regular one.
func partitionSessions(sessions []*SessionState, workerMap map[string]*workerInfo, parentChildren map[string][]*SessionState, childIDs map[string]bool, nOrchs int) *dashboardPartition {
	p := &dashboardPartition{
		orchs:           make([]*orchPartition, nOrchs),
		regularGroupMap: map[string]*AgentGroup{},
	}
	for i := range p.orchs {
		p.orchs[i] = &orchPartition{rigAgentMap: map[string][]*Agent{}}
	}
	for _, s := range sessions {
		if childIDs[s.SessionID] {
			continue
		}
		agent := buildAgent(s, workerMap, parentChildren)

		if wi, isOrch := workerMap[s.SessionID]; isOrch {
			p.orchs[wi.orch].add(wi, agent)
		} else {
			p.addRegularAgent(s, agent)
		}
	}
	return p
}

// addRegularAgent files agent under its project's group, creating the group
// on first sight ("unknown" when the session has no project name).
func (p *dashboardPartition) addRegularAgent(s *SessionState, agent *Agent) {
	key := s.ProjectName
	if key == "" {
		key = "unknown"
	}
	g, ok := p.regularGroupMap[key]
	if !ok {
		g = &AgentGroup{Name: key}
		p.regularGroupMap[key] = g
		p.regularOrder = append(p.regularOrder, key)
	}
	g.Agents = append(g.Agents, agent)
}

// buildAgent recursively creates an Agent tree from a session and its children.
//
// The Agent embeds a shallow COPY of the session, not the caller's pointer:
// unifySubagents writes Subagents through the embedded SessionState, and the
// input sessions are routinely shared with concurrent JSON marshals (the
// daemon's websocket fan-out, the relay hub's push encode) — writing in place
// is a data race (#572: TSan flagged hub.go's encode racing this write via
// the relay's /api/v1/sessions handler). The group tree owning its own
// structs makes BuildAgentGroups non-mutating; nothing reads the input's
// Subagents afterwards (the detector populates session.Subagents itself
// before save/broadcast — session_detector_subagent.go).
func buildAgent(s *SessionState, workerMap map[string]*workerInfo, parentChildren map[string][]*SessionState) *Agent {
	cp := *s.ClientCopy()
	agent := &Agent{SessionState: &cp}

	// Annotate with orchestrator role.
	if wi, ok := workerMap[s.SessionID]; ok {
		agent.Role = wi.Role
		agent.Icon = wi.Icon
		agent.Description = wi.Description
		agent.WorkerName = wi.Name
		agent.WorkerID = wi.ID
	}

	// Attach children recursively.
	if children, ok := parentChildren[s.SessionID]; ok {
		agent.Children = make([]*Agent, 0, len(children))
		for _, c := range children {
			agent.Children = append(agent.Children, buildAgent(c, workerMap, parentChildren))
		}
	}

	// Unify subagents summary: merge in-process agents with file-based children.
	unifySubagents(agent)
	// Subagent enrichment can add a task estimate to a ready parent. Project
	// after enrichment so the complete client response follows the ready-state
	// metric contract without changing the source session.
	agent.SessionState = agent.SessionState.ClientCopy()

	return agent
}
