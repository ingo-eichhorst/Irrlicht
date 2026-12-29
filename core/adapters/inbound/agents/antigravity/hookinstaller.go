// hookinstaller.go merges irrlicht's lifecycle hook into antigravity's
// customization root (issue #1723, epic #1355 — the last adapter).
//
// # The one file that loads, and how that was established
//
// Antigravity's shipped doc (`~/.gemini/antigravity-cli/builtin/skills/
// agy-customizations/docs/hooks.md`) says hooks live "in your customization
// root directory (e.g. `.agents/hooks.json`)". Measured against agy 1.1.18,
// the only file it actually loads is **`~/.gemini/config/hooks.json`**. The
// observable is agy's own startup line (`hooks_manager.go:53`), and it was
// driven red-first in an isolated HOME that was a byte-complete clone of the
// real `~/.gemini`:
//
//	(no file)                     loaded 0 named hooks from 0 hooks.json file(s)
//	one named hook                loaded 1 named hooks from 1 hooks.json file(s)
//	two named hooks, ONE file     loaded 2 named hooks from 1 hooks.json file(s)
//	`{ this is not json`          loaded 0 named hooks from 1 ... + a parse error naming our path
//	back to one named hook        loaded 1 named hooks from 1 hooks.json file(s)
//
// The 1→2 row is the load-bearing one: the count tracks the CONTENTS of the
// file, so this is antigravity parsing what irrlicht wrote rather than merely
// stat-ing it. Three plausible alternatives were measured to load NOTHING and
// are recorded so nobody re-treads them: `~/.gemini/config/plugins/<name>/`
// (what `agy plugin install` stages, and it prints `hooks : 1 processed`
// while loading zero), `<workspace>/.agents/hooks.json`, and any location
// reachable via `JETSKI_APP_DATA_DIR`, which does not relocate the
// customization root at all.
//
// # Why this is a merge and not a file irrlicht owns
//
// That file is also where antigravity's own `/hooks` TUI command writes — the
// binary's changelog says so ("Fixed a bug where the /hooks command wrote
// configurations to ~/.gemini/antigravity-cli/hooks.json instead of the
// shared ~/.gemini/config/hooks.json"). So unlike pi (#1721) and opencode
// (#1719), irrlicht does not own this document. Apply/Verify/Remove are a
// merge into a user-owned JSON file, keyed by a top-level hook NAME, and
// upstream states that multiple named hooks for the same event are merged and
// executed sequentially — coexistence is the normal case, not an edge one.
//
// Nothing here diffs bytes. The map is built with ordinary Go map operations
// and handed to hookjson.ReadSettings/WriteSettings UNMODIFIED, exactly as
// kiro-cli's flat installer does: jsonc_splicer.go's splice is the only place bytes
// are diffed against the file on disk, and it already carries the property
// test docs/testing-philosophy.md requires of a structural-diff byte emitter
// (TestSplice_PropertyRandomMutations). What this file adds on top of that is
// MERGE SEMANTICS over a document shape the splicer knows nothing about, so it
// carries its own generator-driven property test —
// hookinstaller_property_test.go — over the axis a real user's file varies on:
// other named hooks, other events under our own name, foreign handlers inside
// our own event array, and comments. #1753 is the incident that says a
// property test which does not vary the axis the real input varies on is not
// coverage.
//
// # The document shape, and the trap in it
//
//	{
//	  "lint-checker": { "PostToolUse": [ {"matcher": "...", "hooks": [ ... ]} ] },
//	  "irrlicht":     { "Stop":        [ {"type":"command","command":"...","timeout":5} ] }
//	}
//
// The per-event STRUCTURE differs and getting it wrong means the hook silently
// does not load: `PreToolUse`/`PostToolUse` are GROUPED (a `matcher` +
// `hooks` wrapper), while `PreInvocation`/`PostInvocation`/`Stop` are FLAT —
// the array elements are handler objects directly. This adapter installs only
// `Stop`, so only the flat shape is written; hookEntry's doc records the
// grouped shape so a future event addition does not have to rediscover it.
//
// # Delivery
//
// Address-free (contracttesting.DeliveryAddressFree): the installed command
// names the `irrlichd hook-post antigravity` beacon (core/pkg/hookbeacon),
// which reads the daemon's published address at fire time. Upstream supports
// only `type: "command"` — the doc's own "Current Limitations" says so, and
// there is no `url` field anywhere in the handler schema — so the beacon is
// not a preference here, it is the only expressible delivery. Nothing
// address-shaped reaches the user's file, which makes the #1178 stale-port
// class inexpressible rather than fixed once more.
package antigravity

import (
	"path/filepath"

	"irrlicht/core/adapters/inbound/agents/agentpaths"
	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/atomicfile"
	"irrlicht/core/pkg/hookbeacon"
)

// HookEventStop is antigravity's wire name for the turn-end event — the one
// event this adapter installs. It fires when the execution loop terminates,
// and its payload carries the conversation id, the transcript path, a
// terminationReason and fullyIdle (see hooks.go for what is and is not read
// off it).
const HookEventStop = "Stop"

// installedHookEvents is every antigravity lifecycle event this adapter
// registers. Exactly one, and the exclusions are the finding rather than an
// omission. Antigravity's binary accepts five config keys — PreToolUse,
// PostToolUse, PreInvocation, PostInvocation, Stop (CallSessionStartHook
// exists as a symbol but SessionStart is not a valid key, so it is not
// registrable at all):
//
//   - PostToolUse fires after EVERY tool step. It is the event the #1723
//     probes proved the channel with, and it buys irrlicht nothing the
//     transcript does not already have — the transcript records every tool
//     call and its result — at the cost of one process spawn per tool call,
//     inside a loop antigravity blocks on synchronously.
//
//   - PreToolUse is excluded on the #1719 hazard at its maximum strength.
//     Its result can carry `decision: allow|deny|ask|force_ask`,
//     `permissionOverrides` and `overwrite` — a monitoring channel that can
//     answer a user's permission prompt or rewrite a tool call's arguments.
//     It was ALSO the one event with a plausible payoff: the #1723 audit
//     argued that `matcher: "ask_question"` would bracket antigravity's one
//     genuine blocked-on-user interval and win the `2-17` catalog cell. That
//     matcher was never observed to fire — the audit read the step type
//     `CORTEX_STEP_TYPE_ASK_QUESTION` out of the binary, which is evidence
//     that a tool name exists, not that a hook matched to it is invoked — and
//     shipping it would mean installing the most dangerous result type in the
//     schema on the strength of an inference. It is a deliberate follow-up
//     behind one live observation, not a gap nobody noticed.
//
//   - PreInvocation/PostInvocation can inject steps into the agent's own loop
//     (`injectSteps`, `terminationBehavior`), and neither reports anything
//     about the turn that Stop does not.
//
// The residue: through hooks, antigravity is a working/ready adapter, exactly
// as pi is (#1721). `waiting` stays where it already was — the transcript-tail
// cue — and that is a measured position rather than an open gap.
var installedHookEvents = []string{HookEventStop}

// hookEventSince records the agy version each installed event is known to
// exist at. There is no upstream changelog entry dating the Stop event, so
// this is pinned to the version it was OBSERVED firing at rather than to the
// version it was introduced at; minAgyVersion must be >= every value here,
// which AssertHookVersionGate enforces.
var hookEventSince = map[string]string{
	HookEventStop: "1.1.18",
}

// minAgyVersion is the lowest agy version this adapter's install requires.
//
// 1.1.18 is the only version anything here was verified against, and the floor
// covers more than one event name: the load location (`~/.gemini/config/
// hooks.json` rather than the doc's `.agents/`, a path the binary's own
// changelog records as having MOVED), the flat-vs-grouped per-event structure,
// the camelCase protojson payload field names, and that Stop is invoked at
// all. None of that was bisected backwards, and 1.1.2 — the version #1723's
// audit read — is known to differ in the code around it. core/pkg/cliversion
// fails OPEN on an unknown or unparseable version, so overshooting costs a
// missing install on an old CLI rather than a wrong install on a new one,
// which is the safe direction (the same reasoning pi's, kiro-cli's and
// gemini-cli's floors document).
const minAgyVersion = "1.1.18"

// HookEndpointPath is the daemon's antigravity hook route. Exported so
// registerHookRoutes (core/cmd/irrlichd/startup_http.go) and beaconroute_test.go's
// pinned map both derive from the same segment this installer renders into the
// beacon command it writes. A mismatch is a permanent silent 404: the beacon
// exits 0 by design, so nothing anywhere reports it.
//
// A var, not a const, because hookbeacon.EndpointPath composes the route from
// its own unexported prefix — deriving it here keeps this constant from
// drifting away from the beacon's own routing convention.
var HookEndpointPath = hookbeacon.EndpointPath(AdapterName)

// configDirName is the $HOME-relative customization root antigravity loads
// hooks.json from, and hooksFilename is the file inside it. No environment
// override is honored because none exists: JETSKI_APP_DATA_DIR was tested
// against three layouts under a scratch directory and the boot still reported
// `loaded 0 named hooks from 0`.
const (
	configDirName = ".gemini/config"
	hooksFilename = "hooks.json"
)

// displayHooksPath is the consent copy's home-relative spelling of the file
// HooksPath resolves absolutely.
const displayHooksPath = "~/.gemini/config/hooks.json"

// hookName is the top-level key irrlicht owns in that document. Every other
// top-level key is somebody else's named hook — the user's own `/hooks`
// output, or another tool's — and is preserved untouched by install, verify
// and uninstall alike.
const hookName = "irrlicht"

// HooksPath is the single file this permission's Writes.Path resolves — the
// shared, user-owned document antigravity loads named hooks from.
func HooksPath() (string, error) {
	dir, err := agentpaths.AbsRoot(configDirName)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, hooksFilename), nil
}

// --- install / verify / uninstall ---

// EnsureHooksInstalled merges irrlicht's named hook into the user's
// hooks.json for the irrlichd that is running now, creating the file (and
// antigravity's config directory) if neither exists. Returns true if anything
// changed.
//
// Idempotent, and self-healing across a moved binary: an entry of ours whose
// beacon command names a different irrlichd is rewritten IN PLACE, never
// duplicated.
func EnsureHooksInstalled() (bool, error) {
	beacon, err := hookbeacon.InstalledCommand(AdapterName)
	if err != nil {
		return false, err
	}
	return ensureInstalledWithCommand(beacon)
}

// ensureInstalledWithCommand is EnsureHooksInstalled with the beacon command
// resolved by the caller — the seam the #1178 contract's ForeignInstall uses
// to seed the install a DIFFERENTLY-situated daemon would have written.
// hookbeacon.InstalledCommand is called exactly once per entry point, which is
// the shape hookbeacon's own doc comment asks adopters for.
func ensureInstalledWithCommand(beacon string) (bool, error) {
	path, err := HooksPath()
	if err != nil {
		return false, err
	}
	doc, err := hookjson.ReadSettings(path)
	if err != nil {
		return false, err
	}

	ours, err := ourNamedHook(doc)
	if err != nil {
		return false, err
	}

	modified := false
	for _, event := range installedHookEvents {
		handlers, _ := ours[event].([]interface{})
		next, changed := reconcileHandlers(handlers, beacon)
		if changed {
			ours[event] = next
			modified = true
		}
	}
	if !modified {
		return false, nil
	}

	doc[hookName] = ours
	return true, hookjson.WriteSettings(path, doc, atomicfile.WriteFile)
}

// VerifyHooksInstalled reports whether our entries are still present and
// current, without writing anything (issue #1372).
//
// This matters more here than for an adapter that owns its file: antigravity's
// own `/hooks` TUI writes to this exact document, so the user's next `/hooks`
// run — or a hand-edit, or another tool's plugin install — can remove our
// named hook with the permission still reading granted and nothing anywhere
// reporting it.
func VerifyHooksInstalled() (agent.HookEntryStatus, error) {
	path, err := HooksPath()
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	doc, err := hookjson.ReadSettings(path)
	if err != nil {
		return agent.HookEntryStatus{}, err
	}

	// A missing document, a missing "irrlicht" key and an "irrlicht" key
	// holding a non-object all read as "no entries": indexing a nil map is
	// legal and yields the zero value, so every installed event falls out as
	// Missing. That is exactly right for the first two. For the third,
	// EnsureHooksInstalled REFUSES rather than repairing — reporting Missing
	// aims the verifier's repair at a write that will fail loudly with the
	// reason, which is better than reporting health for a channel that is dead.
	ours, _ := doc[hookName].(map[string]interface{})

	var status agent.HookEntryStatus
	for _, event := range installedHookEvents {
		handlers, _ := ours[event].([]interface{})
		found, current := inspectHandlers(handlers)
		switch {
		case !found:
			status.Missing = append(status.Missing, event)
		case !current:
			status.Stale = append(status.Stale, event)
		}
	}
	return status, nil
}

// UninstallHooks removes irrlicht's handlers from the user's hooks.json,
// leaving every other named hook — and every foreign handler inside our own —
// untouched. Returns true if anything changed.
//
// Identification is by the beacon sentinel alone, which names neither an
// address nor a binary path, so this is not scoped to the daemon that
// installed: `irrlichd --uninstall-hooks` run from one daemon removes what
// another wrote (#1178's fourth obligation).
//
// The FILE is deliberately never deleted, even when our removal empties the
// document to `{}`. It is shared with antigravity's own `/hooks` command,
// which may write into it moments later, and an empty object is a state agy
// reads without complaint (`loaded 0 named hooks from 1 hooks.json file(s)`).
// What IS cleaned up is our own named hook: an empty `"irrlicht": {}` left
// behind would keep claiming a key in a document irrlicht no longer has any
// business in, which is #1371's "revoking consent gives the user their file
// back" one level in.
func UninstallHooks() (bool, error) {
	path, err := HooksPath()
	if err != nil {
		return false, err
	}
	doc, err := hookjson.ReadSettings(path)
	if err != nil {
		return false, err
	}
	ours, ok := doc[hookName].(map[string]interface{})
	if !ok {
		return false, nil
	}

	modified := false
	for _, event := range installedHookEvents {
		handlers, ok := ours[event].([]interface{})
		if !ok {
			continue
		}
		kept, removed := dropOurHandlers(handlers)
		if !removed {
			continue
		}
		modified = true
		if len(kept) == 0 {
			delete(ours, event)
		} else {
			ours[event] = kept
		}
	}
	if !modified {
		return false, nil
	}
	if len(ours) == 0 {
		delete(doc, hookName)
	}
	return true, hookjson.WriteSettings(path, doc, atomicfile.WriteFile)
}
