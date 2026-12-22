package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/righome"
)

// nightlyCase is one row of testdata/nightly/cases.json, which holds the rows as
// data (a table of this many same-shape rows in Go fails SonarCloud's
// duplication gate). The row says what the driver recorded; the want_ fields say
// what the judge must decide.
type nightlyCase struct {
	Name              string            `json:"name"`
	Selected          []string          `json:"selected"`
	Attempts          []map[string]any  `json:"attempts"`
	Incomplete        bool              `json:"incomplete"`
	RefEnd            string            `json:"ref_end"`
	ReplaydataChanged any               `json:"replaydata_changed"`
	ExtraAgentCells   []string          `json:"extra_agent_cells"`
	WantExit          int               `json:"want_exit"`
	WantVerdict       string            `json:"want_verdict"`
	WantCells         map[string]string `json:"want_cells"`
	WantCellReasons   map[string]string `json:"want_cell_reasons"`
	WantReasons       []string          `json:"want_reasons"`
	WantFlaky         []string          `json:"want_flaky"`
	WantAttribution   map[string]string `json:"want_attribution"`
	WantBundle        map[string]string `json:"want_bundle"`
}

const testRef = "0123456789abcdef0123456789abcdef01234567"

// writeNight lays a night dir down as nightly.sh would, from a case.
func writeNight(t *testing.T, c nightlyCase) string {
	t.Helper()
	dir := t.TempDir()
	meta := map[string]any{
		"schema": 1, "night": "20261221T030000Z", "host": "testhost",
		"started_at": "2026-12-21T03:00:00Z", "ended_at": "2026-12-21T03:30:00Z",
		"ref": testRef, "ref_end": testRef, "shared_host": false,
		"replaydata_changed": false,
		"agents": []map[string]any{{
			"agent": "codex", "installed": "0.179.0", "verified": "0.147.0",
			"latest": "0.179.0", "status": "ready", "cells": c.Selected,
		}},
	}
	switch c.RefEnd {
	case "":
	case "-":
		meta["ref_end"] = ""
	default:
		meta["ref_end"] = c.RefEnd
	}
	switch v := c.ReplaydataChanged.(type) {
	case nil:
	case bool:
		meta["replaydata_changed"] = v
	case string:
		delete(meta, "replaydata_changed")
	}
	if len(c.ExtraAgentCells) > 0 {
		meta["agents"] = append(meta["agents"].([]map[string]any), map[string]any{
			"agent": "other", "installed": "1.0.0", "status": "ready", "cells": c.ExtraAgentCells})
	}
	writeFileJSON(t, filepath.Join(dir, nightMetaFile), meta)
	var lines bytes.Buffer
	for _, a := range c.Attempts {
		if _, ok := a["agent"]; !ok {
			a["agent"] = "codex"
		}
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(b)
		lines.WriteByte('\n')
	}
	writeFileBytes(t, filepath.Join(dir, nightCellsFile), lines.Bytes())
	if !c.Incomplete {
		writeFileBytes(t, filepath.Join(dir, nightCompleteFn), nil)
	}
	return dir
}

func writeFileJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	writeFileBytes(t, path, b)
}

func writeFileBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func loadNightlyCases(t *testing.T) []nightlyCase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "nightly", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []nightlyCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("testdata/nightly/cases.json holds %d cases; the table has been truncated", len(cases))
	}
	return cases
}

func runNightlyReportJSON(t *testing.T, dir string) (nightReport, int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run([]string{"nightly", "report", dir, "--json"}, &out, &errb)
	var rep nightReport
	if code != exitUsage {
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("report --json is not JSON: %v\n%s", err, out.String())
		}
	}
	return rep, code, errb.String()
}

// TestNightlyJudge is the judge's rule table: every per-cell class, the retry
// rule, and each of the night-level red conditions. A subtest's name is its
// row's name; tools/lib/nightly-mutations_test.sh judges its mutations by them.
func TestNightlyJudge(t *testing.T) {
	for _, c := range loadNightlyCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			rep, code, stderr := runNightlyReportJSON(t, writeNight(t, c))
			if code != c.WantExit || rep.Verdict != c.WantVerdict {
				t.Fatalf("exit %d verdict %q, want exit %d verdict %q (reasons %v, stderr %q)", code, rep.Verdict, c.WantExit, c.WantVerdict, rep.Reasons, stderr)
			}
			cells := map[string]cellVerdict{}
			for _, cv := range rep.Cells {
				cells[cv.Agent+"/"+cv.Cell] = cv
			}
			for k, want := range c.WantCells {
				if got := cells[k].Verdict; got != want {
					t.Errorf("%s: verdict %q, want %q (%s)", k, got, want, cells[k].Reason)
				}
			}
			for k, want := range c.WantCellReasons {
				if got := cells[k].Reason; got != want {
					t.Errorf("%s: reason %q, want %q", k, got, want)
				}
			}
			for k, want := range c.WantAttribution {
				if got := cells[k].Attribution; got != want {
					t.Errorf("%s: attribution %q, want %q", k, got, want)
				}
			}
			for k, want := range c.WantBundle {
				if got := cells[k].Bundle; got != want {
					t.Errorf("%s: bundle %q, want %q", k, got, want)
				}
			}
			for _, k := range c.WantFlaky {
				if !cells[k].Flaky {
					t.Errorf("%s: not flagged flaky", k)
				}
			}
			for _, want := range c.WantReasons {
				if !strings.Contains(strings.Join(rep.Reasons, "\n"), want) {
					t.Errorf("night reasons %v lack %q", rep.Reasons, want)
				}
			}
		})
	}
}

// TestNightlyReportReadsOnlyWhatItCanTrust: a night dir the judge cannot read
// with confidence is exit 2, never a smaller or greener night.
func TestNightlyReportReadsOnlyWhatItCanTrust(t *testing.T) {
	base := nightlyCase{Selected: []string{"basic-turn"}, Attempts: []map[string]any{
		{"cell": "basic-turn", "attempt": 1, "run_rc": 0, "manifest_verdict": "STAGED", "check_exit": 0, "shape_exit": 0}}}
	for _, tc := range []struct {
		name   string
		damage func(dir string)
		want   string
	}{
		{"night.json missing", func(d string) { os.Remove(filepath.Join(d, nightMetaFile)) }, "cannot read night.json"},
		{"night.json not JSON", func(d string) { writeFileBytes(t, filepath.Join(d, nightMetaFile), []byte("{")) }, "night.json does not parse"},
		{"night.json with an unknown field", func(d string) {
			writeFileBytes(t, filepath.Join(d, nightMetaFile), []byte(`{"ref":"abc","hots":"x"}`))
		}, "night.json does not parse"},
		{"night.json with no ref", func(d string) { writeFileBytes(t, filepath.Join(d, nightMetaFile), []byte(`{"night":"n"}`)) }, "records no ref"},
		{"cells.jsonl missing", func(d string) { os.Remove(filepath.Join(d, nightCellsFile)) }, "cannot read cells.jsonl"},
		{"a cells.jsonl line that is not JSON", func(d string) { writeFileBytes(t, filepath.Join(d, nightCellsFile), []byte("not json\n")) }, "cells.jsonl line 1 does not parse"},
		{"a cells.jsonl line with an unknown field", func(d string) {
			writeFileBytes(t, filepath.Join(d, nightCellsFile), []byte(`{"agent":"codex","cell":"x","attempt":1,"verdikt":"green"}`+"\n"))
		}, "cells.jsonl line 1 does not parse"},
		{"a cells.jsonl line that names no cell", func(d string) {
			writeFileBytes(t, filepath.Join(d, nightCellsFile), []byte(`{"agent":"codex"}`+"\n"))
		}, "names no agent, cell or attempt number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeNight(t, base)
			tc.damage(dir)
			var out, errb bytes.Buffer
			code := run([]string{"nightly", "report", dir}, &out, &errb)
			if code != exitUsage || !strings.Contains(errb.String(), tc.want) {
				t.Fatalf("exit %d, stderr %q; want exit 2 naming %q", code, errb.String(), tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, nightReportMD)); err == nil {
				t.Fatal("an unreadable night wrote a report")
			}
		})
	}
	t.Run("a directory that does not exist", func(t *testing.T) {
		var out, errb bytes.Buffer
		if code := run([]string{"nightly", "report", filepath.Join(t.TempDir(), "nope")}, &out, &errb); code != exitUsage {
			t.Fatalf("exit %d, want 2", code)
		}
	})
}

// TestNightlyReportWritesAndPrints: report.md and report.json land in the night
// dir, the markdown is what is printed, and a red night prints why.
func TestNightlyReportWritesAndPrints(t *testing.T) {
	c := nightlyCase{Selected: []string{"basic-turn", "session-start"}, Attempts: []map[string]any{
		{"cell": "basic-turn", "attempt": 1, "run_rc": 0, "manifest_verdict": "STAGED", "check_exit": 1, "check_axes": []string{"state"}, "bundle": "runs/codex-basic-turn-1/codex/x"},
		{"cell": "basic-turn", "attempt": 2, "run_rc": 0, "manifest_verdict": "STAGED", "check_exit": 1, "check_axes": []string{"state"}, "bundle": "runs/codex-basic-turn-2/codex/x"},
		{"cell": "session-start", "attempt": 1, "run_rc": 0, "manifest_verdict": "STAGED", "check_exit": 0, "shape_exit": 0}}}
	dir := writeNight(t, c)
	var out, errb bytes.Buffer
	if code := run([]string{"nightly", "report", dir}, &out, &errb); code != exitFail {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, errb.String())
	}
	md, err := os.ReadFile(filepath.Join(dir, nightReportMD))
	if err != nil {
		t.Fatal(err)
	}
	if string(md) != out.String() {
		t.Fatalf("printed markdown differs from report.md:\n%s\n---\n%s", out.String(), md)
	}
	for _, want := range []string{": RED", "codex/basic-turn is red", "| codex | 0.179.0 | 0.147.0 | 0.179.0 |",
		"1 green, 0 yellow, 1 red, 0 not run", "## Red cells", "runs/codex-basic-turn-2/codex/x", "(unattributed)"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("report.md lacks %q:\n%s", want, md)
		}
	}
	var rep nightReport
	b, err := os.ReadFile(filepath.Join(dir, nightReportJSON))
	if err != nil || json.Unmarshal(b, &rep) != nil || rep.Verdict != verdictRed {
		t.Fatalf("report.json unreadable or not red: %v %s", err, b)
	}
}

// TestNightlyReportSummarisesAgentsThatDidNotRun: an agent NOT RUN by preflight
// is named with its reason, and does not by itself make the night red.
func TestNightlyReportSummarisesAgentsThatDidNotRun(t *testing.T) {
	c := nightlyCase{Selected: []string{"basic-turn"}, Attempts: []map[string]any{
		{"cell": "basic-turn", "attempt": 1, "run_rc": 0, "manifest_verdict": "STAGED", "check_exit": 0, "shape_exit": 0}}}
	dir := writeNight(t, c)
	var meta map[string]any
	b, _ := os.ReadFile(filepath.Join(dir, nightMetaFile))
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	meta["agents"] = append(meta["agents"].([]any), map[string]any{
		"agent": "hermes", "installed": "0.19.0", "status": "not_run", "reason": "docker is not installed",
		"latest_error": "lookup failed: connection refused"})
	writeFileJSON(t, filepath.Join(dir, nightMetaFile), meta)
	var out, errb bytes.Buffer
	if code := run([]string{"nightly", "report", dir}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d, want 0 (stderr %q):\n%s", code, errb.String(), out.String())
	}
	for _, want := range []string{"NOT RUN: docker is not installed", "unknown (lookup failed: connection refused)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

// TestNightlySelect: the cells a night re-drives are the observed cli-local
// cells, narrowed by --cells; an unobserved name is refused, not dropped.
func TestNightlySelect(t *testing.T) {
	root := validRepo(t)
	obsAgent, obsCell := firstObservedCell(t, root)
	for _, tc := range []struct {
		name, spec string
		want       int
		wantOut    string
		wantErr    string
	}{
		{"all lists observed cells", "all", exitOK, obsCell, ""},
		{"a named observed cell", obsCell, exitOK, obsCell + "\n", ""},
		{"an unknown name is refused", "no-such-cell", exitUsage, "", `"no-such-cell" is not an observed cli-local cell`},
		{"one good and one bad name is refused", obsCell + ",nope", exitUsage, "", `"nope" is not an observed`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run([]string{"nightly", "select", "--agent", obsAgent, "--cells", tc.spec, "--repo-root", root}, &out, &errb)
			if code != tc.want || !strings.Contains(out.String(), tc.wantOut) || !strings.Contains(errb.String(), tc.wantErr) {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d, out containing %q, err containing %q", code, out.String(), errb.String(), tc.want, tc.wantOut, tc.wantErr)
			}
		})
	}
	t.Run("core keeps only core scenarios, over the real catalog", func(t *testing.T) {
		realRoot := absRoot("../../../..")
		_, view, err := statusViewForRequest(statusRequest{RepoRoot: realRoot, Profile: "cli-local"})
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, a := range view.Agents {
			got, err := selectNightlyCells(realRoot, a, "core")
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range got {
				if !matrix.IsCoreScenario(n) {
					t.Errorf("%s: core selected %q, which is not a core scenario", a, n)
				}
			}
			total += len(got)
		}
		if total == 0 {
			t.Fatal("core selected no cell for any agent: the selection is vacuous")
		}
	})
	t.Run("an agent that is not a column is refused", func(t *testing.T) {
		var out, errb bytes.Buffer
		if code := run([]string{"nightly", "select", "--agent", "nope", "--repo-root", root}, &out, &errb); code != exitUsage {
			t.Fatalf("exit %d, want 2", code)
		}
	})
}

func firstObservedCell(t *testing.T, root string) (agent, cell string) {
	t.Helper()
	_, view, err := statusViewForRequest(statusRequest{RepoRoot: root, Profile: "cli-local"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range view.Agents {
		for _, sv := range view.Scenarios {
			if c, ok := sv.Cells[a]; ok && c.DisplayState == "observed" {
				return a, sv.Name
			}
		}
	}
	t.Skip("the validRepo fixture has no observed cell")
	return "", ""
}

// TestNightlyUnisolatableIsRighomesTable: the columns --shared-host skips are
// righome.Unisolatable's keys, printed from where they are declared, so a new
// entry there is skipped without a second edit.
func TestNightlyUnisolatableIsRighomesTable(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"nightly", "unisolatable"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	got := strings.Fields(out.String())
	var want []string
	for k := range righome.Unisolatable {
		want = append(want, k)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) || len(got) == 0 {
		t.Fatalf("printed %v, want righome.Unisolatable's keys %v", got, want)
	}
	for _, must := range []string{"claudecode", "opencode", "gemini-cli", "antigravity"} {
		if !slices.Contains(got, must) {
			t.Errorf("%s missing from %v", must, got)
		}
	}
}
