package services

import (
	"context"
	"fmt"
	"time"

	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// startWatching constructs the agent's watchers fresh, registers their
// event streams with the detector, and starts their Watch loops under a
// per-agent cancellable context. Takes s.mu internally (callers hold
// effectMu, never mu).
func (s *PermissionService) startWatching(agentName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, running := s.watching[agentName]; running {
		return
	}
	factory := s.factories[agentName]
	if factory == nil || s.registrar == nil {
		return
	}
	parent := s.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	for _, w := range factory() {
		s.registrar.AddWatcher(ctx, w)
		go func(w inbound.Watcher) {
			if err := w.Watch(ctx); err != nil && err != context.Canceled {
				s.log.LogError("agent-watcher", "", fmt.Sprintf("%s watcher error: %v", agentName, err))
			}
		}(w)
	}
	s.watching[agentName] = cancel
	s.log.LogInfo("permissions", "", fmt.Sprintf("monitoring started for %s", agentName))
}

// stopWatching cancels the agent's watcher context: Watch loops and
// detector drains exit, so existing sessions stop updating immediately.
// Takes s.mu internally (callers hold effectMu, never mu).
func (s *PermissionService) stopWatching(agentName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cancel, running := s.watching[agentName]
	if !running {
		return
	}
	cancel()
	delete(s.watching, agentName)
	s.log.LogInfo("permissions", "", fmt.Sprintf("monitoring stopped for %s", agentName))
}

// runDetectionLoop polls for live agent processes and broadcasts a
// permissions_updated message whenever any agent's detected flag flips —
// that is what makes the wizard appear when a new agent shows up. The
// loop exits for good once nothing is pending: answers only ever move
// pending → granted/denied at runtime, so with nothing left to prompt
// for, the per-agent process scans would run forever for no consumer.
func (s *PermissionService) runDetectionLoop(ctx context.Context) {
	ticker := time.NewTicker(s.detectInterval)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		done := !s.anyPendingLocked()
		s.mu.Unlock()
		if done {
			s.log.LogInfo("permissions", "", "all permissions answered — detection poller stopped")
			return
		}
		s.pollDetection()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pollDetection runs one detection pass. The (potentially slow) process
// scans happen outside the lock. Agents with a registered probe (Gas
// Town's GT_ROOT directory check) use it instead of the process matcher.
func (s *PermissionService) pollDetection() {
	cur := make(map[string]bool, len(s.agents))
	for _, a := range s.agents {
		if probe, ok := s.probes[a.Identity.Name]; ok {
			cur[a.Identity.Name] = probe()
			continue
		}
		cur[a.Identity.Name] = s.hasLive(a.Process.Match)
	}
	s.mu.Lock()
	changed := false
	for name, live := range cur {
		if s.detected[name] != live {
			s.detected[name] = live
			changed = true
		}
	}
	s.mu.Unlock()
	if changed {
		s.push.Broadcast(outbound.PushMessage{Type: outbound.PushTypePermissionsUpdated})
	}
}
