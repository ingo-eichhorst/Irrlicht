package kirov3

import (
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/pkg/tailer"
)

// Fixtures under testdata/kirohome are laid out as a Kiro home directory.
// Public repository, so every local path was replaced and the 11.8k-character
// session_start system prompt was trimmed to its first sentence.
//
//   - sessions/03a978027c5dc65f/sess_2ddd0b2b-…: REAL. The only V3 session
//     ever observed with rows, written by `kiro-cli --v3` on 2026-07-15
//     (8 rows: user, turn_start, assistant, session_metadata,
//     usage_summary, session_event, turn_end, session_start).
//   - sessions/f54c48de88ec6a0d/sess_cb09459b-…: REAL. A session Kiro IDE
//     1.5.49 created on launch (2026-11-30): session.json, no messages.jsonl.
//   - session-leases/sess_cb09459b-….lease: REAL. The lease Kiro IDE held
//     for that session while it ran; token and host id redacted.
//   - sessions/f54c48de88ec6a0d/sess_5e1f0513-…: SYNTHESIZED. No IDE chat
//     has been observed (no Kiro sign-in). The real CLI rows re-keyed to a
//     new id, with the IDE system-prompt sentence from the 1.5.49 extension
//     bundle; its session.json carries a "_fixture" note saying so.
//
// The workspace-hash directory names are sha256(workspace path)[:16] of the
// replacement paths, the rule checked against both real directories.
const (
	cliSessionRel   = "sessions/03a978027c5dc65f/sess_2ddd0b2b-37be-451c-b05a-d0d64be12d6c"
	emptySessionRel = "sessions/f54c48de88ec6a0d/sess_cb09459b-195e-44f1-9272-7e3a8139e06f"
	ideSessionRel   = "sessions/f54c48de88ec6a0d/sess_5e1f0513-0000-4000-8000-000000000513"
)

// kiroHome copies testdata/kirohome into a temp dir, so a test can add or
// rewrite files, and returns its path.
func kiroHome(t *testing.T) string {
	t.Helper()
	src := filepath.Join("testdata", "kirohome")
	dst := t.TempDir()
	copied := 0
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		copied++
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	if copied < 6 {
		t.Fatalf("copied %d fixture files, want at least 6; the fixture tree is missing", copied)
	}
	return dst
}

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
	dir := filepath.Join(kiroHome(t), cliSessionRel)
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
	dir := filepath.Join(kiroHome(t), cliSessionRel)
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
	dir := filepath.Join(kiroHome(t), ideSessionRel)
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

// TestParser_UnknownRowsSkip pins that a row type this parser does not know
// never stops the tail or changes the state: the store has no row-level
// version, and a later Kiro will add row types.
func TestParser_UnknownRowsSkip(t *testing.T) {
	for _, raw := range []string{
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
	dir := filepath.Join(kiroHome(t), ideSessionRel)
	setStatus(t, dir, StatusWaitingOnUser)
	tl := tailer.NewTranscriptTailer(filepath.Join(dir, TranscriptFilename), &Parser{}, "kiro-ide")

	if m := tail(t, tl); !m.TranscriptPermissionPending {
		t.Fatal("status waiting_on_user did not leave the session waiting after a backfill")
	}

	setStatus(t, dir, StatusIdle)
	if m := tail(t, tl); m.TranscriptPermissionPending {
		t.Fatal("status idle with no new row did not release the waiting session")
	}

	setStatus(t, dir, StatusWaitingOnUser)
	if m := tail(t, tl); !m.TranscriptPermissionPending {
		t.Fatal("status waiting_on_user with no new row did not make the session waiting")
	}
}

// TestParser_FailedStatus_RaisesSessionError — status failed is read from
// the bundle's schema, not observed. It must reach the session as an error
// once, through a skipped bookkeeping row too.
func TestParser_FailedStatus_RaisesSessionError(t *testing.T) {
	dir := filepath.Join(kiroHome(t), ideSessionRel)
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
	if ev.EventType != "turn_start" || ev.ModelName != "" || ev.CWD != "" {
		t.Fatalf("ParseLine = %+v", ev)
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
