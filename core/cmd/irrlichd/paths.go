package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/logging"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
)

// dataDir returns the irrlichd state directory (~/.local/share/irrlicht).
// home should come from os.UserHomeDir(); pass "" only when the lookup
// failed.
//
// IRRLICHT_HOME relocates this tree — socket, addr file, history rollups,
// the on-disk web fallback, and recordings all live beneath it. The session
// store, per-session ledgers, and cost store live under different roots
// (Application Support); stateStoreDir routes those through IRRLICHT_HOME too,
// so a dev/test daemon is fully isolated from the production install (and from
// other worktrees) without touching ~/.local/share/irrlicht/ or
// ~/Library/Application Support/Irrlicht/. Recordings still honor the narrower
// IRRLICHT_RECORDINGS_DIR override when set.
func dataDir(home string) string {
	if v := os.Getenv("IRRLICHT_HOME"); v != "" {
		return v
	}
	if home == "" {
		return "/tmp/irrlicht"
	}
	return filepath.Join(home, ".local", "share", "irrlicht")
}

// stateStoreDir returns the directory for a named state store (e.g. "instances",
// "cost", "sessions") when IRRLICHT_HOME is set, so every store nests beneath it
// for full isolation. Returns "" when IRRLICHT_HOME is unset, signaling the
// caller to keep its production-default location unchanged. Needed because the
// session repo and cost store root under ~/Library/Application Support/Irrlicht
// and ledgers under ~/.local/share/irrlicht/sessions — none of which flow
// through dataDir.
func stateStoreDir(sub string) string {
	if v := os.Getenv("IRRLICHT_HOME"); v != "" {
		return filepath.Join(v, sub)
	}
	return ""
}

// isolatedHome returns the directory this daemon was GIVEN as its own —
// IRRLICHT_HOME — or "" when it was given none.
//
// Read this next to dataDir's comment above, which says a daemon with
// IRRLICHT_HOME set is "fully isolated from the production install". That is
// true of everything routed through dataDir and stateStoreDir, and it is
// exactly the sentence that made #1449 easy to get wrong: the agent config
// files irrlicht writes on grant — ~/.claude/settings.json, ~/.codex/hooks.json,
// ~/.config/kitty/kitty.conf — follow $HOME and do NOT move with IRRLICHT_HOME.
// So this value is not "the daemon is isolated"; it is the one root a managed
// user file could live under and still be the daemon's own to write. The
// judgment is PermissionService.sharedConfigRefusal's.
func isolatedHome() string {
	return os.Getenv("IRRLICHT_HOME")
}

// resolveRecordingsDir returns where lifecycle recordings live: the
// IRRLICHT_RECORDINGS_DIR override when set, else <dir-of-socket>/recordings
// (IRRLICHT_HOME-relative via sockPath). Shared by the recorder writer and the
// History tab's read-side concurrency reader (#751) so the two never drift.
func resolveRecordingsDir(sockPath string) string {
	if d := os.Getenv("IRRLICHT_RECORDINGS_DIR"); d != "" {
		return d
	}
	return filepath.Join(filepath.Dir(sockPath), "recordings")
}

// resolveSessionRepo resolves the on-disk session store, honoring IRRLICHT_HOME
// for both the instances dir and the per-session ledger dir. It performs no
// pruning or sweeps — the daemon layers those on at startup; --diagnose must
// not mutate state. Shared so a diagnostics snapshot reads exactly the stores
// the daemon writes (no IRRLICHT_HOME drift between the two paths).
func resolveSessionRepo() (*filesystem.SessionRepository, error) {
	if dir := stateStoreDir("sessions"); dir != "" {
		metrics.SetLedgerDir(dir)
	}
	if dir := stateStoreDir("instances"); dir != "" {
		return filesystem.NewWithDir(dir), nil
	}
	return filesystem.New()
}

// buildDiagnostics constructs the diagnostics bundle service (issue #736) from
// the daemon's resolved stores. Shared by the GET /debug/bundle handler and the
// --diagnose CLI so both snapshot the exact same locations. fsRepo supplies both
// the (uncached) session list and the instances dir; ledger and log dirs honor
// IRRLICHT_HOME via the same accessors the daemon writes through.
// hookHealth is nil-meaningful: the daemon passes liveHookHealth, --diagnose
// passes nil, and hooks.json reports which it got. See hooksView. probeHealth
// (#1534) is nil-meaningful the same way and for a sharper reason — probesView
// carries it.
func buildDiagnostics(fsRepo *filesystem.SessionRepository, allAgents []agent.Agent, cfg config.Config, hookHealth func() services.HookHealthSnapshot, probeHealth func() services.ProbeHealthSnapshot, numbersOnly *services.NumbersOnlyGate) *services.DiagnosticsService {
	home, _ := os.UserHomeDir()
	ledgerDir, _ := metrics.LedgerDir()
	logsDir, _ := logging.LogDir()
	return services.NewDiagnosticsService(services.DiagnosticsServiceDeps{
		Repo:           fsRepo,
		Obs:            processlifecycle.Observer(),
		IsAlive:        processlifecycle.IsAlive,
		Agents:         allAgents,
		DefaultAdapter: claudecode.AdapterName,
		Cfg:            cfg,
		Version:        Version,
		HookHealth:     hookHealth,
		ProbeHealth:    probeHealth,
		NumbersOnly:    numbersOnly,
		LedgerFilename: metrics.LedgerFilename,
		Paths: services.DiagnosticsPaths{
			Home:            home,
			InstancesDir:    fsRepo.InstancesDir(),
			LedgerDir:       ledgerDir,
			LogsDir:         logsDir,
			PermissionsFile: filepath.Join(dataDir(home), "permissions.json"),
		},
	})
}

// liveHookHealth snapshots the in-process hook-receiver counters for the
// diagnostics bundle (issue #1364). Only the daemon wires it: these counters
// accumulate in whatever process served the hooks, and --diagnose is not that
// process.
// watchdog carries the liveness half (#1368) and verifier the entry-presence
// half (#1372); either may be nil, which reads the same way the whole function
// being absent does — that section is omitted, not zeroed.
func liveHookHealth(watchdog *services.HookLivenessWatchdog, verifier *services.HookEntryVerifier) func() services.HookHealthSnapshot {
	return func() services.HookHealthSnapshot {
		rows := hookjson.UnknownEvents()
		snap := services.HookHealthSnapshot{
			UnknownEvents:       make([]services.UnknownHookEvent, 0, len(rows)),
			UnknownNamesDropped: hookjson.UnknownEventNamesDropped(),
			UnknownEventsTotal:  hookjson.UnknownEventTotal(),
			Channels:            watchdog.Snapshot(),
			ReceiptsTotal:       hookjson.HookReceiptTotal(),
			EntryReverification: verifier.Snapshot(),
		}
		for _, row := range rows {
			snap.UnknownEvents = append(snap.UnknownEvents, services.UnknownHookEvent{
				Adapter: row.Adapter,
				Event:   row.Event,
				Count:   row.Count,
			})
		}
		return snap
	}
}

// liveProbeHealth snapshots the in-process probe counters for the diagnostics
// bundle (issue #1534). Only the daemon wires it, and the reason differs from
// liveHookHealth's in the one way that matters: the --diagnose CLI is not a
// process that served no hooks, it is a process that DOES run these probes —
// building processes.json shells out to pgrep and lsof through the same
// observer — so its counts are small, real, and about nothing but its own
// bundle collection. probesView omits them rather than publishing numbers that
// would look like the daemon's.
func liveProbeHealth() func() services.ProbeHealthSnapshot {
	return func() services.ProbeHealthSnapshot {
		rows := processlifecycle.ProbeCounts()
		loops := processlifecycle.ClientLoopCounts()
		gate := processlifecycle.HostGateCounts()
		snap := services.ProbeHealthSnapshot{
			Probes:                    make([]services.ProbeCount, 0, len(rows)),
			OutcomeRule:               processlifecycle.ProbeOutcomeRule(),
			UndeclaredKinds:           processlifecycle.UndeclaredProbeKinds(),
			ClientLoops:               make([]services.ClientLoopCount, 0, len(loops)),
			ClientLoopStarvationRule:  processlifecycle.ClientLoopStarvationRule(),
			UndeclaredClientLoopKinds: processlifecycle.UndeclaredClientLoopKinds(),
			// #1525's outcomes ride this snapshot rather than one of their own:
			// an aborted walk is the downstream view of a probe that did not
			// answer, so the two figures are only useful side by side, and one
			// nil-meaningful seam is one thing to get wrong in --diagnose
			// instead of two.
			HostGate:                   make([]services.HostGateOutcomeCount, 0, len(gate)),
			HostGateOutcomeRule:        processlifecycle.HostGateOutcomeRule(),
			UndeclaredHostGateOutcomes: processlifecycle.UndeclaredHostGateOutcomes(),
		}
		for _, row := range rows {
			snap.Probes = append(snap.Probes, services.ProbeCount{
				Probe:      row.Probe,
				Answered:   row.Answered,
				Unanswered: row.Unanswered,
				MemoHits:   row.MemoHits,
			})
		}
		for _, row := range loops {
			snap.ClientLoops = append(snap.ClientLoops, services.ClientLoopCount{
				Multiplexer:       row.Multiplexer,
				CandidatesProbed:  row.CandidatesProbed,
				AbandonedOnBudget: row.AbandonedOnBudget,
				StarvedByScan:     row.StarvedByScan,
			})
		}
		for _, row := range gate {
			snap.HostGate = append(snap.HostGate, services.HostGateOutcomeCount{
				Outcome: row.Outcome,
				Count:   row.Count,
			})
		}
		return snap
	}
}

// hookAdapterNames lists the adapters that declare a hook install, so the
// liveness watchdog can publish a row for a channel that has produced no
// traffic at all — the most telling row in a bundle from a user whose hooks
// never worked once.
//
// Derived from the registry rather than written out, for the reason all.go
// exists: a hook-receiving adapter added later must not have to remember to
// appear here.
func hookAdapterNames(allAgents []agent.Agent) []string {
	var out []string
	for _, a := range allAgents {
		for _, p := range a.Permissions {
			// The hooks key, not just "declares a managed user file": since
			// #1383 widened Writes, an adapter that only patches something
			// like CLAUDE.md would otherwise earn a hook-liveness row for a
			// channel it never uses — a permanently silent channel reported
			// as broken.
			if p.Key == agent.HooksPermissionKey && p.Writes != nil {
				out = append(out, a.Identity.Name)
				break
			}
		}
	}
	return out
}

// runDiagnose writes a diagnostics bundle to the current directory and exits.
// For headless / curl-only installs that can't hit GET /debug/bundle. It
// resolves the same stores the daemon would (honoring IRRLICHT_HOME) without
// starting the daemon.
func runDiagnose() {
	fsRepo, err := resolveSessionRepo()
	if err != nil {
		log.Fatalf("diagnose: init session repo: %v", err)
	}
	cfg := config.Default()
	if v := os.Getenv("IRRLICHT_MAX_SESSION_AGE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.MaxSessionAge = d
		}
	}
	const out = "irrlicht-diag.tar.gz"
	f, err := os.Create(out)
	if err != nil {
		log.Fatalf("diagnose: create %s: %v", out, err)
	}
	defer f.Close()
	// nil hook health on purpose: this process has served no hooks, so its
	// counters are structurally zero and publishing them would read as an
	// all-clear. hooks.json says so and points at GET /debug/bundle.
	//
	// nil probe health on purpose too, and NOT for the same reason (#1534):
	// this process does run probes — WriteBundle's own processes.json walk
	// shells out through the observer — so its counters are non-zero and
	// describe only that walk. Publishing them under the daemon's field names
	// would be a plausible-looking number nobody would check. probes.json says
	// so and points at GET /debug/bundle.
	//
	// The list error is dropped on purpose: the gate that comes with it covers
	// every session, which is what the bundle needs to know.
	numbersOnly, _ := loadNumbersOnlyGate(fsRepo, func(string) {})
	if err := buildDiagnostics(fsRepo, agents.All(), cfg, nil, nil, numbersOnly).WriteBundle(f); err != nil {
		log.Fatalf("diagnose: write bundle: %v", err)
	}
	abs, _ := filepath.Abs(out)
	fmt.Printf("Wrote diagnostics bundle to %s\n", abs)
}

// socketPath returns the Unix socket path for irrlichd. It routes through
// dataDir so the IRRLICHT_HOME override is honored even when os.UserHomeDir()
// fails (dataDir maps an empty home to /tmp/irrlicht when no override is set).
func socketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(dataDir(home), "irrlichd.sock")
}

// resolveUIDir locates the directory containing the dashboard's index.html.
// See resolveUIDirFor for the search order.
func resolveUIDir() string {
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	return resolveUIDirFor(os.Getenv(envUIDir), exe, home)
}

// resolveUIDirFor is the pure variant of resolveUIDir for testing. Search
// order: env → <exe>/../Resources/web (production .app bundle) → <home>/
// .local/share/irrlicht/web (daemon-only curl install) → walk up from <exe>
// to the enclosing repo root (a directory containing .git) and check for
// platforms/web/index.html (dev checkout). Returns "" on miss.
//
// The dev walk-up is bounded by .git so it can't escape a git worktree
// into a parent repo's platforms/web/ — that bug would silently serve the
// wrong dashboard during dev.
func resolveUIDirFor(env, exe, home string) string {
	if hasIndexHTML(env) {
		return env
	}
	if cand := uiDirFromExeResources(exe); cand != "" {
		return cand
	}
	if cand := uiDirFromHome(home); cand != "" {
		return cand
	}
	return uiDirFromRepoRoot(exe)
}

// hasIndexHTML reports whether dir contains index.html — i.e. the dashboard is
// installed there. Empty dir is always a miss.
func hasIndexHTML(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "index.html")) // #nosec G703 -- dir comes from the UI-dir env override, the executable's location or $HOME (resolveUIDirFor), never request input
	return err == nil
}

// uiDirFromExeResources checks <exe>/../Resources/web, the production .app
// bundle layout. Returns "" when exe is unknown or the candidate has no UI.
func uiDirFromExeResources(exe string) string {
	if exe == "" {
		return ""
	}
	if cand := filepath.Join(filepath.Dir(exe), "..", "Resources", "web"); hasIndexHTML(cand) {
		return cand
	}
	return ""
}

// uiDirFromHome checks <home>/.local/share/irrlicht/web, the daemon-only curl
// install layout. Returns "" when home is unknown or the candidate has no UI.
func uiDirFromHome(home string) string {
	if home == "" {
		return ""
	}
	if cand := filepath.Join(dataDir(home), "web"); hasIndexHTML(cand) {
		return cand
	}
	return ""
}

// uiDirFromRepoRoot walks up from <exe> to the enclosing repo root (a
// directory containing .git) and checks for platforms/web/index.html (dev
// checkout). Returns "" on miss.
//
// The walk-up is bounded by .git so it can't escape a git worktree into a
// parent repo's platforms/web/ — that bug would silently serve the wrong
// dashboard during dev.
func uiDirFromRepoRoot(exe string) string {
	if exe == "" {
		return ""
	}
	dir := filepath.Dir(exe)
	for range 8 {
		if isGitRepoRoot(dir) {
			if cand := filepath.Join(dir, "platforms", "web"); hasIndexHTML(cand) {
				return cand
			}
			return "" // repo root found, no UI inside — don't escape
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// isGitRepoRoot reports whether dir contains a .git entry, marking it as the
// top of a git checkout or worktree.
func isGitRepoRoot(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}
