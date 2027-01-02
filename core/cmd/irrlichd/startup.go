package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/git"
	"irrlicht/core/adapters/outbound/mdns"
	"irrlicht/core/adapters/outbound/recorder"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// relaySetup bundles the outbound relay-publishing wiring (issue #722): the
// daemon pushes session events to a standalone irrlichtrelay over the same
// broadcaster the local WebSocket uses, so remote clients see this daemon's
// sessions without needing inbound reachability (works behind NAT). The
// PublishController owns the forwarder's lifecycle so the macOS app can
// start/stop/reconfigure publishing live over the loopback PUT
// /api/v1/relay/publish — no daemon relaunch.
type relaySetup struct {
	cancel            context.CancelFunc
	publishController *relay.PublishController
}

// setupRelay wires the PublishController (always constructed, so the
// activation endpoint can turn publishing on later) and seeds it once from
// IRRLICHT_RELAY_URL / IRRLICHT_RELAY_TOKEN so headless/standalone daemons
// keep working as before. Publishing is strictly one-way: the relay carries
// this daemon's telemetry outward and accepts nothing inbound (#1875). The
// history goes along unless the switch is off (#2385); without a cost tracker
// there is none.
func setupRelay(logger outbound.Logger, push outbound.PushBroadcaster, cachedRepo outbound.SessionRepository, allAgents []agent.Agent, costTracker outbound.CostTracker) *relaySetup {
	r := &relaySetup{}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel

	home, _ := os.UserHomeDir()
	identity, err := relay.LoadOrCreateIdentity(dataDir(home))
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("relay identity persistence failed (using ephemeral id): %v", err))
	}
	snapshot := func() ([]*session.SessionState, []relay.AgentInfo) {
		sessions, err := cachedRepo.ListAll()
		if err != nil {
			sessions = nil
		}
		infos := make([]relay.AgentInfo, 0, len(allAgents))
		for _, a := range allAgents {
			infos = append(infos, relay.AgentInfo{
				Name:         a.Identity.Name,
				DisplayName:  a.Identity.DisplayName,
				IconSVGLight: a.Identity.IconSVGLight,
				IconSVGDark:  a.Identity.IconSVGDark,
			})
		}
		return sessions, infos
	}
	// Bearer token for an auth-enabled relay: IRRLICHT_RELAY_TOKEN or
	// <dataDir>/relay-token.json (mode 0600). Empty against a no-auth relay.
	r.publishController = relay.NewPublishController(ctx, identity, push, snapshot, logger)
	usageLog, _ := costTracker.(outbound.UsageLogSource)
	r.publishController.ShareHistory(usageLog, relay.LoadHistorySwitch(dataDir(home), logger))
	if relayURL := os.Getenv("IRRLICHT_RELAY_URL"); relayURL != "" {
		r.publishController.Apply(relay.PublishConfig{Enabled: true, URL: relayURL, Token: relay.LoadDaemonToken(dataDir(home))})
	}
	return r
}

// setupProcessWatcher starts the kqueue EVFILT_PROC NOTE_EXIT monitor unless
// demo mode disables it. detector is a pointer to the not-yet-constructed
// SessionDetector: ProcessWatcher only invokes its exit callback after
// SessionDetector.Run() subscribes to Watcher events, so by the time the
// callback fires, *detector has been assigned by the caller. Returns a nil
// watcher and nil cleanup when disabled or on init failure — the caller
// treats a nil cleanup as "nothing to defer".
func setupProcessWatcher(demoMode bool, detector **services.SessionDetector, logger outbound.Logger) (outbound.ProcessWatcher, func()) {
	if demoMode {
		return nil, nil
	}
	pw, err := processlifecycle.NewMonitor(func(pid int, sessionID string) {
		(*detector).HandleProcessExit(pid, sessionID, "process watcher: pid exited (NOTE_EXIT)")
	})
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("ProcessWatcher init failed (non-fatal): %v", err))
		return nil, nil
	}
	// godre:S8188 flags procCancel as not deferred here — intentional:
	// procCancel is bundled into the returned cleanup closure for the CALLER
	// to defer at daemon-shutdown scope (see the doc comment above), not
	// within this setup function. A bare `defer procCancel()` here would
	// cancel the watcher the instant setupProcessWatcher returns.
	procCtx, procCancel := context.WithCancel(context.Background())
	go func() {
		if err := pw.Run(procCtx); err != nil && err != context.Canceled {
			logger.LogError("process-watcher", "", fmt.Sprintf("event loop error: %v", err))
		}
	}()
	return pw, func() {
		pw.Close()
		procCancel()
	}
}

// setupRecording enables lifecycle recording (opt-in via --record or
// IRRLICHT_RECORD=1), and with it the per-pass decision trace (#2222) at
// <recordings>/trace/<recording-stem>.jsonl. Always returns a cleanup func — a
// no-op on init failure — so the caller can unconditionally defer it.
func setupRecording(detector *services.SessionDetector, sockPath string, logger outbound.Logger) func() {
	recordingsDir := resolveRecordingsDir(sockPath)
	rec, err := recorder.NewJSONLRecorder(recordingsDir)
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to init lifecycle recorder: %v", err))
		return func() {
			// no-op cleanup — recorder never initialized
		}
	}
	detector.SetRecorder(rec)
	logger.LogInfo("startup", "", fmt.Sprintf("lifecycle recording enabled: %s", rec.Path()))

	// The trace is a diagnostic beside the recording: failing to open it is
	// logged and recording carries on without it. The tracer is handed over
	// only once it exists — a nil *jsonlTracer in the interface is not nil.
	tracer, err := recorder.NewJSONLTracer(rec.Path())
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to init decision trace: %v", err))
		return func() { rec.Close() }
	}
	detector.SetDecisionTracer(tracer)
	logger.LogInfo("startup", "", fmt.Sprintf("decision trace enabled: %s", tracer.Path()))
	return func() {
		rec.Close()
		tracer.Close()
	}
}

// sweepZombies runs the synchronous startup zombie sweep: before the
// detector's event loop and before the API has anything new to broadcast,
// so persisted records inherited from a prior daemon run whose process is
// gone are gone from the API too. Skipped under demo mode (which seeds
// sessions without backing processes on purpose).
func sweepZombies(demoMode bool, detector *services.SessionDetector, logger outbound.Logger) {
	if demoMode {
		return
	}
	if n := detector.CleanupZombies(); n > 0 {
		logger.LogInfo("startup", "", fmt.Sprintf("cleaned up %d zombie session(s) inherited from a prior daemon run", n))
	}
}

// startBackgroundLoops launches the detector's event loop and its
// long-running companion (the yield sweeper), then — outside demo mode —
// exercises granted
// permissions (re-apply hook/statusline installs, start watchers) and
// launches the detection poller. Effects run synchronously so a grant-all
// daemon (demo/record/test) is fully monitoring before startup proceeds.
// Returns a func that cancels the shared context and waits for the loop that has
// something to clear up; the caller defers it.
// startBackgroundLoopsDeps bundles startBackgroundLoops' dependencies.
type startBackgroundLoopsDeps struct {
	Detector     *services.SessionDetector
	CachedRepo   outbound.SessionRepository
	GitResolver  *git.Adapter
	PermService  *services.PermissionService
	HookVerifier *services.HookEntryVerifier
	Cfg          config.Config
	DemoMode     bool
	Logger       outbound.Logger
	// QuotaLog gets the past of Codex (#2378); nil when it could not be opened.
	QuotaLog *filesystem.QuotaLog
	// MuseAccountSweeper polls Meta's account API for live Muse sessions
	// (#2057); nil when its transport could not be built.
	MuseAccountSweeper *services.MuseAccountSweeper
	// MistralVibeSweeper binds the Mistral Vibe plan reading to live vibe
	// sessions (#2012); nil when its transport could not be built.
	MistralVibeSweeper *services.MistralVibeSweeper
	// CopilotAccountSweeper shows the GitHub Copilot plan on the sessions
	// Copilot charged (#2011); nil when its transport could not be built.
	CopilotAccountSweeper *services.CopilotAccountSweeper
	// AntigravityUsageSweeper shows the Antigravity plan on the sessions of the
	// agy CLI (#2366).
	AntigravityUsageSweeper *services.AntigravityUsageSweeper
	// ClaudeLimitsSweeper shows the weekly limits that a Claude plan has for
	// single models (#2410).
	ClaudeLimitsSweeper *services.ClaudeModelLimitsSweeper
	// RoutedAccountSweepers poll the account reading of sessions bound to a
	// provider by their observed route, one per routedAccountProviders entry.
	// A sweeper is nil when its parts could not be built.
	RoutedAccountSweepers []*services.RoutedAccountSweeper
	// PaneLabelSweeper gives sessions the labels of their herdr pane (#2373).
	PaneLabelSweeper *services.PaneLabelSweeper
	// PaneStateReporter shows each session's state on its herdr pane (#2373).
	PaneStateReporter *services.PaneStateReporter
}

func startBackgroundLoops(deps startBackgroundLoopsDeps) (stop func()) {
	logger := deps.Logger
	detectorCtx, detectorCancel := context.WithCancel(context.Background())
	var paneStateReporting sync.WaitGroup
	go func() {
		if err := deps.Detector.Run(detectorCtx); err != nil && err != context.Canceled {
			logger.LogError("session-detector", "", fmt.Sprintf("detector error: %v", err))
		}
	}()

	// Yield sweep (issue #373): periodically correlates `git revert` commits
	// back to the sessions that authored the reverted work, flipping their
	// YieldState to reverted. Read-mostly and fault-tolerant, so it runs in
	// every mode.
	go services.NewYieldSweeper(deps.CachedRepo, deps.GitResolver, logger, deps.Cfg.YieldSweepInterval).Run(detectorCtx)

	if !deps.DemoMode {
		deps.PermService.Start(detectorCtx)
		// Hook-entry re-verification (#1372). Started only outside demo mode
		// and only after PermService.Start, which re-applies every granted
		// install: starting it earlier would have the loop racing the boot
		// repair and reporting a clobber the daemon was already fixing.
		//
		// It is inert in demo mode by omission rather than by an internal
		// check — demo mode has no real consent state, so a loop asking
		// "is this granted" would be asking a fiction.
		go deps.HookVerifier.Run(detectorCtx)
		if deps.QuotaLog != nil {
			go fillInCodexPast(detectorCtx, deps.QuotaLog, func() bool {
				return deps.PermService.Granted(codex.AdapterName, codex.PermissionKeyTranscripts)
			}, logger, codexPastCheckInterval)
		}
		// Started after PermService.Start for the same reason: the sweep
		// reads the Muse account-API grant on every tick, and it is only real
		// outside demo mode.
		if deps.MuseAccountSweeper != nil {
			go deps.MuseAccountSweeper.Run(detectorCtx)
		}
		if deps.MistralVibeSweeper != nil {
			go deps.MistralVibeSweeper.Run(detectorCtx)
		}
		if deps.CopilotAccountSweeper != nil {
			go deps.CopilotAccountSweeper.Run(detectorCtx)
		}
		go deps.AntigravityUsageSweeper.Run(detectorCtx)
		go deps.ClaudeLimitsSweeper.Run(detectorCtx)
		go deps.PaneLabelSweeper.Run(detectorCtx)
		paneStateReporting.Go(func() { deps.PaneStateReporter.Run(detectorCtx) })
		for _, sweeper := range deps.RoutedAccountSweepers {
			if sweeper != nil {
				go sweeper.Run(detectorCtx)
			}
		}
		// Hooks are delivered by Claude Code's native `type: http` transport
		// straight to the daemon (#1161) — no curl, no shell — so there is no
		// external tool whose absence could silently no-op delivery (the reason
		// the pre-#1161 curl-on-PATH startup warning existed). The transcript
		// OpenToolStalled fallback (#488) still covers a down/unreachable daemon.
	}

	return func() {
		detectorCancel()
		// It takes its tokens off the panes on the way out.
		paneStateReporting.Wait()
	}
}

// shutdown gracefully stops mDNS advertising and the HTTP server, bounded
// by a shared deadline.
func shutdown(srv *http.Server, mdnsAdv *mdns.Advertiser, logger outbound.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if mdnsAdv != nil {
		mdnsAdv.Shutdown(ctx)
	}

	if err := srv.Shutdown(ctx); err != nil {
		logger.LogError("shutdown", "", fmt.Sprintf("graceful shutdown error: %v", err))
	}
}
