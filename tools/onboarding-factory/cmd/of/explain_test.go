package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// heldPassRun is the committed synthetic run explain's tests read: a session
// that goes working → waiting at seq 4, has two passes the waiting-exit dwell
// holds, and publishes waiting → working at seq 8 (see the corpus README).
var heldPassRun = filepath.Join("..", "..", "internal", "explain", "testdata", "held-pass")

// TestExplainShowsTheHeldPassBetweenTwoTransitions is #2222's `of explain`
// defect test: asked why the session still read waiting at 10:00:05 — two
// seconds after its transcript started reading working — it must answer from
// the run alone. The last transition is the working → waiting at seq 4; the
// pass between that and T is the activity pass the dwell held with 6 s left;
// the first pass after T is the refresh tick that held it again with 1 s left.
// The interleaved second session must not appear.
func TestExplainShowsTheHeldPassBetweenTwoTransitions(t *testing.T) {
	code, out, errOut := runOf("explain", heldPassRun, "sess-explain-a", "2026-12-17T10:00:05Z")
	if code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, errOut)
	}
	for _, want := range []string{
		"last transition",
		"working → waiting",
		"user_blocking_tool",
		"HELD 6.0s left",
		"first pass after",
		"refresh-tick",
		"HELD 1.0s left",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "sess-other-b") {
		t.Errorf("output shows the other session:\n%s", out)
	}
	if held := strings.Index(out, "HELD 6.0s left"); held >= 0 && held > strings.Index(out, "first pass after") {
		t.Errorf("the held pass is printed after the first pass after T, not before it:\n%s", out)
	}
}

// TestExplainJSON is the same question for a script: the held pass, with its
// dwell decision, between the transition and T.
func TestExplainJSON(t *testing.T) {
	code, out, errOut := runOf("explain", "--json", heldPassRun, "sess-explain", "2026-12-17T10:00:05Z")
	if code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, errOut)
	}
	var got struct {
		SessionID      string `json:"session_id"`
		LastTransition struct {
			Seq int64 `json:"seq"`
		} `json:"last_transition"`
		Passes []struct {
			Pass  string `json:"pass"`
			Dwell *struct {
				Admitted    bool  `json:"admitted"`
				Held        bool  `json:"held"`
				RemainingMS int64 `json:"remaining_ms"`
			} `json:"dwell"`
		} `json:"passes"`
		FirstAfter *struct {
			Pass string `json:"pass"`
		} `json:"first_after"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if got.SessionID != "sess-explain-a" || got.LastTransition.Seq != 4 {
		t.Errorf("session %q last transition seq %d, want sess-explain-a (resolved from the prefix) at seq 4", got.SessionID, got.LastTransition.Seq)
	}
	if len(got.Passes) != 2 || got.Passes[1].Dwell == nil || !got.Passes[1].Dwell.Held || got.Passes[1].Dwell.RemainingMS != 6000 {
		t.Errorf("passes = %+v, want the seq-4 pass then the held one with 6000 ms left", got.Passes)
	}
	if got.FirstAfter == nil || got.FirstAfter.Pass != "refresh-tick" {
		t.Errorf("first_after = %+v, want the refresh-tick pass", got.FirstAfter)
	}
}

// TestExplainUsage pins the argument contract: three positional arguments
// and an RFC 3339 time, each refused as a usage error.
func TestExplainUsage(t *testing.T) {
	for _, args := range [][]string{
		{"explain"},
		{"explain", heldPassRun, "sess-explain-a"},
		{"explain", heldPassRun, "sess-explain-a", "10:00:05"},
	} {
		code, _, errOut := runOf(args...)
		if code != exitUsage {
			t.Errorf("of %v: exit %d, want %d (stderr %q)", args, code, exitUsage, errOut)
		}
	}
}
