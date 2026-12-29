// hookinstaller.go manages Kiro CLI hook entries for the irrlicht daemon
// (issue #1716, epic #1355 Phase D).
//
// Two things make this installer unlike claudecode's, codex's, copilot's or
// gemini-cli's, and both come from the #1716 audit rather than from this
// file's own invention.
//
// # The entry shape is flat, not hookjson's nested matcher-group shape
//
// hookjson.EnsureInstalled unconditionally writes Claude Code's
// `"stop": [ { "matcher": "", "hooks": [ { "command": "..." } ] } ]` shape.
// kiro-cli wants `"stop": [ { "command": "..." } ]` — no matcher-group
// wrapper — and given the nested form it does not merely ignore the unknown
// field: it rejects the WHOLE agent config and silently falls back to a
// different one, while `kiro-cli agent validate` on that same file returns
// exit 0 (validate is looser than load). That is a false-positive install:
// the permission would read granted, EnsureHooksInstalled would report
// success, and the channel would be dead.
//
// Per AGENTS.md, a hand-rolled structural-diff writer is exactly the class
// of code that owes property-test coverage (hookjson's own splicer shipped
// with seven green round-trip tests and a defect corrupting ~11% of random
// documents). This installer avoids writing one: ensureFlatHooksInstalled,
// uninstallFlatHooks and verifyFlatHooksInstalled (hookinstaller_flat.go) build
// an ordinary Go map — a flat array of {"command": ...} objects instead of nested
// matcher groups — and hand it to hookjson.ReadSettings/WriteSettings UNMODIFIED.
// Those two functions are the only place bytes are diffed against the file on
// disk (jsonc_splicer.go's splice, already covered by hookjson's own property test),
// so this installer inherits that coverage rather than duplicating the risk.
//
// # No config to add a hooks key to exists for a default user
//
// Every other adapter's install adds a "hooks" key to a config the user's
// agent already reads. kiro-cli only fires hooks for an agent config
// selected via `--agent <name>` or `chat.defaultAgent`, and a default
// install of Kiro CLI has neither: `~/.kiro/agents/` holds no config (only
// the packaged `agent_config.json.example`), and
// `~/.kiro/settings/cli.json` sets no `chat.defaultAgent`. There is nothing
// to add a hooks key to.
//
// kiro-cli ships exactly the two commands built for this
// (`kiro-cli agent --help`): `agent create <name> --from <src>` and
// `agent set-default <name>`. So EnsureHooksInstalled, on first grant,
// materializes a full copy of the user's actual built-in default
// (`kiro-cli agent create irrlicht --from kiro_default` — measured live to
// reproduce the complete system prompt, `"tools": ["*"]`, the standard
// `resources` list and `"model": null`), injects the flat hook entries into
// that copy, and points `chat.defaultAgent` at it. The prior default (which
// may be "none — the built-in was in effect") is recorded before it is
// overwritten and restored on uninstall; see restorePriorDefaultAgent.
//
// This is a real, ongoing cost, stated in the consent copy (agent.go) rather
// than only here: the copy is a snapshot of the built-in default at grant
// time, not a mirror, so it will not pick up what a kiro-cli upgrade changes
// in the built-in agent. A version-triggered refresh (regenerate from
// kiro_default and re-inject on a kiro-cli upgrade, skipped when the file no
// longer matches what was written) is exactly the shape
// services.HookEntryVerifier already re-checks granted installs with, and is
// left as a follow-up rather than built here — the audit's own comments
// record it as "part of the feature, not a follow-up" for a reason: without
// it, the agent silently drifts from what the user would get by upgrading
// normally. Flagged in the PR description this file ships with, not buried.
package kirocli

import (
	"context"
	"errors"
	"os"

	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/hookbeacon"
)

// HookEndpointPath is the daemon's kiro-cli hook route. Exported so
// registerHookRoutes (core/cmd/irrlichd/startup_http.go) and beaconroute_test.go's
// pinned map both derive from the same segment this installer renders into
// the beacon command it writes, per hookbeacon's install.go doc: "A mismatch
// is a permanent silent 404: the beacon exits 0 by design, so nothing
// anywhere reports it."
//
// A var, not a const, for the same reason gemini-cli's is: hookbeacon.EndpointPath
// composes the route from its own unexported prefix, so deriving it here
// keeps this constant from being able to drift from the beacon's own routing
// convention.
var HookEndpointPath = hookbeacon.EndpointPath(AdapterName)

// irrlichtAgentName is both the agent kiro-cli materializes
// (agents/irrlicht.json) and the value written to chat.defaultAgent.
const irrlichtAgentName = "irrlicht"

// minCLIVersion is the lowest kiro-cli version this adapter's install
// requires.
//
// Pinned to exactly the version the #1716 audit verified against —
// kiro-cli 2.6.0, live, in an isolated KIRO_HOME — rather than assumed to
// extend backward. No earlier kiro-cli was bisected for when `agent create
// --from`, `agent set-default` or the flat hook-entry shape first shipped,
// so nothing supports a lower floor; core/pkg/cliversion fails OPEN on an
// unparseable or unknown version, so overshooting here costs a missing
// install on an old CLI rather than a wrong one on a new CLI, which is the
// safe direction (see hookversion_test.go for the same reasoning gemini-cli's
// floor documents).
const minCLIVersion = "2.6.0"

// hookEventSince records the kiro-cli version each installed event is proven
// (by the same live session the floor above is pinned to) to exist with the
// payload shape this adapter depends on. minCLIVersion must be >= every
// value here, which AssertHookVersionGate enforces.
var hookEventSince = map[string]string{
	HookPostToolUse: minCLIVersion,
	HookStop:        minCLIVersion,
}

// installedHookEvents are the kiro-cli hook events we install handlers for —
// two of the five the CLI's hook system fires (agentSpawn, userPromptSubmit,
// preToolUse, postToolUse, stop; #1716's audit confirmed all five live).
//
// Deliberately NOT these three:
//
//   - preToolUse is excluded on the audit's own finding: it fires for EVERY
//     tool call under trust-all, and — measured at a live approval prompt —
//     neither its payload nor the transcript carries any discriminator
//     separating "waiting for approval" from "trust-all, running now". Only
//     DURATION distinguishes them, and any waiting detection built on that
//     would need a calibrated threshold this issue never measured, not a
//     value typed into a constant. This mirrors gemini-cli's exclusion of the
//     structurally identical BeforeTool for the same reason.
//   - agentSpawn is excluded on evidence: it fires once at session start, and
//     process discovery plus the transcript's own first write already cover
//     that — the same "no stated payoff beyond what discovery and tailing
//     already give" reasoning gemini-cli's package comment applies to
//     SessionStart/SessionEnd.
//   - userPromptSubmit is excluded on the same evidence copilot's and
//     gemini-cli's analogous exclusions cite: the transcript's own turn-
//     opening event (a "Prompt"-kind line, parser.go) already opens the turn,
//     so a hook duplicating that signal buys nothing irrlicht's lifecycle
//     state model needs.
var installedHookEvents = []string{
	HookPostToolUse,
	HookStop,
}

// --- orchestration: EnsureHooksInstalled / VerifyHooksInstalled / UninstallHooks ---

// EnsureHooksInstalled brings the kiro-cli install fully into the granted
// state: the irrlicht agent config exists (materialized from the user's
// built-in default on first grant, and REGENERATED from it after a kiro-cli
// upgrade — agentrefresh.go, issue #1736), carries our flat hook entries, and
// is the effective default agent. Returns true if anything was modified.
//
// The four steps are independent and each is idempotent, so a retry after a
// partial failure (materialized but not yet defaulted, say) only performs
// what is still missing.
//
// One ordering is load-bearing: the refresh runs BEFORE the hook entries are
// reconciled, so a rebuilt document goes through the same injection a freshly
// materialized one does, and so the refresh DECIDES against the file as it
// actually stands — including an entry of ours that has drifted (#1373), which
// is a state the baseline must not read as a user edit.
//
// The baseline is recorded last, but that position is NOT load-bearing and is
// deliberately not claimed to be: agentConfigFingerprint subtracts the "hooks"
// key, so the injection cannot move it. That subtraction is what replaces the
// "re-record after our own writes" rule a whole-file hash would have needed —
// see agentrefresh.go's header for why that rule is wrong in the one case that
// matters.
//
// A failed refresh is carried to the end rather than returned at once: it left
// the previous config restored (regenerateFromBuiltinDefault), so the remaining
// steps still have work worth doing, and returning early would let one failed
// rebuild suppress an entry repair.
func EnsureHooksInstalled() (bool, error) {
	configPath, err := irrlichtAgentConfigPath()
	if err != nil {
		return false, err
	}
	ctx := context.Background()

	modified, created := false, false
	if _, statErr := os.Stat(configPath); errors.Is(statErr, os.ErrNotExist) {
		if err := kiroAgentCreateFromDefault(ctx, irrlichtAgentName, kiroBuiltinDefaultAgent); err != nil {
			return false, err
		}
		modified, created = true, true
	} else if statErr != nil {
		return false, statErr
	}

	version, verdict, regenerated, refreshErr := reconcileAgentSnapshot(ctx, configPath, created)
	modified = modified || regenerated

	hookMod, err := ensureFlatHooksInstalled(kiroHookConfig(configPath))
	if err != nil {
		return modified, err
	}
	modified = modified || hookMod

	if err := writeAgentSnapshotState(configPath, version, verdict); err != nil {
		return modified, err
	}

	defaultMod, err := ensureDefaultAgent(ctx)
	if err != nil {
		return modified, err
	}
	modified = modified || defaultMod

	return modified, refreshErr
}

// VerifyHooksInstalled reports what our entries look like in the irrlicht
// agent config right now, without writing anything (issue #1372). Read-only
// by construction: it neither materializes the agent config nor touches
// chat.defaultAgent, so an absent config reports every event Missing rather
// than being created by the read.
func VerifyHooksInstalled() (agent.HookEntryStatus, error) {
	configPath, err := irrlichtAgentConfigPath()
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	return verifyFlatHooksInstalled(kiroHookConfig(configPath))
}

// UninstallHooks removes irrlicht's flat hook entries from the irrlicht
// agent config and restores whatever chat.defaultAgent held before this
// adapter first changed it. Returns true if anything was modified.
//
// The agent config file itself is left in place, inert, rather than deleted:
// once defaulted away from, the user may since have started using it
// directly (kiro-cli does not distinguish "the agent irrlicht created" from
// any other), and removing a file out from under a running kiro-cli chat
// session is a worse surprise than an unused file surviving a toggle-off.
func UninstallHooks() (bool, error) {
	modified := false

	if restored, err := restorePriorDefaultAgent(context.Background()); err != nil {
		return modified, err
	} else if restored {
		modified = true
	}

	configPath, err := irrlichtAgentConfigPath()
	if err != nil {
		return modified, err
	}
	if _, statErr := os.Stat(configPath); statErr != nil {
		// Nothing to strip entries from — either never installed or already
		// gone. Not an error: uninstall of an absent install is a no-op.
		return modified, nil
	}
	hookMod, err := uninstallFlatHooks(kiroHookConfig(configPath))
	if err != nil {
		return modified, err
	}

	// The refresh baseline describes an install that no longer exists, and
	// leaving it behind is the residue #1739 was filed about — a stale copy is
	// what a LATER grant would read. Removed on a best-effort basis and NOT
	// counted as a modification, the same treatment restorePriorDefaultAgent
	// gives its own sidecar: this is irrlicht's bookkeeping, not the user's
	// hook install. A re-grant finds no baseline and adopts (refreshAdopted),
	// which is the correct reading — the config on disk is whatever survived
	// the uninstall, not something we wrote.
	if statePath, pathErr := agentSnapshotStatePath(); pathErr == nil {
		_ = os.Remove(statePath)
	}

	return modified || hookMod, nil
}
