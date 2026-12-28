package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/tools/onboarding-factory/internal/validate"
)

func TestScenarioAddThenValidate(t *testing.T) {
	root := validRepo(t)
	proc := filepath.Join(t.TempDir(), "p.md")
	_ = os.WriteFile(proc, []byte("1. do a thing\n"), 0o644)
	code, out, errs := runOf("scenario", "add", "--id", "9.1", "--name", "new-scn",
		"--description", "d", "--process-file", proc, "--repo-root", root)
	if code != exitOK {
		t.Fatalf("add failed: %d %s", code, errs)
	}
	if !strings.Contains(out, "new-scn ok") {
		t.Fatalf("unexpected out: %s", out)
	}
	// present + tree still valid
	if code, _, _ := runOf("validate", "--repo-root", root); code != exitOK {
		t.Fatal("validate failed after add")
	}
	b, _ := os.ReadFile(filepath.Join(root, "replaydata", "agents", "scenarios.json"))
	if !strings.Contains(string(b), `"new-scn"`) || !strings.Contains(string(b), "1. do a thing") {
		t.Fatalf("scenario not written with process: %s", b)
	}
}

func TestScenarioAddRejectsDupAndBadID(t *testing.T) {
	root := validRepo(t)
	if code, _, _ := runOf("scenario", "add", "--id", "1.1", "--name", "x", "--repo-root", root); code != exitFail {
		t.Fatal("dup id must fail")
	}
	if code, _, _ := runOf("scenario", "add", "--id", "bad", "--name", "y", "--repo-root", root); code != exitFail {
		t.Fatal("bad id must fail")
	}
	if code, _, _ := runOf("scenario", "add", "--id", "9.9", "--name", "session-start", "--repo-root", root); code != exitFail {
		t.Fatal("dup name must fail")
	}
}

func TestScenarioUpdate(t *testing.T) {
	root := validRepo(t)
	acc := filepath.Join(t.TempDir(), "a.md")
	_ = os.WriteFile(acc, []byte("- new crit\n"), 0o644)
	code, _, errs := runOf("scenario", "update", "--name", "session-start", "--acceptance-file", acc, "--repo-root", root)
	if code != exitOK {
		t.Fatalf("update failed: %d %s", code, errs)
	}
	b, _ := os.ReadFile(filepath.Join(root, "replaydata", "agents", "scenarios.json"))
	if !strings.Contains(string(b), "new crit") {
		t.Fatalf("update not applied: %s", b)
	}
	if code, _, _ := runOf("scenario", "update", "--name", "ghost", "--repo-root", root); code != exitFail {
		t.Fatal("update of missing scenario must fail")
	}
}

func TestAgentAdd(t *testing.T) {
	root := validRepo(t)
	code, _, errs := runOf("agent", "add", "--id", "newcli", "--name", "New CLI", "--provider", "acme",
		"--transcript-extension", "jsonl.zstd", "--prereq", "set ACME_API_KEY", "--prereq", "install acme", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("agent add failed: %d %s", code, errs)
	}
	var am agentMeta
	b, _ := os.ReadFile(filepath.Join(root, "replaydata", "agents", "newcli", "metadata.json"))
	if json.Unmarshal(b, &am) != nil || am.Provider != "acme" || len(am.Prerequisites) != 2 {
		t.Fatalf("agent metadata wrong: %s", b)
	}
	// registered as a column
	_, out, _ := runOf("status", "--json", "--repo-root", root)
	var v statusView
	_ = json.Unmarshal([]byte(out), &v)
	found := false
	for _, a := range v.Agents {
		if a == "newcli" {
			found = true
		}
	}
	if !found {
		t.Fatalf("newcli not registered as column: %v", v.Agents)
	}
	var catalog struct {
		Meta struct {
			TranscriptExtensions map[string]string `json:"transcript_extensions"`
		} `json:"meta"`
	}
	b, _ = os.ReadFile(filepath.Join(root, "replaydata", "agents", "scenarios.json"))
	if json.Unmarshal(b, &catalog) != nil || catalog.Meta.TranscriptExtensions["newcli"] != "jsonl.zstd" {
		t.Fatalf("transcript extension was not registered: %s", b)
	}
	// idempotency guard
	if code, _, _ := runOf("agent", "add", "--id", "newcli", "--name", "x", "--provider", "y", "--repo-root", root); code != exitFail {
		t.Fatal("duplicate agent add must fail")
	}
}

func TestAgentAddRejectsUnsafeTranscriptExtension(t *testing.T) {
	root := validRepo(t)
	code, _, errs := runOf("agent", "add", "--id", "unsafe", "--name", "Unsafe", "--provider", "acme",
		"--transcript-extension", "jsonl/../../outside", "--repo-root", root)
	if code != exitFail {
		t.Fatalf("unsafe transcript extension must fail: code=%d stderr=%s", code, errs)
	}
	if fileExists(filepath.Join(root, "replaydata", "agents", "unsafe", "metadata.json")) {
		t.Fatal("rejected transcript extension created agent metadata")
	}
	b, err := os.ReadFile(filepath.Join(root, "replaydata", "agents", "scenarios.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"unsafe"`) {
		t.Fatal("rejected transcript extension mutated the catalog")
	}
}

func TestAgentTranscriptExtensionMustBeSupported(t *testing.T) {
	root := validRepo(t)
	if code, _, errs := runOf("agent", "add", "--id", "typo", "--name", "Typo", "--provider", "acme",
		"--transcript-extension", "jsonl.zst", "--repo-root", root); code != exitFail {
		t.Fatalf("unsupported transcript extension must fail: code=%d stderr=%s", code, errs)
	}

	if code, _, errs := runOf("agent", "update", "--id", "claudecode",
		"--transcript-extension", "", "--repo-root", root); code != exitFail {
		t.Fatalf("empty transcript extension update must fail: code=%d stderr=%s", code, errs)
	}
}

func TestPrintRecordReportShowsUnexpectedKnownFailurePass(t *testing.T) {
	report := &validate.RecordReport{
		Pass: true,
		Asserts: []validate.RecordAssertResult{{
			Name: "known defect", OK: true, KnownFailing: true,
		}},
	}
	var out strings.Builder
	printRecordReport(&out, "events", report, report.ExpectedPass())
	if got := out.String(); !strings.Contains(got, "UNEXPECTED PASS") || !strings.Contains(got, "! known defect") {
		t.Fatalf("unexpected pass must be distinct in text output:\n%s", got)
	}
}

func TestCellWriteFK(t *testing.T) {
	root := validRepo(t)
	cellFile := filepath.Join(t.TempDir(), "cell.json")
	_ = os.WriteFile(cellFile, []byte(`{"details":{"assessment":{"agent_supports":"yes"}}}`), 0o644)
	// dangling scenario → fail
	if code, _, _ := runOf("cell", "write", "--agent", "claudecode", "--scenario", "ghost", "--file", cellFile, "--repo-root", root); code != exitFail {
		t.Fatal("cell write with unknown scenario must fail")
	}
	// real scenario → ok, FK forced
	code, _, errs := runOf("cell", "write", "--agent", "claudecode", "--scenario", "basic-turn", "--file", cellFile, "--repo-root", root)
	if code != exitOK {
		t.Fatalf("cell write failed: %d %s", code, errs)
	}
	b, _ := os.ReadFile(filepath.Join(root, "replaydata", "agents", "claudecode", "scenarios", "2-1_basic-turn", "metadata.json"))
	if !strings.Contains(string(b), `"scenario_id": "basic-turn"`) {
		t.Fatalf("scenario_id FK not forced: %s", b)
	}
}

func TestCellWriteDefaultsRecipeFields(t *testing.T) {
	// writeRecipe writes a cell whose details.recipe is the given JSON, then
	// returns the rendered metadata.json so callers assert on the defaults.
	writeRecipe := func(t *testing.T, root, recipe string) string {
		t.Helper()
		cellFile := filepath.Join(t.TempDir(), "cell.json")
		if err := os.WriteFile(cellFile, []byte(`{"details":{"recipe":`+recipe+`}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := runOf("cell", "write", "--agent", "claudecode", "--scenario", "basic-turn", "--file", cellFile, "--repo-root", root); code != exitOK {
			t.Fatalf("cell write failed: %d %s", code, errs)
		}
		b, _ := os.ReadFile(filepath.Join(root, "replaydata", "agents", "claudecode", "scenarios", "2-1_basic-turn", "metadata.json"))
		return string(b)
	}
	t.Run("script recipe gets timeout+settings defaults", func(t *testing.T) {
		got := writeRecipe(t, validRepo(t), `{"script":[{"type":"send","text":"hi"}]}`)
		if !strings.Contains(got, `"timeout_seconds": 120`) {
			t.Fatalf("timeout_seconds not defaulted:\n%s", got)
		}
		if !strings.Contains(got, `"settings": {}`) {
			t.Fatalf("settings not defaulted:\n%s", got)
		}
	})
	t.Run("explicit values are preserved", func(t *testing.T) {
		got := writeRecipe(t, validRepo(t), `{"timeout_seconds":240,"settings":{"k":"v"},"script":[{"type":"send","text":"hi"}]}`)
		if !strings.Contains(got, `"timeout_seconds": 240`) {
			t.Fatalf("explicit timeout overwritten:\n%s", got)
		}
	})
	t.Run("record_blocked recipe is left alone", func(t *testing.T) {
		got := writeRecipe(t, validRepo(t), `{"applicable":false,"script":[{"type":"send","text":"hi"}]}`)
		if strings.Contains(got, `"timeout_seconds"`) {
			t.Fatalf("record_blocked recipe should not be defaulted:\n%s", got)
		}
	})
}

func TestCellSpec(t *testing.T) {
	root := validRepo(t)
	specFile := filepath.Join(t.TempDir(), "expected.jsonl")
	// meta line lacks scenario_id (FK forced on write) + one verbatim phase line
	// (well-formed per ParseShardSpec: phase name + exactly one of expected_state/kind).
	const phase = `{"phase":"birth","expected_state":"ready","relative_to":"start"}`
	_ = os.WriteFile(specFile, []byte(
		`{"schema_version":1,"notes":"a > b & c"}`+"\n"+phase+"\n"), 0o644)

	// dangling scenario → fail
	if code, _, _ := runOf("cell", "spec", "--agent", "claudecode", "--scenario", "ghost", "--file", specFile, "--repo-root", root); code != exitFail {
		t.Fatal("cell spec with unknown scenario must fail")
	}
	// real scenario → ok, FK forced on meta, phase line verbatim, meta NOT HTML-escaped
	code, _, errs := runOf("cell", "spec", "--agent", "claudecode", "--scenario", "basic-turn", "--file", specFile, "--repo-root", root)
	if code != exitOK {
		t.Fatalf("cell spec failed: %d %s", code, errs)
	}
	b, _ := os.ReadFile(filepath.Join(root, "replaydata", "agents", "claudecode", "scenarios", "2-1_basic-turn", "expected.jsonl"))
	if !strings.Contains(string(b), `"scenario_id":"basic-turn"`) {
		t.Fatalf("scenario_id FK not forced on meta line: %s", b)
	}
	if !strings.Contains(string(b), phase) {
		t.Fatalf("phase line not preserved verbatim: %s", b)
	}
	// Literal > and & survive: HTML-escaping would have written the > /
	// & forms, so a matching literal substring proves the meta line was
	// emitted unescaped (matching the rest of replaydata's style).
	if !strings.Contains(string(b), `a > b & c`) {
		t.Fatalf("meta notes HTML-escaped or not preserved: %s", b)
	}

	// malformed JSONL → fail
	bad := filepath.Join(t.TempDir(), "bad.jsonl")
	_ = os.WriteFile(bad, []byte("not json\n"), 0o644)
	if code, _, _ := runOf("cell", "spec", "--agent", "claudecode", "--scenario", "basic-turn", "--file", bad, "--repo-root", root); code != exitFail {
		t.Fatal("cell spec with malformed JSONL must fail")
	}
	// a `null` meta line must error cleanly, not panic the nil map
	nullMeta := filepath.Join(t.TempDir(), "null.jsonl")
	_ = os.WriteFile(nullMeta, []byte("null\n"), 0o644)
	if code, _, _ := runOf("cell", "spec", "--agent", "claudecode", "--scenario", "basic-turn", "--file", nullMeta, "--repo-root", root); code != exitFail {
		t.Fatal("cell spec with a null meta line must fail cleanly")
	}
	// a structurally-invalid phase (neither expected_state nor kind) is rejected at write time
	badPhase := filepath.Join(t.TempDir(), "badphase.jsonl")
	_ = os.WriteFile(badPhase, []byte(`{"schema_version":1}`+"\n"+`{"phase":"birth"}`+"\n"), 0o644)
	if code, _, _ := runOf("cell", "spec", "--agent", "claudecode", "--scenario", "basic-turn", "--file", badPhase, "--repo-root", root); code != exitFail {
		t.Fatal("cell spec with an invalid phase line must fail")
	}
}

func TestVerifyCommand(t *testing.T) {
	root := validRepo(t)
	cell := filepath.Join(root, "replaydata", "agents", "claudecode", "scenarios", "1-1_session-start")
	// validRepo's newest recording is "r1" (has a non-empty events.jsonl). Drop
	// the golden summary there so it's the one ValidateObservations reads.
	rec := filepath.Join(cell, "recordings", "r1")
	_ = os.WriteFile(filepath.Join(rec, "transcript.jsonl.replay.json.golden"),
		[]byte(`{"schema_version":1,"summary":{"estimated_cost_usd":0.1,"cum_input_tokens":5,"cum_output_tokens":5,"model_name":"claude-opus-4-7"}}`), 0o644)
	// expected.jsonl with a passing observations block + a trivially-passing state spec
	_ = os.WriteFile(filepath.Join(cell, "expected.jsonl"),
		[]byte(`{"schema_version":1,"scenario_id":"session-start","observations":{"model":"claude-opus-4-7","cost_nonzero":true}}`+"\n"), 0o644)

	code, out, errs := runOf("verify", "--agent", "claudecode", "--scenario", "session-start", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("verify should pass: code=%d out=%s err=%s", code, out, errs)
	}
	if !strings.Contains(out, "observations: PASS") {
		t.Fatalf("expected observations PASS: %s", out)
	}

	// flip the asserted model → verify must fail
	_ = os.WriteFile(filepath.Join(cell, "expected.jsonl"),
		[]byte(`{"schema_version":1,"scenario_id":"session-start","observations":{"model":"WRONG"}}`+"\n"), 0o644)
	if code, _, _ := runOf("verify", "--agent", "claudecode", "--scenario", "session-start", "--repo-root", root); code != exitFail {
		t.Fatalf("verify must fail on model mismatch, got %d", code)
	}
}

func TestVerifyKeepsStateAndObservationsWithinExecutionProfile(t *testing.T) {
	root := mixedProfileRepo(t)
	cellDir := filepath.Join(root, "replaydata", "agents", "claudecode", "scenarios", "1-1_session-start")
	write(t, filepath.Join(cellDir, "expected.jsonl"),
		`{"schema_version":1,"scenario_id":"session-start","observations":{"model":"desktop-model"}}`+"\n"+
			`{"phase":"ready","expected_state":"ready","relative_to":"start","max_delay_ms":5000}`+"\n")

	cliDir := filepath.Join(cellDir, "recordings", "r1")
	write(t, filepath.Join(cliDir, "events.jsonl"),
		`{"seq":1,"ts":"2026-05-01T00:00:00Z","kind":"transcript_new","session_id":"cli"}`+"\n")
	write(t, filepath.Join(cliDir, "transcript.jsonl.replay.json.golden"),
		`{"schema_version":1,"summary":{"model_name":"cli-model"}}`+"\n")

	desktopDir := filepath.Join(cellDir, "recordings", "r2")
	write(t, filepath.Join(desktopDir, "events.jsonl"),
		`{"seq":1,"ts":"2026-05-01T00:00:00Z","kind":"transcript_new","session_id":"desktop"}`+"\n"+
			`{"seq":2,"ts":"2026-05-01T00:00:01Z","kind":"state_transition","session_id":"desktop","new_state":"ready"}`+"\n")
	write(t, filepath.Join(desktopDir, "transcript.jsonl.replay.json.golden"),
		`{"schema_version":1,"summary":{"model_name":"desktop-model"}}`+"\n")

	code, out, errs := runOf("verify", "--agent", "claudecode", "--scenario", "session-start", "--repo-root", root)
	if code != exitFail {
		t.Fatalf("default CLI verification mixed in newer Desktop evidence: exit=%d stderr=%s", code, errs)
	}
	if !strings.Contains(out, "state:        FAIL") {
		t.Fatalf("default CLI state verification must fail:\n%s", out)
	}
	if !strings.Contains(out, "observations: FAIL") {
		t.Fatalf("default CLI verification must fail from both CLI evidence streams:\n%s", out)
	}
	code, out, errs = runOf("verify", "--agent", "claudecode", "--scenario", "session-start",
		"--profile", "desktop-local", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("Desktop verification did not select Desktop evidence: exit=%d stderr=%s", code, errs)
	}
	if !strings.Contains(out, "state:        PASS") {
		t.Fatalf("Desktop state verification must pass:\n%s", out)
	}
	if !strings.Contains(out, "observations: PASS") {
		t.Fatalf("Desktop verification must use both Desktop evidence streams:\n%s", out)
	}
}

// TestAgentUpdate covers the verb a `record` sweep uses to promote a
// column-level finding (which tools the live CLI actually exposes, which auth
// mode works) into the column's prerequisites, so later cells inherit it
// instead of rediscovering it. The three properties that matter are that it
// refuses an unknown column, that --add-prereq is additive AND idempotent, and
// that an update naming only prerequisites leaves name/provider alone — a
// reset there would silently corrupt a column the caller never mentioned.
func TestAgentUpdate(t *testing.T) {
	root := validRepo(t)
	if code, _, errs := runOf("agent", "add", "--id", "newcli", "--name", "New CLI", "--provider", "acme",
		"--prereq", "install acme", "--repo-root", root); code != exitOK {
		t.Fatalf("agent add failed: %d %s", code, errs)
	}
	// unknown column → fail, and never create one
	if code, _, _ := runOf("agent", "update", "--id", "ghost", "--add-prereq", "x", "--repo-root", root); code != exitFail {
		t.Fatal("update of a missing agent must fail")
	}
	if fileExists(filepath.Join(root, "replaydata", "agents", "ghost", "metadata.json")) {
		t.Fatal("a failed update must not create the column")
	}

	// --add-prereq appends without disturbing what is already there …
	if code, _, errs := runOf("agent", "update", "--id", "newcli",
		"--add-prereq", "roster: only skills_list and skill_view are callable", "--repo-root", root); code != exitOK {
		t.Fatalf("agent update failed: %d %s", code, errs)
	}
	am := readAgentMeta(t, root, "newcli")
	if len(am.Prerequisites) != 2 || am.Prerequisites[0] != "install acme" {
		t.Fatalf("add-prereq did not append: %v", am.Prerequisites)
	}
	// … leaves the fields it was not given alone …
	if am.Name != "New CLI" || am.Provider != "acme" {
		t.Fatalf("update reset an unmentioned field: %+v", am)
	}
	// … and is idempotent, so re-running a promotion cannot duplicate it.
	if code, _, errs := runOf("agent", "update", "--id", "newcli",
		"--add-prereq", "roster: only skills_list and skill_view are callable", "--repo-root", root); code != exitOK {
		t.Fatalf("second agent update failed: %d %s", code, errs)
	}
	if got := readAgentMeta(t, root, "newcli").Prerequisites; len(got) != 2 {
		t.Fatalf("add-prereq is not idempotent: %v", got)
	}
	// --prereq replaces the whole list.
	if code, _, errs := runOf("agent", "update", "--id", "newcli", "--prereq", "only this", "--repo-root", root); code != exitOK {
		t.Fatalf("prereq replace failed: %d %s", code, errs)
	}
	if got := readAgentMeta(t, root, "newcli").Prerequisites; len(got) != 1 || got[0] != "only this" {
		t.Fatalf("--prereq did not replace: %v", got)
	}
}

func readAgentMeta(t *testing.T, root, id string) agentMeta {
	t.Helper()
	var am agentMeta
	b, err := os.ReadFile(filepath.Join(root, "replaydata", "agents", id, "metadata.json"))
	if err != nil || json.Unmarshal(b, &am) != nil {
		t.Fatalf("unreadable agent metadata: %v %s", err, b)
	}
	return am
}
