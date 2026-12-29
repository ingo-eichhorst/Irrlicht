// hookinstaller.go installs irrlicht's Hermes Agent shell hooks — the two
// files this adapter writes into a user's Hermes installation (issue #1722,
// epic #1355).
//
// # The epic's verdict, and what the source actually says
//
// Epic #1355 cut hermes as "cost without payoff for now. hermes is a
// ProcessOwnedStore whose metrics `of verify` cannot validate anyway", and
// #1722 restated the payoff half as "a hook would buy event-driven
// invalidation rather than latency". Both halves are wrong, and the second
// one is wrong in the same way opencode's was.
//
// Measured against Hermes Agent v0.19.0 — read out of the Python package's own
// source, and fired live through `hermes hooks test` against an isolated
// HERMES_HOME:
//
//   - **hermes has a first-class hook system with its own CLI subcommand.**
//     `hermes hooks {list|test|revoke|doctor}` (hermes_cli/hooks.py) and a
//     growing set of lifecycle events (`VALID_HOOKS` in
//     hermes_cli/plugins.py — 23 at v0.19.0, 37 at v0.20.5 five weeks later;
//     #1773. No single count is asserted here because nothing in this
//     adapter re-derives it, and one already went stale), and THREE
//     independent subscription mechanisms — a gateway-only Python handler
//     directory, in-process Python plugins under `~/.hermes/plugins/`, and
//     SHELL hooks declared as a `hooks:` block in `~/.hermes/config.yaml`
//     (agent/shell_hooks.py). Nobody had looked; `--help` was never the
//     evidence.
//
//   - **The payoff is not invalidation.** hermes fires
//     `pre_approval_request` and `post_approval_response` around every
//     dangerous-command approval, and the pending request they bracket lives
//     in a process-local `_gateway_queues` map and a `contextvars` session
//     key. NOTHING about a request awaiting an answer reaches `state.db` —
//     the schema has `sessions`, `messages`, `session_model_usage`,
//     `state_meta`, `gateway_routing`, `compression_locks` and
//     `async_delegations`, and no approval table at all. So hermes's store
//     cannot express "the user is being asked right now", and before this
//     channel this adapter had no `waiting` state whatsoever. That is
//     opencode's shape exactly (#1719), arrived at from the other end.
//
//   - **The shell-hook route ships no code.** Unlike opencode and pi, where
//     irrlicht writes an executable artifact into the agent's plugin
//     directory, a hermes shell hook is a COMMAND LINE: hermes spawns it as
//     a subprocess with `shlex.split(...)`, `shell=False`, and pipes JSON to
//     its stdin. The command irrlicht installs names irrlicht's own binary.
//     hermes' own docs table calls this the mechanism with "inter-process
//     isolation: yes", against "no" for both Python routes.
//
//   - **hermes gates it behind its own consent, and irrlicht must satisfy
//     that consent to install anything that fires.** A configured hook does
//     not run until its `(event, command)` pair is recorded in
//     `~/.hermes/shell-hooks-allowlist.json`; without it hermes logs "not
//     allowlisted — skipped" and the permission would read `granted` with
//     nothing ever arriving. That is why this install writes TWO files and
//     declares both (Writes.Path plus Writes.Also). The allowlist entry is
//     the honest completion of the user's #570 grant, not a bypass of
//     hermes' gate: the grant IS a person answering the same question hermes'
//     TTY prompt asks, and the consent copy says so in those words.
//
// # Live re-verification against a repaired v0.19.0 install (#1766)
//
// #1765's audit ran against a hermes checkout that turned out to be stale
// (`_old/`, ~4 weeks behind) because the installed CLI was a broken shim;
// #1773 re-derived the same claims from upstream's git history instead
// (source-read only, HEAD vs origin/main, no CLI). #1766 repaired the local
// install — `hermes --version` now prints "Hermes Agent v0.19.0 (2026.7.20)
// · upstream 13f4cfeb · local e289e561" — and this section is what actually
// running it, live, against a working v0.19.0, confirmed or corrected:
//
//   - **The 23-event count.** `hermes hooks test <unknown-event>` prints
//     `VALID_HOOKS` verbatim in its "Valid events:" error line. Run live it
//     names exactly 23 events, including all three installed here and all
//     three of the control-bearing ones this adapter excludes — the same
//     number #1773 read out of the source tree, now shown by the CLI itself
//     rather than inferred from a set literal.
//   - **`extra.session_key`.** hermes ships no synthetic default payload for
//     either approval event (`hermes_cli/hooks.py`'s `_DEFAULT_PAYLOADS` has
//     no `pre_approval_request` / `post_approval_response` entry — a gap in
//     hermes' OWN test tooling, not this adapter), so reproducing the real
//     shape needs `hermes hooks test <event> --payload-file <f>` with a
//     `session_key` field in `<f>`. Fired live this way, `_serialize_payload`
//     (agent/shell_hooks.py, unchanged from the source #1773 read) puts it
//     under the response's `extra.session_key`, top-level `session_id`
//     absent — exactly the shape hooks.go's sessionID() reads.
//   - **`hermes hooks doctor` against a real installed entry** — this
//     machine's actual `~/.hermes` (all three events installed, allowlisted,
//     and firing) — found all three hooks "ran clean … observer-only", but
//     also flagged all three with a false "script modified since approval"
//     on every run. That finding was real and is now fixed: see
//     formatScriptMtimeISO's doc comment (hookinstaller_allowlist.go) for the
//     root cause (a lexicographic-vs-parsed timestamp mismatch with hermes' own
//     zero-microsecond isoformat spelling) and
//     TestFormatScriptMtimeISO_MatchesHermesConditionalMicroseconds /
//     TestFormatScriptMtimeISO_NoFalseDriftAcrossAZeroMicrosecondRoundTrip
//     (hookinstaller_test.go) for the regression coverage.
//   - **The three subscription mechanisms.** Shell hooks (this adapter's
//     route) are confirmed live end-to-end above. The other two — hermes'
//     plugin loader (`hermes_cli/plugins.py`: bundled/user
//     `~/.hermes/plugins/`/project/pip sources) and the gateway-only handler
//     path — are unchanged in the installed source and this adapter uses
//     neither, so nothing here re-verifies them beyond confirming their code
//     is still present; #1773 already covered gateway exclusion in depth via
//     source, and nothing in that area is CLI-reachable to re-check live.
//
// Nothing in the event mapping or the `minHermesVersion` floor moved: this
// is a confirmation of #1773's source-read claims by a different method
// (a working CLI instead of git history), plus one genuine, previously
// undiscovered adapter-side bug the CLI surfaced that source-reading alone
// would not have — the mtime format mismatch above.
//
// # Why `pre_tool_call` and `pre_verify` are not installed
//
// This is the #1719 safety lesson in its hermes spelling, and it is a source
// fact rather than a preference. `agent/shell_hooks._parse_response` reads a
// hook's STDOUT as a control channel for exactly two events: `pre_tool_call`
// accepts `{"action": "block"}` / `{"decision": "block"}` and vetoes the tool
// call, and `pre_verify` accepts `{"action": "continue"}` and keeps the
// agent's turn running. A monitoring channel must not be able to do either,
// so neither event is installed — and because "we remembered not to" is not a
// mechanism, hooks_test.go's TestInstalledEventsAreObserverOnly fails the
// build if one appears in installedHookEvents.
//
// The command itself is wrapped in `/bin/sh -c` so its stdout is redirected to
// /dev/null before hermes can read it. That is defence in depth rather than
// the guard — but it is not theoretical: hookbeacon.LegacyGuardToken puts
// `--version` FIRST in the command line, so an irrlichd predating #1417
// prints a version banner on stdout, once per firing, straight into hermes'
// response parser.
//
// # Delivery
//
// Address-free (contracttesting.DeliveryAddressFree): the command names the
// `irrlichd hook-post hermes` beacon (core/pkg/hookbeacon), which reads the
// daemon's published address at fire time. Nothing address-shaped is written
// into the user's config, so the #1178 stale-port class is inexpressible.
//
// # What this does NOT cover
//
//   - Hermes PROFILES. `hermes -p <name>` relocates HERMES_HOME to
//     `~/.hermes/profiles/<name>/`, which has its own config.yaml and its own
//     allowlist. This installs into the home the daemon resolves — the
//     default one, or whatever HERMES_HOME names — and a session started
//     under another profile is watched by the store watcher alone, exactly as
//     it was before this channel existed.
//   - The gateway platforms (whatsapp, slack, …). The hooks fire there too,
//     but those sessions never reach a dispatch: gateway sessions are minted
//     `uuid.uuid4().hex[:8]` against the `hex[:6]` sessionIDShape (hooks.go)
//     actually accepts, so the exclusion is id-shape by hex length — not
//     `source`, which the shell-hook envelope does not carry at all. See
//     TestSessionIDShape_RejectsGatewayMintedIDs and
//     TestHookReceiver_GatewaySurfaceApprovalIsQuiet in hooks_test.go (#1773).
package hermes

import (
	"fmt"
	"path/filepath"
	"strings"

	"irrlicht/core/adapters/inbound/agents/hookyaml"
	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/hookbeacon"
)

// HookEndpointPath is the daemon's hermes hook route. Exported so
// registerHookRoutes (core/cmd/irrlichd/startup_http.go) and beaconroute_test.go's
// pinned map both derive from the same segment the installed command carries.
var HookEndpointPath = hookbeacon.EndpointPath(AdapterName)

// hookBlockKey is the top-level key in hermes' config.yaml that holds shell
// hook definitions.
const hookBlockKey = "hooks"

// hookRegionOwner is the token embedded in the marker comments delimiting the
// region of config.yaml this installer owns.
const hookRegionOwner = "irrlicht"

// configFileName and allowlistFileName are the two files under HERMES_HOME
// this permission's Apply writes. Both are declared on the permission
// (Writes.Path and Writes.Also) — an install that wrote only the first would
// be an install that never fires.
const (
	configFileName    = "config.yaml"
	allowlistFileName = "shell-hooks-allowlist.json"
)

// displayConfigPath and displayAllowlistPath are the consent copy's
// home-relative spellings of the two files.
const (
	displayConfigPath    = "$HERMES_HOME/config.yaml"
	displayAllowlistPath = "$HERMES_HOME/shell-hooks-allowlist.json"
)

// hookTimeoutSeconds bounds hermes' wait for the beacon.
//
// hermes runs a shell hook SYNCHRONOUSLY in the agent's own thread
// (`subprocess.run(..., timeout=spec.timeout)`), so this number is a ceiling
// on how long a wedged daemon can stall the user's turn. hermes' own default
// is 60 seconds, which is exactly the stall #1373 built the beacon to avoid;
// the beacon bounds itself at one second (hookbeacon.DefaultTimeout) and
// always exits 0, so two is a ceiling that should never be reached and is
// imperceptible if it is.
const hookTimeoutSeconds = 2

// shellInterpreter wraps the beacon command. See this file's header: the
// wrapper is what puts `>/dev/null` between the beacon's stdout and hermes'
// response parser, and what keeps `|| true` for a binary that has been
// deleted. It has a second, smaller payoff — hermes derives
// `script_mtime_at_approval` from the first path-shaped token of the command
// (`agent/shell_hooks._command_script_path`), so an unwrapped command would
// name irrlichd itself and every irrlicht upgrade would make
// `hermes hooks doctor` warn "script modified since approval".
const shellInterpreter = "/bin/sh"

// --- path resolution ---

// homeDirAbs is homeDir with the failure reported rather than papered over.
//
// homeDir falls back to the RELATIVE ".hermes" when os.UserHomeDir fails,
// which is harmless for a store path that simply finds nothing, and is not
// harmless for a file this code WRITES: a relative path would land wherever
// the daemon happens to be running. #1449's shared-config refusal is lexical
// over the resolved path, so handing it a relative one is exactly the input
// it cannot judge.
func homeDirAbs() (string, error) {
	dir := homeDir()
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("hermes: cannot resolve an absolute Hermes home (got %q); set %s", dir, homeEnvVar)
	}
	return dir, nil
}

// ConfigPath is the file this permission's Writes.Path resolves — hermes'
// own config.yaml, where the `hooks:` block lives.
func ConfigPath() (string, error) {
	dir, err := homeDirAbs()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, configFileName), nil
}

// AllowlistPath is the second file the install writes, declared on
// Writes.Also. hermes will not run a configured hook whose (event, command)
// pair is absent from it.
func AllowlistPath() (string, error) {
	dir, err := homeDirAbs()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, allowlistFileName), nil
}

// --- command rendering ---

// hookCommand renders the value of a `command:` field for an already-resolved
// beacon line.
func hookCommand(beacon string) string {
	return shellInterpreter + " -c " + shellQuote(beacon)
}

// shellQuote wraps s in single quotes, escaping embedded quotes with the
// portable '\” form. hermes parses the field with Python's shlex in POSIX
// mode, which implements exactly this grammar, so a home directory containing
// a quote or a space survives the round trip intact.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// hookEntries renders the hookyaml region contents for a resolved command.
func hookEntries(command string) []hookyaml.Entry {
	entries := make([]hookyaml.Entry, 0, len(installedHookEvents))
	for _, e := range installedHookEvents {
		entries = append(entries, hookyaml.Entry{
			Event:          e,
			Command:        command,
			TimeoutSeconds: hookTimeoutSeconds,
		})
	}
	return entries
}

func hookYAMLConfig(path, command string) hookyaml.Config {
	return hookyaml.Config{
		Path:     path,
		BlockKey: hookBlockKey,
		Owner:    hookRegionOwner,
		Entries:  hookEntries(command),
		// hermes rewrites its whole config.yaml from a parsed dict whenever it
		// saves one — `hermes config set`, the setup wizard, a dashboard save
		// (hermes_cli/config.save_config -> utils.atomic_yaml_write). Every
		// comment in the file goes with it, INCLUDING the markers that
		// delimit our region, while the entries survive as data and keep
		// firing. Without a sentinel this installer would then read its own
		// entries as a user's colliding hooks forever and
		// `--uninstall-hooks` would find nothing to remove, leaving them in
		// the user's config with no way to take them out.
		//
		// The beacon sentinel is the right token: it is in every command this
		// installer writes, it deliberately excludes the binary path so an
		// entry naming a moved irrlichd is still ours, and it is the same
		// string every other adapter identifies its entries by.
		Sentinel: hookbeacon.Sentinel(AdapterName),
	}
}

// --- install / verify / uninstall ---

// EnsureHooksInstalled writes irrlicht's `hooks:` region into hermes'
// config.yaml and records the matching approvals in hermes' shell-hook
// allowlist, for the irrlichd that is running now. Reports whether anything
// changed.
//
// Idempotent, and self-healing across a moved binary: an already-installed
// region naming a different irrlichd is rewritten in place.
func EnsureHooksInstalled() (bool, error) {
	beacon, err := hookbeacon.InstalledCommand(AdapterName)
	if err != nil {
		return false, err
	}
	return ensureInstalledWithCommand(beacon)
}

// ensureInstalledWithCommand is EnsureHooksInstalled with the beacon command
// resolved by the caller — the seam #1178's contract uses to seed the install
// a differently-situated daemon would have written.
// hookbeacon.InstalledCommand is called exactly once per entry point, which is
// the shape hookbeacon's doc comment asks adopters for.
func ensureInstalledWithCommand(beacon string) (bool, error) {
	configPath, err := ConfigPath()
	if err != nil {
		return false, err
	}
	command := hookCommand(beacon)

	changedConfig, err := hookyaml.EnsureInstalled(hookYAMLConfig(configPath, command))
	if err != nil {
		return false, err
	}
	changedAllowlist, err := ensureAllowlisted(command)
	if err != nil {
		return false, err
	}
	return changedConfig || changedAllowlist, nil
}

// VerifyHooksInstalled reports whether the install is still present and
// current, without writing anything (issue #1372).
//
// Both files are checked, and the allowlist is not the lesser half: hermes'
// own `hermes hooks revoke` removes an approval and leaves the config entry
// standing, which produces a config that LOOKS installed and a hook that
// never fires. That is the exact shape #1372 exists to notice.
func VerifyHooksInstalled() (agent.HookEntryStatus, error) {
	configPath, err := ConfigPath()
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	beacon, err := hookbeacon.InstalledCommand(AdapterName)
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	command := hookCommand(beacon)

	present, canonical, err := hookyaml.Inspect(hookYAMLConfig(configPath, command))
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	if !present {
		return agent.HookEntryStatus{Missing: allInstalledEvents()}, nil
	}
	if !canonical {
		return agent.HookEntryStatus{Stale: allInstalledEvents()}, nil
	}

	missing, err := unallowlistedEvents(command)
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	if len(missing) > 0 {
		// Configured but not approved: hermes skips registration entirely and
		// logs "not allowlisted". Reported as Missing rather than Stale
		// because from the channel's point of view the entry is not there.
		return agent.HookEntryStatus{Missing: missing}, nil
	}
	return agent.HookEntryStatus{}, nil
}

// UninstallHooks removes irrlicht's region from config.yaml and its approvals
// from the allowlist. Reports whether anything changed.
//
// Both halves are unconditional and independent: a user who ran
// `hermes hooks revoke` has an allowlist with nothing of ours in it and a
// config that still does, and the reverse happens if someone edits the config
// by hand. Neither file is created if it does not exist.
func UninstallHooks() (bool, error) {
	configPath, err := ConfigPath()
	if err != nil {
		return false, err
	}
	// The command is irrelevant to removal — hookyaml finds the region by its
	// markers and the allowlist filter matches on the beacon sentinel — so the
	// uninstall keeps working when the binary it names has been deleted.
	changedConfig, err := hookyaml.Uninstall(hookYAMLConfig(configPath, "placeholder"))
	if err != nil {
		return false, err
	}
	changedAllowlist, err := removeAllowlisted()
	if err != nil {
		return false, err
	}
	return changedConfig || changedAllowlist, nil
}
