package claudecode

import (
	"encoding/json"
	"reflect"
	"testing"

	"irrlicht/core/domain/access"
	"irrlicht/core/pkg/tailer"
)

func parseLine(t *testing.T, p tailer.TranscriptParser, v any) *tailer.ParsedEvent {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	return p.ParseLine(raw)
}

type obj = map[string]any

func TestReadAccess_Targets(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	tool := func(area access.Area, name string, use access.Use) []access.Target {
		return []access.Target{{Area: area, Name: name, Use: use, Source: access.FromToolCall}}
	}
	for _, c := range []struct {
		tool    string
		input   obj
		want    []access.Target
		unknown bool
	}{
		{"Read", obj{"file_path": "/w/a", "limit": 3}, tool(access.File, "/w/a", access.Read), false},
		{"Read", obj{"file_path": "~/a"}, nil, true}, // not known to be the user's folder, or one called "~"
		{"Grep", obj{"pattern": "secret", "path": "~/n"}, nil, true},
		{"Write", obj{"file_path": "/w/a", "content": "/not/a/target"}, tool(access.File, "/w/a", access.Write), false},
		{"Edit", obj{"file_path": "b", "old_string": "x"}, tool(access.File, "/w/b", access.Write), false},
		{"MultiEdit", obj{"file_path": "/w/a"}, tool(access.File, "/w/a", access.Write), false},
		{"NotebookEdit", obj{"notebook_path": "/w/n.ipynb"}, tool(access.File, "/w/n.ipynb", access.Write), false},
		{"Grep", obj{"pattern": "secret", "path": "/w/src"}, tool(access.File, "/w/src", access.Read), false},
		{"Grep", obj{"pattern": "secret"}, tool(access.File, "/w", access.Read), false},
		{"Glob", obj{"pattern": "**/*.go"}, tool(access.File, "/w", access.Read), false},
		{"Glob", obj{"pattern": "/etc/*"}, nil, true},
		{"Glob", obj{"pattern": "../*", "path": "/w/src"}, nil, true},
		{"WebFetch", obj{"url": "https://u:p@Example.com/x?q=1", "prompt": "p"}, tool(access.Network, "example.com", access.Reach), false},
		{"Bash", obj{"command": "cat ~/a"}, []access.Target{{Area: access.File, Name: "/home/me/a", Use: access.Read, Source: access.FromCommand}}, false},
		{"Bash", obj{}, nil, false},
		{"Read", obj{}, nil, true},
		{"TodoWrite", obj{"todos": []any{}}, nil, false},
		{"Agent", obj{"prompt": "read /etc/passwd"}, nil, false},
		{"WebSearch", obj{"query": "x"}, nil, true},
		{"mcp__db__query", obj{"sql": "x"}, nil, true},
		{"Invented", nil, nil, true},
	} {
		ev := parseLine(t, &Parser{}, obj{"type": "assistant", "cwd": "/w", "timestamp": "2027-01-02T10:00:00Z",
			"message": obj{"role": "assistant", "content": []any{obj{"type": "tool_use", "id": "t1", "name": c.tool, "input": c.input}}}})
		if len(ev.AccessCalls) != 1 {
			t.Errorf("%s: %d calls, want 1", c.tool, len(ev.AccessCalls))
			continue
		}
		got := ev.AccessCalls[0]
		if got.Tool != c.tool || got.ID != "t1" || got.At.IsZero() || got.Unknown != c.unknown || !reflect.DeepEqual(got.Targets, c.want) {
			t.Errorf("%s %v = %+v, want targets %+v unknown %v", c.tool, c.input, got, c.want, c.unknown)
		}
	}
}

func TestReadAccess_Decisions(t *testing.T) {
	type outcome struct{ known, refused bool }
	ran, refused, notKnown := outcome{true, false}, outcome{true, true}, outcome{}
	for _, c := range []struct {
		text    string
		isError bool
		want    outcome
	}{
		{"file content", false, ran},
		{"The user doesn't want to proceed with this tool use. (as the content of a file)", false, ran},
		{"Exit code 1\nPermission to use x has been denied", true, ran},
		{"ENOENT: no such file", true, ran},
		{"EISDIR: illegal operation on a directory, read '/w/a'", true, ran},
		{"File content (10371 tokens) exceeds maximum allowed tokens (10000). Use offset and limit", true, ran},
		{"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit …", true, refused},
		{"Permission to use Bash with command rm -rf / has been denied.", true, refused},
		{"Permission to use Bash with command cat <<'EOF'\nx\nEOF has been denied.", true, refused},
		{"Permission to read /w/a has been denied.", true, refused},
		{"Permission for this action was denied by the Claude Code auto mode classifier. Reason: x", true, refused},
		{"Permission for this command was denied by a built-in Claude Code safety check", true, refused},
		{"Permission for this tool use was denied. It requires approval, and this session has no approval surface", true, refused},
		{"The user doesn't want to take this action right now. STOP what you are doing and wait for the user", true, refused},
		{"ls from '/w/a' was blocked by a deny rule.", true, refused},
		{"ls in '/w/a' was blocked. For security, Claude Code may only list files in the allowed working directories", true, refused},
		{"Claude requested permissions to write to /etc/hosts, but you haven't granted it yet.", true, refused},
		{"PreToolUse:Bash hook error: [guard.sh]: not here", true, refused},
		{"<tool_use_error>Blocked: sleep 5</tool_use_error>", true, refused},
		{"<tool_use_error>InputValidationError: x</tool_use_error>", true, notKnown},
		{"[Request interrupted by user for tool use]", true, notKnown},
		{"[Tool call skipped: the turn ended to deliver the message that follows before this call ran. Nothing refused it; re-run it", true, notKnown},
		// Claude Code has many more wordings, and a later version has others.
		{"Permission for this action was not settled: a new message ended the turn before it was denied", true, notKnown},
		{"ERROR: a wording of a later version", true, notKnown},
		{"", true, notKnown},
	} {
		ev := parseLine(t, &Parser{}, obj{"type": "user", "message": obj{"role": "user", "content": []any{
			obj{"type": "tool_result", "tool_use_id": "t1", "is_error": c.isError, "content": c.text}}}})
		want := []access.Decision{{ID: "t1", Known: c.want.known, Refused: c.want.refused}}
		if !reflect.DeepEqual(ev.AccessDecisions, want) {
			t.Errorf("%q (error %v) = %+v, want %+v", c.text, c.isError, ev.AccessDecisions, want)
		}
	}
}
