package main

import (
	"context"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	activationhandler "irrlicht/core/adapters/inbound/activation"
	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/inbound/agents/dsh"
	"irrlicht/core/adapters/inbound/agents/geminicli"
	"irrlicht/core/adapters/inbound/agents/hermes"
	"irrlicht/core/adapters/inbound/agents/kirocli"
	"irrlicht/core/adapters/inbound/agents/opencode"
	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/inbound/agents/vibe"
	gastownadapter "irrlicht/core/adapters/inbound/orchestrators/gastown"
	"irrlicht/core/adapters/inbound/orchestrators/workerlist"
	permissionshandler "irrlicht/core/adapters/inbound/permissions"
	sessionshandler "irrlicht/core/adapters/inbound/sessions"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/git"
	"irrlicht/core/adapters/outbound/mdns"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/adapters/outbound/mistralvibe"
	"irrlicht/core/adapters/outbound/recorder"
	"irrlicht/core/adapters/outbound/relay"
	wshub "irrlicht/core/adapters/outbound/websocket"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/daemonaddr"
	"irrlicht/core/ports/inbound"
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

// initCostTracker opens the append-only per-project cost JSONL store,
// backfills CO2 estimates onto pre-#829 rows, prunes rows older than 400 days
// (so per-year queries stay fast), and records a baseline row for every
// existing session so rates are computable without waiting for new activity.
func initCostTracker(logger outbound.Logger, fsRepo *filesystem.SessionRepository) outbound.CostTracker {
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
// this daemon's telemetry outward and accepts nothing inbound (#1875).
func setupRelay(logger outbound.Logger, push outbound.PushBroadcaster, cachedRepo outbound.SessionRepository, allAgents []agent.Agent) *relaySetup {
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
	if relayURL := os.Getenv("IRRLICHT_RELAY_URL"); relayURL != "" {
		r.publishController.Apply(true, relayURL, relay.LoadDaemonToken(dataDir(home)))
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

// registerCoreRoutesDeps bundles registerCoreRoutes' dependencies.
type registerCoreRoutesDeps struct {
	FSRepo            *filesystem.SessionRepository
	CachedRepo        outbound.SessionRepository
	HistoryTracker    *services.HistoryTracker
	Push              outbound.PushBroadcaster
	AllAgents         []agent.Agent
	Version           string
	PublishController *relay.PublishController
	Cfg               config.Config
	// HookLiveness supplies the per-adapter hook-liveness rows for hooks.json
	// (#1368). Built before this call because the diagnostics bundle is
	// registered earlier in startup than the detector that drives it.
	HookLiveness *services.HookLivenessWatchdog
	// HookVerifier supplies the entry re-verification rows for hooks.json
	// (#1372), for the same reason and with the same timing as HookLiveness:
	// built before this call, its consent collaborators injected after the
	// permission service exists.
	HookVerifier *services.HookEntryVerifier
}

// registerCoreRoutes wires the always-on API surface: session state, the
// WebSocket stream, agent/version metadata, relay publish status, pprof, and
// the diagnostics bundle. The sessions endpoint itself is registered
// separately by registerSessionRoutes, once orchMonitor is available.
func registerCoreRoutes(mux *http.ServeMux, deps registerCoreRoutesDeps) {
	mux.HandleFunc("GET /state", handleGetState(deps.CachedRepo))

	hub := wshub.NewHub(deps.Push, historySnapshotProvider(deps.HistoryTracker))
	mux.HandleFunc("GET /api/v1/sessions/stream", hub.ServeWS)
	mux.HandleFunc("GET /api/v1/agents", handleGetAgents(deps.AllAgents))
	mux.HandleFunc("GET /api/v1/version", handleGetVersion(deps.Version))
	mux.HandleFunc("GET /api/v1/relay/publish", handleGetPublishStatus(deps.PublishController))
	// PUT reconfigures publishing on the running daemon (issue #722). Loopback
	// only: it mutates forwarder config and carries the relay token in its body.
	mux.HandleFunc("PUT /api/v1/relay/publish", localhostOnly(handlePutPublishStatus(deps.PublishController)))

	// pprof debug endpoints for runtime profiling (localhost only).
	mux.HandleFunc("GET /debug/pprof/", localhostOnly(pprof.Index))
	mux.HandleFunc("GET /debug/pprof/cmdline", localhostOnly(pprof.Cmdline))
	mux.HandleFunc("GET /debug/pprof/profile", localhostOnly(pprof.Profile))
	mux.HandleFunc("GET /debug/pprof/symbol", localhostOnly(pprof.Symbol))
	mux.HandleFunc("GET /debug/pprof/trace", localhostOnly(pprof.Trace))

	// Diagnostics bundle (issue #736): a redacted .tar.gz of session state,
	// per-PID liveness, trimmed logs, and config for bug reports. Localhost
	// only — it carries session paths and (pre-redaction) process argv. Reads
	// fsRepo directly for a fresh, uncached snapshot.
	diagSvc := buildDiagnostics(deps.FSRepo, deps.AllAgents, deps.Cfg, liveHookHealth(deps.HookLiveness, deps.HookVerifier), liveProbeHealth())
	mux.HandleFunc("GET /debug/bundle", localhostOnly(handleDiagnosticsBundle(diagSvc)))
}

// registerUIRoutes serves the dashboard's static assets from disk with one
// blanket http.FileServer, or a plain-text explainer if the UI directory
// can't be found. It serves whatever the directory holds and asserts nothing
// about its contents, which is why an incomplete release staging showed up
// here as a page that loaded and then did nothing (#1900): the dashboard's
// ES-module imports 404ed one by one. What the directory must contain is
// pinned by TestRegisterUIRoutesServesTheStagedReleaseTree, not here.
// Ensures web assets are served with the correct
// Content-Type regardless of the host OS mime.types database (absent on
// stripped Linux images — Go's content-sniffing fallback returns text/plain
// for CSS, which has no magic bytes).
func registerUIRoutes(mux *http.ServeMux, logger outbound.Logger) {
	_ = mime.AddExtensionType(".js", "application/javascript")
	_ = mime.AddExtensionType(".css", "text/css")

	if uiDir := resolveUIDir(); uiDir != "" {
		logger.LogInfo("startup", "", fmt.Sprintf("serving UI from %s", uiDir))
		mux.Handle("/", http.FileServer(http.Dir(uiDir)))
		return
	}

	logger.LogError("startup", "", fmt.Sprintf("UI directory not found — set %s to the directory containing index.html", envUIDir))
	body := fmt.Sprintf("Dashboard UI not found.\nSet %s to the directory containing index.html, or reinstall via the DMG / curl installer.\n", envUIDir)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, body)
	})
}

// newHTTPServer builds the shared http.Server for both the Unix socket and
// TCP listeners. WriteTimeout is intentionally 0: WebSocket streams and
// long-polling responses need unbounded writes, and gorilla/websocket sets
// its own per-message deadlines.
func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// setupUnixSocket creates the daemon's Unix socket, removing any stale
// socket left by a prior daemon lifetime first.
func setupUnixSocket(logger outbound.Logger) (string, net.Listener) {
	sockPath := socketPath()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0700); err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to create socket dir: %v", err))
		os.Exit(1)
	}
	os.Remove(sockPath) // remove stale socket
	unixL, err := net.Listen("unix", sockPath)
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to listen on unix socket: %v", err))
		os.Exit(1)
	}
	return sockPath, unixL
}

// setupTCPListener binds the daemon's TCP listener — default loopback;
// override with IRRLICHT_BIND_ADDR. IRRLICHT_BIND_ADDR=127.0.0.1:0 binds an
// ephemeral port (used by the startup smoke test so N daemons can run in
// parallel). Returns the listener and its actual bound address (the
// OS-assigned port when the request was :0).
func setupTCPListener(logger outbound.Logger) (net.Listener, string) {
	bindAddr := daemonaddr.BindAddr()
	tcpL, err := net.Listen("tcp", bindAddr)
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to listen on TCP %s: %v", bindAddr, err))
		os.Exit(1)
	}
	return tcpL, tcpL.Addr().String()
}

// setupMDNS advertises _irrlicht._tcp on the local network, opt-in via
// IRRLICHT_MDNS=1 to avoid broadcasting the daemon on networks the user did
// not intend to share on. Advertises the port actually bound (resolvedAddr),
// not the default — otherwise a daemon on a custom/ephemeral port would point
// discovery clients at 7837 (a dead or production port). resolvedAddr carries
// the OS-assigned port when the request was :0, so PortOf's own :0 fallback is
// never reached here.
func setupMDNS(resolvedAddr string, logger outbound.Logger) *mdns.Advertiser {
	if os.Getenv("IRRLICHT_MDNS") != "1" {
		logger.LogInfo("startup", "", "mDNS: disabled (set IRRLICHT_MDNS=1 to advertise)")
		return nil
	}
	adv, err := mdns.New(daemonaddr.PortOf(resolvedAddr))
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("mDNS advertisement failed (non-fatal): %v", err))
		return nil
	}
	logger.LogInfo("startup", "", "mDNS: advertising _irrlicht._tcp on the local network")
	return adv
}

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

// registerSessionRoutesDeps bundles registerSessionRoutes' dependencies.
type registerSessionRoutesDeps struct {
	CachedRepo  outbound.SessionRepository
	OrchMonitor *services.OrchestratorMonitor
	CostTracker outbound.CostTracker
	// FinishedSubagents serves removed child sessions' final usage on
	// /api/v1/sessions?include=finished_subagents (#2061). nil serves none.
	FinishedSubagents outbound.FinishedSubagentStore
	// AutonomySpans backs the History view's Autonomy section (#1905). nil is
	// valid and yields empty-but-valid payloads.
	AutonomySpans outbound.AutonomySpanStore
	SockPath      string
	Push          outbound.PushBroadcaster
	Logger        outbound.Logger
	GitResolver   *git.Adapter
	// HookHealth is the same live snapshot function the diagnostics bundle
	// gets (liveHookHealth). #1801 gives its two client-invisible diagnoses —
	// entries that went missing, channels that have gone silent — a second
	// outlet on /api/v1/sessions, because a hook fault degrades every
	// session's classification and until now was visible only inside a
	// `--diagnose` tarball. nil is valid and means "report no daemon-wide
	// faults", matching liveHookHealth's own nil-meaningful seam.
	HookHealth func() services.HookHealthSnapshot
	// ObserveGranted reports an adapter's observe consent, gating the auth.json
	// reads of the rate-limit inheritance pass on /api/v1/sessions (#2095).
	// nil fails closed: no wrapper file is read and nothing is inherited.
	ObserveGranted func(adapter string) bool
}

// registerSessionRoutes wires the sessions/history/focus endpoints. Kept
// separate from registerCoreRoutes because it needs orchMonitor.
func registerSessionRoutes(mux *http.ServeMux, deps registerSessionRoutesDeps) {
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(deps.CachedRepo, deps.OrchMonitor, deps.CostTracker,
		deps.HookHealth, deps.ObserveGranted, deps.FinishedSubagents))

	// History tab analytics (issue #369): trailing/calendar/custom-range cost
	// series + linear forecast, computed from the cost snapshot files. #373 adds
	// chart=yield (per-project productive-vs-reverted spend over sessions). Phase
	// 3 (#751) adds chart=agents, a concurrent-agents series reconstructed from
	// the lifecycle recordings (read-only; empty unless --record has been used).
	// #951 adds chart=dora, computed on request from deps.GitResolver — no
	// persistence, no background sweep. The tracker also reuses GitResolver to
	// fold worktree sessions into their real repo's project name (#1046).
	concurrencyTracker := filesystem.NewConcurrencyTrackerWithDir(resolveRecordingsDir(deps.SockPath), deps.GitResolver)
	// #1905 adds chart=autonomy_duration / chart=autonomy_spans, served from
	// the always-on span log rather than the opt-in recordings.
	mux.HandleFunc("GET /api/v1/history", handleGetHistory(deps.CostTracker, deps.CachedRepo, concurrencyTracker, deps.GitResolver, deps.AutonomySpans))

	focusService := services.NewFocusService(deps.CachedRepo, deps.Push, deps.Logger)
	// localhostOnly: focus raises a window on the machine the daemon runs on,
	// for someone who sits at it. irrlicht-focus calls it over loopback.
	mux.HandleFunc("POST /api/v1/sessions/{id}/focus",
		localhostOnly(sessionshandler.NewFocusHandler(focusService, deps.Logger)))
}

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
	AutonomySpans     outbound.AutonomySpanStore
	FinishedSubagents outbound.FinishedSubagentStore
	HistoryTracker    *services.HistoryTracker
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
		SessionEnded:       agents.SessionEndedProbes(deps.AllAgents),
		CurrentTranscripts: currentTranscripts,
		ProcessNames:       processNames,
		LiveCWDs:           processlifecycle.LiveCWDs,
	})
	if deps.CostTracker != nil {
		detector.SetCostTracker(deps.CostTracker)
	}
	if deps.AutonomySpans != nil {
		detector.SetAutonomySpanStore(deps.AutonomySpans)
	}
	// SetFinishedSubagentStore is a bare field assignment, so a nil store
	// leaves the detector's nil default: nothing is retained.
	detector.SetFinishedSubagentStore(deps.FinishedSubagents)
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

// setupPermissionService wires the PermissionService (issue #570): the
// single source of truth for consent state. It exercises grants (hook
// install, watcher start), undoes revokes, arbitrates wizard answers
// between the macOS and web UIs, and feeds the always-on detection poller
// that makes the wizard appear when a new agent shows up. Under demo mode
// the factories and detection are nil — the daemon never monitors anything
// live.
// setupPermissionServiceDeps bundles setupPermissionService's dependencies.
type setupPermissionServiceDeps struct {
	Detector         *services.SessionDetector
	Push             outbound.PushBroadcaster
	Logger           outbound.Logger
	Cfg              config.Config
	AllAgents        []agent.Agent
	WatcherFactories map[string]services.WatcherFactory
	DemoMode         bool
	Home             string
	// Effects are the grant/revoke effects only the daemon's runtime wiring
	// can build (consentEffects).
	Effects consentEffects
}

// herdrPaneRecorder returns the seam that stores the herdr pane a pi session
// reported about itself, for the launcher reader to use (#1936). A Node agent
// that sets process.title hides its own environment from
// sysctl(kern.procargs2), so this is the only route by which $HERDR_PANE_ID
// reaches irrlicht for pi.
//
// Gated on the SAME consent as ReadLauncherEnv, and separately rather than by
// reusing that closure: the report arrives through the pi hooks channel, which
// is granted independently, so without this check a user who turned "Terminal
// focus" off would still have their pane captured through a side channel.
// Checked per call so a revoke takes effect immediately, and dropping the
// report on arrival rather than storing it and declining to use it.
func herdrPaneRecorder(permService *services.PermissionService) services.HerdrPaneRecorder {
	return func(pid int, paneID, socketPath string) {
		if !permService.Granted(processlifecycle.LauncherName, processlifecycle.PermissionKeyLauncherEnv) {
			return
		}
		processlifecycle.RememberHerdrPane(pid, paneID, socketPath)
	}
}

// setAdapterLiveProbes registers the detection probes of the pseudo-adapters
// whose rows are offered while their agent runs: Claude Code's
// account-identity read, Mistral Vibe's browser-session read (#2012),
// offered while a vibe process runs and never keyed on Chrome's directory,
// which would be a read before consent, and the GitHub Copilot plan quota
// (#2011), which is offered while the Copilot CLI runs and not looked for in gh.
func setAdapterLiveProbes(permService *services.PermissionService, allAgents []agent.Agent) {
	permService.SetDetectionProbe(claudecode.AccountName, adapterLiveProbe(allAgents, claudecode.AdapterName))
	permService.SetDetectionProbe(mistralvibe.Name, adapterLiveProbe(allAgents, vibe.AdapterName))
	permService.SetDetectionProbe(copilotaccountapi.Name, adapterLiveProbe(allAgents, copilot.AdapterName))
}

// adapterLiveProbe is the detection probe for a pseudo-adapter whose
// permission is relevant exactly when the named agent adapter is running
// (Claude Code's account-identity read, Mistral Vibe's browser-session read,
// the GitHub Copilot plan quota), so it is detected by that agent's
// live-process matcher.
func adapterLiveProbe(allAgents []agent.Agent, adapterName string) func() bool {
	var match agent.ProcessMatcher
	for _, a := range allAgents {
		if a.Identity.Name == adapterName {
			match = a.Process.Match
			break
		}
	}
	return func() bool {
		return match != nil && processlifecycle.HasLiveProcess(match)
	}
}

// accountBinderFor builds the AccountBinder that attributes Claude Code and
// Codex quota snapshots to the account their home is logged into (#2095),
// each gated on its own consent.
func accountBinderFor(permService *services.PermissionService, home string, logger outbound.Logger) *services.AccountBinder {
	accountReader := claudecode.NewAccountReader(func() bool {
		return permService.Granted(claudecode.AccountName, claudecode.PermissionKeyAccount)
	})
	return services.NewAccountBinder(
		map[string]outbound.SessionAccountReader{
			claudecode.AdapterName: accountReader,
			// Codex is attributed to the auth.json beside the session's
			// own sessions/ folder, gated on codex's observe consent.
			codex.AdapterName: codex.NewAccountReader(func() bool { return permService.ObserveGranted(codex.AdapterName) }),
		},
		filesystem.NewAccountHomeStore(dataDir(home)), logger, nil)
}

func setupPermissionService(mux *http.ServeMux, deps setupPermissionServiceDeps) *services.PermissionService {
	detector := deps.Detector
	logger := deps.Logger
	allAgents := deps.AllAgents
	permStore := filesystem.NewPermissionStore(dataDir(deps.Home))
	// Fold the pre-wizard task-eta consent record (activation.json, issue
	// #558) into the store before the service loads it (issue #577).
	services.MigrateLegacyTaskEtaConsent(dataDir(deps.Home), permStore,
		claudecode.AdapterName, claudecode.PermissionKeyInstructions, logger)

	var hasLive services.HasLiveProcessFunc
	if !deps.DemoMode {
		hasLive = processlifecycle.HasLiveProcess
	}
	// consentCatalog (consentcatalog.go) composes the agent adapters with the
	// daemon-wide entries. It is shared with the --print-managed-files
	// and --uninstall-hooks flag paths on purpose: what the wizard offers is
	// what grant-all grants, so it has to be the same list the recorder's
	// protected file set is projected from (#1383).
	permissionAgents := consentCatalog(allAgents, deps.Effects)
	permService := services.NewPermissionService(services.PermissionServiceDeps{
		Agents:    permissionAgents,
		Store:     permStore,
		Push:      deps.Push,
		Log:       logger,
		Mode:      deps.Cfg.PermissionMode,
		Registrar: detector,
		Factories: deps.WatcherFactories,
		HasLive:   hasLive,
		// #1449: the first two decide whether an Apply may write the user's
		// real agent configs. #1769: RecordAdapters additionally narrows WHICH
		// agent's grant-all auto-grant runs at all. Nothing here is consulted
		// in ask mode.
		IsolatedHome:            isolatedHome(),
		AllowSharedConfigWrites: deps.Cfg.AllowSharedConfigWrites,
		RecordAdapters:          deps.Cfg.RecordAdapters,
	})
	// Gas Town is detected by root-directory presence (stat-only), not by
	// a live process matcher.
	permService.SetDetectionProbe(gastownadapter.Name, gastownadapter.RootDetected)
	// The worker list is detected by its status file's presence (stat-only):
	// $IRRLICHT_WORKERLIST_FILE, else workerlist.json in the data directory.
	permService.SetDetectionProbe(workerlist.Name, func() bool { return workerlist.FileDetected(dataDir(deps.Home)) })
	// Launcher and endpoint-route capture are both relevant whenever ANY
	// agent runs, so each wizard row appears alongside the first detected
	// agent's. Short-circuits on the first live match, and the detection
	// poller only runs while something is pending, so the extra scans are
	// bounded. Shared rather than duplicated per #2002's new entry — one
	// scan, two probes reading the same verdict.
	anyAgentLive := func() bool {
		for _, a := range allAgents {
			if processlifecycle.HasLiveProcess(a.Process.Match) {
				return true
			}
		}
		return false
	}
	permService.SetDetectionProbe(processlifecycle.LauncherName, anyAgentLive)
	permService.SetDetectionProbe(processlifecycle.EndpointName, anyAgentLive)
	// kitty is a host integration, not an agent: detected by a live kitty
	// process or an existing kitty config directory.
	permService.SetDetectionProbe(processlifecycle.KittyName, processlifecycle.KittyDetected)
	setAdapterLiveProbes(permService, allAgents)

	// Capture terminal/IDE identity at first PID assignment so the menu-bar
	// app can jump back to the launching terminal on row/notification click.
	// Consent-gated per capture (#570): checked on every call so a revoke
	// takes effect immediately; without the grant, click-to-focus falls
	// back to app-level activation.
	detector.SetLauncherEnvReader(func(pid int) (*session.Launcher, bool) {
		if !permService.Granted(processlifecycle.LauncherName, processlifecycle.PermissionKeyLauncherEnv) {
			// Not "there is no host" — "we were not allowed to look". A revoke
			// must not clear the hosts captured while the grant was live
			// (#1485).
			return nil, false
		}
		return processlifecycle.ReadLauncherEnv(pid)
	})
	// Observe a session's provider endpoint at the same first-PID-assignment
	// point as launcher capture, gated on its OWN permission (#2002) — never
	// the launcher grant above, and never read at all while denied.
	// ObserveRoute itself distinguishes denied from every other outcome, so
	// the closure only has to forward the current grant state. A Claude Code
	// session resolves the URL from its settings files before its env
	// (#2010); every other adapter keeps the env-only read — those files are
	// Claude Code's and say nothing about another agent's route.
	detector.SetRouteReader(processlifecycle.SessionRouteReader(claudecode.AdapterName, func() bool {
		return permService.Granted(processlifecycle.EndpointName, processlifecycle.PermissionKeyEndpointEnv)
	}))
	// Let a pi session tell us which herdr pane it is in, for the reader
	// above to use (#1936).
	detector.SetHerdrPaneRecorder(herdrPaneRecorder(permService))
	// Flag detached Claude Code background agents (Agent View bg agents that keep
	// running in the daemon pool) so the UI can badge them instead of showing a
	// phantom row (#744). Reads ~/.claude/sessions/<pid>.json, gated by the same
	// transcripts/observe consent as other claude process reads (#570).
	detector.SetBackgroundReader(func(pid int) *session.BackgroundAgent {
		if !permService.Granted(claudecode.AdapterName, claudecode.PermissionKeyTranscripts) {
			return nil
		}
		name, ok := claudecode.ReadBackgroundMeta(pid)
		if !ok {
			return nil
		}
		return &session.BackgroundAgent{Name: name}
	})
	// Let the liveness sweep reap a session bound to a still-alive PID that is
	// the adapter's background infra rather than the session — Claude Code's
	// --bg-spare pool helper outlives every session, so a mis-bound session
	// would otherwise never be reaped (#727). Demo mode never tracks live
	// processes, so leave the reaper unwired there.
	if !deps.DemoMode {
		detector.SetInfraReaper(agents.ArgvExcluders(allAgents), processlifecycle.ReadArgv)
		// Recognize a root bound to its adapter's session host — codex's
		// app-server, opencode 2.x's service. The presession sweep then
		// retires a codex TUI's placeholder once a root in its cwd binds to
		// the app-server (#2082), the ready TTL ends an idle opencode root
		// the live service still hosts, and such a root captures no launcher
		// from the service (#2107). Wired together with SetLauncherPIDs below:
		// an adapter with no LauncherPID is read as one whose hosts have no
		// client.
		detector.SetSessionHosts(agents.SessionHosts(allAgents), processlifecycle.ReadArgv)
		// Read a hosted codex root's launcher from its TUI when that TUI is
		// the only one in the root's cwd, rather than from the daemon (#2083).
		detector.SetLauncherPIDs(agents.LauncherPIDs(allAgents))
		// End a hosted codex root when its TUI exits, rather than when the
		// app-server lets go of the thread a minute later (#2233).
		detector.SetClientPIDs(agents.ClientPIDs(allAgents))
		detector.SetLauncherReadGate(func() bool {
			return permService.Granted(processlifecycle.LauncherName, processlifecycle.PermissionKeyLauncherEnv)
		})
		// Reject a candidate PID launched by something other than a known
		// terminal or IDE before a session is ever created — e.g. CodexBar
		// keeping an Antigravity `agy` process running in the background for
		// quota polling, with no distinguishing argv or cwd (#784). Demo mode
		// never tracks live processes, so leave the gate unwired there.
		// HostGate rather than IsKnownInteractiveHost: same verdict (both go
		// through one hostGateFor), plus the aborted-walk line and the outcome
		// counters probes.json publishes (#1525).
		detector.SetHostGate(agents.RequireKnownHost(allAgents), processlifecycle.HostGate(logger))
		// The gate judges only the Antigravity CLI that is called `agy`: a
		// Homebrew one was never judged, and starting to would hide its sessions
		// in every terminal the gate does not know (#2330).
		detector.SetHostGatePIDs(agents.HostGatePIDs(allAgents))
		// Consent gate for the detector's own transcript reads (startup seed +
		// stale-working refresh of PERSISTED sessions) — the watcher pipeline
		// is gated by construction, but these two paths read repo-listed
		// transcripts directly and must honor per-adapter consent too (#570).
		// Demo mode keeps the gate open: it serves synthetic seeded sessions
		// and never reads live agent files in the first place.
		detector.SetConsentGate(permService.ObserveGranted)
		// Attribute Claude Code quota snapshots to the account their home is
		// logged into (#2095), gated on the account permission's own consent.
		// Demo mode serves synthetic sessions with no real identity file, so
		// it is left unwired there.
		detector.SetAccountBinder(accountBinderFor(permService, deps.Home, logger))
	}

	registerPermissionRoutes(mux, permService, logger)

	return permService
}

// registerPermissionRoutes wires the consent API: the snapshot every surface
// reads, and the routes that change consent.
func registerPermissionRoutes(mux *http.ServeMux, permService *services.PermissionService, logger outbound.Logger) {
	mux.HandleFunc("GET /api/v1/permissions",
		permissionshandler.NewGetHandler(permService, logger))
	// localhostOnly: consent is given on the machine it applies to. A LAN
	// dashboard shows the snapshot above and cannot change it.
	mux.HandleFunc("POST /api/v1/permissions/answer",
		localhostOnly(permissionshandler.NewAnswerHandler(permService, logger)))
	// Consent-changed nudge (#1425): another local process — today
	// `irrlichd --uninstall-hooks` and `irrlichd --uninstall-task-eta` (#1437) —
	// has written to permissions.json, and the
	// running daemon otherwise reads that file exactly once, at startup.
	// localhostOnly for the same reason the activation alias is: adopting a
	// stored grant can run an Apply closure that rewrites a sensitive user
	// file, so it must not be reachable from the LAN.
	mux.HandleFunc("POST /api/v1/permissions/reload",
		localhostOnly(permissionshandler.NewReloadHandler(permService, logger)))
	// Task-eta activation (issue #558): legacy alias over the
	// claude-code/instructions permission (issue #577), kept so the macOS
	// Settings toggle's wire shape stays stable. localhostOnly: the granted
	// effect rewrites a sensitive user file (~/.claude/CLAUDE.md) and must
	// not be reachable from the LAN.
	mux.HandleFunc("/api/v1/activation/task-eta",
		localhostOnly(activationhandler.NewHandler(permService,
			claudecode.AdapterName, claudecode.PermissionKeyInstructions, logger)))
}

// registerHookRoutes wires the hook receivers: Claude Code's PermissionRequest/
// PostToolUse/Stop events (routed to the detector, which satisfies
// claudecode.HookTarget) and the per-tick statusline JSON carrying rate_limits
// for Pro/Max subscribers (issue #309); plus Codex's PermissionRequest/
// PostToolUse/Stop events (issue #1171) — the detector satisfies
// codex.HookTarget the same way; plus Copilot's Notification/Stop events; plus
// Gemini CLI's Notification/AfterTool/AfterAgent events (issue #1717),
// delivered by the `irrlichd hook-post gemini-cli` beacon rather than a native
// http hook — the detector satisfies geminicli.HookTarget's extra two methods
// (HandlePermissionPromptHook, ReleasePermissionPromptHold) alongside the two
// every other receiver already calls; plus Mistral Vibe's post_agent_turn
// event (issue #1718), named post_agent from Vibe 2.21.0 (#2171), also beacon-delivered (`irrlichd hook-post
// mistral-vibe`) — the detector satisfies vibe.HookTarget's single method,
// HandleStopHook, which every other receiver already calls too; plus Kiro
// CLI's postToolUse/stop events (issue #1716), also beacon-delivered
// (`irrlichd hook-post kiro-cli`) — the detector satisfies kirocli.HookTarget
// with the same two methods codex's and copilot's receivers call; plus pi's
// agent_settled event (issue #1721), also beacon-delivered (`irrlichd
// hook-post pi`) but delivered by a JavaScript extension irrlicht installs
// into pi's own auto-discovery directory rather than by a config entry —
// pi has no config-file hook mechanism at all — with the detector
// satisfying pi.HookTarget's single method, HandleStopHook. All are
// consent-gated: hooks installed by a pre-consent daemon keep firing until
// the wizard is answered, so payloads are dropped while pending.
//
// Hermes Agent's pre_approval_request/post_approval_response/on_session_end
// events (issue #1722) are beacon-delivered too (`irrlichd hook-post hermes`),
// and are the second receiver — after opencode's — whose adapter reads a
// SHARED STORE rather than transcript files: the approval pair is a
// blocked-on-user state hermes persists nowhere, so it is not reachable from
// state.db at any polling interval. Delivered by a `hooks:` entry in the
// user's config.yaml naming irrlicht's own binary, so unlike opencode and pi
// nothing executable is installed. The detector satisfies hermes.HookTarget's
// three methods, the same set opencode's receiver calls.
func registerHookRoutes(mux *http.ServeMux, detector *services.SessionDetector, metricsCollector outbound.MetricsCollector, permService *services.PermissionService, logger outbound.Logger) {
	// Agents post to the loopback URL daemonaddr resolves, so every receiver
	// sits behind localhostOnly. post is the one place that adds the guard;
	// register a new receiver through it. It takes an http.Handler because each
	// constructor returns a hookjson.HookHandler — the handler together with
	// the confiner it enforces #1361 with (issue #1390).
	post := func(path string, h http.Handler) {
		mux.HandleFunc("POST "+path, localhostOnly(h.ServeHTTP))
	}
	post(claudecode.HookEndpointPath,
		claudecode.NewHookHandler(detector, metricsCollector, permService, logger))
	post(claudecode.StatuslineEndpointPath,
		claudecode.NewStatuslineHandler(metricsCollector, permService, logger))
	post(codex.HookEndpointPath, codex.NewHookHandler(detector, permService, logger))
	post(copilot.HookEndpointPath, copilot.NewHookHandler(detector, permService, logger))
	post(geminicli.HookEndpointPath, geminicli.NewHookHandler(detector, permService, logger))
	post(vibe.HookEndpointPath, vibe.NewHookHandler(detector, permService, logger))
	post(kirocli.HookEndpointPath, kirocli.NewHookHandler(detector, permService, logger))
	post(pi.HookEndpointPath, pi.NewHookHandler(detector, permService, logger))
	post(opencode.HookEndpointPath, opencode.NewHookHandler(detector, permService, logger))
	post(hermes.HookEndpointPath, hermes.NewHookHandler(detector, permService, logger))
	post(antigravity.HookEndpointPath, antigravity.NewHookHandler(detector, permService, logger))
}

// publishAddrFile writes the addr file and thereby signals "the daemon is
// up" — called only once every route is registered. Publishing earlier
// raced a fast client (including this package's own startup smoke test)
// against still-in-progress mux registration: a request landing in that
// window fell through to the catch-all "/" handler — surfaced as a spurious
// 503 on GET /api/v1/permissions under loaded CI (#795).
//
// Writes atomically (temp + rename) so a reader polling the file can never
// observe a half-written, truncated host:port.
func publishAddrFile(addrPath, resolvedAddr string, logger outbound.Logger) {
	tmpAddr := addrPath + ".tmp"
	if err := os.WriteFile(tmpAddr, []byte(resolvedAddr+"\n"), 0600); err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to write addr file %s: %v", tmpAddr, err))
		return
	}
	if err := os.Rename(tmpAddr, addrPath); err != nil {
		logger.LogError("startup", "", fmt.Sprintf("failed to publish addr file %s: %v", addrPath, err))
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
// Returns the cancel func for the shared context; the caller defers it.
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
	// MuseAccountSweeper polls Meta's account API for live Muse sessions
	// (#2057); nil when its transport could not be built.
	MuseAccountSweeper *services.MuseAccountSweeper
	// MistralVibeSweeper binds the Mistral Vibe plan reading to live vibe
	// sessions (#2012); nil when its transport could not be built.
	MistralVibeSweeper *services.MistralVibeSweeper
	// CopilotAccountSweeper shows the GitHub Copilot plan on the sessions
	// Copilot charged (#2011); nil when its transport could not be built.
	CopilotAccountSweeper *services.CopilotAccountSweeper
	// RoutedAccountSweepers poll the account reading of sessions bound to a
	// provider by their observed route, one per routedAccountProviders entry
	// (Z.ai's and MiniMax's quotas, #2010; DeepSeek's and OpenRouter's
	// balances, #2009). An entry is nil when its parts could not be built.
	RoutedAccountSweepers []*services.RoutedAccountSweeper
}

func startBackgroundLoops(deps startBackgroundLoopsDeps) context.CancelFunc {
	logger := deps.Logger
	detectorCtx, detectorCancel := context.WithCancel(context.Background())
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

	return detectorCancel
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
