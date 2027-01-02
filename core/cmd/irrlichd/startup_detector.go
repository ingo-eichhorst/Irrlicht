package main

import (
	"net/http"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/dsh"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/git"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// buildDetectorDeps bundles buildDetector's dependencies.
type buildDetectorDeps struct {
	DemoMode          bool
	PWPort            outbound.ProcessWatcher
	CachedRepo        outbound.SessionRepository
	Logger            outbound.Logger
	GitResolver       *git.Adapter
	MetricsCollector  outbound.MetricsCollector
	Push              outbound.PushBroadcaster
	Version           string
	Cfg               config.Config
	AllAgents         []agent.Agent
	CostTracker       outbound.CostTracker
	PlanUsage         *services.PlanUsageTracker
	AutonomySpans     outbound.AutonomySpanStore
	FinishedSubagents outbound.FinishedSubagentStore
	FinishedSessions  outbound.FinishedSessionStore
	HistoryTracker    *services.HistoryTracker
	NumbersOnly       *services.NumbersOnlyGate
	Access            *services.AccessRecorder
	DSHObserveGranted func() bool
}

// buildDetector constructs the SessionDetector (orchestrating Watchers +
// ProcessWatcher; Watchers register dynamically via AddWatcher as
// permissions are granted) plus the per-adapter watcher factories consulted
// by the PermissionService. Watcher construction is consent-gated (#570):
// instead of starting every agent's watchers at boot, each agent gets a
// factory that the PermissionService invokes only when the user grants that
// agent's observe permission — and cancels on revoke. Skipped entirely
// under demo mode, which serves only what's already on disk in instances/.
func buildDetector(deps buildDetectorDeps) (*services.SessionDetector, map[string]services.WatcherFactory) {
	// Suppress ghost proc pre-sessions for live processes whose real session
	// is already persisted. The PID discriminator in HasRealSessionForPID
	// prevents historical sessions on disk (GH #113, within MaxSessionAge)
	// from blocking new processes in the same project.
	realSessionCheck := func(projectDir string, pid int) bool {
		sessions, err := deps.CachedRepo.ListAll()
		if err != nil {
			return false
		}
		return processlifecycle.HasRealSessionForPID(sessions, projectDir, pid)
	}
	dshChildFilter := func(provider string, pid int) bool {
		if deps.DSHObserveGranted == nil || !deps.DSHObserveGranted() {
			return false
		}
		return dsh.OwnsProviderChild(provider, pid, func(parentPID int) bool {
			return visibleDSHParent(deps.CachedRepo, deps.DSHObserveGranted, parentPID)
		})
	}

	var watcherFactories map[string]services.WatcherFactory
	if !deps.DemoMode {
		watcherFactories = make(map[string]services.WatcherFactory, len(deps.AllAgents))
		for _, a := range deps.AllAgents {
			watcherFactories[a.Identity.Name] = func() []inbound.Watcher {
				ws, _ := buildAgentWatchers(a, deps.Cfg.MaxSessionAge, realSessionCheck, dshChildFilter, deps.Logger)
				return ws
			}
		}
	}

	pidDiscovers := agents.PIDDiscoverers(deps.AllAgents)
	sharedPIDOwners := agents.SharedPIDOwners(deps.AllAgents)
	releasedPIDs := agents.ReleasedPIDs(deps.AllAgents)
	currentTranscripts := agents.CurrentTranscripts(deps.AllAgents)
	processNames := agents.ProcessNames(deps.AllAgents)

	detector := services.NewSessionDetector(nil, services.SessionDetectorDeps{
		PW:                 deps.PWPort,
		Repo:               deps.CachedRepo,
		Log:                deps.Logger,
		Git:                deps.GitResolver,
		Metrics:            deps.MetricsCollector,
		Broadcaster:        deps.Push,
		Version:            deps.Version,
		ReadyTTL:           deps.Cfg.ReadySessionTTL,
		PIDDiscovers:       pidDiscovers,
		SharedPIDOwners:    sharedPIDOwners,
		ReleasedPIDs:       releasedPIDs,
		PIDClaims:          agents.PIDClaims(deps.AllAgents),
		CurrentTranscripts: currentTranscripts,
		ProcessNames:       processNames,
		LiveCWDs:           processlifecycle.LiveCWDs,
	})
	if deps.CostTracker != nil {
		detector.SetCostTracker(deps.CostTracker)
	}
	// Demo mode has no account binder, and the pass would take the seeded
	// sessions' plan usage for that of sessions without an account.
	if !deps.DemoMode {
		detector.SetPlanUsageTracker(deps.PlanUsage)
	}
	if deps.AutonomySpans != nil {
		detector.SetAutonomySpanStore(deps.AutonomySpans)
	}
	// SetFinishedSubagentStore is a bare field assignment, so a nil store
	// leaves the detector's nil default: nothing is retained.
	detector.SetFinishedSubagentStore(deps.FinishedSubagents)
	detector.SetFinishedSessionStore(deps.FinishedSessions)
	detector.SetNumbersOnlyGate(deps.NumbersOnly)
	detector.SetAccessRecorder(deps.Access)
	detector.SetHistoryTracker(deps.HistoryTracker)

	// Cache-creation regression detector (#374): per-project baseline from the
	// session repo; findings logged to events.log for the ir:agent-releases
	// consumer. Self-disables when cacheBloatThreshold <= 0 (the kill switch).
	detector.SetCacheBloatDetector(services.NewCacheBloatDetector(
		deps.CachedRepo,
		services.NewLoggerCacheBloatSink(deps.Logger),
		services.CacheBloatConfig{
			BaselineDays:       deps.Cfg.CacheBloatBaselineDays,
			Threshold:          deps.Cfg.CacheBloatThreshold,
			VersionDeltaTokens: deps.Cfg.CacheBloatVersionDeltaTokens,
			MinTurns:           deps.Cfg.CacheBloatMinTurns,
		},
	))

	return detector, watcherFactories
}

func visibleDSHParent(repo outbound.SessionRepository, consent func() bool, pid int) bool {
	if consent == nil || !consent() || repo == nil {
		return false
	}
	sessions, err := repo.ListAll()
	if err != nil {
		return false
	}
	for _, state := range sessions {
		if isVisibleDSHParent(state, pid) {
			return true
		}
	}
	return false
}

func isVisibleDSHParent(state *session.SessionState, pid int) bool {
	if state == nil || state.Adapter != dsh.AdapterName || state.PID != pid || state.TranscriptPath == "" {
		return false
	}
	return state.State == session.StateWorking || state.State == session.StateWaiting
}

type dshObserveConsent struct {
	service *services.PermissionService
}

func (c *dshObserveConsent) granted() bool {
	if c.service == nil {
		return false
	}
	return c.service.ObserveGranted(dsh.AdapterName)
}

func setupDetectorAndPermissions(mux *http.ServeMux, detectorDeps buildDetectorDeps,
	permissionDeps setupPermissionServiceDeps) (*services.SessionDetector, *services.PermissionService) {
	dshConsent := &dshObserveConsent{}
	detectorDeps.DSHObserveGranted = dshConsent.granted
	detector, watcherFactories := buildDetector(detectorDeps)
	permissionDeps.Detector = detector
	permissionDeps.WatcherFactories = watcherFactories
	permService := setupPermissionService(mux, permissionDeps)
	dshConsent.service = permService
	return detector, permService
}
