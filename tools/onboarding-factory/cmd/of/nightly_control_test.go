package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	latestTested   = "0.180.0"
	latestVerified = "0.147.0"
)

// latestCase is one row of testdata/nightly/latest-cases.json: one codex cell on
// a latest-versions night. An attempt or control says only what differs from a
// staged run that proved its version (fillLatest).
type latestCase struct {
	Name                  string           `json:"name"`
	Verified              string           `json:"verified"`
	Attempts              []map[string]any `json:"attempts"`
	Controls              []map[string]any `json:"controls"`
	WantExit              int              `json:"want_exit"`
	WantVerdict           string           `json:"want_verdict"`
	WantCell              string           `json:"want_cell"`
	WantReason            string           `json:"want_reason"`
	WantAttribution       string           `json:"want_attribution"`
	WantAttributionReason string           `json:"want_attribution_reason"`
	WantControl           *controlVerdict  `json:"want_control"`
}

// fillLatest completes a row's line with the facts of a staged run on version.
func fillLatest(line map[string]any, n int, version string) map[string]any {
	for k, v := range map[string]any{
		"agent": "codex", "cell": "basic-turn", "attempt": n, "run_rc": 0, "manifest_verdict": "STAGED",
		"version_requested": version, "version_start": version, "version_end": version,
	} {
		if _, ok := line[k]; !ok {
			line[k] = v
		}
	}
	return line
}

func writeLatestNight(t *testing.T, c latestCase) string {
	t.Helper()
	verified := latestVerified
	switch c.Verified {
	case "":
	case "-":
		verified = ""
	default:
		verified = c.Verified
	}
	row := nightlyCase{Selected: []string{"basic-turn"}}
	for i, a := range c.Attempts {
		row.Attempts = append(row.Attempts, fillLatest(a, i+1, latestTested))
	}
	for _, a := range c.Controls {
		a["role"] = roleControl
		row.Attempts = append(row.Attempts, fillLatest(a, 1, verified))
	}
	dir := writeNight(t, row)
	editNight(t, dir, func(meta, agent map[string]any) {
		meta["schema"], meta["versions"] = nightSchema, versionsLatest
		agent["tested"], agent["verified"] = latestTested, verified
	})
	return dir
}

// editNight rewrites night.json; edit gets the document and its first agent.
func editNight(t *testing.T, dir string, edit func(meta, agent map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, nightMetaFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	edit(meta, meta["agents"].([]any)[0].(map[string]any))
	writeFileJSON(t, path, meta)
}

func loadLatestCases(t *testing.T) []latestCase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "nightly", "latest-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var cases []latestCase
	if err := dec.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("latest-cases.json holds %d cases; the table has been truncated", len(cases))
	}
	return cases
}

// TestNightlyLatestJudge is the version check's and the attribution's rule
// table. tools/lib/nightly-mutations_test.sh judges its mutations by row name.
func TestNightlyLatestJudge(t *testing.T) {
	for _, c := range loadLatestCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			rep, code, stderr := runNightlyReportJSON(t, writeLatestNight(t, c))
			if len(rep.Cells) != 1 {
				t.Fatalf("%d cells judged, want 1 (exit %d, stderr %q)", len(rep.Cells), code, stderr)
			}
			cv := rep.Cells[0]
			if code != c.WantExit || rep.Verdict != c.WantVerdict || cv.Verdict != c.WantCell {
				t.Errorf("exit %d, night %q, cell %q; want %d, %q, %q (%s)", code, rep.Verdict, cv.Verdict, c.WantExit, c.WantVerdict, c.WantCell, cv.Reason)
			}
			if !strings.Contains(cv.Reason, c.WantReason) {
				t.Errorf("reason %q lacks %q", cv.Reason, c.WantReason)
			}
			assertAttribution(t, cv, c)
		})
	}
}

// assertAttribution checks what cv says about the version: the attribution, its
// reason and the control it rests on, as far as c names them.
func assertAttribution(t *testing.T, cv cellVerdict, c latestCase) {
	t.Helper()
	if c.WantAttribution != "" && cv.Attribution != c.WantAttribution {
		t.Errorf("attribution %q, want %q (%s)", cv.Attribution, c.WantAttribution, cv.AttributionReason)
	}
	if !strings.Contains(cv.AttributionReason, c.WantAttributionReason) {
		t.Errorf("attribution reason %q lacks %q", cv.AttributionReason, c.WantAttributionReason)
	}
	if w := c.WantControl; w != nil {
		if cv.Control == nil || cv.Control.Version != w.Version || cv.Control.Verdict != w.Verdict || cv.Control.Bundle != w.Bundle {
			t.Errorf("control %+v, want %+v", cv.Control, w)
		}
	}
}

// TestNightlyLatestReportNamesTheControl: the printed report carries the version
// under test, the attribution, and the control's result with its bundle.
func TestNightlyLatestReportNamesTheControl(t *testing.T) {
	dir := writeLatestNight(t, latestCase{
		Attempts: []map[string]any{{"check_exit": 1, "check_axes": []string{"state"}}, {"check_exit": 1, "check_axes": []string{"state"}, "bundle": "runs/a2"}},
		Controls: []map[string]any{{"check_exit": 0, "shape_exit": 0, "bundle": "runs/ctl"}},
	})
	var out, errb bytes.Buffer
	if code := run([]string{"nightly", "report", dir}, &out, &errb); code != exitFail {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, errb.String())
	}
	for _, want := range []string{
		"codex/basic-turn is red on 0.180.0 (drift)",
		"| agent | under test | control | installed |", "| codex | 0.180.0 | 0.147.0 | 0.179.0 |",
		"(drift): the spec broke on axis state", "Evidence bundle: `runs/a2`",
		"Attribution: red on 0.180.0, and the spec held on the control 0.147.0",
		"Control on 0.147.0: GREEN. Control bundle: `runs/ctl`",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

// TestNightlyReadsAnN1Night: a night dir with N1's field set (schema 1, no
// versions, no roles) gives the report N1's own judge wrote. want-report.* came
// from `of nightly report` built at 971578a4d, before N2; this is a lock. The check
// result under logs/ is reduced to what the judge reads; N1's driver kept it too.
func TestNightlyReadsAnN1Night(t *testing.T) {
	src := filepath.Join("testdata", "nightly", "n1-night")
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"nightly", "report", dir}, &out, &errb); code != exitFail {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, errb.String())
	}
	for _, name := range []string{nightReportMD, nightReportJSON} {
		want, err := os.ReadFile(filepath.Join(src, "want-"+name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the one N1's judge wrote:\n%s\n--- want\n%s", name, got, want)
		}
	}
}

// TestNightlyRefusesVersionFieldsItCannotRead: a night whose version facts do
// not add up is exit 2, never judged without the version check.
func TestNightlyRefusesVersionFieldsItCannotRead(t *testing.T) {
	green := func() latestCase {
		return latestCase{Attempts: []map[string]any{{"check_exit": 0, "shape_exit": 0}}}
	}
	for _, tc := range []struct {
		name string
		row  latestCase
		edit func(meta, agent map[string]any)
		want string
	}{
		{"a ready agent with no version under test", green(), func(_, a map[string]any) { delete(a, "tested") }, "records no version under test for codex"},
		{"an unknown versions mode", green(), func(m, _ map[string]any) { m["versions"] = "lates" }, `unknown versions mode "lates"`},
		{"a schema newer than the judge", green(), func(m, _ map[string]any) { m["schema"] = nightSchema + 1 }, "newer than the 3 this judge reads"},
		{"an unknown role", latestCase{Attempts: []map[string]any{{"role": "contrl"}}}, func(_, _ map[string]any) {}, `unknown role "contrl"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeLatestNight(t, tc.row)
			editNight(t, dir, tc.edit)
			var out, errb bytes.Buffer
			if code := run([]string{"nightly", "report", dir}, &out, &errb); code != exitUsage || !strings.Contains(errb.String(), tc.want) {
				t.Fatalf("exit %d, stderr %q; want exit 2 naming %q", code, errb.String(), tc.want)
			}
		})
	}
}

func runNightlyControlVerb(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := runNightly(append([]string{"control"}, args...), strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

// TestNightlyControlVerbAgreesWithTheReport: the driver's question and the
// report's reading are one rule. For every row of the table, `run` is answered
// exactly when the report does not say "no control run".
func TestNightlyControlVerbAgreesWithTheReport(t *testing.T) {
	asked := 0
	for _, c := range loadLatestCases(t) {
		if len(c.Attempts) == 0 || c.WantCell != verdictRed {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			rep, _, _ := runNightlyReportJSON(t, writeLatestNight(t, c))
			var lines strings.Builder
			for _, a := range c.Attempts {
				b, err := json.Marshal(a)
				if err != nil {
					t.Fatal(err)
				}
				lines.Write(append(b, '\n'))
			}
			code, out, errb := runNightlyControlVerb(t, lines.String(), "--tested", latestTested, "--verified", rep.Agents[0].Verified)
			if code != exitOK {
				t.Fatalf("exit %d: %s", code, errb)
			}
			wantRun := !strings.HasPrefix(rep.Cells[0].AttributionReason, "no control run: ")
			if got := out == "run\t"+latestVerified+"\n"; got != wantRun {
				t.Errorf("the verb said %q, the report %q", out, rep.Cells[0].AttributionReason)
			}
		})
		asked++
	}
	if asked == 0 {
		t.Fatal("no row was asked")
	}
}

// TestNightlyControlVerbRefusals: an answer about nothing, or about two cells,
// is exit 2; --version-only answers from the versions alone.
func TestNightlyControlVerbRefusals(t *testing.T) {
	mk := func(cell, role string) string {
		return fmt.Sprintf(`{"agent":"codex","cell":%q,"attempt":1,"role":%q}`+"\n", cell, role)
	}
	for _, tc := range []struct{ name, stdin, want string }{
		{"no attempts", "", "no attempt line on stdin"},
		{"two cells", mk("a", "") + mk("b", ""), "more than one cell"},
		{"a control line", mk("a", "control"), "not an attempt on the version under test"},
		{"not JSON", "x\n", "does not parse"},
	} {
		if code, _, errb := runNightlyControlVerb(t, tc.stdin, "--tested", "2.0.0", "--verified", "1.0.0"); code != exitUsage || !strings.Contains(errb, tc.want) {
			t.Errorf("%s: exit %d, stderr %q; want exit 2 naming %q", tc.name, code, errb, tc.want)
		}
	}
	for _, tc := range []struct{ tested, verified, want string }{
		{"2.0.0", "1.0.0", "run\t1.0.0\n"},
		{"2.0.0", "", "none\tthe agent has no verified version\n"},
		{"", "1.0.0", "none\tno version under test was selected\n"},
	} {
		if code, out, _ := runNightlyControlVerb(t, "", "--version-only", "--tested", tc.tested, "--verified", tc.verified); code != exitOK || out != tc.want {
			t.Errorf("tested %q verified %q: exit %d, %q; want %q", tc.tested, tc.verified, code, out, tc.want)
		}
	}
}
