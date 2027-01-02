package codex

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"irrlicht/core/domain/access"
	"irrlicht/core/pkg/tailer"
)

// readAccess puts on ev what the line's tool call touches, or what became of the
// call it has the output of (#2375). Codex names its working directory in lines
// of their own, so the parser remembers the last one. In any other line ev.CWD is
// the directory of one command, which holds for that command only.
func (p *Parser) readAccess(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	switch raw["type"] {
	case "session_meta", "turn_context", "message": // the last one in the oldest format only
		if ev.CWD != "" {
			p.cwd = ev.CWD
		}
	}
	item := raw
	if payload, ok := raw["payload"].(map[string]interface{}); ok && raw["type"] == "response_item" {
		item = payload
	}
	id, _ := item["call_id"].(string)
	switch item["type"] {
	case "function_call", "custom_tool_call":
		name, _ := item["name"].(string)
		c := access.Call{ID: id, Tool: name, At: ev.Timestamp}
		readToolTargets(&c, item, p.cwd)
		ev.AccessCalls = append(ev.AccessCalls, c)
	case "web_search_call":
		ev.AccessCalls = append(ev.AccessCalls, access.Call{Tool: "web_search", At: ev.Timestamp, Unknown: true})
	case "function_call_output", "custom_tool_call_output":
		if id != "" {
			output, _ := item["output"].(string)
			ev.AccessDecisions = append(ev.AccessDecisions, accessDecision(id, output))
		}
	}
}

// noTargetTools touch no file, host, database or secret themselves. A subagent's
// calls are in the record of its own session.
var noTargetTools = map[string]bool{
	"update_plan": true, "request_user_input": true, "spawn_agent": true, "send_input": true,
	"wait": true, "wait_agent": true, "close_agent": true, "resume_agent": true,
}

// readToolTargets puts the targets of one call on c. A tool that is not known
// here marks it unknown; that includes write_stdin, which types into a program
// that runs already.
func readToolTargets(c *access.Call, item map[string]interface{}, cwd string) {
	patch, _ := item["input"].(string)
	input := map[string]interface{}{}
	if arguments, _ := item["arguments"].(string); arguments != "" {
		if json.Unmarshal([]byte(arguments), &input) != nil {
			c.Unknown = true
			return
		}
	}
	text := func(key string) string {
		s, _ := input[key].(string)
		return s
	}
	switch c.Tool {
	case "shell", "shell_command", "exec_command":
		dir := cwd
		if w := text("workdir"); w != "" {
			dir = access.FilePath(w, cwd)
		}
		home, _ := os.UserHomeDir()
		c.AddCommand(commandLine(input), dir, home)
	case "apply_patch":
		if patch == "" {
			patch = text("input")
		}
		c.AddPatch(patch, cwd)
	case "view_image":
		c.AddFile(text("path"), cwd, access.Read)
	case "read_file":
		c.AddFile(text("file_path"), cwd, access.Read)
	case "list_dir":
		c.AddFile(text("dir_path"), cwd, access.Read)
	default:
		c.Unknown = !noTargetTools[c.Tool]
	}
}

// commandLine is the command of a shell tool, which is a text or a list of words.
func commandLine(input map[string]interface{}) string {
	for _, key := range []string{"cmd", "command"} {
		switch v := input[key].(type) {
		case string:
			return v
		case []interface{}:
			words := make([]string, len(v))
			for i, w := range v {
				s, _ := w.(string)
				words[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
			}
			return strings.Join(words, " ")
		}
	}
	return ""
}

var (
	// refusedCall is how Codex begins the output of a call it did not run,
	// because the user said no or its approval policy did. Read in 0.180.0; no
	// recording has one.
	refusedCall = regexp.MustCompile(`^(exec command rejected by user|patch rejected\b|approval policy is ` +
		`|exec_command failed for .*[Rr]ejected)`)
	// ranCall is how the output of a command that ran begins.
	ranCall = regexp.MustCompile(`^(\{"output":|Command: |Chunk ID: |Exit code: |Wall time: )`)
)

func accessDecision(id, output string) access.Decision {
	refused := refusedCall.MatchString(output)
	return access.Decision{ID: id, Refused: refused, Known: refused || ranCall.MatchString(output)}
}
