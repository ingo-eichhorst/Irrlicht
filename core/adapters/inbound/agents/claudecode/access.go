package claudecode

import (
	"os"
	"regexp"
	"strings"

	"irrlicht/core/domain/access"
	"irrlicht/core/pkg/tailer"
)

// readAccess puts on ev what the line's tool calls touch and what became of the
// calls it has results for (#2375).
func readAccess(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	msg, _ := raw["message"].(map[string]interface{})
	content, _ := msg["content"].([]interface{})
	for _, item := range content {
		block, _ := item.(map[string]interface{})
		switch block["type"] {
		case "tool_use":
			if name, _ := block["name"].(string); name != "" {
				c := access.Call{Tool: name, At: ev.Timestamp}
				c.ID, _ = block["id"].(string)
				input, _ := block["input"].(map[string]interface{})
				readToolTargets(&c, input, ev.CWD)
				ev.AccessCalls = append(ev.AccessCalls, c)
			}
		case "tool_result":
			if id, _ := block["tool_use_id"].(string); id != "" {
				isError, _ := block["is_error"].(bool)
				ev.AccessDecisions = append(ev.AccessDecisions, accessDecision(id, isError, toolResultText(block)))
			}
		}
	}
}

// noTargetTools touch no file, host, database or secret themselves. A subagent's
// calls are in the record of its own session.
var noTargetTools = map[string]bool{
	"TodoWrite": true, "TaskCreate": true, "TaskUpdate": true, "TaskList": true, "TaskGet": true,
	"TaskOutput": true, "TaskStop": true, "BashOutput": true, "KillShell": true, "AskUserQuestion": true,
	"EnterPlanMode": true, "ExitPlanMode": true, "ToolSearch": true, "ScheduleWakeup": true,
	"Agent": true, "Task": true, "SendMessage": true,
}

// readToolTargets puts the targets a tool's input names on c. Any tool that is
// not known here, an MCP tool among them, marks it unknown.
func readToolTargets(c *access.Call, input map[string]interface{}, cwd string) {
	text := func(key string) string {
		s, _ := input[key].(string)
		return s
	}
	path := func(key string) string {
		if p := text(key); !strings.HasPrefix(p, "~") {
			return p
		}
		return "" // the tools ask for whole paths; whose folder this is, is not certain
	}
	switch c.Tool {
	case "Read":
		c.AddFile(path("file_path"), cwd, access.Read)
	case "NotebookRead":
		c.AddFile(path("notebook_path"), cwd, access.Read)
	case "Edit", "Write", "MultiEdit":
		c.AddFile(path("file_path"), cwd, access.Write)
	case "NotebookEdit":
		c.AddFile(path("notebook_path"), cwd, access.Write)
	case "Grep", "Glob", "LS":
		if p := text("pattern"); c.Tool == "Glob" && (strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, "..")) {
			c.Unknown = true // the pattern leads out of the directory
			return
		}
		where := path("path")
		if text("path") == "" {
			where = "."
		}
		c.AddFile(where, cwd, access.Read)
	case "WebFetch":
		c.AddURL(text("url"))
	case "Bash", "Monitor":
		home, _ := os.UserHomeDir()
		c.AddCommand(text("command"), cwd, home)
	default:
		c.Unknown = !noTargetTools[c.Tool]
	}
}

// refusedCall is how Claude Code begins the result of a call it did not run,
// because the user said no, a rule or the auto mode denied it, nobody was there
// to ask, or a hook blocked it. Read in 2.1.358; the first is in the recordings.
var refusedCall = regexp.MustCompile(`^(The user doesn't want to proceed with this tool use` +
	`|Permission (to use|for this action) .*(has been|was) denied` +
	`|[^\n]{0,300}haven't granted it yet` +
	`|(Hook )?PreToolUse:\S+ (hook error|denied this tool)` +
	`|<tool_use_error>Blocked:)`)

func accessDecision(id string, isError bool, text string) access.Decision {
	switch {
	case !isError:
		return access.Decision{ID: id, Known: true}
	case strings.HasPrefix(text, "Exit code "):
		return access.Decision{ID: id, Known: true} // a command that ran and failed
	case refusedCall.MatchString(text):
		return access.Decision{ID: id, Known: true, Refused: true}
	case strings.HasPrefix(text, "<tool_use_error>"), strings.HasPrefix(text, "[Request interrupted"):
		return access.Decision{ID: id}
	}
	return access.Decision{ID: id, Known: true}
}
