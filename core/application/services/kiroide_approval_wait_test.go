package services_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/application/replayengine"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// approvalReplay feeds a real Kiro IDE approval session to a kirov3 parser
// through a real tailer, the way Kiro wrote it: rows appended in order, and
// session.json as it stood at that moment (the copy taken during the wait
// until the turn ends, then the one taken after it).
type approvalReplay struct {
	dir string
	// afterTurn is session.json as Kiro left it after the turn.
	afterTurn []byte
	rows      []string
	types     []string
	cursor    int
	tl        *tailer.TranscriptTailer
	state     string
}

func newApprovalReplay(t *testing.T, ending string) *approvalReplay {
	t.Helper()
	dir := kirov3test.CopyApproval(t, ending)
	data, err := os.ReadFile(filepath.Join(dir, kirov3.TranscriptFilename))
	if err != nil {
		t.Fatal(err)
	}
	r := &approvalReplay{dir: dir, rows: strings.Split(strings.TrimRight(string(data), "\n"), "\n")}
	for _, row := range r.rows {
		var v struct {
			Payload struct {
				Type string `json:"type"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(row), &v); err != nil {
			t.Fatalf("fixture %q: unreadable row %q: %v", ending, row, err)
		}
		r.types = append(r.types, v.Payload.Type)
	}
	r.afterTurn = r.readFile(t, kirov3.MetaFilename)
	r.writeMeta(t, r.readFile(t, kirov3test.DuringWaitMetaFilename))
	transcript := filepath.Join(dir, kirov3.TranscriptFilename)
	if err := os.WriteFile(transcript, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.tl = tailer.NewTranscriptTailer(transcript, &kirov3.Parser{}, kiroide.AdapterName)
	r.state = session.StateReady
	return r
}

// readFile reads a file of the copied fixture directory.
func (r *approvalReplay) readFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// writeMeta puts data in place as the session's session.json.
func (r *approvalReplay) writeMeta(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, kirov3.MetaFilename), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// rowThrough returns the first row at or after the cursor whose payload type
// is rowType, failing when the fixture has none: a step the fixture cannot
// reach must not pass by asserting on the previous step's state.
func (r *approvalReplay) rowThrough(t *testing.T, rowType string) int {
	t.Helper()
	for i := r.cursor; i < len(r.rows); i++ {
		if r.types[i] == rowType {
			return i
		}
	}
	t.Fatalf("fixture has no %s row after row %d", rowType, r.cursor)
	return -1
}

// appendThrough appends the rows up to and including index last.
func (r *approvalReplay) appendThrough(t *testing.T, last int) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(r.dir, kirov3.TranscriptFilename), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(r.rows[r.cursor:last+1], "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
	r.cursor = last + 1
}

// payloadOf decodes row i's payload.
func (r *approvalReplay) payloadOf(t *testing.T, i int) map[string]any {
	t.Helper()
	var v struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(r.rows[i]), &v); err != nil {
		t.Fatal(err)
	}
	return v.Payload
}

// expect tails what has been appended, classifies it from the current state,
// and requires want. It reports rather than stops, so one run shows every
// step: which ones the code under test gets wrong, and which it already gets
// right.
func (r *approvalReplay) expect(t *testing.T, want, step string) {
	t.Helper()
	m, err := r.tl.TailAndProcess()
	if err != nil {
		t.Fatalf("%s: TailAndProcess: %v", step, err)
	}
	v := services.ClassifyStateTiered(r.state, replayengine.TailerToDomain(m))
	if v.State != want {
		t.Errorf("%s: state = %q (rule %q, LastEventType %q, TranscriptPermissionPending %v), want %q",
			step, v.State, v.Rule, m.LastEventType, m.TranscriptPermissionPending, want)
	}
	r.state = v.State
}

// TestClassifyState_KiroIDE_ToolApprovalWait replays the three REAL Kiro IDE
// tool-approval sessions (kirov3test.ApprovalAccept/Deny/Cancel: live Kiro IDE
// 1.5.49 and 1.6.2, 2026-11-30) and checks the state at each step a user can
// see.
//
// Kiro writes a pending_interaction row when it asks the user to approve a
// tool call and an interaction_resolved row when the user answers, while
// session.json says in_progress throughout (the fixture's
// session.during-wait.json). Before this test, a session sat in working for
// the whole wait: the live run that found it showed working for a 72 s
// approval wait.
//
//   - While the approval is pending the session is waiting.
//   - Once it is resolved, whatever the answer, the wait is over and the turn
//     has not ended, so the session is working. In the cancel session the
//     turn_end follows 3 ms later.
//   - The turn's turn_end makes it ready, including a cancelled turn_end.
func TestClassifyState_KiroIDE_ToolApprovalWait(t *testing.T) {
	cases := []struct {
		ending         string
		wantOutcome    string
		wantSelected   string
		wantStopReason string
	}{
		{kirov3test.ApprovalAccept, "selected", "accept", "end_turn"},
		{kirov3test.ApprovalDeny, "selected", "reject", "end_turn"},
		{kirov3test.ApprovalCancel, "cancelled", "", "cancelled"},
	}
	for _, c := range cases {
		t.Run(c.ending, func(t *testing.T) {
			r := newApprovalReplay(t, c.ending)

			r.appendThrough(t, r.rowThrough(t, "tool_call"))
			r.expect(t, session.StateWorking, "tool_call written, approval not yet asked")

			r.appendThrough(t, r.rowThrough(t, "pending_interaction"))
			r.expect(t, session.StateWaiting, "tool approval pending")

			resolved := r.rowThrough(t, "interaction_resolved")
			p := r.payloadOf(t, resolved)
			selected, _ := p["selectedOption"].(string)
			if p["outcome"] != c.wantOutcome || selected != c.wantSelected {
				t.Fatalf("fixture's interaction_resolved = outcome %v selectedOption %q, want %q/%q",
					p["outcome"], selected, c.wantOutcome, c.wantSelected)
			}
			r.appendThrough(t, resolved)
			r.expect(t, session.StateWorking, "approval resolved ("+c.wantOutcome+"), turn not ended")

			end := r.rowThrough(t, "turn_end")
			if got := r.payloadOf(t, end)["stopReason"]; got != c.wantStopReason {
				t.Fatalf("fixture's turn_end stopReason = %v, want %q", got, c.wantStopReason)
			}
			r.appendThrough(t, len(r.rows)-1)
			r.writeMeta(t, r.afterTurn)
			r.expect(t, session.StateReady, "turn_end ("+c.wantStopReason+")")
		})
	}
}
