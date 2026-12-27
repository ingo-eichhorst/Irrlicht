package vibe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"irrlicht/core/pkg/tailer"
)

// Issue #2334: the record that only sets a session's title.

const (
	vibe3Recordings  = "../../../../../replaydata/agents/mistral-vibe-v3/scenarios/*/recordings/*/transcript.jsonl"
	compactRecording = "../../../../../replaydata/agents/mistral-vibe-v3/scenarios/2-12_context-compaction/recordings/2026-12-25-12-46-43_irrlichd-0.6.11+8748367/transcript.jsonl"
)

// parseLine reads one journal line with a parser that has seen nothing before
// it, as after a segment roll or a daemon restart.
func parseLine(t *testing.T, line string) *tailer.ParsedEvent {
	t.Helper()
	return parse(&Parser{}, decodeLine(t, line))
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

// withoutTitle is an envelope less what a rename changes.
func withoutTitle(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeLine(t, string(b))
	sess := jsonObject(out, "session")
	for _, key := range []string{"title", "titleSource", "updatedAt"} {
		delete(sess, key)
	}
	return out
}

// Red-first (#2334), over every committed Vibe 3 recording: an idle record is
// skipped when it differs from the envelope before it in nothing but the title,
// and is read as a turn end otherwise. The comparison knows the record before
// it, which the parser does not. Seen red on origin/main (83e996743): each of
// the six title records read as turn_done.
func TestTitleRecord_InEveryRecording(t *testing.T) {
	files, err := filepath.Glob(vibe3Recordings)
	if err != nil {
		t.Fatal(err)
	}
	titles, turnEnds := 0, 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var before map[string]any
		for line := range strings.Lines(string(b)) {
			raw := decodeLine(t, line)
			env := envelopeOf(jsonString(raw, "type"), jsonObject(raw, "payload"))
			if env == nil {
				continue
			}
			titled := jsonString(jsonObject(env, "session"), "title") != jsonString(jsonObject(before, "session"), "title") &&
				reflect.DeepEqual(withoutTitle(t, env), withoutTitle(t, before))
			before = env
			if jsonString(jsonObject(jsonObject(env, "session"), "status"), "type") != "idle" {
				continue
			}

			ev, where := parseLine(t, line), filepath.Base(filepath.Dir(file))+" record "+jsonNumber(raw, "sequence")
			switch {
			case !titled:
				turnEnds++
				if ev.Skip || ev.EventType != "turn_done" {
					t.Errorf("%s: %q (skip %v), want a turn end", where, ev.EventType, ev.Skip)
				}
			default:
				titles++
				if !ev.Skip {
					t.Errorf("%s only sets the title and reads as %q, want it skipped", where, ev.EventType)
				}
				if ev.Tokens == nil || ev.Contribution == nil {
					t.Errorf("%s: tokens %v, contribution %v; a skipped title record still carries both", where, ev.Tokens, ev.Contribution)
				}
			}
		}
	}
	if titles < 6 || turnEnds < 15 {
		t.Fatalf("saw %d title records and %d turn ends in %d recordings, want at least 6 and 15", titles, turnEnds, len(files))
	}
}

func jsonNumber(m map[string]any, key string) string {
	b, _ := json.Marshal(m[key])
	return string(b)
}

// Locks (#2334), except the two title records at the top: a record that is like
// one in all but one respect keeps the meaning it had.
func TestTitleRecord_WhatStaysATurnEnd(t *testing.T) {
	const ended, later = 1795962690000, 1795962700000 // later is envelope's updatedAt
	for _, tc := range []struct {
		name string
		edit func(env, session, turn map[string]any)
		ops  []map[string]any
		want string // "" is skipped
	}{
		{name: "the title record itself"},
		{name: "after an interrupted turn", edit: func(_, _, turn map[string]any) { turn["status"] = "interrupted" }},
		{name: "the turn ends with it", want: "turn_done",
			edit: func(_, _, turn map[string]any) { turn["completedAt"] = later }},
		{name: "the turn's end is not dated", want: "turn_done",
			edit: func(_, _, turn map[string]any) { delete(turn, "completedAt") }},
		{name: "no turn yet", want: "turn_done",
			edit: func(env, _, _ map[string]any) { env["latestTurn"] = nil }},
		{name: "the turn failed", want: "turn_done",
			edit: func(_, _, turn map[string]any) { turn["status"] = "failed" }},
		{name: "no title", want: "turn_done",
			edit: func(_, session, _ map[string]any) { delete(session, "title") }},
		{name: "a failed session", want: "turn_done",
			edit: func(_, session, _ map[string]any) { session["status"] = map[string]any{"type": "failed"} }},
		{name: "an archived session", want: "turn_done",
			edit: func(_, session, _ map[string]any) { session["status"] = map[string]any{"type": "archived"} }},
		{name: "a running session", want: "assistant_message",
			edit: func(_, session, _ map[string]any) { session["status"] = map[string]any{"type": "running"} }},
		{name: "a history entry with it", want: "turn_done",
			ops: []map[string]any{compactionEntry("replace_entry", "completed", "Context compacted")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := map[string]any{"id": "t1", "status": "completed", "completedAt": ended}
			env := envelope(map[string]any{"type": "idle"}, turn)
			session := env["session"].(map[string]any)
			session["title"] = "Echo hello command"
			if tc.edit != nil {
				tc.edit(env, session, turn)
			}
			ev := parse(&Parser{}, record(t, "projection_delta", delta(append(tc.ops, setEnvelope(env))...)))
			if got := ev.EventType; ev.Skip != (tc.want == "") || got != tc.want {
				t.Errorf("read as %q (skip %v), want %q", got, ev.Skip, tc.want)
			}
		})
	}
}

// Lock (#2334): the record is still priced under the session's model and keeps
// its working directory, both read from meta.json.
func TestTitleRecord_KeepsTheSessionsModel(t *testing.T) {
	b, err := os.ReadFile(subagentSegment("3c53f235-2558-1fcc-5cb8-2061bf37a916", "0000000000000015"))
	if err != nil {
		t.Fatal(err)
	}
	segment := filepath.Join(unifiedSession(t), "0000000000000015.jsonl")
	want := readSidecar(segment, &sidecarCache{})
	if want == nil || want.model == "" || want.cwd == "" {
		t.Fatalf("the fixture's meta.json names no model or folder: %+v", want)
	}
	ev := parse(&Parser{path: segment}, decodeLine(t, strings.TrimSpace(string(b))))
	model := tailer.NormalizeModelName(want.model)
	if ev.ModelName != model || ev.Contribution == nil || ev.Contribution.Model != model || ev.CWD != want.cwd {
		t.Errorf("model %q, contribution %+v, folder %q; want %q twice and %q",
			ev.ModelName, ev.Contribution, ev.CWD, model, want.cwd)
	}
}

// Lock (#2334): a compaction in a session that has a title still runs from
// /compact to its receipt. The 2-12 recording's session had no title, so the
// test gives it one; the record in the middle of its compaction that changes
// only the envelope is then skipped, and nothing else reads differently.
func TestTitleRecord_CompactionInATitledSession(t *testing.T) {
	b, err := os.ReadFile(compactRecording)
	if err != nil {
		t.Fatal(err)
	}
	plain, titled := &Parser{}, &Parser{}
	var skipped []string
	compacting, ends := false, 0
	for line := range strings.Lines(string(b)) {
		want := parse(plain, decodeLine(t, line))
		raw := decodeLine(t, line)
		payload := jsonObject(raw, "payload")
		if env := envelopeOf(jsonString(raw, "type"), payload); env != nil {
			jsonObject(env, "session")["title"] = "Echo hello command"
		}
		got, seq := parse(titled, raw), jsonNumber(raw, "sequence")
		compacting = compacting || strings.Contains(line, methodCompact)
		switch {
		case got.Skip && !want.Skip:
			skipped = append(skipped, seq)
			if !compacting || want.EventType == "turn_done" {
				t.Errorf("record %s is skipped with a title and reads as %q without one", seq, want.EventType)
			}
		case got.EventType != want.EventType || got.Skip != want.Skip:
			t.Errorf("record %s reads as %q with a title and as %q without one", seq, got.EventType, want.EventType)
		}
		if compacting && got.EventType == "turn_done" {
			ends++
			if typ := jsonString(raw, "type"); ends == 1 && typ != recordReceiptSucceeded {
				t.Errorf("the compaction ends at record %s, a %s; want its receipt", seq, typ)
			}
			compacting = false
		}
	}
	if !reflect.DeepEqual(skipped, []string{"18"}) || ends != 1 {
		t.Fatalf("skipped records %v and %d compaction ends, want record 18 and one", skipped, ends)
	}
}
