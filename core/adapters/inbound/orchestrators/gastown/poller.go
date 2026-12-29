// Package gastown — poller invokes the gt CLI to collect rig, polecat, dog,
// and boot state, enriches it with session data, and maps it to the standardised
// orchestrator.State model.
package gastown

import (
	"context"
	"sync"
	"time"

	"irrlicht/core/domain/orchestrator"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// poller queries the gt CLI for rig, polecat, dog, and boot state and maps
// the results to the standardised orchestrator.State model.
type poller struct {
	collector *collector
	gtBin     string
	sessions  sessionLister
	// fetchTimeout bounds each gt CLI call. Defaults to defaultFetchTimeout;
	// the replay test raises it so a load-starved fake-gt subprocess can't
	// falsely time out into the fallback path (#586).
	fetchTimeout time.Duration
	// logger records gt fetch timeouts so silent fallback to cached/empty
	// state is observable in production. May be nil (e.g. tests).
	logger outbound.Logger
	// timeoutMu guards timingOut, which tracks per-fetch consecutive-timeout
	// streaks so a wedged gt binary logs once per streak, not every tick (#625).
	timeoutMu sync.Mutex
	timingOut map[string]bool
}

// newPoller creates a poller that reads from the given collector and
// shells out to gtBin for rig/polecat state.
func newPoller(collector *collector, gtBin string, sessions sessionLister) *poller {
	return &poller{
		collector:    collector,
		gtBin:        gtBin,
		sessions:     sessions,
		fetchTimeout: defaultFetchTimeout,
		timingOut:    make(map[string]bool),
	}
}

// BuildOrchestratorState fetches current gt state and returns the standardised
// orchestrator.State model. Called by Adapter on each poll tick.
func (p *poller) BuildOrchestratorState(ctx context.Context) *orchestrator.State {
	daemon := p.collector.daemonState()
	now := time.Now().UTC()
	gtRoot := p.collector.Root()

	if !p.collector.Detected() || p.gtBin == "" {
		return &orchestrator.State{
			Adapter:   "gastown",
			Running:   false,
			Root:      gtRoot,
			UpdatedAt: now,
		}
	}

	// Fetch rig list, polecat list, dog list, and boot status in parallel.
	var wg sync.WaitGroup
	var rigs []rigState
	var polecats []polecatState
	var dogs []dogState
	var boot *bootStatus

	wg.Add(4)
	go func() { defer wg.Done(); rigs = p.fetchRigs(ctx) }()
	go func() { defer wg.Done(); polecats = p.fetchPolecats(ctx) }()
	go func() { defer wg.Done(); dogs = p.fetchDogs(ctx) }()
	go func() { defer wg.Done(); boot = p.fetchBootStatus(ctx) }()
	wg.Wait()

	running := daemon != nil && daemon.Running
	return p.mapToOrchestratorState(rigs, polecats, dogs, boot, running, now)
}

// mapToOrchestratorState maps raw Gas Town types to the standardised model.
func (p *poller) mapToOrchestratorState(
	rigs []rigState,
	polecats []polecatState,
	dogs []dogState,
	boot *bootStatus,
	running bool,
	now time.Time,
) *orchestrator.State {
	gtRoot := p.collector.Root()

	icons := make(map[string]string, len(roleMeta))
	for role, meta := range roleMeta {
		icons[role] = meta.Icon
	}
	state := &orchestrator.State{
		Adapter:   "gastown",
		Running:   running,
		Root:      gtRoot,
		UpdatedAt: now,
		RoleIcons: icons,
	}

	// Get all sessions for CWD matching.
	var sessions []*session.SessionState
	if p.sessions != nil {
		sessions, _ = p.sessions.ListAll()
	}

	idx := buildSessionIndex(sessions)

	state.GlobalAgents = buildGlobalAgents(gtRoot, boot, idx)
	state.Codebases = buildCodebases(gtRoot, rigs, polecats, dogs, sessions, idx)

	return state
}
