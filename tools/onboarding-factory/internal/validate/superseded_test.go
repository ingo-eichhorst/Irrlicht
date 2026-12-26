package validate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The spec under test is pi's committed basic-turn spec, so a change to it that
// stops exercising same_session_as shows up here.
const piBasicTurnSpec = "../../../../replaydata/agents/pi/scenarios/2-1_basic-turn/expected.jsonl"

// placeholderEvents is a kept recording of that cell (pi 0.83.0, 2026-12-22),
// reduced to the fields the validator reads and with the real session's id
// shortened to "real". The placeholder proc-80266 is replaced 71 ms after it is
// created, and everything the spec asks for happens on "real".
var placeholderEvents = []string{
	`{"ts":"2026-12-22T22:18:32.154455+01:00","kind":"transcript_new","session_id":"proc-80266"}`,
	`{"ts":"2026-12-22T22:18:32.182504+01:00","kind":"presession_created","session_id":"proc-80266"}`,
	`{"ts":"2026-12-22T22:18:32.182575+01:00","kind":"state_transition","session_id":"proc-80266","new_state":"ready"}`,
	`{"ts":"2026-12-22T22:18:32.183444+01:00","kind":"pid_discovered","session_id":"proc-80266","pid":80266}`,
	`{"ts":"2026-12-22T22:18:32.227326+01:00","kind":"transcript_new","session_id":"real"}`,
	`{"ts":"2026-12-22T22:18:32.253125+01:00","kind":"presession_removed","session_id":"proc-80266","reason":"superseded by real session for project"}`,
	`{"ts":"2026-12-22T22:18:32.253183+01:00","kind":"state_transition","session_id":"real","new_state":"working"}`,
	`{"ts":"2026-12-22T22:18:32.253220+01:00","kind":"state_transition","session_id":"real","prev_state":"working","new_state":"ready"}`,
	`{"ts":"2026-12-22T22:18:32.265291+01:00","kind":"pid_discovered","session_id":"real","pid":80266}`,
	`{"ts":"2026-12-22T22:18:32.265533+01:00","kind":"state_transition","session_id":"real","prev_state":"ready","new_state":"working"}`,
	`{"ts":"2026-12-22T22:18:32.265716+01:00","kind":"state_transition","session_id":"real","prev_state":"working","new_state":"ready"}`,
	`{"ts":"2026-12-22T22:18:32.333798+01:00","kind":"process_exited","session_id":"real","pid":80266}`,
	`{"ts":"2026-12-22T22:18:32.334395+01:00","kind":"process_exited","session_id":"proc-80266","pid":80266}`,
}

func gradeEvents(t *testing.T, spec string, events []string) *ExpectedReport {
	t.Helper()
	// The validator refuses a path holding "..", so it gets an absolute one.
	spec, err := filepath.Abs(spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(events, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := ValidateExpectedAgainst(spec, path)
	if err != nil {
		t.Fatalf("ValidateExpectedAgainst: %v", err)
	}
	if report == nil {
		t.Fatalf("nothing was graded: %s or %s is missing", spec, path)
	}
	return report
}

// edited returns events with each "old" line fragment replaced; an empty
// replacement drops the line. It fails when a fragment matches no line, so a
// case cannot quietly grade the unedited recording.
func edited(t *testing.T, events []string, edits map[string]string) []string {
	t.Helper()
	used := map[string]bool{}
	var out []string
	for _, line := range events {
		keep := true
		for old, repl := range edits {
			if !strings.Contains(line, old) {
				continue
			}
			used[old] = true
			if repl == "" {
				keep = false
				continue
			}
			line = strings.ReplaceAll(line, old, repl)
		}
		if keep {
			out = append(out, line)
		}
	}
	for old := range edits {
		if !used[old] {
			t.Fatalf("edit %q matched no event", old)
		}
	}
	return out
}

// A placeholder and the session that replaced it are one row to a user, so
// same_session_as follows from the first to the second (#2233).
func TestSameSessionAsFollowsAPlaceholderToItsReplacement(t *testing.T) {
	const pidOfReal = `"kind":"pid_discovered","session_id":"real","pid":80266}`
	for name, events := range map[string][]string{
		"as recorded": placeholderEvents,
		// What an interactive run has: the PID of the real session twice.
		"its PID is reported twice": edited(t, placeholderEvents, map[string]string{
			pidOfReal: pidOfReal + "\n" + `{"ts":"2026-12-22T22:18:32.265300+01:00",` + pidOfReal}),
	} {
		t.Run(name, func(t *testing.T) {
			if report := gradeEvents(t, piBasicTurnSpec, events); !report.Pass {
				t.Fatalf("want every phase to pass, got %s: %s", report.Summary, strings.Join(failedPhaseSummaries(report.Phases), "; "))
			}
		})
	}
}

// Once the placeholder is replaced, what happens on its old row is not the
// session's any more. The daemon records the process exit on both rows, and it
// can show the old row again (aider's 4-2 recording of 2026-05-25).
func TestSameSessionAsIgnoresThePlaceholderAfterTheSwap(t *testing.T) {
	spec := filepath.Join(t.TempDir(), "expected.jsonl")
	mustWrite(t, spec, `{"schema_version":1,"scenario_id":"test","source":"unit test"}`+"\n"+
		`{"phase":"session_birth","expected_state":"ready","relative_to":"start"}`+"\n"+
		`{"phase":"turn_start","expected_state":"working","relative_to":"session_birth","same_session_as":"session_birth"}`+"\n"+
		`{"phase":"turn_end","expected_state":"ready","relative_to":"turn_start","same_session_as":"session_birth"}`+"\n"+
		`{"phase":"teardown","kind":"process_exited","relative_to":"turn_end","same_session_as":"session_birth"}`+"\n")
	const (
		realReady   = `"session_id":"real","prev_state":"working","new_state":"ready"`
		oldRowReady = `"session_id":"proc-80266","new_state":"ready"`
	)
	cases := map[string]struct {
		edits map[string]string
		red   string
	}{
		"the real session never exits":      {map[string]string{`"kind":"process_exited","session_id":"real"`: `"kind":"process_exited","session_id":"another"`}, "teardown"},
		"the real session never gets ready": {map[string]string{realReady: oldRowReady}, "turn_end"},
		"nothing is wrong":                  {nil, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var red string
			for _, phase := range gradeEvents(t, spec, edited(t, placeholderEvents, c.edits)).Phases {
				if !phase.Pass {
					red = phase.Phase
					break
				}
			}
			if red != c.red {
				t.Fatalf("first red phase: want %q, got %q", c.red, red)
			}
		})
	}
}

// Following must not make a spec weaker. In each case the session the user saw
// never worked, or nothing proves which session it was, so turn_start stays red.
func TestSameSessionAsStaysRedWhenNothingProvesTheReplacement(t *testing.T) {
	const (
		realWorking = `"session_id":"real","new_state":"working"`
		realAgain   = `"session_id":"real","prev_state":"ready","new_state":"working"`
		realPID     = `"session_id":"real","pid":80266}`
	)
	neverWorks := map[string]string{realWorking: "", realAgain: ""}
	// another is a second session of the same process, and it does work.
	another := func(born string) []string {
		return []string{
			`{"ts":"` + born + `","kind":"transcript_new","session_id":"another"}`,
			`{"ts":"2026-12-22T22:18:32.400000+01:00","kind":"pid_discovered","session_id":"another","pid":80266}`,
			`{"ts":"2026-12-22T22:18:32.410000+01:00","kind":"state_transition","session_id":"another","new_state":"working"}`,
		}
	}
	cases := map[string][]string{
		"the replacement never works": edited(t, placeholderEvents, neverWorks),
		"the session belongs to another process": edited(t, placeholderEvents, map[string]string{
			realPID: `"session_id":"real","pid":777}`}),
		"only a later session of the same process works": append(edited(t, placeholderEvents, map[string]string{
			realWorking: "", realAgain: "", realPID: ""}),
			another("2026-12-22T22:18:32.300000+01:00")...),
		"two sessions of the process were there at the swap": insertAt(placeholderEvents, 4,
			another("2026-12-22T22:18:32.200000+01:00")),
		"the session has no PID to prove it": edited(t, placeholderEvents, map[string]string{
			`"kind":"pid_discovered",` + realPID: `"kind":"transcript_activity","session_id":"real"}`}),
		"the placeholder was never replaced": edited(t, placeholderEvents, map[string]string{`"kind":"presession_removed"`: ""}),
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			report := gradeEvents(t, piBasicTurnSpec, events)
			if birth := report.Phases[0]; !birth.Pass {
				t.Fatalf("session_birth must still match the placeholder, got %q", birth.Reason)
			}
			start := report.Phases[1]
			if start.Phase != "turn_start" || start.Pass {
				t.Fatalf("want turn_start red, got %+v", start)
			}
			// A reader must see that the replacement was looked at too.
			if want := `for session "proc-80266" or its replacement "real" at`; name == "the replacement never works" && !strings.Contains(start.Reason, want) {
				t.Errorf("the reason %q lacks %q", start.Reason, want)
			}
		})
	}
}

// pi's basic-turn spec wants the PID and the exit on the session that worked.
// The PID may be bound during the turn, which is when pi 1.11.0 has it; the exit
// must come after the turn (#2233).
func TestPiBasicTurnWantsThePIDAndTheExitOnTheSessionThatWorked(t *testing.T) {
	// One turn on "real", with the PID bound while it runs.
	duringTheTurn := edited(t, placeholderEvents, map[string]string{
		`2026-12-22T22:18:32.253220+01:00","kind":"state_transition"`:    `2026-12-22T22:18:32.253220+01:00","kind":"transcript_activity"`,
		`"session_id":"real","prev_state":"ready","new_state":"working"`: "",
	})
	cases := []struct {
		name   string
		events []string
		failed string // the first phase that must be red, "" for none
	}{
		{"the PID is bound during the turn", duringTheTurn, ""},
		{"the session that worked never exits", edited(t, duringTheTurn, map[string]string{
			`"kind":"process_exited","session_id":"real"`: `"kind":"process_exited","session_id":"another"`}), "teardown"},
		{"it exits before the turn ends", edited(t, duringTheTurn, map[string]string{
			`22:18:32.333798`: `22:18:32.265400`}), "teardown"},
		{"it never gets a PID", edited(t, duringTheTurn, map[string]string{
			`"proc-80266"`: `"real"`, `"kind":"pid_discovered"`: ""}), "pid_bind"},
		{"only another session gets a PID", edited(t, edited(t, duringTheTurn, map[string]string{
			`"proc-80266"`: `"real"`}), map[string]string{
			`"kind":"pid_discovered","session_id":"real"`: `"kind":"pid_discovered","session_id":"another"`}), "pid_bind"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var failed string
			for _, phase := range gradeEvents(t, piBasicTurnSpec, c.events).Phases {
				if !phase.Pass {
					failed = phase.Phase
					break
				}
			}
			if failed != c.failed {
				t.Fatalf("first red phase: want %q, got %q", c.failed, failed)
			}
		})
	}
}

// insertAt puts the first extra event at index i and the rest at the end, which
// keeps the recording in time order.
func insertAt(events []string, i int, extra []string) []string {
	out := append([]string{}, events[:i]...)
	out = append(out, extra[0])
	out = append(out, events[i:]...)
	return append(out, extra[1:]...)
}

// Lock: a spec that names the replacement itself with new_session keeps working,
// because the replacement still counts as a session no phase has matched
// (codex's basic-turn is written that way).
func TestNewSessionStillMatchesTheReplacement(t *testing.T) {
	spec := filepath.Join(t.TempDir(), "expected.jsonl")
	mustWrite(t, spec, `{"schema_version":1,"scenario_id":"test","source":"unit test"}`+"\n"+
		`{"phase":"presession_birth","expected_state":"ready","relative_to":"start"}`+"\n"+
		`{"phase":"session_birth","expected_state":"working","relative_to":"presession_birth","new_session":true}`+"\n"+
		`{"phase":"turn_end","expected_state":"ready","relative_to":"session_birth","same_session_as":"session_birth"}`+"\n")
	if report := gradeEvents(t, spec, placeholderEvents); !report.Pass {
		t.Fatalf("want every phase to pass, got %s: %s", report.Summary, strings.Join(failedPhaseSummaries(report.Phases), "; "))
	}
}
