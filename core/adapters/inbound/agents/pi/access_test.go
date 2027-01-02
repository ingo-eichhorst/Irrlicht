package pi

import (
	"encoding/json"
	"reflect"
	"testing"

	"irrlicht/core/domain/access"
	"irrlicht/core/pkg/tailer"
)

type obj = map[string]any

func parse(t *testing.T, p *Parser, v any) *tailer.ParsedEvent {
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

func TestReadAccess_Targets(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	first := &Parser{}
	parse(t, first, obj{"type": "session", "cwd": "/w"})
	// A daemon that starts again does not read the first line again.
	p := &Parser{}
	p.SetParserLedger(first.GetParserLedger())

	for _, c := range []struct {
		tool    string
		input   obj
		want    *access.Target
		unknown bool
	}{
		{"read", obj{"path": "a", "limit": 3}, &access.Target{Area: access.File, Name: "/w/a", Use: access.Read, Source: access.FromToolCall}, false},
		{"read", obj{"path": "@~/a"}, &access.Target{Area: access.File, Name: "/home/me/a", Use: access.Read, Source: access.FromToolCall}, false},
		{"edit", obj{"path": "/w/a", "edits": []any{}}, &access.Target{Area: access.File, Name: "/w/a", Use: access.Write, Source: access.FromToolCall}, false},
		{"write", obj{"path": "a", "content": "x"}, &access.Target{Area: access.File, Name: "/w/a", Use: access.Write, Source: access.FromToolCall}, false},
		{"grep", obj{"pattern": "x"}, &access.Target{Area: access.File, Name: "/w", Use: access.Read, Source: access.FromToolCall}, false},
		{"bash", obj{"command": "cat a"}, &access.Target{Area: access.File, Name: "/w/a", Use: access.Read, Source: access.FromCommand}, false},
		{"read", obj{}, nil, true},
		{"deploy", obj{"path": "a"}, nil, true},
	} {
		ev := parse(t, p, obj{"type": "message", "message": obj{"role": "assistant", "stopReason": "toolUse",
			"content": []any{obj{"type": "toolCall", "id": "t1", "name": c.tool, "arguments": c.input}}}})
		var want []access.Target
		if c.want != nil {
			want = []access.Target{*c.want}
		}
		if len(ev.AccessCalls) != 1 || ev.AccessCalls[0].Unknown != c.unknown || !reflect.DeepEqual(ev.AccessCalls[0].Targets, want) {
			t.Errorf("%s %v = %+v, want %+v unknown %v", c.tool, c.input, ev.AccessCalls, want, c.unknown)
		}
	}
}

func TestReadAccess_Decisions(t *testing.T) {
	for _, isError := range []bool{false, true} {
		ev := parse(t, &Parser{}, obj{"type": "message", "message": obj{"role": "toolResult", "toolCallId": "t1", "isError": isError}})
		if want := []access.Decision{{ID: "t1", Known: !isError}}; !reflect.DeepEqual(ev.AccessDecisions, want) {
			t.Errorf("error %v: %+v, want %+v", isError, ev.AccessDecisions, want)
		}
	}
}
