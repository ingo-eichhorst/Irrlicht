package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/agentwiring"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/adapters/inbound/orchestrators/workerlist"
	"irrlicht/core/adapters/outbound/git"
	"irrlicht/core/adapters/outbound/gtbin"
	"irrlicht/core/adapters/outbound/logging"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/config"
	"irrlicht/core/pkg/capacity"
	"irrlicht/core/pkg/daemonaddr"
	"irrlicht/core/ports/outbound"
)

// Version is injected at build time via -ldflags "-X main.Version=x.y.z".
var Version = "dev"

// The daemon's bind address and default port live in core/pkg/daemonaddr, so
// the agent hook installers resolve the same endpoint the daemon actually
// listens on rather than agreeing with it by convention (#1178).
const envUIDir = "IRRLICHT_UI_DIR"

func main() {
	args := os.Args[1:]
	if action := selectAction(args); action != actionRunDaemon {
		os.Exit(runCLIAction(action, args))
	}
	runDaemon()
}

// loadConfig builds the daemon's runtime config, applying the
// IRRLICHT_MAX_SESSION_AGE override when set and valid.
func loadConfig(logger outbound.Logger) config.Config {
	cfg := config.Default()
	if v := os.Getenv("IRRLICHT_MAX_SESSION_AGE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.MaxSessionAge = d
		} else {
			logger.LogError("startup", "", fmt.Sprintf("invalid IRRLICHT_MAX_SESSION_AGE %q, using default %s", v, cfg.MaxSessionAge))
		}
	}
	logger.LogInfo("startup", "", fmt.Sprintf("max session age: %s", cfg.MaxSessionAge))
	return cfg
}

// resolveGTPath resolves the gt binary path (GT_BIN env → common paths →
// which gt) and logs what it found. gtbin.New resolves once and Path returns
// that stored result, so the path is the one value for the daemon's life.
func resolveGTPath(logger outbound.Logger) string {
	p := gtbin.New().Path()
	if p != "" {
		logger.LogInfo("startup", "", fmt.Sprintf("gt binary: %s", p))
	} else {
		logger.LogError("startup", "", "gt binary not found (set GT_BIN or add gt to PATH)")
	}
	return p
}

// runDaemon brings up the full daemon: config, core services, HTTP routes,
// the consent-gated detection and permission stack, then serves
// until SIGTERM/SIGINT and shuts down gracefully. Each phase is wired by a
// dedicated setup function (see the startup*.go files); this is the sequencing.
func runDaemon() {
	recordEnabled := hasFlag("--record") || os.Getenv("IRRLICHT_RECORD") == "1"

	logger, err := logging.New()
	if err != nil {
		log.Fatalf("failed to initialise logger: %v", err)
	}
	defer logger.Close()

	// Hook + statusline installation is consent-gated (issue #570): the
	// PermissionService applies them when (and only when) the user grants
	// the corresponding permission — see startBackgroundLoops below.
	// Nothing under the user's home is modified before that.
	cfg := loadConfig(logger)

	go runCapacityRefreshLoop(context.Background(), logger, 30*time.Second, 256*time.Minute, 24*time.Hour)

	gtPath := resolveGTPath(logger)

	fsRepo, cachedRepo := initSessionStorage(logger, cfg)
	numbersOnly, settingsFaults := initNumbersOnly(logger, fsRepo)
	home, _ := os.UserHomeDir()
	planUsage := initPlanUsage(logger, home)
	costTracker := initCostTracker(logger, fsRepo, planUsage.Pricer)
	autonomySpans := initAutonomySpanStore(logger)
	finishedSubagents := initFinishedSubagentStore(logger)
	quotaLog := initQuotaLog(logger)
	finishedSessions := initFinishedSessionStore(logger)
	historyTracker, historyCancel := startHistoryTracker(logger)
	defer historyCancel()

	// Push broadcaster for WebSocket fan-out.
	push := services.NewPushService()

	// Stream history events (snapshots, ticks, upgrades) over the same
	// WebSocket envelope as session-state messages.
	historyTracker.SetEmitFunc(historyEventBroadcaster(push))

	// Unified registration for every inbound agent adapter. Wiring below
	// (fswatchers, process scanners, metrics parser map, PID discovery map)
	// derives from this single slice — the only place new agents need to be
	// listed. The slice itself lives in core/adapters/inbound/agents/all.go
	// so the agent-onboarding viewer can build the same metrics Registry
	// during replay without duplicating the construction.
	allAgents := agents.All()

	// Outbound relay publishing (#722) — see setupRelay's doc comment for the
	// full rationale. One-way since #1875: the daemon publishes telemetry and
	// accepts no instruction back.
	rel := setupRelay(logger, push, cachedRepo, allAgents, costTracker)
	defer rel.cancel()

	// Shared adapters for SessionDetector.
	gitResolver := git.New()
	// The metrics collector (parser map + aider/opencode overrides +
	// Claude Code fallback) is wired by agentwiring.BuildMetricsCollector,
	// the single source of truth shared with the agent-onboarding viewer.
	metricsCollector := agentwiring.BuildMetricsCollector(allAgents, agentwiring.LedgersWithoutText(numbersOnly != nil))

	// --- File-based SessionDetector (primary detection path) ---
	// Forward-reference: detector is assigned before any callbacks can fire,
	// because ProcessWatcher only invokes callbacks after
	// SessionDetector.Run() subscribes to Watcher events.
	var detector *services.SessionDetector

	// IRRLICHT_DEMO_MODE=1 disables ProcessWatcher and per-adapter Watchers
	// so the daemon serves only what's already on disk in instances/. Used by
	// tools/seed-demo-sessions to take controlled screenshots without live
	// agent processes leaking into the dropdown.
	demoMode := os.Getenv("IRRLICHT_DEMO_MODE") == "1"
	if demoMode {
		logger.LogInfo("startup", "", "IRRLICHT_DEMO_MODE=1 — process + agent watchers disabled")
	}

	pwPort, pwCleanup := setupProcessWatcher(demoMode, &detector, logger)
	if pwCleanup != nil {
		defer pwCleanup()
	}

	// Hook-liveness watchdog (#1368). Built here because it has two consumers
	// on opposite sides of startup — the diagnostics bundle registered a few
	// lines below, and the detector built further down — and neither exists
	// yet. Its two collaborators are injected as they appear; until both are,
	// it reports every channel disarmed, which is honest: no hook can have been
	// served before the receivers are registered either.
	hookLiveness := services.NewHookLivenessWatchdog(services.HookLivenessConfig{
		SilentTurns:    cfg.HookSilentTurns,
		DefaultAdapter: claudecode.AdapterName,
		Adapters:       hookAdapterNames(allAgents),
		Receipts:       hookjson.HookReceiptsFor,
	})

	// Hook-entry re-verification loop (#1372). Same construction timing and the
	// same reason as the watchdog above: the diagnostics bundle registered a few
	// lines below reads its snapshot, and its consent collaborators do not exist
	// yet. Until SetConsent runs it reports every target unwatched and writes
	// nothing — which is honest, since nothing has been consented to either.
	//
	// Deliberately a SEPARATE object from the watchdog: that one answers "is
	// anything arriving" from receipts and turns, this one answers "are the
	// entries still there" by re-reading the file, and collapsing them would
	// merge two diagnoses whose whole value is being distinguishable.
	hookVerifier := services.NewHookEntryVerifier(services.HookEntryReverifyConfig{
		Agents:   allAgents,
		Log:      logger,
		Interval: cfg.HookReverifyInterval,
	})

	mux := http.NewServeMux()
	registerCoreRoutes(mux, registerCoreRoutesDeps{
		FSRepo:            fsRepo,
		CachedRepo:        cachedRepo,
		HistoryTracker:    historyTracker,
		Push:              push,
		AllAgents:         allAgents,
		Version:           Version,
		PublishController: rel.publishController,
		Cfg:               cfg,
		HookLiveness:      hookLiveness,
		HookVerifier:      hookVerifier,
		NumbersOnly:       numbersOnly,
	})

	// Static web UI: served from disk out of platforms/web/. The dashboard is
	// an ES-module graph, not a fixed handful of files — every module
	// irrlicht.js imports has to be in the served directory or the browser
	// 404s the graph and renders nothing (#1900). tools/build-release.sh's
	// WEB_FILES is the list that ships; what it must contain is derived and
	// checked by platforms/web/release-files.test.js, and that the routes
	// then serve it by TestRegisterUIRoutesServesTheStagedReleaseTree. API
	// routes registered above take precedence over the catch-all "/".
	registerUIRoutes(mux, logger)

	// Wrapped around the whole mux, so routes registered further down are
	// covered too.
	srv := newHTTPServer(knownHostsOnly(logger, mux))

	sockPath, unixL := setupUnixSocket(logger)

	tcpL, resolvedAddr := setupTCPListener(logger)
	// addrPath is where the "daemon is up" signal is published — see
	// publishAddrFile, called once every route below is registered. The path
	// comes from daemonaddr because client CLIs read it back from there; the
	// two must not drift (it sits next to sockPath either way).
	addrPath := daemonaddr.AddrFilePath()

	mdnsAdv := setupMDNS(resolvedAddr, logger)

	// Orchestrator adapters: detect and watch multi-agent orchestration
	// systems. Gas Town is consent-gated (#570) via the start/stop effects
	// below; the monitor itself runs regardless (idle until a watcher
	// registers) so /api/v1/sessions can always consult it.
	orchMonitor, orchCtx, orchCancel := setupOrchestratorMonitor(push, logger)
	defer orchCancel()

	// The daemon's one AccountPoller (accountpoller.go: "exactly one
	// AccountPoller per daemon"), shared by every account-quota provider:
	// Muse (issue #2007), the routed providers (routedAccountProviders),
	// Mistral Vibe (issue #2012), the GitHub Copilot plan
	// (issue #2011) and the Antigravity plan (issue #2366). Revoke and Forget act only on a provider's own keys, so
	// the providers cannot disturb each other's cached readings. Each
	// provider's grant/revoke effects wire into the permission catalog below;
	// its per-session sweep is started with the other background loops once
	// the detector exists.
	accountPoller := services.NewAccountPoller()
	museAPI := museAccountAPIEffects(logger, accountPoller)
	routedAPIs := routedAccountAPIs(logger, accountPoller)
	vibeAPI := mistralVibeEffects(logger, accountPoller)
	copilotAPI := copilotAccountAPIEffects(logger, accountPoller)
	antigravityPlan := antigravityUsageEffects(accountPoller)

	effects := accountQuotaConsentEffects(museAPI, routedAPIs, vibeAPI, copilotAPI, antigravityPlan)
	// Claude's weekly limits per model (issue #2410).
	claudeLimits := claudeUsageEffects(accountPoller, dataDir(home))
	effects.StartClaudeUsage, effects.StopClaudeUsage = claudeLimits.Start, claudeLimits.Stop
	effects.RefPrefixes = loadRefPrefixes(dataDir(home), logger)
	effects.StartGastown, effects.StopGastown = gastownEffects(orchCtx, orchMonitor, gtPath, cachedRepo, logger)
	// The worker-list watcher (#2148), consent-gated like Gas Town; its path
	// is resolved once, at startup.
	effects.StartWorkerlist, effects.StopWorkerlist = workerlistEffects(orchCtx, orchMonitor,
		workerlist.ResolvePath(dataDir(home)), logger)
	accessRecorder := newAccessRecorder(home, allAgents, logger)
	effects.DeleteAccessRecord, effects.DropAccessNames = accessRecorder.DeleteAll, accessRecorder.DropNames
	detector, permService := setupDetectorAndPermissions(mux, buildDetectorDeps{
		DemoMode:          demoMode,
		PWPort:            pwPort,
		CachedRepo:        cachedRepo,
		Logger:            logger,
		GitResolver:       gitResolver,
		MetricsCollector:  metricsCollector,
		Push:              push,
		Version:           Version,
		Cfg:               cfg,
		AllAgents:         allAgents,
		CostTracker:       costTracker,
		PlanUsage:         planUsage,
		AutonomySpans:     autonomySpans,
		FinishedSubagents: finishedSubagents,
		FinishedSessions:  finishedSessions,
		HistoryTracker:    historyTracker,
		NumbersOnly:       numbersOnly,
		Access:            accessRecorder,
	}, setupPermissionServiceDeps{
		Push:      push,
		Logger:    logger,
		Cfg:       cfg,
		AllAgents: allAgents,
		DemoMode:  demoMode,
		Home:      home,
		Effects:   effects,
	})

	connectQuotaLog(quotaLog, logger, accountPoller, detector)
	connectAccess(mux, accessRecorder, permService, cachedRepo, numbersOnly, logger)

	// Register API endpoints that need orchMonitor.
	registerSessionRoutes(mux, registerSessionRoutesDeps{
		CachedRepo:        cachedRepo,
		OrchMonitor:       orchMonitor,
		CostTracker:       costTracker,
		PlanUsage:         planUsage,
		PlanPrices:        detector,
		AutonomySpans:     autonomySpans,
		QuotaLog:          quotaLog,
		FinishedSubagents: finishedSubagents,
		FinishedSessions:  finishedSessions,
		SockPath:          sockPath,
		Push:              push,
		Logger:            logger,
		GitResolver:       gitResolver,
		// Same live snapshot registerCoreRoutes hands the diagnostics bundle
		// (#1801) — one source, two outlets, so the banner and hooks.json can
		// never disagree about whether hooks are healthy.
		HookHealth:     liveHookHealth(hookLiveness, hookVerifier),
		ObserveGranted: permService.ObserveGranted,
		StandingFaults: settingsFaults,
		RelayIdentity:  rel.publishController.Identity(),
	})

	// The watchdog's second collaborator, available only now: "is this channel
	// expected to deliver" is a consent question, and answering it before the
	// permission service exists would arm the watchdog against channels nobody
	// has agreed to install yet.
	hookLiveness.SetChannelReady(permService.HookChannelReady)
	detector.SetHookLivenessWatchdog(hookLiveness)

	// The verifier's collaborators, available for the same reason and at the
	// same moment. Both come from the permission service on purpose: the loop
	// gets no write path of its own, only the right to ask (#1372/#570).
	hookVerifier.SetConsent(permService.Granted, permService.RepairGrantedHookInstall)

	registerHookRoutes(mux, detector, metricsCollector, permService, logger)

	// Registered before publishAddrFile: once the addr file exists, every
	// reader of it treats the daemon as alive and expects a clean shutdown
	// to remove it. Installing the handler first — it costs nothing — closes
	// the window where a SIGTERM landing between the two got the default
	// disposition and killed the process before os.Remove(addrPath) below
	// ever ran (#1808). Trade-off: a SIGTERM arriving during startup is no
	// longer fatal — it is buffered in sig and only consumed once <-sig
	// below runs — so if startup itself hangs before reaching <-sig, SIGTERM
	// can no longer stop the daemon and SIGKILL is required instead (see
	// #1815 for the general shape of a startup hang going unhandled).
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)

	publishAddrFile(addrPath, resolvedAddr, logger)

	go func() { _ = srv.Serve(unixL) }()
	go func() { _ = srv.Serve(tcpL) }()

	// Lifecycle recording: opt-in via --record flag or IRRLICHT_RECORD=1.
	// Recordings default to <dataDir>/recordings, so IRRLICHT_HOME already
	// isolates them. IRRLICHT_RECORDINGS_DIR is the narrower override that
	// wins even when IRRLICHT_HOME is set, so test harnesses (e.g. the
	// onboarding factory's record path) can pin recordings somewhere specific.
	if recordEnabled {
		defer setupRecording(detector, sockPath, logger)()
	}

	paneStateReporter := newPaneStateReporter(detector, cachedRepo, finishedSubagents, push, permService, logger)

	sweepZombies(demoMode, detector, logger)

	defer startBackgroundLoops(startBackgroundLoopsDeps{
		Detector:                detector,
		CachedRepo:              cachedRepo,
		GitResolver:             gitResolver,
		PermService:             permService,
		HookVerifier:            hookVerifier,
		Cfg:                     cfg,
		DemoMode:                demoMode,
		Logger:                  logger,
		QuotaLog:                quotaLog,
		MuseAccountSweeper:      museAPI.sweeper(detector, cachedRepo, permService, logger),
		MistralVibeSweeper:      vibeAPI.sweeper(detector, cachedRepo, permService, logger),
		CopilotAccountSweeper:   copilotAPI.sweeper(detector, cachedRepo, permService, logger),
		AntigravityUsageSweeper: antigravityPlan.sweeper(detector, cachedRepo, permService, logger),
		ClaudeLimitsSweeper:     claudeLimits.sweeper(detector, cachedRepo, claudeAccountReader(permService), permService, logger),
		RoutedAccountSweepers:   routedAccountSweepers(routedAPIs, detector, cachedRepo, permService, logger),
		PaneLabelSweeper:        newPaneLabelSweeper(effects.RefPrefixes, detector, cachedRepo, permService, logger),
		PaneStateReporter:       paneStateReporter,
	})()

	logger.LogInfo("startup", "", fmt.Sprintf("irrlichd %s listening on unix:%s and tcp:%s", Version, sockPath, resolvedAddr))

	// Wait for SIGTERM or SIGINT (handler installed above, before the addr
	// file was published).
	<-sig

	logger.LogInfo("shutdown", "", "signal received, shutting down")

	// Remove the addr file so it can't outlive the daemon and mislead tooling
	// into connecting to a dead port.
	os.Remove(addrPath)

	shutdown(srv, mdnsAdv, logger)
}

// runCapacityRefreshLoop keeps the LiteLLM model-capacity cache current,
// retrying failed fetches with exponential backoff so a daemon started
// offline recovers as soon as connectivity returns (rather than waiting
// the full successInterval for the next attempt).
func runCapacityRefreshLoop(ctx context.Context, logger outbound.Logger, initialBackoff, maxBackoff, successInterval time.Duration) {
	backoff := initialBackoff
	for {
		if !capacity.IsCacheStale() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(successInterval):
			}
			continue
		}

		config, err := capacity.FetchAndCacheLiteLLMData()
		if err != nil {
			logger.LogError("capacity", "", fmt.Sprintf("remote refresh failed (retry in %s): %v", backoff, err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}

		logger.LogInfo("capacity", "", fmt.Sprintf("cached %d remote models from LiteLLM", len(config.Models)))
		backoff = initialBackoff
		select {
		case <-ctx.Done():
			return
		case <-time.After(successInterval):
		}
	}
}
