package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// schedNight is a night as a row of due-cases.json or outcome-cases.json tells
// it: codex on 0.181.0 over its core cells, all green, but for what the row says.
type schedNight struct {
	DaysAgo       int               `json:"days_ago"`
	Agent         string            `json:"agent"`
	Version       string            `json:"version"`
	Only          []string          `json:"only"`  // selected cells; default the core ones
	Cells         map[string]string `json:"cells"` // cell -> green (default)|yellow|undiffed|flaky|known_failing|flaky_known_failing|check_lost|red|red_on_control|drift|not_run|halted|missing
	Under         string            `json:"under"` // a subdirectory of a scheduled night's directory
	Incomplete    bool              `json:"incomplete"`
	NotReady      bool              `json:"not_ready"`
	InstalledMode bool              `json:"installed_mode"`
	Broken        bool              `json:"broken"`
	Login         string            `json:"login"`
	OtherLogin    string            `json:"other_login"` // of a second agent, pi, in the same night
	Meta          map[string]any    `json:"meta"`        // overrides of night.json
}

const dueLatest = "0.181.0"

var schedCore = []string{"session-start", "basic-turn", "auto-executed-tool-call"}

// dueRepo is a catalog where codex and pi have the three core cells of schedCore
// observed, and codex one cell outside the core twelve.
func dueRepo(t *testing.T, verified string) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "replaydata", "agents", "scenarios.json"), `{
  "meta": {"min_versions": {"codex": "0.1.0", "pi": "0.1.0", "aider": "0.1.0"}, "verified_versions": {"codex": "`+verified+`"},
    "release_sources": {"codex": {"kind": "npm", "id": "@openai/codex"}, "pi": {"kind": "none"}, "aider": {"kind": "none"}}},
  "scenarios": [
    {"id": "1.1", "name": "session-start", "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "2.1", "name": "basic-turn", "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "2.2", "name": "auto-executed-tool-call", "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "9.1", "name": "not-a-core-cell", "description": "d", "process": "p", "acceptance_criteria": "a"}
  ]
}`)
	for _, c := range [][2]string{{"codex", "1-1_session-start"}, {"codex", "2-1_basic-turn"}, {"codex", "2-2_auto-executed-tool-call"},
		{"codex", "9-1_not-a-core-cell"}, {"pi", "1-1_session-start"}, {"pi", "2-1_basic-turn"}, {"pi", "2-2_auto-executed-tool-call"}} {
		cell(t, root, c[0], c[1], "yes", "full", "ready")
		recording(t, root, c[0], c[1], "r1", false)
	}
	return root
}

// attemptsAs returns the cells.jsonl lines of a cell that ended as state.
func attemptsAs(t *testing.T, state string) []map[string]any {
	t.Helper()
	ran := func(check, shape int, reason string) map[string]any {
		return map[string]any{"run_rc": 0, "manifest_verdict": "STAGED", "check_exit": check, "shape_exit": shape, "shape_reason": reason}
	}
	red := ran(1, 0, "")
	red["check_axes"] = []string{"state"}
	control := func(check int) map[string]any {
		c := ran(check, 0, "")
		c["role"], c["version_requested"], c["version_start"], c["version_end"] = roleControl, "0.147.0", "0.147.0", "0.147.0"
		return c
	}
	checked := func(text string) map[string]any {
		a := ran(0, 0, "")
		a["check_json"] = text
		return a
	}
	switch state {
	case "", "green":
		return []map[string]any{ran(0, 0, "")}
	case "known_failing":
		return []map[string]any{checked(checkKnownFailing)}
	case "flaky_known_failing":
		return []map[string]any{red, checked(checkKnownFailing)}
	case "check_lost":
		return []map[string]any{checked("")}
	case "yellow":
		return []map[string]any{ran(0, 1, "+key_paths a.`b` under "+os.Getenv("HOME")+"/x")}
	case "undiffed":
		return []map[string]any{ran(0, 2, "/Volumes/data/nights/n/transcript.jsonl: line 1 is not a JSON object")}
	case "flaky":
		return []map[string]any{red, ran(0, 0, "")}
	case "red":
		return []map[string]any{red, red}
	case "red_on_control":
		return []map[string]any{red, red, control(1)}
	case "drift":
		return []map[string]any{red, red, control(0)}
	case "not_run":
		return []map[string]any{{"run_rc": 1, "stderr": "precheck refused"}}
	case "halted":
		return []map[string]any{{"halted": "halted after codex/session-start: timeout"}}
	case "missing":
		return nil
	}
	t.Fatalf("unknown cell state %q", state)
	return nil
}

// writeSchedNight lays n down as nightly.sh would, in dir.
func writeSchedNight(t *testing.T, dir string, n schedNight) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	n.Agent, n.Version = firstNonEmpty(n.Agent, "codex"), firstNonEmpty(n.Version, dueLatest)
	if n.Only == nil {
		n.Only = schedCore
	}
	writeFileJSON(t, filepath.Join(dir, nightMetaFile), n.nightMeta())
	if n.Broken {
		writeFileBytes(t, filepath.Join(dir, nightMetaFile), []byte("{"))
	}
	cells := n.Only
	if n.NotReady {
		cells = nil
	}
	var lines bytes.Buffer
	for _, c := range cells {
		for i, a := range attemptsAs(t, n.Cells[c]) {
			line := n.attemptLine(c, i+1, a)
			writeCheckResult(t, dir, line)
			b, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			lines.Write(append(b, '\n'))
		}
	}
	writeFileBytes(t, filepath.Join(dir, nightCellsFile), lines.Bytes())
	if !n.Incomplete {
		writeFileBytes(t, filepath.Join(dir, nightCompleteFn), nil)
	}
}

// nightMeta is n's night.json. The agent, version and cells must be filled in.
func (n schedNight) nightMeta() map[string]any {
	start := time.Now().UTC().AddDate(0, 0, -n.DaysAgo).Format(time.RFC3339)
	entry := map[string]any{"agent": n.Agent, "installed": n.Version, "verified": "0.147.0", "latest": n.Version, "status": "ready", "cells": n.Only}
	meta := map[string]any{"schema": nightSchema, "versions": versionsLatest, "night": "n", "host": "testhost", "started_at": start, "ended_at": start,
		"ref": testRef, "ref_end": testRef, "replaydata_changed": false, "agents": []any{entry}}
	if n.InstalledMode {
		meta["versions"] = versionsInstalled
	} else {
		entry["tested"] = n.Version
	}
	if n.Login != "" {
		entry["login"] = n.Login
	}
	if n.OtherLogin != "" {
		meta["agents"] = append(meta["agents"].([]any), map[string]any{"agent": "pi", "installed": "1.11.0", "status": agentStatusNotRun,
			"tested": "1.11.0", "cells": []string{}, "login": n.OtherLogin})
	}
	if n.NotReady {
		entry["status"], entry["cells"] = agentStatusNotRun, []string{}
	}
	for k, v := range n.Meta {
		meta[k] = v
	}
	return meta
}

// attemptLine is the cells.jsonl line of one attempt on cell: facts, and on a
// latest-versions night the version of a run that was staged, unless facts bring
// their own.
func (n schedNight) attemptLine(cell string, attempt int, facts map[string]any) map[string]any {
	line := map[string]any{"agent": n.Agent, "cell": cell, "attempt": attempt}
	if !n.InstalledMode && facts["manifest_verdict"] != nil {
		line["version_requested"], line["version_start"], line["version_end"] = n.Version, n.Version, n.Version
	}
	for k, v := range facts {
		line[k] = v
	}
	return line
}

// loadRows reads a table of testdata/nightly, refusing a field no row type has.
func loadRows[T any](t *testing.T, name string) []T {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "nightly", name))
	if err != nil {
		t.Fatal(err)
	}
	var rows []T
	if err := decodeStrict(b, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("%s holds no row", name)
	}
	return rows
}

func dueJSON(t *testing.T, root, nights string, args ...string) (answers []dueAnswer, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	t.Setenv(envLookupPause, "0")
	code := run(append([]string{"nightly", "due", "--json", "--repo-root", root, "--nights-dir", nights}, args...), &out, &errb)
	if code != exitOK {
		t.Fatalf("exit %d, want 0 (stderr %q)", code, errb.String())
	}
	if err := json.Unmarshal(out.Bytes(), &answers); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	return answers, errb.String()
}

type dueCase struct {
	Name     string       `json:"name"`
	Verified string       `json:"verified"`
	Nights   []schedNight `json:"nights"`
	Want     string       `json:"want"`
	Reason   string       `json:"reason"` // {N} is the date N days ago
	Held     string       `json:"held"`   // the i-th of nights is in "night<i>"
	Stderr   string       `json:"stderr"`
}

var daysAgoRe = regexp.MustCompile(`\{([0-9]+)\}`)

// TestNightlyDue is the due table, over night dirs on disk. Each subtest carries
// its row's name; tools/lib/nightly-scheduled-mutations_test.sh judges by them.
func TestNightlyDue(t *testing.T) {
	for _, tc := range loadRows[dueCase](t, "due-cases.json") {
		t.Run(tc.Name, func(t *testing.T) {
			// Nights and the judge must agree on what day it is.
			for time.Until(time.Now().UTC().Truncate(24*time.Hour).Add(24*time.Hour)) < 5*time.Second {
				time.Sleep(time.Second)
			}
			nights := filepath.Join(t.TempDir(), "nights")
			for i, n := range tc.Nights {
				writeSchedNight(t, filepath.Join(nights, "night"+strconv.Itoa(i), n.Under), n)
			}
			root := dueRepo(t, firstNonEmpty(tc.Verified, "0.147.0"))
			got, stderr := dueJSON(t, root, nights, "--agents", "codex", "--latest", "codex="+dueLatest)
			if len(got) != 1 || got[0].Agent != "codex" {
				t.Fatalf("answers %+v, want one for codex", got)
			}
			assertDueAnswer(t, got[0], tc)
			if !strings.Contains(stderr, tc.Stderr) {
				t.Errorf("stderr %q lacks %q", stderr, tc.Stderr)
			}
		})
	}
}

// assertDueAnswer checks got's decision, its reason with the row's {N} dates
// filled in, and the night it says held.
func assertDueAnswer(t *testing.T, got dueAnswer, tc dueCase) {
	t.Helper()
	if got.Decision != tc.Want {
		t.Errorf("decision %q (%s), want %q", got.Decision, got.Reason, tc.Want)
	}
	reason := daysAgoRe.ReplaceAllStringFunc(tc.Reason, func(m string) string {
		n, _ := strconv.Atoi(strings.Trim(m, "{}"))
		return time.Now().UTC().AddDate(0, 0, -n).Format(time.DateOnly)
	})
	if !strings.Contains(got.Reason, reason) {
		t.Errorf("reason %q lacks %q", got.Reason, reason)
	}
	if got.Held != tc.Held {
		t.Errorf("held %q, want %q", got.Held, tc.Held)
	}
}

// TestNightlyDueBlocks: whatever cannot be answered is blocked by name, beside
// the agents that can be, and never a skip.
func TestNightlyDueBlocks(t *testing.T) {
	srv := registry(t, map[string]string{"/@openai%2Fcodex": "500"})
	t.Setenv(envNPMRegistry, srv.URL)
	root := dueRepo(t, "0.147.0")
	nights := filepath.Join(t.TempDir(), "none-yet")
	got, _ := dueJSON(t, root, nights, "--agents", "codex, pi,codex,nosuch,aider", "--latest", "aider=1.0.0")
	want := []struct{ agent, reason string }{
		{"codex", "the latest version could not be looked up: "},
		{"pi", "the agent has no release source"},
		{"nosuch", "the verified version could not be read: "},
		{"aider", "the agent has no observed core cell"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d answers, want one per named agent, repeats dropped: %+v", len(got), got)
	}
	for i, w := range want {
		if got[i].Agent != w.agent || got[i].Decision != dueBlocked || !strings.Contains(got[i].Reason, w.reason) {
			t.Errorf("answer %d is %+v, want %s blocked with %q", i, got[i], w.agent, w.reason)
		}
	}
}

// TestNightlyDueAsksTheRegistry: without --latest the version comes from the
// agent's release source, and the plain output is one tab-separated line.
func TestNightlyDueAsksTheRegistry(t *testing.T) {
	srv := registry(t, map[string]string{"/@openai%2Fcodex": `{"dist-tags": {"latest": "0.182.0"}, "versions": {"0.181.0": {}, "0.182.0": {}}}`})
	t.Setenv(envNPMRegistry, srv.URL)
	t.Setenv("IRRLICHT_ONBOARD_NIGHTS_DIR", t.TempDir())
	code, out, errs := runOf("nightly", "due", "--agents", "codex", "--repo-root", dueRepo(t, "0.147.0"))
	if want := "codex\tcore\t0.182.0\tno concluded core night on 0.182.0"; code != exitOK || !strings.HasPrefix(out, want) {
		t.Errorf("exit %d, %q (stderr %q); want 0 and %q", code, out, errs, want)
	}
}

// TestNightlyDueRefusals: a question it cannot answer is exit 2 with nothing on
// stdout.
func TestNightlyDueRefusals(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	writeFileBytes(t, file, nil)
	for name, args := range map[string][]string{
		"no agents":         {"--agents", " , "},
		"a stray argument":  {"--agents", "codex", "pi"},
		"a bad --latest":    {"--agents", "codex", "--latest", "codex"},
		"an unlistable dir": {"--agents", "codex", "--nights-dir", file},
	} {
		if code, out, _ := runOf(append([]string{"nightly", "due"}, args...)...); code != exitUsage || out != "" {
			t.Errorf("%s: exit %d, stdout %q; want 2 and nothing", name, code, out)
		}
	}
}

type outcomeCase struct {
	Name      string     `json:"name"`
	Night     schedNight `json:"night"`
	Verdict   string     `json:"verdict"`
	Concluded bool       `json:"concluded"`
	Record    bool       `json:"record"`
	WhyNot    string     `json:"why_not"`
}

// TestNightlyOutcome: which nights verify a version. The subtests carry the row's
// name, as above.
func TestNightlyOutcome(t *testing.T) {
	root := dueRepo(t, "0.147.0")
	for _, tc := range loadRows[outcomeCase](t, "outcome-cases.json") {
		t.Run(tc.Name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "night")
			writeSchedNight(t, dir, tc.Night)
			code, out, errs := runOf("nightly", "outcome", dir, "--repo-root", root)
			var got []agentOutcome
			if err := json.Unmarshal([]byte(out), &got); code != exitOK || err != nil || len(got) == 0 {
				t.Fatalf("exit %d, %v, %q (stderr %q)", code, err, out, errs)
			}
			if g := got[0]; g.Verdict != tc.Verdict || g.Concluded != tc.Concluded || g.Record != tc.Record || !strings.Contains(g.WhyNot, tc.WhyNot) || (tc.WhyNot == "") != (g.WhyNot == "") {
				t.Errorf("got %+v, want %+v", g, tc)
			}
			if code, _, errs := runOf("nightly", "outcome", dir, "--repo-root", root, "--body", "codex"); (code == exitOK) != tc.Record {
				t.Errorf("--body exit %d (%s), want text exactly when the version is to be recorded", code, errs)
			}
		})
	}
}

// TestNightlyOutcomeBody: the pull request names the versions, the host, the ref,
// the date, every format change and every flaky cell, and no home path.
func TestNightlyOutcomeBody(t *testing.T) {
	t.Setenv("HOME", "/Users/somebody")
	root := dueRepo(t, "0.147.0")
	dir := filepath.Join(t.TempDir(), "night")
	writeSchedNight(t, dir, schedNight{Cells: map[string]string{"session-start": "yellow", "basic-turn": "flaky", "auto-executed-tool-call": "undiffed"}})
	code, out, errs := runOf("nightly", "outcome", dir, "--repo-root", root, "--body", "codex")
	if code != exitOK {
		t.Fatalf("exit %d (stderr %q)", code, errs)
	}
	for _, want := range []string{
		"all 3 core cells of `codex` on 0.181.0", "(before: 0.147.0)", "`testhost`", "`" + testRef + "`", time.Now().UTC().Format(time.DateOnly),
		"- `session-start`: `transcript format changed: +key_paths a.'b' under <path>`",
		"- `basic-turn`: `flaky: attempt 1 was red (the spec broke on axis state)`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the text lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "<path>: line 1 is not a JSON object") || strings.Contains(out, "/Users/somebody") || strings.Contains(out, "/Volumes") {
		t.Errorf("the text must name no path of the host:\n%s", out)
	}
	writeSchedNight(t, dir, schedNight{})
	if _, out, _ = runOf("nightly", "outcome", dir, "--repo-root", root, "--body", "codex"); strings.Count(out, "none\n") != 3 {
		t.Errorf("a green night must say none three times:\n%s", out)
	}
	if code, _, _ := runOf("nightly", "outcome", dir, "--repo-root", root, "--body", "pi"); code != exitUsage {
		t.Errorf("an agent the night does not hold: exit %d, want 2", code)
	}
}

// TestNightlyOutcomeBodyCountsKnownFailingCells: the opening sentence counts only
// the cells that held, and each known failing one is named with what passed. A
// night without one that held has no text: TestNightlyOutcome.
func TestNightlyOutcomeBodyCountsKnownFailingCells(t *testing.T) {
	root := dueRepo(t, "0.147.0")
	const opening = "The nightly re-verification drove all 3 core cells of `codex` on 0.181.0, and "
	for _, tc := range []struct {
		name    string
		cells   map[string]string
		opening string
		named   string
	}{
		{"none", nil, "every one held its committed spec. This records 0.181.0", "none\n"},
		{"one", map[string]string{"basic-turn": "known_failing"},
			"2 of 3 held the committed spec. The rest is known failing (below), which is no evidence for 0.181.0. This records 0.181.0",
			"- `basic-turn`: `0/5 phases passed`\n"},
		{"all but one", map[string]string{"session-start": "known_failing", "basic-turn": "flaky_known_failing"},
			"1 of 3 held the committed spec. The rest is known failing (below), which is no evidence for 0.181.0. This records 0.181.0",
			"- `session-start`: `0/5 phases passed`\n- `basic-turn`: `0/5 phases passed`\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "night")
			writeSchedNight(t, dir, schedNight{Cells: tc.cells})
			code, out, errs := runOf("nightly", "outcome", dir, "--repo-root", root, "--body", "codex")
			if code != exitOK || !strings.HasPrefix(out, opening+tc.opening) {
				t.Errorf("exit %d (stderr %q), want a text that opens with %q:\n%s", code, errs, opening+tc.opening, out)
			}
			if want := "\n**Known failing, no evidence for this version**\n\n" + tc.named + "\n**"; !strings.Contains(out, want) {
				t.Errorf("the text lacks %q:\n%s", want, out)
			}
		})
	}
}

func TestRedactPaths(t *testing.T) {
	for _, tc := range []struct{ home, in, want string }{
		{"/Users/somebody", "/Users/somebody/.codex and -Users-somebody-code", "<path> and ~-code"},
		{"/Users/somebody", "(/Volumes/data/nights/n/t.jsonl): line 1", "(<path>): line 1"},
		{"/Users/somebody", "+key_paths files./Users/somebody/x.y; -tool_names a", "+key_paths files.<path>; -tool_names a"},
		{"/Users/somebody", "yellow and/or green, a.b", "yellow and/or green, a.b"},
		{"/", "/a/b -x", "<path> -x"},
	} {
		t.Setenv("HOME", tc.home)
		if got := redactPaths(tc.in); got != tc.want {
			t.Errorf("home %s: redactPaths(%q) = %q, want %q", tc.home, tc.in, got, tc.want)
		}
	}
}

// TestNightlySelectCanary: the canary is two fixed cells, whatever else is
// observed.
func TestNightlySelectCanary(t *testing.T) {
	code, out, errs := runOf("nightly", "select", "--agent", "codex", "--cells", "canary", "--repo-root", dueRepo(t, "0.147.0"))
	if got := strings.Fields(out); code != exitOK || !slices.Equal(got, []string{"basic-turn", "auto-executed-tool-call"}) {
		t.Errorf("exit %d, %q (stderr %q)", code, got, errs)
	}
}

// TestNightlyReportReadsAnAgentLogin: the report turns red on a damaged login and
// names it; a login that was checked and is fine changes nothing.
func TestNightlyReportReadsAnAgentLogin(t *testing.T) {
	for login, want := range map[string]string{
		"ok": "", "the real login file no longer parses": "codex's login: the real login file no longer parses",
		"unchecked": "the end-of-night check of codex's login was not recorded",
	} {
		dir := filepath.Join(t.TempDir(), "night")
		writeSchedNight(t, dir, schedNight{Login: login})
		rep, code, stderr := runNightlyReportJSON(t, dir)
		if want == "" && (code != exitOK || rep.Verdict != verdictGreen) {
			t.Errorf("%q: exit %d, verdict %s (%s), want a green night", login, code, rep.Verdict, stderr)
		}
		if want != "" && (code != exitFail || !slices.Contains(rep.Reasons, want)) {
			t.Errorf("%q: exit %d, reasons %q, want red with %q", login, code, rep.Reasons, want)
		}
	}
}
