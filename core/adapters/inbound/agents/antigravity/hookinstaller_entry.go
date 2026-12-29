package antigravity

import (
	"strings"

	"irrlicht/core/pkg/hookbeacon"
)

// hookTimeoutSeconds bounds how long antigravity waits for our handler.
//
// Antigravity's `timeout` is in SECONDS (hooks.md: "Execution timeout in
// seconds", default 30) — NOT milliseconds, which is the unit gemini-cli uses
// for the same-named field and which hookbeacon's own doc warns callers about.
// Five seconds is comfortably above the beacon's own 1s internal deadline
// (hookbeacon.DefaultTimeout, which bounds reading stdin, dialing and the
// POST) and far below the 30s default, because these hooks "run synchronously
// and block the agent loop": a wedged process must not be able to stall a
// user's turn for half a minute.
const hookTimeoutSeconds = 5

// inertResultSuffix is appended to the beacon command so the handler's stdout
// is exactly `{}`.
//
// This is the mitigation for the one genuine hazard in this install, and it is
// not belt-and-braces. The shipped doc CONTRADICTS ITSELF about whether Stop's
// result is honored: the Supported Event Types table says "N/A (ignored)",
// while §5 "Stop Contract" documents `decision: "continue"` blocking the stop
// and re-entering the loop with an injected reason. Both cannot be true, and
// the safe reading is §5's — irrlicht's monitoring channel must be incapable
// of influencing the agent under EITHER reading.
//
// `{}` is inert under both: it is a valid JSON object with no `decision` key,
// and §5 says "any other value allows the agent to stop". It is also exactly
// what #1723's probe emitted on the run where Stop was measured firing, so the
// installed handler's stdout is byte-identical to the one that was observed to
// be safe rather than merely argued to be.
//
// It is a SUFFIX rather than a change to hookbeacon.Command because the beacon
// deliberately never holds a stdout handle (that package's "Why Options has no
// Stdout"), and it already redirects its own stdout to /dev/null. So the
// beacon still cannot write a control value; the shell prints one fixed inert
// byte pair after it. printf exits 0, which also means the compound command's
// status is 0 even if a future beacon change stopped guaranteeing it.
const inertResultSuffix = `; printf '{}'`

// hookCommand renders the shell command to install for a resolved beacon
// command line. See inertResultSuffix for why the `printf` is not optional.
func hookCommand(beacon string) string { return beacon + inertResultSuffix }

// beaconOf reads the beacon command back out of an installed handler command,
// reporting false for anything not in the shape hookCommand renders.
func beaconOf(command string) (string, bool) {
	if !strings.HasSuffix(command, inertResultSuffix) {
		return "", false
	}
	return strings.TrimSuffix(command, inertResultSuffix), true
}

// commandIsCanonical reports whether an installed handler command is the one
// this daemon would write now.
//
// It delegates to hookbeacon.IsCanonical rather than comparing against a
// freshly rendered string, and that is load-bearing: IsCanonical deliberately
// answers TRUE for the two drifts a rewrite cannot repair (our own path being
// unresolvable, and a dead binary that the rewrite would name again), because
// hookjson has no "the bytes did not change, skip the write" branch and a
// drift reported forever is a user's config rewritten on every daemon start,
// forever, without converging.
func commandIsCanonical(command string) bool {
	beacon, ok := beaconOf(command)
	if !ok {
		return false
	}
	return hookbeacon.IsCanonical(beacon, AdapterName)
}

// hookEntry builds the flat handler object installed under our named hook.
//
// FLAT is the shape `Stop` requires — the array elements are handler objects
// directly. `PreToolUse`/`PostToolUse` would instead need a grouped wrapper
// (`{"matcher": "...", "hooks": [ <this object> ]}`); getting that wrong is
// not a validation error, the hook simply never loads, which is why the two
// shapes are named here rather than left to whoever adds a second event.
//
// `type` is written explicitly even though it defaults to "command": it is the
// only supported value, and stating it means an entry read back from disk is
// judged on the same three keys it was written with.
func hookEntry(beacon string) map[string]interface{} {
	return map[string]interface{}{
		"type":    "command",
		"command": hookCommand(beacon),
		"timeout": hookTimeoutSeconds,
	}
}

// isOurs reports whether a handler object is one irrlicht installed, by the
// beacon sentinel. The sentinel names neither the daemon's address (there is
// none) nor the irrlichd binary path, so an entry left by a differently-
// situated daemon is still recognized as ours — which is the precondition for
// rewriting it in place instead of appending a second one beside it, and for
// `irrlichd --uninstall-hooks` finding it from any daemon.
func isOurs(handler map[string]interface{}) bool {
	command, _ := handler["command"].(string)
	return strings.Contains(command, hookbeacon.Sentinel(AdapterName))
}

// entryIsCanonical reports whether one of OUR handler objects is exactly what
// this daemon would write now.
//
// The key-count check is deliberate: an entry carrying an extra key is
// rewritten rather than tolerated, so a rewrite always produces a canonical
// entry and the ensure/verify loop converges. Without it a stray key would be
// reported stale forever by a repair that never removed it.
func entryIsCanonical(handler map[string]interface{}) bool {
	if len(handler) != 3 {
		return false
	}
	if t, _ := handler["type"].(string); t != "command" {
		return false
	}
	if !numberIs(handler["timeout"], hookTimeoutSeconds) {
		return false
	}
	command, _ := handler["command"].(string)
	return commandIsCanonical(command)
}

// numberIs compares a JSON-decoded number against an int. A value written by
// this process is an int; the same value read back through encoding/json is a
// float64, so both spellings have to answer alike or every re-read would
// report drift.
func numberIs(v interface{}, want int) bool {
	switch n := v.(type) {
	case int:
		return n == want
	case float64:
		return n == float64(want)
	default:
		return false
	}
}
