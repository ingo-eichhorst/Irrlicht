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
	Agent               string   `json:"agent"`
	Status              string   `json:"status"`
	Reason              string   `json:"reason"`
	BaselineTranscripts int      `json:"baseline_transcripts"`
	RecordTypes         shapeSet `json:"record_types"`
	KeyPaths            shapeSet `json:"key_paths"`
	ToolNames           shapeSet `json:"tool_names"`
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
// and exit 0. A recording without a JSONL transcript (aider's transcript.md)
// must exit 2, never 0. It passes by
// construction once the census reads every file, so it is a lock, not a
// red-first test.
func TestShape_EveryCommittedRecordingAgainstItselfIsUnchanged(t *testing.T) {
	root := absRoot(repoRootFromTest(t))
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
		{"agent contradicts corpus", []string{"a", "--corpus", "pi", "--agent", "codex"}, `--agent names agent "codex" but --corpus names "pi"`},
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

// vibeCorpusRepo lays out recordings under
// <root>/replaydata/agents/mistral-vibe/scenarios/s/recordings/<name>/ and
// returns root and each recording's directory.
func vibeCorpusRepo(t *testing.T, recordings map[string]string) (string, map[string]string) {
	t.Helper()
	root := t.TempDir()
	dirs := map[string]string{}
	for name, content := range recordings {
		dir := filepath.Join(root, "replaydata", "agents", "mistral-vibe", "scenarios", "s", "recordings", name)
		write(t, filepath.Join(dir, "transcript.jsonl"), content)
		dirs[name] = dir
	}
	return root, dirs
}

// vibeNewToolTranscript calls a tool the corpus never saw and lacks the
// corpus's read_file.
const vibeNewToolTranscript = `{"role": "user", "content": "go", "injected": false, "message_id": "m-1"}
{"role": "assistant", "content": "", "injected": false, "message_id": "m-2", "tool_calls": [{"id": "c-1", "index": 0, "type": "function", "function": {"name": "brand_new", "arguments": "{}"}}]}
{"role": "tool", "content": "ok", "injected": false, "name": "brand_new", "tool_call_id": "c-1"}
`

// TestShape_CorpusExcludesTheTranscriptItselfAndCountsOnlyAdditions: a
// transcript that already sits in the corpus (a just-promoted recording) is
// compared with the OTHER recordings, never with a union containing itself,
// which could not show an addition (review finding 1 on PR #2250). The verb
// reports only additions against a corpus: the transcript lacks the corpus's
// read_file, and that must not count (finding 3).
func TestShape_CorpusExcludesTheTranscriptItselfAndCountsOnlyAdditions(t *testing.T) {
	root, dirs := vibeCorpusRepo(t, map[string]string{
		"r0-old":      vibeReadFileTranscript,
		"r1-old":      vibeReadFileTranscript,
		"r2-promoted": vibeNewToolTranscript,
	})
	code, stdout, stderr := runOf("shape", dirs["r2-promoted"], "--corpus", "mistral-vibe", "--repo-root", root, "--json")
	if code != exitFail {
		t.Fatalf("exit=%d; want 1 (changed: brand_new is new to the corpus)\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	r := decodeShapeReport(t, stdout)
	if r.BaselineTranscripts != 2 {
		t.Errorf("baseline_transcripts=%d; want 2, the corpus without the transcript itself", r.BaselineTranscripts)
	}
	if want := []string{"brand_new"}; !reflect.DeepEqual(r.ToolNames.Added, want) {
		t.Errorf("tool names added=%q; want %q", r.ToolNames.Added, want)
	}
	if len(r.ToolNames.Removed) != 0 {
		t.Errorf("tool names removed=%q; against a corpus only additions count", r.ToolNames.Removed)
	}

	// r1 has nothing r0 lacks, and lacks r2's brand_new: unchanged against a
	// corpus, though against r2 alone it would count as removed.
	code, stdout, stderr = runOf("shape", dirs["r1-old"], "--corpus", "mistral-vibe", "--repo-root", root)
	if code != exitOK {
		t.Errorf("a transcript lacking only part of the rest of the corpus: exit=%d; want 0\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
}

// TestShape_PathsNamingDifferentAgentsAreRefused: two recordings of
// different agents cannot be compared with one discriminator, so paths that
// name different agents exit 2 rather than reading as format drift (review
// finding 4 on PR #2250).
func TestShape_PathsNamingDifferentAgentsAreRefused(t *testing.T) {
	root := t.TempDir()
	codex := filepath.Join(root, "replaydata", "agents", "codex", "scenarios", "s", "recordings", "r")
	write(t, filepath.Join(codex, "transcript.jsonl"), `{"type":"session_meta","payload":{"id":"x"}}`+"\n")
	claude := filepath.Join(root, "replaydata", "agents", "claudecode", "scenarios", "s", "recordings", "r")
	write(t, filepath.Join(claude, "transcript.jsonl"), `{"type":"user","message":{"content":"hi"}}`+"\n")

	cases := []struct {
		name string
		args []string
	}{
		{"--against names another agent", []string{codex, "--against", claude}},
		{"--corpus names another agent", []string{codex, "--corpus", "claudecode", "--repo-root", root}},
		{"--agent contradicts the paths", []string{codex, "--against", codex, "--agent", "claudecode"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runOf(append([]string{"shape"}, c.args...)...)
			if code != exitUsage {
				t.Fatalf("exit=%d; want 2\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if !strings.Contains(stderr, "codex") || !strings.Contains(stderr, "claudecode") {
				t.Errorf("stderr=%q; want it to name both agents", stderr)
			}
		})
	}
}
