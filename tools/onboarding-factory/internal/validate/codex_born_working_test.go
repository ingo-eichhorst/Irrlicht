package validate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"irrlicht/tools/onboarding-factory/internal/matrix"
)

// codex creates a session's rollout when its first prompt is sent. Until 0.147.0
// the header came about half a second before the prompt, so the daemon created
// the session `ready` and moved it to `working` with the next read. From 0.179.0
// both are written within 20 ms and the first read holds the prompt too: the
// session is created `working` (18 of 20 runs, 2026-12-23, #2233). Same
// observable: the row the user looks at was ready before the prompt and works
// after it.

// bornByFork is the one new session a codex spec expects without a prompt before
// it: /fork writes the rollout, so `ready` is its only state at birth.
const bornByFork = "1-6_checkpoint-rewind v2_session_birth"

const codexScenarios = "../../../../replaydata/agents/codex/scenarios"

// rewriteEvents copies an events.jsonl through edit, which gets the decoded
// lines of one recording and returns the ones to keep.
func rewriteEvents(t *testing.T, src string, edit func([]map[string]any) []map[string]any) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	var evs []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	var out strings.Builder
	for _, e := range edit(evs) {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(append(b, '\n'))
	}
	dst := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(dst, []byte(out.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

// bornWorking turns the first n real sessions' "created ready, then working"
// into "created working", and reports how many it turned.
func bornWorking(evs []map[string]any, n int) (out []map[string]any, turned int) {
	born := map[string]bool{} // created working here, its ready→working still to drop
	for _, e := range evs {
		sid, _ := e["session_id"].(string)
		if e["kind"] == "state_transition" && !strings.HasPrefix(sid, "proc-") {
			switch {
			case e["prev_state"] == nil && e["new_state"] == "ready" && turned < n:
				e["new_state"] = "working"
				born[sid] = true
				turned++
			case born[sid] && e["new_state"] == "working":
				delete(born, sid)
				continue
			}
		}
		out = append(out, e)
	}
	return out, turned
}

// promptBirths counts the spec's phases that take a new session's birth after a
// prompt, and fails for one that takes `ready` only.
func promptBirths(t *testing.T, cell, spec string) int {
	t.Helper()
	_, phases, err := loadExpected(spec)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range phases {
		if !p.NewSession || p.ExpectedState != "ready" || cell+" "+p.Phase == bornByFork {
			continue
		}
		n++
		if got := resolvedStatesFor(p, matrix.ProfileCLILocal); !slices.Contains(got, "working") {
			t.Errorf("%s takes only %v at birth; codex 0.179.0 creates the session working", p.Phase, got)
		}
	}
	return n
}

func TestCodexSpecsAcceptASessionCreatedWorking(t *testing.T) {
	// Absolute: the validator takes a path with ".." for no recording.
	root, err := filepath.Abs(codexScenarios)
	if err != nil {
		t.Fatal(err)
	}
	specs, err := filepath.Glob(filepath.Join(root, "*", "expected.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	graded := 0
	for _, spec := range specs {
		dir := filepath.Dir(spec)
		cell := filepath.Base(dir)
		t.Run(cell, func(t *testing.T) {
			sessions := promptBirths(t, cell, spec)
			if sessions == 0 {
				return
			}
			events := newestCLILocalEvents(t, dir)
			graded++
			if rep := validateCLILocal(t, spec, events); !rep.Pass {
				t.Fatalf("the committed recording does not pass its own spec: %s", rep.Summary)
			}
			assertAcceptsBornWorking(t, spec, events, sessions)

			// The accepted states are wider; the prompt still has to show.
			if rep := validateCLILocal(t, spec, rewriteEvents(t, events, neverWorking)); rep.Pass {
				t.Error("a session that never works passes the spec")
			}
		})
	}
	if graded < 19 {
		t.Errorf("graded %d recorded cells, want the 19 of 2026-12-23 or more", graded)
	}
}

// newestCLILocalEvents names the events.jsonl of the cell's newest cli-local
// recording, and skips the test of a cell that has none.
func newestCLILocalEvents(t *testing.T, dir string) string {
	t.Helper()
	rec, ok, err := matrix.NewestRecording(dir, matrix.ProfileCLILocal)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Skip("no cli-local recording to rewrite")
	}
	return filepath.Join(rec.Dir, "events.jsonl")
}

func validateCLILocal(t *testing.T, spec, events string) *ExpectedReport {
	t.Helper()
	rep, err := ValidateExpectedAgainstForProfile(spec, events, matrix.ProfileCLILocal)
	if err != nil || rep == nil {
		t.Fatalf("validate: %v (report %v)", err, rep)
	}
	return rep
}

// assertAcceptsBornWorking rewrites the recording so that its first sessions
// are created working, and requires the spec to accept that.
func assertAcceptsBornWorking(t *testing.T, spec, events string, sessions int) {
	t.Helper()
	turned := 0
	rep := validateCLILocal(t, spec, rewriteEvents(t, events, func(evs []map[string]any) (out []map[string]any) {
		out, turned = bornWorking(evs, sessions)
		return out
	}))
	if turned != sessions {
		t.Fatalf("turned %d sessions, want %d: the recording has another shape than this test assumes", turned, sessions)
	}
	if !rep.Pass {
		t.Errorf("a session created working fails the spec: %s", firstFailure(rep))
	}
}

// neverWorking drops every event that moves a session to working.
func neverWorking(evs []map[string]any) (out []map[string]any) {
	for _, e := range evs {
		if e["new_state"] != "working" {
			out = append(out, e)
		}
	}
	return out
}

func firstFailure(rep *ExpectedReport) string {
	for _, p := range rep.Phases {
		if !p.Pass {
			return p.Phase + ": " + p.Reason
		}
	}
	return "no failed phase"
}
