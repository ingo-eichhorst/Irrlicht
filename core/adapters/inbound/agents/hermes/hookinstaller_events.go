package hermes

// Hermes' own wire names for the three lifecycle events this adapter
// subscribes to. They are hermes', not Claude Code's: #1722 and #1355 both
// warn against reusing `session.hookSignalEffects` rows keyed on Claude Code's
// vocabulary, and none of these three is dispatched through that map — hooks.go
// routes each to a dedicated SessionDetector entry point.
const (
	// HookEventPreApprovalRequest is fired by tools/approval.py immediately
	// before the user is asked to approve a dangerous command, on every
	// surface (CLI prompt, gateway, and the smart auxiliary-LLM decision).
	//
	// It is a NARROW assert, which is the property that makes it usable at
	// all: approval.py fires it only after `check_all_command_guards` has
	// matched a command against a danger pattern and only when the pattern is
	// not already approved for the session. It is emphatically not a
	// before-every-tool event, and must never be treated as one.
	//
	// hermes documents it as an observer: "Observers only: return values are
	// ignored. Plugins cannot veto or pre-answer an approval from these hooks."
	HookEventPreApprovalRequest = "pre_approval_request"

	// HookEventPostApprovalResponse is fired with the outcome for EVERY way an
	// approval ends — `once`, `session`, `always`, `deny`, `timeout`, and the
	// two smart-mode verdicts. A denial and a timeout both release, which is
	// what keeps this out of copilot's position where a hold has no matching
	// release and pins the session `waiting`.
	HookEventPostApprovalResponse = "post_approval_response"

	// HookEventOnSessionEnd is fired at the end of every run_conversation call
	// (agent/turn_finalizer.py) — i.e. once per TURN, not once per session,
	// despite the name. Its `extra` carries `completed` and `interrupted`, so
	// it covers the turn finishing and the user interrupting alike, which is
	// the same authoritative turn-end claim Claude Code's Stop makes.
	HookEventOnSessionEnd = "on_session_end"
)

// installedHookEvents is every hermes event this adapter subscribes to. The
// exclusions are the finding rather than an omission:
//
//   - `pre_tool_call` and `pre_verify` are the two events whose STDOUT hermes
//     reads as a decision. See hookinstaller.go's header; the exclusion is
//     enforced by a test, not by memory.
//
//   - `pre_llm_call` is the third event with a return contract
//     (`{"context": …}` is prepended to the user's message). It also fires
//     once per turn as the turn OPENS, which the store's own new `messages`
//     rows already report — the watcher emits activity off them.
//
//   - `on_session_start` would duplicate discovery: hermes INSERTs the
//     `sessions` row while the session is live, ~2s in, which is what this
//     adapter already discovers on.
//
//   - `post_api_request` carries `usage` and `finish_reason` and was the
//     candidate #1722 asked about for metrics. It is not installed: the store
//     already carries per-model token and cost rows (`session_model_usage`),
//     so the hook would add a process spawn per API request — several per
//     turn — for a number irrlicht already has. What `of verify` cannot
//     validate is the REPLAY golden for a ProcessOwnedStore adapter, and a
//     hook does not change that.
//
//   - `post_tool_call`, `subagent_start`/`subagent_stop`, the `kanban_*`
//     trio and the gateway hooks are either store-covered or out of this
//     adapter's scope (the gateway platforms are excluded by sessionIDShape's
//     hex length, not by `source` — see hooks.go and the tests that
//     hookinstaller.go's header names).
var installedHookEvents = []string{
	HookEventPreApprovalRequest,
	HookEventPostApprovalResponse,
	HookEventOnSessionEnd,
}

// controlBearingHookEvents are the hermes events whose stdout the agent reads
// as a decision (agent/shell_hooks._parse_response). Installing one would give
// a monitoring channel the ability to veto a tool call or keep a turn running.
//
// Declared here rather than only in prose so hooks_test.go can assert the
// intersection with installedHookEvents is empty — the guard #1719's first
// version of this idea lacked.
var controlBearingHookEvents = []string{
	"pre_tool_call", // {"action":"block"} / {"decision":"block"} vetoes the tool
	"pre_verify",    // {"action":"continue"} keeps the turn running
	"pre_llm_call",  // {"context": "..."} is prepended to the user's message
}

// hookEventSince records the hermes version each installed event is KNOWN to
// exist in. All three are pinned to minHermesVersion because that is the
// version they were read out of and fired against; the installed package is a
// squashed source tree with no usable history to bisect an earlier number
// from, and inventing one would be a claim nothing here supports.
// AssertHookVersionGate enforces that minHermesVersion is >= every value here.
var hookEventSince = map[string]string{
	HookEventPreApprovalRequest:   minHermesVersion,
	HookEventPostApprovalResponse: minHermesVersion,
	HookEventOnSessionEnd:         minHermesVersion,
}

// minHermesVersion is the lowest Hermes Agent version this adapter's install
// requires.
//
// Pinned to the version everything here was measured against — 0.19.0, read
// out of the installed package and confirmed by `hermes --version`, which
// prints "Hermes Agent v0.19.0 (2026.7.20) · …" and which core/pkg/cliversion
// parses. The floor is not a claim about one event: it covers the `hooks:`
// config block, the allowlist file name and record shape, the stdin envelope,
// and the three event names and their payload fields — none of which was
// bisected. cliversion fails OPEN on an unknown or unparseable version, so
// overshooting costs a missing install on an old CLI rather than a wrong one
// on a new CLI.
const minHermesVersion = "0.19.0"

func allInstalledEvents() []string {
	return append([]string(nil), installedHookEvents...)
}
