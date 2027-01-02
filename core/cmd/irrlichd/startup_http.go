package main

import (
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"time"

	activationhandler "irrlicht/core/adapters/inbound/activation"
	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/inbound/agents/geminicli"
	"irrlicht/core/adapters/inbound/agents/hermes"
	"irrlicht/core/adapters/inbound/agents/kirocli"
	"irrlicht/core/adapters/inbound/agents/opencode"
	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/inbound/agents/vibe"
	permissionshandler "irrlicht/core/adapters/inbound/permissions"
	sessionshandler "irrlicht/core/adapters/inbound/sessions"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/git"
	"irrlicht/core/adapters/outbound/mdns"
	"irrlicht/core/adapters/outbound/relay"
	wshub "irrlicht/core/adapters/outbound/websocket"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/pkg/daemonaddr"
	"irrlicht/core/ports/outbound"
)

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
	// NumbersOnly keeps covered sessions' text out of the bundle (#2372).
	NumbersOnly *services.NumbersOnlyGate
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
	diagSvc := buildDiagnostics(deps.FSRepo, deps.AllAgents, deps.Cfg, liveHookHealth(deps.HookLiveness, deps.HookVerifier), liveProbeHealth(), deps.NumbersOnly)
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

// registerSessionRoutesDeps bundles registerSessionRoutes' dependencies.
type registerSessionRoutesDeps struct {
	CachedRepo  outbound.SessionRepository
	OrchMonitor *services.OrchestratorMonitor
	CostTracker outbound.CostTracker
	// PlanUsage lists the subscriptions and their prices, PlanPrices changes
	// one (#2369). A nil PlanUsage serves no /api/v1/plan-prices.
	PlanUsage  *services.PlanUsageTracker
	PlanPrices planPriceSetter
	// FinishedSubagents serves removed child sessions' final usage on
	// /api/v1/sessions?include=finished_subagents (#2061). nil serves none.
	FinishedSubagents outbound.FinishedSubagentStore
	// QuotaLog backs the History view's chart Plans (#2378). nil says that no
	// readings are stored.
	QuotaLog *filesystem.QuotaLog
	// FinishedSessions serves the sessions that ended in a herdr pane on
	// ?include=finished_sessions (#2374). nil serves none.
	FinishedSessions outbound.FinishedSessionStore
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
	// StandingFaults are daemon-wide faults found at start that last until a
	// restart; /api/v1/sessions lists them before the hook faults.
	StandingFaults []services.DaemonError
	// RelayIdentity names this machine in a history answer by machine (#2385).
	RelayIdentity relay.Identity
}

// registerSessionRoutes wires the sessions/history/focus endpoints. Kept
// separate from registerCoreRoutes because it needs orchMonitor.
func registerSessionRoutes(mux *http.ServeMux, deps registerSessionRoutesDeps) {
	costs := &costAttachCache{}
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(costs, deps.CachedRepo, deps.OrchMonitor, deps.CostTracker,
		deps.HookHealth, deps.ObserveGranted,
		&finishedUsage{subagents: deps.FinishedSubagents, sessions: deps.FinishedSessions, log: deps.Logger},
		deps.StandingFaults...))
	if deps.PlanUsage != nil {
		registerPlanPriceRoutes(mux, deps.PlanUsage, deps.PlanPrices, costs.clear, deps.Logger)
	}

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
	mux.HandleFunc("GET /api/v1/history", historyByMachine(deps.CostTracker, deps.RelayIdentity,
		historyPlans(deps.QuotaLog, deps.Logger,
			handleGetHistory(deps.CostTracker, deps.CachedRepo, concurrencyTracker, deps.GitResolver, deps.AutonomySpans))))

	focusService := services.NewFocusService(deps.CachedRepo, deps.Push, deps.Logger)
	// localhostOnly: focus raises a window on the machine the daemon runs on,
	// for someone who sits at it. irrlicht-focus calls it over loopback.
	mux.HandleFunc("POST /api/v1/sessions/{id}/focus",
		localhostOnly(sessionshandler.NewFocusHandler(focusService, deps.Logger)))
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
