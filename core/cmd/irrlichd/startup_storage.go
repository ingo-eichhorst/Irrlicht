package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/metrics"
	wshub "irrlicht/core/adapters/outbound/websocket"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// initSessionStorage opens the filesystem session repository, prunes stale
// session files and dead proc-<pid> entries left by prior daemon lifetimes,
// and returns both the raw repo (for baseline scans) and a caching wrapper
// (returned as the outbound.SessionRepository interface since the concrete
// cached type is unexported).
func initSessionStorage(logger outbound.Logger, cfg config.Config) (*filesystem.SessionRepository, outbound.SessionRepository) {
	// Resolve the store (IRRLICHT_HOME-aware) then layer the daemon's startup
	// pruning/sweeps on top — see resolveSessionRepo, shared with --diagnose.
	fsRepo, err := resolveSessionRepo()
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to init filesystem repo: %v", err))
		os.Exit(1)
	}

	// #1797: the port logger, not the stderr fallback — see
	// SessionRepository.logger for why. Must precede the first ListAll (the
	// PruneStale below) and any sharing of fsRepo across goroutines.
	fsRepo.SetLogger(logger)

	pruned, err := fsRepo.PruneStale(cfg.MaxSessionAge)
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to prune stale sessions: %v", err))
	} else if pruned > 0 {
		logger.LogInfo("startup", "", fmt.Sprintf("pruned %d stale session files", pruned))
	}
	pruneDeadProcSessions(fsRepo, logger)
	pruneOrphanLedgers(fsRepo, logger)

	cachedRepo := filesystem.NewCachedSessionRepository(fsRepo, 3*time.Second)
	return fsRepo, cachedRepo
}

// pruneOrphanLedgers removes per-session ledger files in
// ~/.local/share/irrlicht/sessions/ that no longer correspond to any session
// known to the repo. Handles transcripts deleted while the daemon was off —
// the live-daemon case is covered by SessionDetector.onRemoved calling
// MetricsCollector.PruneEntry.
func pruneOrphanLedgers(fsRepo *filesystem.SessionRepository, logger outbound.Logger) {
	dir, err := metrics.LedgerDir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		logger.LogError("startup", "", fmt.Sprintf("ledger dir read failed: %v", err))
		return
	}
	allSessions, err := fsRepo.ListAll()
	if err != nil {
		return
	}
	removed := removeOrphanLedgerFiles(dir, entries, expectedLedgerNames(allSessions))
	if removed > 0 {
		logger.LogInfo("startup", "", fmt.Sprintf("pruned %d orphan ledger files", removed))
	}
}

// expectedLedgerNames maps each session with a transcript to its ledger
// filename, the set of ledger files that are still owned by a known session.
func expectedLedgerNames(allSessions []*session.SessionState) map[string]struct{} {
	expected := make(map[string]struct{}, len(allSessions))
	for _, s := range allSessions {
		if s.TranscriptPath == "" {
			continue
		}
		expected[metrics.LedgerFilename(s.TranscriptPath)] = struct{}{}
	}
	return expected
}

// removeOrphanLedgerFiles deletes every ledger-suffixed file in dir/entries
// that isn't in expected, returning the count removed.
func removeOrphanLedgerFiles(dir string, entries []os.DirEntry, expected map[string]struct{}) int {
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, metrics.LedgerSuffix) {
			continue
		}
		if _, ok := expected[name]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			removed++
		}
	}
	return removed
}

// pruneDeadProcSessions removes proc-<pid> session files whose backing
// process is no longer alive. These survive a daemon restart because the
// in-memory tracked map is lost, leaving orphaned proc files on disk.
func pruneDeadProcSessions(fsRepo *filesystem.SessionRepository, logger outbound.Logger) {
	allSessions, err := fsRepo.ListAll()
	if err != nil {
		return
	}
	for _, s := range allSessions {
		var pid int
		if _, err := fmt.Sscanf(s.SessionID, "proc-%d", &pid); err != nil || pid <= 0 {
			continue
		}
		if err := syscall.Kill(pid, 0); err != nil {
			_ = fsRepo.Delete(s.SessionID)
			logger.LogInfo("startup", s.SessionID, "pruned dead proc session")
		}
	}
}

// initPlanUsage loads the subscriptions, their prices and the last quota
// reading counted for each (#2369).
func initPlanUsage(logger outbound.Logger, home string) *services.PlanUsageTracker {
	return services.NewPlanUsageTracker(filesystem.NewPlanStore(dataDir(home)), logger, nil)
}

// initAccountUsage loads the limit windows of each account and has planUsage tell
// it what each session costs (#2374).
func initAccountUsage(logger outbound.Logger, home string, planUsage *services.PlanUsageTracker) *services.AccountUsageTracker {
	usage := services.NewAccountUsageTracker(filesystem.NewAccountUsageStore(dataDir(home)), logger, nil)
	planUsage.SetCostRecorder(usage.ObserveCost)
	return usage
}

// initCostTracker opens the append-only per-project cost JSONL store,
// backfills CO2 estimates onto pre-#829 rows, prunes rows older than 400 days
// (so per-year queries stay fast), and records a baseline row for every
// existing session so rates are computable without waiting for new activity.
// planPrices supplies the prices for costs on the plan basis (#2369).
func initCostTracker(logger outbound.Logger, fsRepo *filesystem.SessionRepository, planPrices func() outbound.PlanPricer) outbound.CostTracker {
	var costTracker *filesystem.CostTracker
	if dir := stateStoreDir("cost"); dir != "" {
		costTracker = filesystem.NewCostTrackerWithDir(dir)
	} else {
		var err error
		costTracker, err = filesystem.NewCostTracker()
		if err != nil {
			logger.LogError("startup", "", fmt.Sprintf("failed to init cost tracker: %v", err))
			return nil
		}
	}
	// One-time migration (issue #829): estimate CO2 for history recorded
	// before the field existed, so upgrading doesn't leave the CO2 chart
	// flat at zero for activity that's already on disk. Idempotent — see
	// BackfillCO2's marker file.
	if err := costTracker.BackfillCO2(); err != nil {
		logger.LogError("startup", "", fmt.Sprintf("cost tracker CO2 backfill failed: %v", err))
	}
	// Route provider resolution through services.ProviderForSession so the
	// evidence rule lives in one place (issue #1994: a session's own native
	// quota snapshot is confirmed evidence; an adapter name or a configured
	// credential list is not). As of #1994 this resolves identically to the
	// tracker's own built-in default — pi/opencode wrapper agents no longer
	// attribute to an inherited subscription here, since that inheritance
	// was credential-based, not session evidence — but centralizing it keeps
	// a single call site ready for whatever evidence source lands next.
	costTracker.SetProviderResolver(func(s *session.SessionState) string {
		return services.ProviderForSession(s)
	})
	costTracker.SetPlanPrices(planPrices)
	if err := costTracker.Prune(costRetentionDays); err != nil {
		logger.LogError("startup", "", fmt.Sprintf("cost tracker prune failed: %v", err))
	}
	allSessions, err := fsRepo.ListAll()
	if err != nil {
		return costTracker
	}
	for _, s := range allSessions {
		if err := costTracker.RecordBaseline(s); err != nil {
			logger.LogError("startup", s.SessionID, fmt.Sprintf("cost tracker baseline failed: %v", err))
		}
	}
	return costTracker
}

// initAutonomySpanStore opens the append-only per-project autonomy span JSONL
// store and prunes rows older than 400 days.
//
// Same directory model, same 400 days, and deliberately the same call site as
// initCostTracker above (#1905): the two logs are the daemon's only unconditional
// append-only histories, and the one thing that must never drift between them is
// how long they keep data — a chart whose store prunes on a different schedule
// than the chart's own longest range silently truncates its own longest view.
func initAutonomySpanStore(logger outbound.Logger) outbound.AutonomySpanStore {
	var store *filesystem.AutonomySpanTracker
	if dir := stateStoreDir(autonomyStateDir); dir != "" {
		store = filesystem.NewAutonomySpanTrackerWithDir(dir)
	} else {
		var err error
		store, err = filesystem.NewAutonomySpanTracker()
		if err != nil {
			logger.LogError("startup", "", fmt.Sprintf("failed to init autonomy span store: %v", err))
			return nil
		}
	}
	if err := store.Prune(costRetentionDays); err != nil {
		logger.LogError("startup", "", fmt.Sprintf("autonomy span prune failed: %v", err))
	}
	return store
}

// initFinishedSubagentStore opens the store of removed child sessions' final
// usage (#2061) — under IRRLICHT_HOME when the daemon is isolated, else the
// app-support dir — or returns nil, which disables it, when neither resolves.
func initFinishedSubagentStore(logger outbound.Logger) outbound.FinishedSubagentStore {
	if dir := stateStoreDir(finishedSubagentsStateDir); dir != "" {
		return filesystem.NewFinishedSubagentStoreWithDir(dir)
	}
	store, err := filesystem.NewFinishedSubagentStore()
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to init finished-subagent store: %v", err))
		return nil
	}
	return store
}

// finishedSubagentsStateDir is that store's subdirectory under IRRLICHT_HOME.
const finishedSubagentsStateDir = "finished-subagents"

// initFinishedSessionStore opens the store of the sessions that ended in a
// herdr pane (#2374), in the same place as the one above, or returns nil, which
// disables it.
func initFinishedSessionStore(logger outbound.Logger) outbound.FinishedSessionStore {
	if file := stateStoreDir(filesystem.FinishedSessionsFileName); file != "" {
		return filesystem.NewFinishedSessionStoreWithPath(file)
	}
	store, err := filesystem.NewFinishedSessionStore()
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to init finished-session store: %v", err))
		return nil
	}
	return store
}

// autonomyStateDir is the span log's subdirectory under the data dir; it
// mirrors the cost log's "cost".
const autonomyStateDir = "autonomy"

// costRetentionDays is how long both append-only logs keep rows. 400 days
// covers the longest range either chart offers (12 months) with room to spare.
const costRetentionDays = 400

// historyEventBroadcaster maps HistoryEvent (the in-memory tagged union the
// tracker emits) onto PushMessage envelopes the WebSocket hub already knows
// how to serialize.
func historyEventBroadcaster(push outbound.PushBroadcaster) func(services.HistoryEvent) {
	return func(ev services.HistoryEvent) {
		switch ev.Kind {
		case services.HistoryEventSnapshot:
			push.Broadcast(outbound.PushMessage{
				Type:        outbound.PushTypeHistorySnapshot,
				SessionID:   ev.SessionID,
				History:     ev.History,
				Generations: ev.Generations,
			})
		case services.HistoryEventTick:
			push.Broadcast(outbound.PushMessage{
				Type:              outbound.PushTypeHistoryTick,
				GranularitySec:    ev.GranularitySec,
				Buckets:           ev.Buckets,
				BucketGenerations: ev.BucketGenerations,
			})
		case services.HistoryEventUpgrade:
			p := ev.Priority
			push.Broadcast(outbound.PushMessage{
				Type:      outbound.PushTypeHistoryUpgrade,
				SessionID: ev.SessionID,
				Priority:  &p,
			})
		}
	}
}

// historySnapshotProvider builds a connect-time hydration list for the
// WebSocket hub. Each PushMessage carries the snapshot's per-granularity
// tick generations alongside the encoded history so a client can dedupe
// any tick that fires between subscribe and the first message dispatch.
func historySnapshotProvider(ht *services.HistoryTracker) wshub.ConnectSnapshots {
	return func() []outbound.PushMessage {
		all := ht.EncodeAll()
		out := make([]outbound.PushMessage, 0, len(all))
		for sid, enc := range all {
			out = append(out, outbound.PushMessage{
				Type:        outbound.PushTypeHistorySnapshot,
				SessionID:   sid,
				History:     enc.History,
				Generations: enc.Generations,
			})
		}
		return out
	}
}

// startHistoryTracker brings up the per-session rolling ring buffers used by
// the history endpoint and returns the tracker plus a cancel func. The
// caller must defer the cancel — HistoryTracker.Run calls save() in its
// ctx.Done branch, so skipping the cancel loses the final flush on clean
// shutdown and history regresses to the last periodic tick.
func startHistoryTracker(logger outbound.Logger) (*services.HistoryTracker, context.CancelFunc) {
	home, _ := os.UserHomeDir()
	ht := services.NewHistoryTrackerWithDir(dataDir(home))
	ht.Load()
	ctx, cancel := context.WithCancel(context.Background())
	go ht.Run(ctx)
	logger.LogInfo("startup", "", "history tracker started")
	return ht, cancel
}
