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

// Issue #2334: records that change a session's envelope after its turn has
// ended, first of all the one that sets its title.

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

// turnState is what an envelope says of the session's latest turn. When it
// differs from the envelope before, a turn began, went on or ended.
type turnState struct {
	id, status  string
	completedAt int64
}

func turnOf(env map[string]any) turnState {
	turn := jsonObject(env, "latestTurn")
	return turnState{jsonString(turn, "id"), jsonString(turn, "status"), jsonInt(turn, "completedAt")}
}

// Red-first (#2334), over every committed Vibe 3 recording: an idle record in
// which a turn ended is read as a turn end, and one in which none did is
// skipped. The test compares the latest turn with the envelope before, which
// the parser cannot. Seen red on origin/main (83e996743): each of the six title
// records read as turn_done. It also holds each turn end to the dates that
// isTitleRecord goes by.
//
// Two kinds of record in which no turn ended still read as turn ends, as they
// did before #2334, because the rule leaves them out on purpose. One is from a
// session without a title. The other brings a history entry: that is how a
// compaction settles, and a daemon started in the middle of one has nothing else
// to end it by (unifiedState.compacting). In 2-12's compaction, which has all
// the recorded ones without a title, this costs nothing: a parser that has read
// the /compact takes them for activity. After a `!` command, whose output joins
// the history of the idle session, it has a price: the ready session flips
// through working (2-15 on Vibe 3.2.9, within 0.2 ms).
func TestTitleRecord_InEveryRecording(t *testing.T) {
	files, err := filepath.Glob(vibe3Recordings)
	if err != nil {
		t.Fatal(err)
	}
	var seen idleRecordCount
	for _, file := range files {
		seen.checkRecording(t, file)
	}
	if seen.skips < 6 || seen.turnEnds < 15 {
		t.Fatalf("saw %d records to skip and %d turn ends in %d recordings, want at least 6 and 15", seen.skips, seen.turnEnds, len(files))
	}
	t.Logf("%d records to skip and %d turn ends in %d recordings", seen.skips, seen.turnEnds, len(files))
}

// idleRecord is a journal record whose envelope shows the session idle.
type idleRecord struct {
	where        string // the recording and the record's number in it
	line         string
	payload, env map[string]any
	turnEnded    bool // the latest turn differs from the envelope before
}

// idleRecordCount checks the idle records of recordings and counts those that
// must be skipped and those in which a turn ended.
type idleRecordCount struct{ skips, turnEnds int }

// checkRecording checks every idle record of one transcript.
func (n *idleRecordCount) checkRecording(t *testing.T, file string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var before map[string]any
	for line := range strings.Lines(string(b)) {
		raw := decodeLine(t, line)
		payload := jsonObject(raw, "payload")
		env := envelopeOf(jsonString(raw, "type"), payload)
		if env == nil {
			continue
		}
		ended := turnOf(env) != turnOf(before)
		before = env
		if jsonString(jsonObject(jsonObject(env, "session"), "status"), "type") != "idle" {
			continue
		}
		where := filepath.Base(filepath.Dir(file)) + " record " + jsonNumber(raw, "sequence")
		n.checkRecord(t, idleRecord{where: where, line: line, payload: payload, env: env, turnEnded: ended})
	}
}

// checkRecord checks how a fresh parser reads rec: as a turn end, or skipped
// with its tokens when only the envelope of a titled session moved.
func (n *idleRecordCount) checkRecord(t *testing.T, rec idleRecord) {
	t.Helper()
	ev, sess := parseLine(t, rec.line), jsonObject(rec.env, "session")
	if rec.turnEnded {
		n.turnEnds++
		if end, last := turnOf(rec.env).completedAt, jsonInt(sess, "updatedAt"); end < last {
			t.Errorf("%s: the turn ended %d ms before the session's last change; isTitleRecord relies on 0", rec.where, last-end)
		}
	}
	if rec.turnEnded || jsonString(sess, "title") == "" || len(jsonObjects(rec.payload, "delta")) != 1 {
		if ev.Skip || ev.EventType != "turn_done" {
			t.Errorf("%s: %q (skip %v), want a turn end", rec.where, ev.EventType, ev.Skip)
		}
		return
	}
	n.skips++
	if !ev.Skip {
		t.Errorf("%s: no turn ended and it reads as %q, want it skipped", rec.where, ev.EventType)
	}
	if ev.Tokens == nil || ev.Contribution == nil {
		t.Errorf("%s: tokens %v, contribution %v; a skipped record still carries both", rec.where, ev.Tokens, ev.Contribution)
	}
}

// Red-first (#2334): the skipped record need not set a title. After /goal, Vibe
// injects a note into the idle session and writes an envelope in which only
// updatedAt has moved (measured on 3.2.9). Nothing ended there, whether or not
// the parser has read the turn end before it. Seen red on origin/main
// (83e996743): it read as turn_done both times.
func TestTitleRecord_OnlyTheTimeMoved(t *testing.T) {
	const ended = 1795962690000
	at := func(updated int) map[string]any {
		env := envelope(map[string]any{"type": "idle"}, map[string]any{"id": "t1", "status": "completed", "completedAt": ended})
		session := env["session"].(map[string]any)
		session["title"], session["updatedAt"] = "Echo hello command", updated
		return record(t, "projection_delta", delta(setEnvelope(env)))
	}
	p := &Parser{}
	if ev := parse(p, at(ended)); ev.Skip || ev.EventType != "turn_done" {
		t.Fatalf("the turn end reads as %q (skip %v), so what follows shows nothing", ev.EventType, ev.Skip)
	}
	parse(p, record(t, recordCommandReserved, map[string]any{"client_command_id": "c1", "method": "session/context/inject"}))
	for name, reader := range map[string]*Parser{"the turn's own parser": p, "a fresh parser": {}} {
		if ev := parse(reader, at(ended+6212)); !ev.Skip {
			t.Errorf("%s reads it as %q, want it skipped", name, ev.EventType)
		}
	}
}

func jsonNumber(m map[string]any, key string) string {
	b, _ := json.Marshal(m[key])
	return string(b)
}

// Locks (#2334), except the two records at the top, which are skipped: a record
// that is like them in all but one respect keeps the meaning it had.
func TestTitleRecord_WhatStaysATurnEnd(t *testing.T) {
	const ended, later = 1795962690000, 1795962700000 // later is envelope's updatedAt
	for _, tc := range []struct {
		name string
		edit func(env, session, turn map[string]any)
		ops  []map[string]any
		want string // "" is skipped
	}{
		{name: "the title record itself"}, // to the parser, any record in which only the envelope moved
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
		raw := decodeTitledLine(t, line)
		got, seq := parse(titled, raw), jsonNumber(raw, "sequence")
		compacting = compacting || strings.Contains(line, methodCompact)
		if onlyTitledIsSkipped(t, seq, got, want, compacting) {
			skipped = append(skipped, seq)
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

// decodeTitledLine is decodeLine for a session that has a title: the record's
// envelope, if it carries one, is given it.
func decodeTitledLine(t *testing.T, line string) map[string]any {
	t.Helper()
	raw := decodeLine(t, line)
	if env := envelopeOf(jsonString(raw, "type"), jsonObject(raw, "payload")); env != nil {
		jsonObject(env, "session")["title"] = "Echo hello command"
	}
	return raw
}

// onlyTitledIsSkipped compares how one record reads with a title (got) and
// without one (want). It reports whether only the titled one is skipped, which
// is right for a record in the middle of a compaction that ends no turn; any
// other difference fails t.
func onlyTitledIsSkipped(t *testing.T, seq string, got, want *tailer.ParsedEvent, compacting bool) bool {
	t.Helper()
	if got.Skip && !want.Skip {
		if !compacting || want.EventType == "turn_done" {
			t.Errorf("record %s is skipped with a title and reads as %q without one", seq, want.EventType)
		}
		return true
	}
	if got.EventType != want.EventType || got.Skip != want.Skip {
		t.Errorf("record %s reads as %q with a title and as %q without one", seq, got.EventType, want.EventType)
	}
	return false
}
