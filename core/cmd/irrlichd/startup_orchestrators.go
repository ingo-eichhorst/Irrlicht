package main

import (
	"context"
	"fmt"

	gastownadapter "irrlicht/core/adapters/inbound/orchestrators/gastown"
	"irrlicht/core/adapters/inbound/orchestrators/workerlist"
	"irrlicht/core/application/services"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// setupOrchestratorMonitor starts the multi-agent orchestration monitor. It
// runs regardless of any single orchestrator's consent state (idle until a
// watcher registers) so /api/v1/sessions can always consult it.
func setupOrchestratorMonitor(push outbound.PushBroadcaster, logger outbound.Logger) (*services.OrchestratorMonitor, context.Context, context.CancelFunc) {
	orchMonitor := services.NewOrchestratorMonitor(nil, push, logger)
	orchCtx, orchCancel := context.WithCancel(context.Background())
	go func() {
		if err := orchMonitor.Run(orchCtx); err != nil && err != context.Canceled {
			logger.LogError("orchestrator-monitor", "", fmt.Sprintf("monitor error: %v", err))
		}
	}()
	return orchMonitor, orchCtx, orchCancel
}

// orchestratorEffects builds the start/stop effect closures of one
// orchestrator's consent permission (#570): start builds the watcher — build
// returns nil when there is nothing to watch — registers it with orchMonitor
// and runs it; stop cancels both. Building happens only in start, because
// constructing a watcher may already read the orchestrator's files. The
// PermissionService runs these as the permission's Apply/Remove effects and
// serializes them, so no extra locking is needed around the watch-cancel
// state captured here.
//
// The watch context is also the monitor registration: once stop has
// cancelled it, the monitor no longer serves this orchestrator's snapshot
// (OrchestratorMonitor.AddWatcher, #2148), so a revoke takes the group off
// /api/v1/sessions at once.
func orchestratorEffects(orchCtx context.Context, orchMonitor *services.OrchestratorMonitor, build func() inbound.OrchestratorWatcher, logger outbound.Logger) (start, stop func() error) {
	var watchCancel context.CancelFunc
	start = func() error {
		if watchCancel != nil {
			return nil
		}
		w := build()
		if w == nil {
			return nil
		}
		watchCtx, cancel := context.WithCancel(orchCtx)
		watchCancel = cancel
		orchMonitor.AddWatcher(watchCtx, w)
		go func() {
			if err := w.Watch(watchCtx); err != nil && err != context.Canceled {
				logger.LogError("orchestrator-watcher", "", fmt.Sprintf("%s watcher error: %v", w.Name(), err))
			}
		}()
		return nil
	}
	stop = func() error {
		if watchCancel != nil {
			watchCancel()
			watchCancel = nil
		}
		return nil
	}
	return start, stop
}

// gastownEffects builds the "gastown/state" permission's effects: even
// constructing the adapter reads ~/gt state files, so nothing is built until
// the permission is granted.
func gastownEffects(orchCtx context.Context, orchMonitor *services.OrchestratorMonitor, gtPath string, cachedRepo outbound.SessionRepository, logger outbound.Logger) (start, stop func() error) {
	return orchestratorEffects(orchCtx, orchMonitor, func() inbound.OrchestratorWatcher {
		gtAdapter := gastownadapter.NewAdapter(gtPath, cachedRepo, logger)
		if !gtAdapter.Detected() {
			logger.LogInfo("permissions", "", "gastown granted but no Gas Town root detected — nothing to watch")
			return nil
		}
		logger.LogInfo("permissions", "", fmt.Sprintf("Gas Town detected at %s", gtAdapter.Root()))
		return gtAdapter
	}, logger)
}

// workerlistEffects builds the "workerlist/state" permission's effects
// (#2148). The watcher starts whether or not the status file exists yet: it
// watches the file's directory, so a pool that starts writing after the
// grant appears without a re-grant.
func workerlistEffects(orchCtx context.Context, orchMonitor *services.OrchestratorMonitor, path string, logger outbound.Logger) (start, stop func() error) {
	return orchestratorEffects(orchCtx, orchMonitor, func() inbound.OrchestratorWatcher {
		logger.LogInfo("permissions", "", fmt.Sprintf("worker list granted — watching %s", path))
		return workerlist.NewAdapter(path, logger)
	}, logger)
}
