package kirov3

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/pkg/tailer"
)

// The fixture home and what in it is real or synthesized are described on
// kirov3test's session constants.
const (
	cliSessionRel = kirov3test.CLISessionRel
	ideSessionRel = kirov3test.IDESessionRel
)

// rows reads a session's messages.jsonl as raw lines.
func rows(t *testing.T, sessionDir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(sessionDir, TranscriptFilename))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// writeRows replaces a session's messages.jsonl with lines.
func writeRows(t *testing.T, sessionDir string, lines []string) string {
	t.Helper()
	path := filepath.Join(sessionDir, TranscriptFilename)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// appendRows appends lines to a session's messages.jsonl.
func appendRows(t *testing.T, path string, lines []string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

// setStatus rewrites session.json's status field in place.
func setStatus(t *testing.T, sessionDir, status string) {
	t.Helper()
	path := filepath.Join(sessionDir, MetaFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["status"] = status
	out, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func tail(t *testing.T, tl *tailer.TranscriptTailer) *tailer.SessionMetrics {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("TailAndProcess: %v", err)
	}
	return m
}

// TestParser_RealSession_WorkingThenReady replays the real V3 rows in two
// passes, the way a live tail sees them: mid-turn the session is working,
// and turn_end settles it — including with session_start arriving after the
// turn_end, as it did on disk.
func TestParser_RealSession_WorkingThenReady(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), cliSessionRel)
	all := rows(t, dir)
	if len(all) != 8 {
		t.Fatalf("fixture has %d rows, want the real session's 8", len(all))
	}
	path := writeRows(t, dir, all[:3]) // user, turn_start, assistant
	tl := tailer.NewTranscriptTailer(path, &Parser{}, "kiro-ide")

	m := tail(t, tl)
	if m.LastEventType != "assistant_message" {
		t.Fatalf("mid-turn LastEventType = %q, want assistant_message (working)", m.LastEventType)
	}
	if m.LastAssistantText != "V3 storage probe complete" {
		t.Errorf("LastAssistantText = %q", m.LastAssistantText)
	}
	if m.FirstUserText != "Reply with exactly: V3 storage probe complete" {
		t.Errorf("FirstUserText = %q", m.FirstUserText)
	}

	appendRows(t, path, all[3:])
	m = tail(t, tl)
	if m.LastEventType != "turn_done" {
		t.Fatalf("after turn_end LastEventType = %q, want turn_done (ready)", m.LastEventType)
	}
	if m.LastCWD != "/tmp/kiro-v3-probe/cwd" {
		t.Errorf("LastCWD = %q, want session.json's workspacePaths[0]", m.LastCWD)
	}
}

// TestParser_TurnStart_IsWorking pins the row that opens a turn on its own:
// a pass that has read only user + turn_start must already be working.
func TestParser_TurnStart_IsWorking(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), cliSessionRel)
	path := writeRows(t, dir, rows(t, dir)[:2])
	m := tail(t, tailer.NewTranscriptTailer(path, &Parser{}, "kiro-ide"))
	if m.LastEventType != "turn_start" {
		t.Fatalf("LastEventType = %q, want turn_start", m.LastEventType)
	}
}

// TestParser_Metrics_ModelAndContext reads the model from session.json and
// the context fill from the session_metadata/contextUsage row (2.1326… in
// the real row) on the IDE-shaped session, whose session.json names a model.
func TestParser_Metrics_ModelAndContext(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	m := tail(t, tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide"))
	if m.ModelName != "qwen3-coder-next" {
		t.Errorf("ModelName = %q, want session.json's modelId", m.ModelName)
	}
	if math.Abs(m.ContextUtilization-2.1326000690460205) > 1e-9 {
		t.Errorf("ContextUtilization = %v, want the row's usagePercentage 2.1326…", m.ContextUtilization)
	}
	if m.PressureLevel != "safe" {
		t.Errorf("PressureLevel = %q, want safe", m.PressureLevel)
	}
	if m.TotalTokens != 0 || m.ContextWindow != 0 {
		t.Errorf("TotalTokens=%d ContextWindow=%d: Kiro reports neither, so neither may be invented",
			m.TotalTokens, m.ContextWindow)
	}
	if m.LastCWD != "/Users/user/project" {
		t.Errorf("LastCWD = %q", m.LastCWD)
	}
}

// TestParser_ContextWindow reads the window that Kiro 1.7.76 writes to
// session.json. Kiro names the model it belongs to, so one that names another
// model than the session's is not taken, and a session on "auto" has none.
func TestParser_ContextWindow(t *testing.T) {
	for _, tc := range []struct {
		name, meta string
		want       int64
	}{
		{"of the session's model", `{"modelId":"qwen3-coder-next","skillCatalogueContextWindow":{"modelId":"qwen3-coder-next","tokens":256000}}`, 256000},
		{"of another model", `{"modelId":"qwen3-coder-next","skillCatalogueContextWindow":{"modelId":"other","tokens":200000}}`, 0},
		{"auto", `{"modelId":"auto","skillCatalogueContextWindow":{"modelId":"auto"}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
			if err := os.WriteFile(filepath.Join(dir, MetaFilename), []byte(tc.meta), 0o644); err != nil {
				t.Fatal(err)
			}
			m := tail(t, tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide"))
			if m.ContextWindow != tc.want {
				t.Errorf("ContextWindow = %d, want %d", m.ContextWindow, tc.want)
			}
			if math.Abs(m.ContextUtilization-2.1326000690460205) > 1e-9 || m.TotalTokens != 0 {
				t.Errorf("ContextUtilization = %v, TotalTokens = %d; want the row's own percentage and no tokens", m.ContextUtilization, m.TotalTokens)
			}
		})
	}
}

// TestParser_UnknownRowsSkip pins that a row type this parser does not know
// never stops the tail or changes the state: the store has no row-level
// version, and a later Kiro will add row types. The same holds for an
// interaction row it cannot pair: a pending_interaction without a toolCallId
// (never seen), and an interaction_resolved naming no open prompt (as after
// a turn_end closed it, or after a restart that resumed mid-wait).
func TestParser_UnknownRowsSkip(t *testing.T) {
	for _, raw := range []string{
		`{"id":"x","timestamp":"2026-11-30T21:07:19.718Z","payload":{"type":"pending_interaction","interactionType":"tool_approval"}}`,
		`{"id":"x","timestamp":"2026-11-30T21:07:22.065Z","payload":{"type":"interaction_resolved","toolCallId":"run_command_never_opened","outcome":"selected","selectedOption":"accept"}}`,
		`{"id":"x","timestamp":"2026-07-15T16:45:55.898Z","payload":{"type":"tool_use_future","name":"x"}}`,
		`{"id":"x","timestamp":"2026-07-15T16:45:55.898Z"}`,
		`{"id":"x","timestamp":"2026-07-15T16:45:55.898Z","payload":"not an object"}`,
	} {
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		if ev := (&Parser{}).ParseLine(row); ev == nil || !ev.Skip {
			t.Errorf("ParseLine(%s) = %+v, want a skipped event", raw, ev)
		}
	}
}

// TestParser_WaitingFromSessionStatus — SYNTHESIZED, UNPROVEN upstream: the
// waiting_on_user status is read from the 1.5.49 bundle's schema and has never
// been seen on disk. It pins what the parser does with it: a session whose
// session.json says waiting_on_user is waiting after a backfill (the user row
// must not open the request, or the tailer wipes it in the same call), and a
// status change alone — no new row — releases it through IdleFlush.
func TestParser_WaitingFromSessionStatus(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	setStatus(t, dir, StatusWaitingOnUser)
	tl := tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide")

	if m := tail(t, tl); !m.TranscriptPermissionPending {
		t.Fatal("status waiting_on_user did not leave the session waiting after a backfill")
	}

	setStatus(t, dir, StatusIdle)
	m := tail(t, tl)
	if m.TranscriptPermissionPending {
		t.Fatal("status idle with no new row did not release the waiting session")
	}
	// The turn had ended (turn_end) before the release: releasing must not
	// leave a non-boundary event type behind, or the classifier reads a
	// finished turn as working.
	if m.LastEventType != "turn_done" {
		t.Fatalf("after releasing a finished turn LastEventType = %q, want turn_done", m.LastEventType)
	}

	setStatus(t, dir, StatusWaitingOnUser)
	if m := tail(t, tl); !m.TranscriptPermissionPending {
		t.Fatal("status waiting_on_user with no new row did not make the session waiting")
	}
}

// TestParser_UnreadableSessionJSON_KeepsWaiting: session.json is rewritten in
// place, so a read can catch it half-written. An unparseable file is no
// information, not "not waiting" — it must not release an open prompt.
func TestParser_UnreadableSessionJSON_KeepsWaiting(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	setStatus(t, dir, StatusWaitingOnUser)
	tl := tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide")
	if m := tail(t, tl); !m.TranscriptPermissionPending {
		t.Fatal("status waiting_on_user did not leave the session waiting")
	}
	if err := os.WriteFile(filepath.Join(dir, MetaFilename), []byte(`{"id":"sess_5e1f`), 0o644); err != nil {
		t.Fatal(err)
	}
	if m := tail(t, tl); !m.TranscriptPermissionPending {
		t.Fatal("a half-written session.json released the waiting session")
	}
}

// TestParser_FailedStatus_SurvivesMultiTurnBackfill: the tailer clears an
// unknown-phase error on every later user row, so a session whose
// session.json says failed must still read failed after a backfill of more
// than one turn — the status is the session's current one, not turn 1's.
func TestParser_FailedStatus_SurvivesMultiTurnBackfill(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	turn := rows(t, dir)
	second := make([]string, 0, 4)
	for _, r := range turn[:3] { // user, turn_start, assistant
		second = append(second, strings.ReplaceAll(r, "2026-07-15T16:45:5", "2026-07-15T16:46:5"))
	}
	second = append(second, strings.ReplaceAll(turn[6], "2026-07-15T16:45:5", "2026-07-15T16:46:5")) // turn_end
	writeRows(t, dir, append(turn, second...))
	setStatus(t, dir, StatusFailed)
	m := tail(t, tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide"))
	if m.SessionError == nil || m.SessionError.Class != "session_failed" {
		t.Fatalf("after a two-turn backfill SessionError = %+v, want class session_failed", m.SessionError)
	}
}

// TestParser_FailedStatus_WithoutNewRow: a status that turns failed after the
// turn's last row still reaches the session, through IdleFlush, and does not
// move the finished turn off turn_done.
func TestParser_FailedStatus_WithoutNewRow(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	tl := tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide")
	if m := tail(t, tl); m.SessionError != nil {
		t.Fatalf("idle session: SessionError = %+v, want none", m.SessionError)
	}
	setStatus(t, dir, StatusFailed)
	m := tail(t, tl)
	if m.SessionError == nil || m.SessionError.Class != "session_failed" {
		t.Fatalf("status failed with no new row: SessionError = %+v, want class session_failed", m.SessionError)
	}
	if m.LastEventType != "turn_done" {
		t.Fatalf("LastEventType = %q, want the finished turn's turn_done", m.LastEventType)
	}
}

// TestParser_FailedStatus_RaisesSessionError — status failed is read from
// the bundle's schema, not observed. It must reach the session as an error.
func TestParser_FailedStatus_RaisesSessionError(t *testing.T) {
	dir := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	setStatus(t, dir, StatusFailed)
	m := tail(t, tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide"))
	if m.SessionError == nil || m.SessionError.Class != "session_failed" {
		t.Fatalf("SessionError = %+v, want class session_failed", m.SessionError)
	}
}

// TestParser_NoPath_ReadsNothing pins the zero value: without an injected
// path the parser maps rows and reads no session.json.
func TestParser_NoPath_ReadsNothing(t *testing.T) {
	var row map[string]any
	_ = json.Unmarshal([]byte(`{"id":"x","timestamp":"2026-07-15T16:45:51.928Z","payload":{"type":"turn_start"}}`), &row)
	ev := (&Parser{}).ParseLine(row)
	if ev.EventType != "turn_start" {
		t.Fatalf("EventType = %q, want turn_start", ev.EventType)
	}
	if read := ev.ModelName + ev.CWD; read != "" {
		t.Fatalf("a parser with no path read session.json: ModelName=%q CWD=%q", ev.ModelName, ev.CWD)
	}
}

// TestMeta_ParentID pins the child rule: only createdReason subagent makes
// parentSessionId a parent. Field names from the 1.5.49 bundle's schema.
func TestMeta_ParentID(t *testing.T) {
	cases := []struct {
		m    *Meta
		want string
	}{
		{&Meta{ParentSessionID: "sess_p", CreatedReason: CreatedReasonSubagent}, "sess_p"},
		{&Meta{ParentSessionID: "sess_p", CreatedReason: "rewind"}, ""},
		{&Meta{ParentSessionID: "sess_p"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := c.m.ParentID(); got != c.want {
			t.Errorf("ParentID(%+v) = %q, want %q", c.m, got, c.want)
		}
	}
}
