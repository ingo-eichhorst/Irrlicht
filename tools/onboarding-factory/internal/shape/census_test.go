package shape

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func writeTranscript(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func take(t *testing.T, agent, content string) *Census {
	t.Helper()
	c, err := Take(writeTranscript(t, content), agent)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	return c
}

func sorted(s set) []string {
	out := make([]string, 0, len(s))
	for v := range s {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// TestTake_KeyPathsCollapseArraysStopAtDepthAndAtDataPaths pins the key-path
// grammar: array elements collapse into "[]", the walk stops below MaxDepth,
// and a DataPaths key is censused while its subtree is not (claudecode's
// message.content[].input holds the arguments of whichever tool ran).
func TestTake_KeyPathsCollapseArraysStopAtDepthAndAtDataPaths(t *testing.T) {
	c := take(t, "claudecode",
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"ls"}},{"type":"text","text":"hi"}]},"a":{"b":{"c":{"d":{"e":1}}}}}`+"\n")
	want := []string{
		"a", "a.b", "a.b.c", "a.b.c.d",
		"message", "message.content", "message.content[].input", "message.content[].name",
		"message.content[].text", "message.content[].type",
		"type",
	}
	if got := sorted(c.KeyPaths["assistant"]); !reflect.DeepEqual(got, want) {
		t.Errorf("key paths=%q\nwant      %q", got, want)
	}
	if got := sorted(c.ToolNames); !reflect.DeepEqual(got, []string{"Bash"}) {
		t.Errorf("tool names=%q; want [Bash]", got)
	}
}

// TestTake_RecordTypeJoinsTypeKeysAndKeepsUntypedRecords: codex's type lives
// in two keys, and a record carrying none of its agent's TypeKeys (gemini-cli
// writes "$set" lines) is censused under Untyped rather than dropped.
func TestTake_RecordTypeJoinsTypeKeysAndKeepsUntypedRecords(t *testing.T) {
	codex := take(t, "codex", `{"type":"response_item","payload":{"type":"function_call","name":"exec_command"}}`+"\n"+
		`{"type":"turn_context","payload":{"cwd":"/x"}}`+"\n")
	if got := sorted(codex.RecordTypes); !reflect.DeepEqual(got, []string{"response_item/function_call", "turn_context"}) {
		t.Errorf("codex record types=%q", got)
	}
	gemini := take(t, "gemini-cli", `{"$set":{"lastUpdated":"x"}}`+"\n"+`{"type":"user","content":"hi"}`+"\n")
	if got := sorted(gemini.RecordTypes); !reflect.DeepEqual(got, []string{Untyped, "user"}) {
		t.Errorf("gemini record types=%q", got)
	}
	if got := sorted(gemini.KeyPaths[Untyped]); !reflect.DeepEqual(got, []string{"$set", "$set.lastUpdated"}) {
		t.Errorf("untyped key paths=%q", got)
	}
}

// TestTake_EmptyToolNamesAreNotToolNames: hermes writes tool_name "" on
// every non-tool record (99 of its 120 committed records).
func TestTake_EmptyToolNamesAreNotToolNames(t *testing.T) {
	c := take(t, "hermes", `{"role":"user","tool_name":""}`+"\n"+`{"role":"tool","tool_name":"terminal"}`+"\n")
	if got := sorted(c.ToolNames); !reflect.DeepEqual(got, []string{"terminal"}) {
		t.Errorf("tool names=%q; want [terminal]", got)
	}
}

// TestCompare_ValueChangeIsNotAFormatChange: the same keys with different
// values, a different order and a different count compare unchanged.
func TestCompare_ValueChangeIsNotAFormatChange(t *testing.T) {
	a := take(t, "mistral-vibe", `{"role":"user","content":"one","message_id":"a"}`+"\n")
	b := take(t, "mistral-vibe", `{"message_id":"zz","content":"two","role":"user"}`+"\n"+`{"role":"user","content":"","message_id":"q"}`+"\n")
	if d := Compare(b, a, AgainstRecording); d.Changed() {
		t.Errorf("a value change read as a format change: %+v", d)
	}
}

// TestCompare_KeyPathsOnlyForSharedRecordTypes: a key new to a record type
// both sides carry is a key-path change; a new record type is reported once,
// as a record type, without listing its key paths.
func TestCompare_KeyPathsOnlyForSharedRecordTypes(t *testing.T) {
	base := take(t, "mistral-vibe", `{"role":"user","content":"x"}`+"\n")
	got := take(t, "mistral-vibe", `{"role":"user","content":"x","injected":false}`+"\n"+`{"role":"system","prompt":"p"}`+"\n")
	d := Compare(got, base, AgainstRecording)
	want := Diff{
		RecordTypes: Change{Added: []string{"system"}},
		KeyPaths:    Change{Added: []string{"user: injected"}},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("diff=%+v\nwant %+v", d, want)
	}
}

// TestCompare_CorpusModeCountsOnlyAdditions: one transcript never covers a
// corpus, so what it lacks is not a change; what the corpus never had is.
func TestCompare_CorpusModeCountsOnlyAdditions(t *testing.T) {
	corpus := take(t, "mistral-vibe", `{"role":"user","content":"x"}`+"\n"+
		`{"role":"tool","name":"bash","content":"y"}`+"\n")
	short := take(t, "mistral-vibe", `{"role":"user","content":"x"}`+"\n")
	if d := Compare(short, corpus, AgainstCorpus); d.Changed() {
		t.Errorf("a transcript lacking part of the corpus read as changed: %+v", d)
	}
	if d := Compare(short, corpus, AgainstRecording); !d.Changed() {
		t.Errorf("against one recording, a missing record type and tool must count")
	}
	renamed := take(t, "mistral-vibe", `{"role":"tool","name":"read","content":"y"}`+"\n")
	d := Compare(renamed, corpus, AgainstCorpus)
	if !reflect.DeepEqual(d.ToolNames, Change{Added: []string{"read"}}) {
		t.Errorf("corpus mode tool names=%+v; want only read added", d.ToolNames)
	}
}

// TestTake_CannotLookIsAnError: every way of not reading a transcript is an
// *Error with its own status, never an empty census that would compare
// unchanged.
func TestTake_CannotLookIsAnError(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "transcript.md")
	if err := os.WriteFile(md, []byte("# aider chat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, agent, path, status, reason string
	}{
		{"agent not in the table", "aider", writeTranscript(t, `{"a":1}`+"\n"), StatusUnsupported, `"aider" is not in the shape discriminator table`},
		{"not JSONL", "mistral-vibe", md, StatusUnsupported, "is not a JSONL transcript"},
		{"unparsable line", "mistral-vibe", writeTranscript(t, `{"role":"user"}`+"\n"+`{"role":`+"\n"), StatusUnreadable, "line 2 is not a JSON object"},
		{"a line that is not an object", "mistral-vibe", writeTranscript(t, `["role"]`+"\n"), StatusUnreadable, "line 1 is not a JSON object"},
		{"a null line", "mistral-vibe", writeTranscript(t, "null\n"), StatusUnreadable, "line 1 is not a JSON object: null"},
		{"no records", "mistral-vibe", writeTranscript(t, "\n  \n"), StatusUnreadable, "holds no records"},
		{"missing file", "mistral-vibe", filepath.Join(dir, "gone.jsonl"), StatusUnreadable, "gone.jsonl"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			census, err := Take(c.path, c.agent)
			var se *Error
			if !errors.As(err, &se) {
				t.Fatalf("Take returned census=%v err=%v; want an *Error", census, err)
			}
			if se.Status != c.status || !strings.Contains(se.Reason, c.reason) {
				t.Errorf("got %s %q; want %s containing %q", se.Status, se.Reason, c.status, c.reason)
			}
		})
	}
}

// TestTakeCorpus_EmptyCorpusIsAnError: an agent in the table with no
// committed JSONL recording has no baseline, so a comparison would read
// unchanged against nothing.
func TestTakeCorpus_EmptyCorpusIsAnError(t *testing.T) {
	_, err := TakeCorpus(t.TempDir(), "mistral-vibe")
	var se *Error
	if !errors.As(err, &se) || se.Status != StatusUnreadable || !strings.Contains(se.Reason, "no committed JSONL recording") {
		t.Fatalf("err=%v; want unreadable: no committed JSONL recording", err)
	}
}
