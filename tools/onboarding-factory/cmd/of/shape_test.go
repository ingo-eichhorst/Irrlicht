package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	internalreplay "irrlicht/tools/onboarding-factory/internal/replay"
	"irrlicht/tools/onboarding-factory/internal/shape"
)

// shapeJSON is the subset of `of shape --json` these tests read.
type shapeJSON struct {
	Agent       string   `json:"agent"`
	Status      string   `json:"status"`
	Reason      string   `json:"reason"`
	RecordTypes shapeSet `json:"record_types"`
	KeyPaths    shapeSet `json:"key_paths"`
	ToolNames   shapeSet `json:"tool_names"`
}

type shapeSet struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func decodeShapeReport(t *testing.T, stdout string) shapeJSON {
	t.Helper()
	var r shapeJSON
	if err := json.Unmarshal([]byte(stdout), &r); err != nil {
		t.Fatalf("of shape --json did not print one JSON report: %v\nstdout=%q", err, stdout)
	}
	return r
}

// vibeReadFileTranscript is a Mistral Vibe transcript in the shape the
// committed mistral-vibe recordings carry (role-keyed records, the tool name
// on the assistant's tool_calls[].function.name and on the tool result's
// name). "read_file" appears only in those two tool-name positions, so the
// rename below changes tool names and nothing else.
const vibeReadFileTranscript = `{"role": "user", "content": "Read README.md, then reply 'done'.", "injected": false, "message_id": "m-1"}
{"role": "assistant", "content": "", "injected": false, "message_id": "m-2", "tool_calls": [{"id": "c-1", "index": 0, "type": "function", "function": {"name": "read_file", "arguments": "{\"file_path\": \"README.md\"}"}}]}
{"role": "tool", "content": "content: hello", "injected": false, "name": "read_file", "tool_call_id": "c-1"}
{"role": "assistant", "content": "done", "injected": false, "message_id": "m-3"}
`

// TestShape_ToolRenameIsAFormatChange is the ticket's motivating case
// (#2232): Mistral Vibe renamed its tool read_file to read in 2.14.0 and back
// in 2.19.0, and the changelog never said so. Two transcripts identical except
// for that rename must report exactly one removed and one added tool name, no
// record-type or key-path change, and exit 1, which the nightly reads as
// yellow.
func TestShape_ToolRenameIsAFormatChange(t *testing.T) {
	root := t.TempDir()
	baseline := filepath.Join(root, "baseline")
	write(t, filepath.Join(baseline, "transcript.jsonl"), vibeReadFileTranscript)
	fresh := filepath.Join(root, "fresh", "transcript.jsonl")
	write(t, fresh, strings.ReplaceAll(vibeReadFileTranscript, `"read_file"`, `"read"`))

	code, stdout, stderr := runOf("shape", fresh, "--against", baseline, "--agent", "mistral-vibe", "--json")
	if code != exitFail {
		t.Fatalf("exit=%d; want %d (changed)\nstdout=%s\nstderr=%s", code, exitFail, stdout, stderr)
	}
	r := decodeShapeReport(t, stdout)
	if r.Status != "changed" {
		t.Errorf("status=%q; want changed", r.Status)
	}
	if want := []string{"read"}; !reflect.DeepEqual(r.ToolNames.Added, want) {
		t.Errorf("tool names added=%q; want %q", r.ToolNames.Added, want)
	}
	if want := []string{"read_file"}; !reflect.DeepEqual(r.ToolNames.Removed, want) {
		t.Errorf("tool names removed=%q; want %q", r.ToolNames.Removed, want)
	}
	if len(r.RecordTypes.Added)+len(r.RecordTypes.Removed)+len(r.KeyPaths.Added)+len(r.KeyPaths.Removed) != 0 {
		t.Errorf("a tool rename must not read as a record-type or key-path change: record_types=%+v key_paths=%+v",
			r.RecordTypes, r.KeyPaths)
	}
}

// TestShape_AgentMissingFromTableIsUnsupported: an agent the discriminator
// table does not describe cannot be censused, so it must exit 2 and say
// "unsupported", never exit 0 ("no change") on a transcript nobody could
// read. Exit 2 alone is not enough evidence: an unknown verb also exits 2
// with the usage text, so the test also requires the word, the agent's name,
// and the absence of the usage text.
func TestShape_AgentMissingFromTableIsUnsupported(t *testing.T) {
	root := t.TempDir()
	baseline := filepath.Join(root, "baseline")
	write(t, filepath.Join(baseline, "transcript.jsonl"), vibeReadFileTranscript)
	fresh := filepath.Join(root, "fresh", "transcript.jsonl")
	write(t, fresh, vibeReadFileTranscript)

	code, stdout, stderr := runOf("shape", fresh, "--against", baseline, "--agent", "not-in-the-table", "--json")
	if code != exitUsage {
		t.Fatalf("exit=%d; want %d (cannot read)\nstdout=%s\nstderr=%s", code, exitUsage, stdout, stderr)
	}
	if strings.Contains(stderr, "usage:") {
		t.Fatalf("exit 2 came from the usage text, not from a refusal to census:\n%s", stderr)
	}
	r := decodeShapeReport(t, stdout)
	if r.Status != "unsupported" {
		t.Errorf("status=%q; want unsupported", r.Status)
	}
	if !strings.Contains(r.Reason, "not-in-the-table") || !strings.Contains(stderr, "unsupported") {
		t.Errorf("the refusal must name the agent and say unsupported: reason=%q stderr=%q", r.Reason, stderr)
	}
}

// TestShape_EveryCommittedRecordingAgainstItselfIsUnchanged is the ticket's
// lock: `of shape <dir> --against <dir>` over every committed recording,
// replaydata/agents/*/scenarios/*/recordings/*, found by a glob rather than a
// typed list. Every recording of an agent in the table must read (no
// unparsable line, at least one record), name its agent from its own path,
// and exit 0. A recording without a JSONL transcript (aider's transcript.md,
// kiro-cli's five transcript.json) must exit 2, never 0. It passes by
// construction once the census reads every file, so it is a lock, not a
// red-first test.
func TestShape_EveryCommittedRecordingAgainstItselfIsUnchanged(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(root, "replaydata", "agents", "*", "scenarios", "*", "recordings", "*"))
	if err != nil {
		t.Fatal(err)
	}
	perAgent := map[string]int{}
	refused := 0
	for _, dir := range dirs {
		agent := agentFromPath(dir)
		code, stdout, stderr := runOf("shape", dir, "--against", dir)
		_, inTable := shape.Lookup(agent)
		jsonl := shape.IsJSONLTranscript(internalreplay.TranscriptPath(dir))
		switch {
		case inTable && jsonl:
			if code != exitOK {
				t.Errorf("%s against itself: exit=%d; want 0\nstdout=%s\nstderr=%s", dir, code, stdout, stderr)
			}
			perAgent[agent]++
		default:
			if code != exitUsage {
				t.Errorf("%s (agent %q, JSONL=%v): exit=%d; want 2, it cannot be censused", dir, agent, jsonl, code)
			}
			refused++
		}
	}
	for _, agent := range shape.Agents() {
		if perAgent[agent] == 0 {
			t.Errorf("no committed recording of table agent %q was checked", agent)
		}
	}
	t.Logf("%d recordings unchanged against themselves across %d agents; %d refused (no JSONL transcript)",
		len(dirs)-refused, len(perAgent), refused)
}

// TestShape_CannotLookExitsTwo: each way the verb can fail to look exits 2
// with a reason, and never 0.
func TestShape_CannotLookExitsTwo(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "good")
	write(t, filepath.Join(good, "transcript.jsonl"), vibeReadFileTranscript)
	aider := filepath.Join(root, "aider")
	write(t, filepath.Join(aider, "transcript.md"), "# aider chat started\n")
	empty := filepath.Join(root, "empty")
	write(t, filepath.Join(empty, "transcript.jsonl"), "\n")
	broken := filepath.Join(root, "broken")
	write(t, filepath.Join(broken, "transcript.jsonl"), vibeReadFileTranscript+`{"role": "assistant", "content": `+"\n")
	noTranscript := filepath.Join(root, "no-transcript")
	write(t, filepath.Join(noTranscript, "events.jsonl"), "{}\n")

	cases := []struct {
		name   string
		args   []string
		reason string
	}{
		{"agent not derivable from the paths", []string{good, "--against", good}, "pass --agent"},
		{"non-JSONL transcript", []string{aider, "--against", good, "--agent", "mistral-vibe"}, "is not a JSONL transcript"},
		{"non-JSONL baseline", []string{good, "--against", aider, "--agent", "mistral-vibe"}, "is not a JSONL transcript"},
		{"transcript with no records", []string{empty, "--against", good, "--agent", "mistral-vibe"}, "holds no records"},
		{"baseline with no records", []string{good, "--against", empty, "--agent", "mistral-vibe"}, "holds no records"},
		// The case that would otherwise exit 0: nothing against nothing.
		{"both sides with no records", []string{empty, "--against", empty, "--agent", "mistral-vibe"}, "holds no records"},
		{"unparsable line", []string{broken, "--against", good, "--agent", "mistral-vibe"}, "line 5 is not a JSON object"},
		{"recording dir without a transcript", []string{good, "--against", noTranscript, "--agent", "mistral-vibe"}, "holds no transcript"},
		{"missing baseline", []string{good, "--against", filepath.Join(root, "gone"), "--agent", "mistral-vibe"}, "gone"},
		{"empty corpus", []string{good, "--corpus", "mistral-vibe", "--repo-root", root}, "no committed JSONL recording"},
		{"corpus of an agent not in the table", []string{good, "--corpus", "aider", "--repo-root", root}, `"aider" is not in the shape discriminator table`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runOf(append([]string{"shape"}, c.args...)...)
			if code != exitUsage {
				t.Fatalf("exit=%d; want 2\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if !strings.Contains(stderr, c.reason) {
				t.Errorf("stderr=%q; want it to name %q", stderr, c.reason)
			}
			if stdout != "" {
				t.Errorf("a refusal printed a text report: %q", stdout)
			}
		})
	}
}

// TestShape_UsageErrors: the flag combinations the verb refuses.
func TestShape_UsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no transcript", []string{"--corpus", "pi"}, "want exactly one transcript"},
		{"two transcripts", []string{"a", "b", "--corpus", "pi"}, "want exactly one transcript"},
		{"neither baseline", []string{"a"}, "exactly one of --against"},
		{"both baselines", []string{"a", "--against", "b", "--corpus", "pi"}, "exactly one of --against"},
		{"agent contradicts corpus", []string{"a", "--corpus", "pi", "--agent", "codex"}, "contradicts"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, _, stderr := runOf(append([]string{"shape"}, c.args...)...)
			requireUsageError(t, code, stderr, c.want)
		})
	}
}

// TestShape_TextReportAndFlagOrder: the human rendering names each change on
// its own line, and flags may come before the positional transcript.
func TestShape_TextReportAndFlagOrder(t *testing.T) {
	root := t.TempDir()
	baseline := filepath.Join(root, "baseline", "transcript.jsonl")
	write(t, baseline, vibeReadFileTranscript)
	fresh := filepath.Join(root, "fresh", "transcript.jsonl")
	write(t, fresh, strings.ReplaceAll(vibeReadFileTranscript, `"read_file"`, `"read"`))

	code, stdout, stderr := runOf("shape", "--agent", "mistral-vibe", "--against", baseline, fresh)
	if code != exitFail {
		t.Fatalf("exit=%d; want 1\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	for _, want := range []string{"mistral-vibe: changed", "+ tool name    read\n", "- tool name    read_file\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text report lacks %q:\n%s", want, stdout)
		}
	}
	code, stdout, _ = runOf("shape", baseline, "--against", baseline, "--agent", "mistral-vibe")
	if code != exitOK || !strings.Contains(stdout, "mistral-vibe: unchanged") {
		t.Errorf("self-diff: exit=%d stdout=%q; want 0 and unchanged", code, stdout)
	}
}
