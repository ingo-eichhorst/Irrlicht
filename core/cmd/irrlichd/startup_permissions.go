package main

import (
	"net/http"

	"irrlicht/core/adapters/inbound/access"
	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/inbound/agents/vibe"
	gastownadapter "irrlicht/core/adapters/inbound/orchestrators/gastown"
	"irrlicht/core/adapters/inbound/orchestrators/workerlist"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/mistralvibe"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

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
// account-identity read and its weekly limits per model (#2410), Mistral Vibe's
// browser-session read (#2012), offered while a vibe process runs and never keyed on
// Chrome's directory, which would be a read before consent, the GitHub Copilot plan quota (#2011),
// which is offered while the Copilot CLI runs and not looked for in gh, and the
// Antigravity plan quota (#2366), which is offered whenever the Antigravity row
// itself is: while a process called agy runs, so not for Homebrew's (#2330).
func setAdapterLiveProbes(permService *services.PermissionService, allAgents []agent.Agent) {
	permService.SetDetectionProbe(claudecode.AccountName, adapterLiveProbe(allAgents, claudecode.AdapterName))
	permService.SetDetectionProbe(claudeusage.Name, adapterLiveProbe(allAgents, claudecode.AdapterName))
	permService.SetDetectionProbe(mistralvibe.Name, adapterLiveProbe(allAgents, vibe.AdapterName))
	permService.SetDetectionProbe(copilotaccountapi.Name, adapterLiveProbe(allAgents, copilot.AdapterName))
	permService.SetDetectionProbe(antigravityusage.Name, adapterLiveProbe(allAgents, antigravity.AdapterName))
}

// adapterLiveProbe is the detection probe for a pseudo-adapter whose
// permission is relevant exactly when the named agent adapter is running
// (Claude Code's account-identity read, Mistral Vibe's browser-session read,
// the plan quotas of GitHub Copilot and Antigravity), so it is detected by that agent's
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

// claudeAccountReader reads which account a Claude Code folder is signed in to, gated
// on its own consent.
func claudeAccountReader(permService *services.PermissionService) *claudecode.AccountReader {
	return claudecode.NewAccountReader(func() bool {
		return permService.Granted(claudecode.AccountName, claudecode.PermissionKeyAccount)
	})
}

// accountBinderFor builds the AccountBinder that attributes Claude Code and
// Codex quota snapshots to the account their home is logged into (#2095),
// each gated on its own consent.
func accountBinderFor(permService *services.PermissionService, home string, logger outbound.Logger) *services.AccountBinder {
	return services.NewAccountBinder(
		map[string]outbound.SessionAccountReader{
			claudecode.AdapterName: claudeAccountReader(permService),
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
	permService.SetDetectionProbe(processlifecycle.HerdrName, processlifecycle.HerdrDetected)
	// The record of accesses is for who runs agents from Herdr. Anyone else finds
	// its permissions in the settings and is not asked.
	permService.SetDetectionProbe(access.Name, processlifecycle.HerdrDetected)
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
	processlifecycle.LogHerdrRefusals(logger)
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
