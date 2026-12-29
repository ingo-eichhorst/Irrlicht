package session

import "irrlicht/core/domain/orchestrator"

// UnattachedWorker is an orchestrator worker with no attached session. It is
// not a session: it carries no session_id and no session `state` field.
// WorkerState is the orchestrator's own Worker.State, set only when the
// orchestrator matched no session to the worker either. A worker still
// holding a SessionID from the last poll (its session ended since) gets none,
// because an adapter may have copied that session's state onto it — the Gas
// Town poller does (buildPolecatWorktrees, appendDogWorkers).
type UnattachedWorker struct {
	Role        string `json:"role,omitempty"`
	Icon        string `json:"icon,omitempty"`
	Description string `json:"description,omitempty"`
	WorkerName  string `json:"worker_name"`
	WorkerID    string `json:"worker_id,omitempty"`
	WorkerState string `json:"worker_state,omitempty"`
	// Stale and LastExit copy orchestrator.Worker's row-only indications
	// (#2148): a stale heartbeat, and the exit code of the last completed run
	// (omitted when none completed; a non-zero value shows as failed).
	Stale    bool `json:"stale,omitempty"`
	LastExit *int `json:"last_exit,omitempty"`
	// Waiting copies orchestrator.Worker.Waiting (#2145): the one worker
	// indication the clients paint in the waiting colour and notify on.
	Waiting bool `json:"waiting,omitempty"`
}

// workerInfo holds orchestrator metadata for a matched session. orch is the
// index, among BuildDashboard's running orchestrators, of the one that
// claimed the session.
type workerInfo struct {
	Role        string
	Icon        string
	Description string
	Rig         string
	Name        string
	ID          string
	orch        int
}

// rigWorkerKey identifies a codebase worker by rig and name — the pair both
// the explicit SessionID match and the CWD fallback produce.
type rigWorkerKey struct{ rig, name string }

// unattachedWorkersByRig returns, per rig, the named codebase workers of orch
// (the orchIdx-th running orchestrator) that no session in sessions is
// attached to. Only named workers qualify; see orchestrator.Worker.Name for
// that contract.
//
// Attachment is read from the sessions actually in this call, through
// workerMap, and not from a worker's own SessionID: the orchestrator state
// and the session list are read at different times (handleGetSessions), so a
// session newer than the last poll is attached by the CWD fallback while its
// worker has no SessionID yet, and a session that ended since then leaves a
// stale SessionID behind. workerMap's keys alone would count that stale id.
func unattachedWorkersByRig(orch *orchestrator.State, orchIdx int, sessions []*SessionState, workerMap map[string]*workerInfo) map[string][]*UnattachedWorker {
	attached := attachedWorkerKeys(sessions, workerMap, orchIdx)
	out := make(map[string][]*UnattachedWorker)
	for _, cb := range orch.Codebases {
		out[cb.Name] = append(out[cb.Name], rigUnattachedWorkers(cb, attached)...)
	}
	return out
}

// attachedWorkerKeys returns the rig workers of the orchIdx-th orchestrator
// that some session in sessions is attached to, by either workerMap source.
// Global agents and unnamed roles produce keys no named codebase worker looks
// up.
func attachedWorkerKeys(sessions []*SessionState, workerMap map[string]*workerInfo, orchIdx int) map[rigWorkerKey]bool {
	attached := make(map[rigWorkerKey]bool)
	for _, s := range sessions {
		if wi := workerMap[s.SessionID]; wi != nil && wi.orch == orchIdx {
			attached[rigWorkerKey{wi.Rig, wi.Name}] = true
		}
	}
	return attached
}

// rigUnattachedWorkers lists cb's named workers that are not in attached, once
// per name: clients key a worker row by group and name, so a name listed here
// is added to attached and its later duplicates are skipped like attached ones.
func rigUnattachedWorkers(cb orchestrator.Codebase, attached map[rigWorkerKey]bool) []*UnattachedWorker {
	var out []*UnattachedWorker
	for _, wt := range cb.Worktrees {
		for _, w := range wt.Workers {
			key := rigWorkerKey{cb.Name, w.Name}
			if w.Name == "" || attached[key] {
				continue
			}
			attached[key] = true
			out = append(out, &UnattachedWorker{
				Role:        w.Role,
				Icon:        w.Icon,
				Description: w.Description,
				WorkerName:  w.Name,
				WorkerID:    w.ID,
				WorkerState: ownWorkerState(w),
				Stale:       w.Stale,
				LastExit:    w.LastExit,
				Waiting:     w.Waiting,
			})
		}
	}
	return out
}

// ownWorkerState is w.State when the orchestrator matched no session to w,
// and "" otherwise (see UnattachedWorker).
func ownWorkerState(w orchestrator.Worker) string {
	if w.SessionID != "" {
		return ""
	}
	return w.State
}

// buildWorkerMaps merges every orchestrator's buildWorkerMap into one
// sessionID → workerInfo index. A session claimed by more than one goes to the
// first in orchs, and workerInfo.orch records which one that was.
func buildWorkerMaps(orchs []*orchestrator.State, sessions []*SessionState) map[string]*workerInfo {
	merged := make(map[string]*workerInfo)
	for i, orch := range orchs {
		for id, wi := range buildWorkerMap(orch, sessions) {
			if _, claimed := merged[id]; !claimed {
				wi.orch = i
				merged[id] = wi
			}
		}
	}
	return merged
}

// buildWorkerMap creates a sessionID → workerInfo index from orchestrator state.
func buildWorkerMap(orch *orchestrator.State, sessions []*SessionState) map[string]*workerInfo {
	m := make(map[string]*workerInfo)
	addGlobalAgentWorkers(m, orch)
	addCodebaseWorkers(m, orch)
	addCWDFallbackWorkers(m, orch, sessions)
	return m
}

// addGlobalAgentWorkers indexes orchestrator-level global agents (no rig)
// into m.
func addGlobalAgentWorkers(m map[string]*workerInfo, orch *orchestrator.State) {
	for _, ga := range orch.GlobalAgents {
		if ga.SessionID != "" {
			m[ga.SessionID] = &workerInfo{
				Role:        ga.Role,
				Icon:        ga.Icon,
				Description: ga.Description,
			}
		}
	}
}

// addCodebaseWorkers indexes per-rig, per-worktree workers into m.
func addCodebaseWorkers(m map[string]*workerInfo, orch *orchestrator.State) {
	for _, cb := range orch.Codebases {
		for _, wt := range cb.Worktrees {
			for _, w := range wt.Workers {
				if w.SessionID != "" {
					m[w.SessionID] = &workerInfo{
						Role:        w.Role,
						Icon:        w.Icon,
						Description: w.Description,
						Rig:         cb.Name,
						Name:        w.Name,
						ID:          w.ID,
					}
				}
			}
		}
	}
}

// addCWDFallbackWorkers fills in workerInfo for sessions not matched by an
// explicit orchestrator/worker SessionID above, by deriving a role from CWD.
func addCWDFallbackWorkers(m map[string]*workerInfo, orch *orchestrator.State, sessions []*SessionState) {
	if orch.Root == "" {
		return
	}
	for _, s := range sessions {
		if _, ok := m[s.SessionID]; ok {
			continue
		}
		iconFn := orchestrator.IconLookup(func(role string) string {
			return orch.RoleIcons[role]
		})
		ri := orchestrator.DeriveGasTownRole(s.CWD, orch.Root, iconFn)
		if ri != nil {
			m[s.SessionID] = &workerInfo{
				Role: ri.Role,
				Icon: ri.Icon,
				Rig:  ri.Rig,
				Name: ri.Name,
			}
		}
	}
}
