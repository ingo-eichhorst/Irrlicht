package shape

import (
	"maps"
	"slices"
)

// Discriminator says, for one agent's JSONL transcript, which keys name a
// record's type and where the names of the tools it calls live. The census
// cannot guess either: Mistral Vibe keys its records by "role", codex by
// "type" plus "payload.type", and the tool names sit at a different path in
// every agent. An agent with no entry here is reported unsupported, never
// censused with a guess (#2232).
//
// Every path is dotted. A segment ending in "[]" is an array whose elements
// are visited in turn.
type Discriminator struct {
	// TypeKeys are the paths whose string values, joined with "/", name a
	// record's type. A record carrying none of them is typed Untyped.
	TypeKeys []string
	// ToolPaths lead to the names of the tools the agent CALLED. A list of the
	// tools merely available (claudecode's deferred-tool attachments,
	// deepseek-harness's request header) is left out on purpose: it follows
	// the user's MCP setup, not the agent's format.
	ToolPaths []string
	// DataPaths are key paths whose subtree is data, not format: a tool's
	// arguments or result, whose keys follow whichever tool ran, or a map
	// keyed by a file path, an id or a model name. The key itself is censused;
	// nothing beneath it is. Without them a different file or tool reads as a
	// format change, and a home path lands in the report.
	DataPaths []string
}

// table is keyed by the agent's directory name under replaydata/agents/.
// Each entry was read off that agent's committed JSONL recordings on
// origin/main b308a4684, kiro-ide's off its first ones (#2192). aider
// (transcript.md) and junie (no recordings) have no entry and are reported
// unsupported.
var table = map[string]Discriminator{
	"antigravity": {
		TypeKeys:  []string{"type"},
		ToolPaths: []string{"tool_calls[].name"},
		DataPaths: []string{"tool_calls[].args"},
	},
	"claudecode": {
		TypeKeys:  []string{"type", "subtype", "attachment.type"},
		ToolPaths: []string{"message.content[].name"},
		DataPaths: []string{"message.content[].input", "toolUseResult", "snapshot.trackedFileBackups"},
	},
	"codex": {
		TypeKeys:  []string{"type", "payload.type"},
		ToolPaths: []string{"payload.name"},
		DataPaths: []string{"payload.changes"},
	},
	"copilot": {
		TypeKeys:  []string{"type"},
		ToolPaths: []string{"data.toolName", "data.toolRequests[].name"},
		DataPaths: []string{"data.arguments", "data.toolRequests[].arguments", "data.modelMetrics"},
	},
	"deepseek-harness": {
		TypeKeys:  []string{"type"},
		ToolPaths: []string{"data.message.content[].name", "data.toolName"},
	},
	"gemini-cli": {
		TypeKeys:  []string{"type", "kind"},
		ToolPaths: []string{"toolCalls[].name"},
		DataPaths: []string{"toolCalls[].args", "toolCalls[].resultDisplay"},
	},
	"hermes": {
		TypeKeys:  []string{"role"},
		ToolPaths: []string{"tool_name"},
	},
	"kiro-cli": {
		TypeKeys:  []string{"kind"},
		ToolPaths: []string{"data.content[].data.name"},
		DataPaths: []string{"data.results"},
	},
	"kiro-ide": {
		TypeKeys:  []string{"payload.type"},
		ToolPaths: []string{"payload.toolName"},
		DataPaths: []string{"payload.args"},
	},
	"mistral-vibe": {
		TypeKeys:  []string{"role"},
		ToolPaths: []string{"tool_calls[].function.name", "name"},
	},
	"mistral-vibe-v3": {
		TypeKeys:  []string{"type", "payload.kind"},
		ToolPaths: []string{"payload.request.call.name", "payload.input.command.result.parts[].name"},
		DataPaths: []string{"payload.session_api.message_receipts", "payload.session_api.tool_calls", "payload.session_api.turn_outcomes"},
	},
	"muse": {
		TypeKeys:  []string{"record_type", "payload_type"},
		ToolPaths: []string{"payload.event.tool_calls[].name", "payload.event.tool_name"},
	},
	"opencode": {
		TypeKeys:  []string{"type"},
		ToolPaths: []string{"tool"},
		DataPaths: []string{"state.input", "state.metadata"},
	},
	"opencode-v2": {
		TypeKeys:  []string{"type"},
		ToolPaths: []string{"content[].name"},
		DataPaths: []string{"content[].state.input", "content[].state.metadata"},
	},
	"pi": {
		TypeKeys:  []string{"type", "message.role"},
		ToolPaths: []string{"message.content[].name", "message.toolName"},
		DataPaths: []string{"message.content[].arguments"},
	},
}

// Lookup returns agent's discriminator, and false when the table has none.
func Lookup(agent string) (Discriminator, bool) {
	d, ok := table[agent]
	return d, ok
}

// Agents lists the agents the table describes, sorted.
func Agents() []string {
	return slices.Sorted(maps.Keys(table))
}
