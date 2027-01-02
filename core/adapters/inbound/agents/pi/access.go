package pi

import (
	"os"
	"strings"

	"irrlicht/core/domain/access"
	"irrlicht/core/pkg/tailer"
)

// readAccess puts on ev what the message's tool calls touch and what became of
// the call it has the result of (#2375). Pi names its working directory only in
// the transcript's first line, so the parser remembers it.
func (p *Parser) readAccess(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	if cwd, _ := raw["cwd"].(string); cwd != "" && raw["type"] == "session" {
		p.cwd = cwd
	}
	msg, _ := raw["message"].(map[string]interface{})
	switch msg["role"] {
	case "assistant":
		content, _ := msg["content"].([]interface{})
		for _, item := range content {
			block, _ := item.(map[string]interface{})
			name, _ := block["name"].(string)
			if block["type"] != "toolCall" || name == "" {
				continue
			}
			c := access.Call{Tool: name, At: ev.Timestamp}
			c.ID, _ = block["id"].(string)
			input, _ := block["arguments"].(map[string]interface{})
			readToolTargets(&c, input, p.cwd)
			ev.AccessCalls = append(ev.AccessCalls, c)
		}
	case "toolResult":
		if id, _ := msg["toolCallId"].(string); id != "" {
			// Pi asks for no permission, so a call that gave a result ran. An
			// error can also be an extension's refusal, which looks the same.
			isError, _ := msg["isError"].(bool)
			ev.AccessDecisions = append(ev.AccessDecisions, access.Decision{ID: id, Known: !isError})
		}
	}
}

// readToolTargets puts the targets of one call on c. A tool that is not known
// here, such as one of an extension, marks it unknown.
func readToolTargets(c *access.Call, input map[string]interface{}, cwd string) {
	home, _ := os.UserHomeDir()
	where, _ := input["path"].(string)
	where = strings.TrimPrefix(where, "@")
	if rest, ok := strings.CutPrefix(where, "~/"); ok {
		where = access.FilePath(rest, home)
	}
	switch c.Tool {
	case "read":
		c.AddFile(where, cwd, access.Read)
	case "edit", "write":
		c.AddFile(where, cwd, access.Write)
	case "ls", "grep", "find":
		if _, given := input["path"]; !given {
			where = "."
		}
		c.AddFile(where, cwd, access.Read)
	case "bash":
		command, _ := input["command"].(string)
		c.AddCommand(command, cwd, home)
	default:
		c.Unknown = true
	}
}
