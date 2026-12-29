package session

import (
	"path/filepath"

	"irrlicht/core/domain/orchestrator"
)

// runningOrchestrators returns the non-nil, running states of orchs, in order.
func runningOrchestrators(orchs []*orchestrator.State) []*orchestrator.State {
	var out []*orchestrator.State
	for _, o := range orchs {
		if o != nil && o.Running {
			out = append(out, o)
		}
	}
	return out
}

// orchPartition is one orchestrator's share of the top-level sessions.
type orchPartition struct {
	agents      []*Agent            // global agents (no rig)
	rigAgentMap map[string][]*Agent // rig name → agents
	rigOrder    []string
}

// add files agent under its rig's bucket, or as a global agent when wi has no
// rig.
func (p *orchPartition) add(wi *workerInfo, agent *Agent) {
	if wi.Rig != "" {
		if _, exists := p.rigAgentMap[wi.Rig]; !exists {
			p.rigOrder = append(p.rigOrder, wi.Rig)
		}
		p.rigAgentMap[wi.Rig] = append(p.rigAgentMap[wi.Rig], agent)
		return
	}
	p.agents = append(p.agents, agent)
}

// buildOrchGroup assembles one orchestrator's top-level group (global agents
// plus a nested sub-group per rig) from its partition and the rigs'
// unattached workers, or returns nil when it contributed neither agents nor
// unattached workers.
func buildOrchGroup(orch *orchestrator.State, partition *orchPartition, unattached map[string][]*UnattachedWorker) *AgentGroup {
	rigGroups := buildRigGroups(orch, partition, unattached)
	if len(partition.agents) == 0 && len(rigGroups) == 0 {
		return nil
	}

	return &AgentGroup{
		Name:   orchGroupName(orch),
		Type:   orch.Adapter,
		Agents: partition.agents,
		Groups: rigGroups,
	}
}

// uniqueOrchGroupName returns name, with " (<adapter>)" appended when the
// adapter chose it (State.Name) and another top-level group already has it,
// and records the result in taken. Both clients key a top-level group by its
// name, and State.Name is user text — a worker list's status file names its
// pool — so it must not take a project's or another orchestrator's key.
// Gas Town sets no State.Name, so its group keeps the name it always had.
func uniqueOrchGroupName(orch *orchestrator.State, name string, taken map[string]bool) string {
	if orch.Name != "" && taken[name] {
		name += " (" + orch.Adapter + ")"
	}
	taken[name] = true
	return name
}

// orchGroupName is orch.Name when the adapter set one (#2148), else the base
// of orch.Root, else "Gas Town" — the rule from before State.Name existed.
func orchGroupName(orch *orchestrator.State) string {
	switch {
	case orch.Name != "":
		return orch.Name
	case orch.Root != "":
		return filepath.Base(orch.Root)
	default:
		return "Gas Town"
	}
}

// buildRigGroups returns one sub-group per rig that has sessions or
// unattached workers: rigs with sessions first, in partition order, then rigs
// whose only rows are unattached workers, in orch.Codebases order.
func buildRigGroups(orch *orchestrator.State, partition *orchPartition, unattached map[string][]*UnattachedWorker) []*AgentGroup {
	order := append([]string(nil), partition.rigOrder...)
	for _, cb := range orch.Codebases {
		if _, hasSessions := partition.rigAgentMap[cb.Name]; !hasSessions && len(unattached[cb.Name]) > 0 {
			order = append(order, cb.Name)
		}
	}

	groups := make([]*AgentGroup, 0, len(order))
	for _, rigName := range order {
		groups = append(groups, &AgentGroup{
			Name:              rigName,
			Status:            codebaseStatus(orch, rigName),
			Agents:            partition.rigAgentMap[rigName],
			UnattachedWorkers: unattached[rigName],
		})
	}
	return groups
}

// codebaseStatus returns the status of the first codebase called rigName, or
// "" when the orchestrator reports none by that name.
func codebaseStatus(orch *orchestrator.State, rigName string) string {
	for _, cb := range orch.Codebases {
		if cb.Name == rigName {
			return cb.Status
		}
	}
	return ""
}
