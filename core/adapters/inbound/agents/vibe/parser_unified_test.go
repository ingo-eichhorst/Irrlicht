package vibe

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"irrlicht/core/pkg/tailer"
)

// Shapes the 3.1.5 capture did not exercise, built from the record and
// envelope models in the 3.1.5 wheel (mistralai_vibe_local_harness,
// source-read, never executed): vibe/_storage.py's journal records and
// session_protocol.py's public session state. The envelope's keys are
// camelCase on disk (measured), so these are too.

// record builds one journal line of the given type and payload.
func record(t *testing.T, typ string, payload any) map[string]any {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"recovery_journal_record_version": 1,
		"sequence":                        1,
		"type":                            typ,
		"payload":                         payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

// envelope is a set_envelope state with the given session status and latest
// turn.
func envelope(status, latestTurn map[string]any) map[string]any {
	return map[string]any{
		"activeCallbacks": []any{},
		"latestTurn":      latestTurn,
		"session": map[string]any{
			"createdAt": 1795962606346,
			"updatedAt": 1795962700000,
			"status":    status,
			"tokenUsage": map[string]any{
				"inputTokens": 100, "outputTokens": 10, "totalTokens": 110, "cachedInputTokens": 40,
			},
			"contextUsage": map[string]any{"totalTokens": 90},
		},
	}
}

// delta is a projection_delta payload holding the given ops.
func delta(ops ...map[string]any) map[string]any {
	return map[string]any{"watermark": 1, "delta": ops}
}

func setEnvelope(state map[string]any) map[string]any {
	return map[string]any{"op": "set_envelope", "state": state}
}

func effectEntry(op, id, status string) map[string]any {
	return map[string]any{"op": op, "entry": map[string]any{
		"type": "effect", "id": id, "generationStatus": status,
		"detail": map[string]any{"kind": "tool", "toolName": "file_system.bash"},
	}}
}

func parse(p *Parser, raw map[string]any) *tailer.ParsedEvent { return p.ParseLine(raw) }

// Source-read (session_protocol.py BlockedSessionStatus): a blocked session
// names the callback it waits on. Not seen in the 3.1.5 journal, which keeps
// the session running and writes callback_registered instead, but it is the
// same wait, so it opens the same prompt.
func TestUnifiedParser_BlockedStatusOpensThePrompt(t *testing.T) {
	ev := parse(&Parser{}, record(t, "projection_delta", delta(setEnvelope(envelope(
		map[string]any{"type": "blocked", "activeTurnId": "turn-1", "callbackId": "cb-1", "callbackKind": "approval"},
		map[string]any{"id": "turn-1", "status": "in_progress"},
	)))))
	if ev.Skip || !slices.Equal(ev.PermissionRequestIDs, []string{"cb-1"}) {
		t.Fatalf("blocked envelope → skip %v, requests %v; want the prompt cb-1 open", ev.Skip, ev.PermissionRequestIDs)
	}
}

// Source-read (_storage.py CallbackRegisteredPayloadV1 and session_protocol.py
// PublicCallbackKind = approval | user_input): a question to the user
// (_session.py registers it as "user_input") waits like an approval. Any
// other kind is not a public wait — BlockedSessionStatus's docstring says a
// private client tool or hook keeps the session running — so it opens nothing.
func TestUnifiedParser_CallbackKinds(t *testing.T) {
	for kind, wantOpen := range map[string]bool{"approval": true, "user_input": true, "client_tool": false} {
		t.Run(kind, func(t *testing.T) {
			ev := parse(&Parser{}, record(t, "callback_registered", map[string]any{
				"callback_id": "cb-" + kind, "kind": kind, "routing": map[string]any{"createdAt": 1795962646677},
			}))
			if open := len(ev.PermissionRequestIDs) == 1; open != wantOpen {
				t.Fatalf("callback kind %q → requests %v, want open=%v", kind, ev.PermissionRequestIDs, wantOpen)
			}
		})
	}
}

// Source-read (session_protocol.py FailedSessionStatus, FailedPublicTurn): a
// failed session, or an idle session whose latest turn failed, ends the turn
// with a terminal session error; an archived session just ends it.
func TestUnifiedParser_FailureEndsTheTurnWithAnError(t *testing.T) {
	cases := []struct {
		name      string
		status    map[string]any
		turn      map[string]any
		wantError bool
	}{
		{"session failed", map[string]any{"type": "failed", "message": "provider unreachable"},
			map[string]any{"id": "t", "status": "in_progress"}, true},
		{"turn failed", map[string]any{"type": "idle"},
			map[string]any{"id": "t", "status": "failed", "error": map[string]any{"message": "rate limited", "code": "rate_limit"}}, true},
		{"archived", map[string]any{"type": "archived"}, map[string]any{"id": "t", "status": "completed"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := parse(&Parser{}, record(t, "projection_delta", delta(setEnvelope(envelope(tc.status, tc.turn)))))
			if ev.EventType != "turn_done" {
				t.Fatalf("EventType = %q, want turn_done", ev.EventType)
			}
			if got := ev.SessionError != nil; got != tc.wantError {
				t.Fatalf("SessionError = %+v, want present=%v", ev.SessionError, tc.wantError)
			}
			notTerminal := tc.wantError && (ev.SessionError.Phase != tailer.ErrorPhaseTerminal || ev.SessionError.Message == "")
			if notTerminal {
				t.Fatalf("SessionError = %+v, want a terminal error with a message", ev.SessionError)
			}
		})
	}
}

// Source-read (_storage.py ProjectionAdvancedPayloadV1): projection_advanced
// carries the whole public state as `snapshot`, which is read like an
// envelope.
func TestUnifiedParser_ProjectionAdvancedIsAnEnvelope(t *testing.T) {
	ev := parse(&Parser{}, record(t, "projection_advanced", map[string]any{
		"watermark": 1,
		"snapshot":  envelope(map[string]any{"type": "idle"}, map[string]any{"id": "t", "status": "completed"}),
	}))
	if ev.EventType != "turn_done" {
		t.Fatalf("EventType = %q, want turn_done", ev.EventType)
	}
	if ev.Contribution == nil || ev.Contribution.Usage.Total() != 110 {
		t.Fatalf("Contribution = %+v, want the snapshot's 110 tokens", ev.Contribution)
	}
}

// Assumed, not measured (#2188): a deny, cancel_turn, or an interrupt during a
// tool or a prompt were not captured, so it is not known whether Vibe always
// settles the tool effect and resolves the callback before the session goes
// idle. The idle envelope itself lists no active callbacks (measured), and the
// session it describes is waiting on nothing, so at the turn end neither stays
// open — observed on the tailer's metrics, the subject: the tailer sweeps the
// open tool at turn_done, and the parser releases the prompt, which the
// tailer would otherwise keep until the next user message.
func TestUnifiedParser_TurnEndClosesWhatIsStillOpen(t *testing.T) {
	running := envelope(map[string]any{"type": "running", "activeTurnId": "t"}, map[string]any{"id": "t", "status": "in_progress"})
	idle := envelope(map[string]any{"type": "idle"}, map[string]any{"id": "t", "status": "interrupted"})
	path := filepath.Join(unifiedSession(t), "0000000000000001.jsonl")
	tl := tailer.NewTranscriptTailer(path, &Parser{}, AdapterName)

	appendLines(t, path,
		recordLine(t, "projection_delta", delta(effectEntry("append_entry", "effect-1", "in_progress"), setEnvelope(running))),
		recordLine(t, "callback_registered", map[string]any{"callback_id": "cb-1", "kind": "approval", "routing": map[string]any{}}))
	if m := tail(t, tl); !m.HasOpenToolCall || !m.TranscriptPermissionPending {
		t.Fatalf("before the turn end: tool open %v, prompt open %v, want both open", m.HasOpenToolCall, m.TranscriptPermissionPending)
	}

	appendLines(t, path, recordLine(t, "projection_delta", delta(setEnvelope(idle))))
	m := tail(t, tl)
	if m.LastEventType != "turn_done" {
		t.Fatalf("LastEventType = %q, want turn_done", m.LastEventType)
	}
	if m.HasOpenToolCall {
		t.Errorf("tool still open after the idle envelope, want the open effect-1 closed")
	}
	if m.TranscriptPermissionPending {
		t.Errorf("prompt still open after the idle envelope, want the open cb-1 released")
	}
}

// An answer that ends on a question sets the waiting cue the classifier
// routes a finished turn to waiting by, from the answer's full text.
func TestUnifiedParser_QuestionAnswerSetsTheWaitingCue(t *testing.T) {
	answer := map[string]any{"op": "append_entry", "entry": map[string]any{
		"type": "message", "role": "assistant", "id": "assistant-1",
		"content": []any{map[string]any{"type": "text", "text": "I can do that two ways. Which one do you want?"}},
	}}
	idle := envelope(map[string]any{"type": "idle"}, map[string]any{"id": "t", "status": "completed"})
	ev := parse(&Parser{}, record(t, "projection_delta", delta(answer, setEnvelope(idle))))
	waitingTurnEnd := ev.EventType == "turn_done" && ev.PendingWaitingCue && ev.AssistantText != ""
	if !waitingTurnEnd {
		t.Fatalf("EventType %q, waiting cue %v, text %q; want a turn end carrying the question as a waiting cue",
			ev.EventType, ev.PendingWaitingCue, ev.AssistantText)
	}
}

// Source-read (_storage.py ProjectionDeltaPayloadV1 makes no op mandatory):
// a projection_delta without a set_envelope is not seen in 3.1.5, where all 25
// carried one. Its entries still count — the user's prompt starts a turn, a
// tool effect is activity — and a delta with nothing in it is skipped.
func TestUnifiedParser_DeltaWithoutEnvelope(t *testing.T) {
	user := map[string]any{"op": "append_entry", "entry": map[string]any{
		"type": "message", "role": "user", "content": []any{map[string]any{"type": "text", "text": "go"}},
	}}
	cases := []struct {
		name string
		ops  []map[string]any
		want string
	}{
		{"user prompt", []map[string]any{user}, "user_message"},
		{"tool effect", []map[string]any{effectEntry("append_entry", "effect-1", "in_progress")}, "assistant_message"},
		{"nothing", []map[string]any{{"op": "remove_entry", "id": "x"}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := parse(&Parser{}, record(t, "projection_delta", delta(tc.ops...)))
			if ev.EventType != tc.want || ev.Skip != (tc.want == "") {
				t.Fatalf("EventType %q skip %v, want %q", ev.EventType, ev.Skip, tc.want)
			}
		})
	}
}

// recordLine is record's JSON line, newline-terminated.
func recordLine(t *testing.T, typ string, payload any) string {
	t.Helper()
	b, err := json.Marshal(record(t, typ, payload))
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// Lock (#2188): the 2.x messages.jsonl shape still parses as before — the
// format is chosen by the line's shape, so a role line never reaches the 3.x
// path and a journal record never reaches the 2.x one.
func TestParser_FormatChosenByLineShape(t *testing.T) {
	legacy := parse(&Parser{}, map[string]any{"role": "assistant", "content": "done"})
	if legacy.EventType != "turn_done" {
		t.Errorf("2.x terminal assistant line → %q, want turn_done", legacy.EventType)
	}
	journal := parse(&Parser{}, record(t, "receipt_succeeded", map[string]any{"client_command_id": "c", "response": map[string]any{}}))
	if !journal.Skip {
		t.Errorf("3.x receipt_succeeded → %+v, want skipped", journal)
	}
	path := filepath.Join(t.TempDir(), transcriptFilename)
	p := &Parser{}
	p.SetTranscriptPath(path)
	if got := sidecarPath(path); got != filepath.Join(filepath.Dir(path), "meta.json") {
		t.Errorf("2.x sidecar = %q, want meta.json beside messages.jsonl", got)
	}
}

// Red-first (#2188): a 3.x segment's meta.json is the session folder's, two
// levels above the segment, not a sibling of it.
func TestSidecarPath_UnifiedSegment(t *testing.T) {
	if got, want := sidecarPath(fixtureSegment(seg1)), filepath.Join(fixtureSessionDir(), "meta.json"); got != want {
		t.Fatalf("sidecarPath(segment) = %q, want %q", got, want)
	}
	if got := cwdFromSidecar(fixtureSegment(seg1)); got != fixtureCWD {
		t.Fatalf("cwdFromSidecar(segment) = %q, want %q (PID discovery's fallback)", got, fixtureCWD)
	}
}
