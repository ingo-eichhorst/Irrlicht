package explain

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/lifecycle"
)

const fixtureStem = "2026-12-17T100000-0a0b0c.jsonl"

var heldPass = filepath.Join("testdata", "held-pass")

// TestResolve pins the three things <run> may be, all landing on the same
// recording and the trace beside it.
func TestResolve(t *testing.T) {
	recordings := filepath.Join(heldPass, "recordings")
	want := Paths{
		Recording: filepath.Join(recordings, fixtureStem),
		Trace:     filepath.Join(recordings, traceDirName, fixtureStem),
	}
	for _, arg := range []string{heldPass, recordings, want.Recording} {
		got, err := Resolve(arg)
		if err != nil || got != want {
			t.Errorf("Resolve(%s) = %+v, %v; want %+v", arg, got, err, want)
		}
	}
}

// TestResolveRefusesToGuess: a directory with two recordings is refused with
// both named, and a recording with no trace beside it is an error — never a
// report built from the edges alone, which would read like an answer.
func TestResolveRefusesToGuess(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.jsonl", "b.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Resolve(dir); err == nil || !strings.Contains(err.Error(), "a.jsonl") || !strings.Contains(err.Error(), "b.jsonl") {
		t.Errorf("two recordings: err = %v, want a refusal naming both", err)
	}
	if _, err := Resolve(filepath.Join(dir, "a.jsonl")); err == nil || !strings.Contains(err.Error(), "no decision trace") {
		t.Errorf("no trace: err = %v, want a missing-trace error", err)
	}
	if _, err := Resolve(t.TempDir()); err == nil {
		t.Error("an empty directory resolved to something")
	}
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

// TestExplainWindow pins the selection: the newest transition at or before T,
// the trace lines from it (a line joins when its seq is at least the
// transition's) to T, and the first line after T.
func TestExplainWindow(t *testing.T) {
	events := []lifecycle.Event{
		{Seq: 2, Timestamp: at("2026-12-17T10:00:00Z"), Kind: lifecycle.KindStateTransition, SessionID: "s", NewState: "working"},
		{Seq: 5, Timestamp: at("2026-12-17T10:00:05Z"), Kind: lifecycle.KindStateTransition, SessionID: "s", PrevState: "working", NewState: "waiting"},
	}
	trace := []lifecycle.PassTrace{
		{Seq: 3, Timestamp: at("2026-12-17T10:00:01Z"), SessionID: "s", Pass: "before-the-transition"},
		{Seq: 5, Timestamp: at("2026-12-17T10:00:05Z"), SessionID: "s", Pass: "published-it"},
		{Seq: 6, Timestamp: at("2026-12-17T10:00:06Z"), SessionID: "other", Pass: "other-session"},
		{Seq: 6, Timestamp: at("2026-12-17T10:00:07Z"), SessionID: "s", Pass: "held"},
		{Seq: 7, Timestamp: at("2026-12-17T10:00:09Z"), SessionID: "s", Pass: "after"},
		{Seq: 8, Timestamp: at("2026-12-17T10:00:10Z"), SessionID: "s", Pass: "later"},
	}
	r, err := Explain(events, trace, "s", at("2026-12-17T10:00:08Z"))
	if err != nil {
		t.Fatal(err)
	}
	if r.LastTransition == nil || r.LastTransition.Seq != 5 {
		t.Fatalf("last transition = %+v, want seq 5", r.LastTransition)
	}
	var got []string
	for _, l := range r.Passes {
		got = append(got, l.Pass)
	}
	if strings.Join(got, ",") != "published-it,held" {
		t.Errorf("passes = %v, want [published-it held]", got)
	}
	if r.FirstAfter == nil || r.FirstAfter.Pass != "after" {
		t.Errorf("first after = %+v, want the seq-7 line", r.FirstAfter)
	}

	early, err := Explain(events, trace, "s", at("2026-12-17T09:59:00Z"))
	if err != nil || early.LastTransition != nil || len(early.Passes) != 0 || early.FirstAfter == nil {
		t.Errorf("before anything: %+v, %v; want no transition, no passes, a first-after", early, err)
	}
}

// TestExplainFailsLoudly: a session the trace never mentions cannot be
// explained, even when the recording names it, and an ambiguous prefix is
// refused rather than resolved to one of its matches.
func TestExplainFailsLoudly(t *testing.T) {
	events := []lifecycle.Event{{Seq: 1, Kind: lifecycle.KindTranscriptNew, SessionID: "only-recorded"}}
	trace := []lifecycle.PassTrace{{Seq: 1, SessionID: "traced-1"}, {Seq: 1, SessionID: "traced-2"}}
	for _, session := range []string{"only-recorded", "traced", "nobody"} {
		if _, err := Explain(events, trace, session, at("2026-12-17T10:00:00Z")); !errors.Is(err, ErrNoSession) {
			t.Errorf("Explain(%q): err = %v, want ErrNoSession", session, err)
		}
	}
}
