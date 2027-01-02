package codex

import (
	"encoding/json"
	"reflect"
	"testing"

	"irrlicht/core/domain/access"
)

type obj = map[string]any

func parse(t *testing.T, p *Parser, v any) (calls []access.Call, decisions []access.Decision) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	ev := p.ParseLine(raw)
	return ev.AccessCalls, ev.AccessDecisions
}

func item(payload obj) obj {
	return obj{"type": "response_item", "timestamp": "2027-01-02T10:00:00Z", "payload": payload}
}

func TestReadAccess_Targets(t *testing.T) {
	file := func(name string, use access.Use, source access.Source) []access.Target {
		return []access.Target{{Area: access.File, Name: name, Use: use, Source: source}}
	}
	arguments := func(v obj) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	patch := "*** Begin Patch\n*** Update File: src/a.go\n@@\n-*** Add File: not one\n+x\n*** End Patch"
	for name, c := range map[string]struct {
		payload obj
		tool    string
		want    []access.Target
		unknown bool
	}{
		"exec_command": {obj{"type": "function_call", "name": "exec_command", "call_id": "c", "arguments": arguments(obj{"cmd": "cat a"})},
			"exec_command", file("/w/a", access.Read, access.FromCommand), false},
		"its workdir": {obj{"type": "function_call", "name": "exec_command", "call_id": "c", "arguments": arguments(obj{"cmd": "cat a", "workdir": "sub"})},
			"exec_command", file("/w/sub/a", access.Read, access.FromCommand), false},
		"a list of words": {obj{"type": "function_call", "name": "shell", "call_id": "c", "arguments": arguments(obj{"command": []string{"bash", "-lc", "cat 'a b'"}})},
			"shell", file("/w/a b", access.Read, access.FromCommand), false},
		"words without a shell": {obj{"type": "function_call", "name": "shell", "call_id": "c", "arguments": arguments(obj{"command": []string{"cat", "a b"}})},
			"shell", file("/w/a b", access.Read, access.FromCommand), false},
		"a patch": {obj{"type": "custom_tool_call", "name": "apply_patch", "call_id": "c", "input": patch},
			"apply_patch", file("/w/src/a.go", access.Write, access.FromToolCall), false},
		"a patch in a command": {obj{"type": "function_call", "name": "shell", "call_id": "c", "arguments": arguments(obj{"command": []string{"apply_patch", patch}})},
			"shell", file("/w/src/a.go", access.Write, access.FromCommand), false},
		"view_image": {obj{"type": "function_call", "name": "view_image", "call_id": "c", "arguments": arguments(obj{"path": "a.png"})},
			"view_image", file("/w/a.png", access.Read, access.FromToolCall), false},
		"update_plan":   {obj{"type": "function_call", "name": "update_plan", "call_id": "c", "arguments": "{}"}, "update_plan", nil, false},
		"write_stdin":   {obj{"type": "function_call", "name": "write_stdin", "call_id": "c", "arguments": "{}"}, "write_stdin", nil, true},
		"code":          {obj{"type": "custom_tool_call", "name": "exec", "call_id": "c", "input": "await tools.x()"}, "exec", nil, true},
		"bad arguments": {obj{"type": "function_call", "name": "view_image", "call_id": "c", "arguments": "{"}, "view_image", nil, true},
		"web search":    {obj{"type": "web_search_call", "action": obj{"query": "q"}}, "web_search", nil, true},
	} {
		p := &Parser{}
		parse(t, p, obj{"type": "session_meta", "payload": obj{"cwd": "/w"}})
		calls, _ := parse(t, p, item(c.payload))
		if len(calls) != 1 || calls[0].Tool != c.tool || calls[0].Unknown != c.unknown || !reflect.DeepEqual(calls[0].Targets, c.want) {
			t.Errorf("%s = %+v, want %s with %+v unknown %v", name, calls, c.tool, c.want, c.unknown)
		}
	}
}

func TestReadAccess_Decisions(t *testing.T) {
	for output, want := range map[string]access.Decision{
		`{"output":"x","metadata":{"exit_code":0}}`:      {ID: "c", Known: true},
		"Chunk ID: a\nWall time: 1":                      {ID: "c", Known: true},
		"exec command rejected by user":                  {ID: "c", Known: true, Refused: true},
		"patch rejected: writing outside of the project": {ID: "c", Known: true, Refused: true},
		"exec_command failed for `/bin/zsh -lc 'rm x'`: CreateProcess { message: \"Rejected(\\\"x\"}": {ID: "c", Known: true, Refused: true},
		"approval policy is Never; reject command":                                                    {ID: "c", Known: true, Refused: true},
		"Plan updated": {ID: "c"},
	} {
		_, got := parse(t, &Parser{}, item(obj{"type": "function_call_output", "call_id": "c", "output": output}))
		if !reflect.DeepEqual(got, []access.Decision{want}) {
			t.Errorf("%q = %+v, want %+v", output, got, want)
		}
	}
}

// The end of a command names the directory that one command ran in.
func TestReadAccess_DirectoryOfOneCommand(t *testing.T) {
	p := &Parser{}
	parse(t, p, obj{"type": "turn_context", "payload": obj{"cwd": "/w"}})
	parse(t, p, obj{"type": "event_msg", "payload": obj{"type": "exec_command_end", "call_id": "b", "cwd": "/w/sub"}})
	calls, _ := parse(t, p, item(obj{"type": "function_call", "name": "view_image", "call_id": "c", "arguments": `{"path":"a.png"}`}))
	if len(calls) != 1 || len(calls[0].Targets) != 1 || calls[0].Targets[0].Name != "/w/a.png" {
		t.Errorf("after a command in /w/sub: %+v, want /w/a.png", calls)
	}
}

// After a restart the lines that named the directory are not read again.
func TestReadAccess_DirectorySurvivesARestart(t *testing.T) {
	before := &Parser{}
	parse(t, before, obj{"type": "turn_context", "payload": obj{"cwd": "/w"}})
	after := &Parser{}
	after.SetParserLedger(before.GetParserLedger())
	calls, _ := parse(t, after, item(obj{"type": "function_call", "name": "view_image", "call_id": "c", "arguments": `{"path":"a.png"}`}))
	if len(calls) != 1 || len(calls[0].Targets) != 1 || calls[0].Targets[0].Name != "/w/a.png" {
		t.Errorf("after a restart: %+v, want /w/a.png", calls)
	}
}
