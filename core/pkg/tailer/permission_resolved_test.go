package tailer

import (
	"os"
	"testing"
)

// permissionStubParser maps one-field rows onto the permission deltas a real
// parser emits: {"t":"req","id":X} opens prompt X, {"t":"res","id":X}
// resolves it by id, {"t":"user"} is a user row (ClearToolNames, no ids),
// {"t":"user-drain","id":X} is a user row that names X, and anything else is
// a plain assistant row.
type permissionStubParser struct{}

func (permissionStubParser) ParseLine(raw map[string]any) *ParsedEvent {
	id, _ := raw["id"].(string)
	switch raw["t"] {
	case "req":
		return &ParsedEvent{EventType: "permission_requested", PermissionRequestIDs: []string{id}}
	case "res":
		return &ParsedEvent{EventType: "permission_completed", PermissionResolvedIDs: []string{id}}
	case "user":
		return &ParsedEvent{EventType: "user_message", ClearToolNames: true}
	case "user-drain":
		// A user row that names the prompts it supersedes (junie's
		// parseUserPrompt drains its open input requests this way).
		return &ParsedEvent{EventType: "user_message", ClearToolNames: true, PermissionResolvedIDs: []string{id}}
	default:
		return &ParsedEvent{EventType: "assistant_message"}
	}
}

type permRow = map[string]any

// permState is what one pass must report.
type permState struct{ pending, resolved bool }

// TestTailAndProcess_TranscriptPermissionResolvedThisPass pins what the flag
// the detector's waiting-exit gate reads (#2205) means: this pass read a
// resolution naming a prompt that was open when the resolution was read. Each
// step appends rows and runs one pass; the flag must describe that pass alone.
func TestTailAndProcess_TranscriptPermissionResolvedThisPass(t *testing.T) {
	path := writeTranscriptLines(t, nil)
	tl := NewTranscriptTailer(path, permissionStubParser{}, "stub")

	steps := []struct {
		name string
		rows []permRow
		want permState
	}{
		{"a prompt opens", []permRow{{"t": "req", "id": "a"}}, permState{true, false}},
		{"its resolution is read", []permRow{{"t": "res", "id": "a"}}, permState{false, true}},
		{"a pass with no resolution after it", []permRow{{"t": "say"}}, permState{false, false}},
		{"a pass with no new rows", nil, permState{false, false}},
		{"a resolution naming no open prompt", []permRow{{"t": "res", "id": "a"}}, permState{false, false}},
		{"a user row clears a prompt without naming it", []permRow{{"t": "req", "id": "b"}, {"t": "user"}}, permState{false, false}},
		{"a user row names the prompt it supersedes", []permRow{{"t": "req", "id": "e"}, {"t": "user-drain", "id": "e"}}, permState{false, true}},
		{"one of two prompts answered", []permRow{{"t": "req", "id": "c"}, {"t": "req", "id": "d"}, {"t": "res", "id": "c"}}, permState{true, true}},
	}
	for _, s := range steps {
		for _, r := range s.rows {
			appendTranscriptLine(t, path, r)
		}
		assertPermissionPass(t, tl, s.name, s.want)
	}

	// A rewrite shorter than what was read is a rotation: the tailer drops its
	// open prompts without marking anything, then re-reads from byte 0. An
	// answered pair in the re-read is read again and marks that pass, even
	// though prompt d, the one left open, was dropped rather than answered.
	if err := os.WriteFile(path, []byte(`{"t":"req","id":"r"}`+"\n"+`{"t":"res","id":"r"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertPermissionPass(t, tl, "a rotation re-reads an answered pair", permState{pending: false, resolved: true})
}

func assertPermissionPass(t *testing.T, tl *TranscriptTailer, step string, want permState) {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("%s: TailAndProcess: %v", step, err)
	}
	if got := (permState{m.TranscriptPermissionPending, m.TranscriptPermissionResolvedThisPass}); got != want {
		t.Errorf("%s: TranscriptPermissionPending=%v TranscriptPermissionResolvedThisPass=%v, want %v/%v",
			step, got.pending, got.resolved, want.pending, want.resolved)
	}
}
