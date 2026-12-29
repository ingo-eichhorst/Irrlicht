package replay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/agentwiring"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/application/replayengine"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/pkg/tailer"
	"irrlicht/tools/onboarding-factory/internal/shard"
)

// SynthesizeEventsFromTranscript builds a lifecycle event stream from a
// recording's transcript file (transcript.jsonl, transcript.jsonl.zstd, or
// transcript.md). Used
// by LoadEventsOrSynthesize when the recording predates the events.jsonl
// recorder — i.e. there is no daemon-produced sidecar to replay.
//
// This is the explicitly-degraded "no sidecar" path. For JSONL
// transcripts it drives core/application/replayengine — the SAME
// transcript→state-transition engine that produces the replay goldens —
// so the synthesized arc carries real waiting/permission semantics and
// can never diverge from what the daemon's classifier would assert.
// (The legacy path here fabricated a naive user→working / assistant→ready
// arc with no waiting state; issue #461 finding #1.)
//
// adapter is the canonical adapter name (e.g. "claude-code"); it selects
// the transcript parser. The aider markdown path keeps a coarse mtime
// approximation because aider transcripts carry no per-line timestamps.
//
// TranscriptNames are the transcript filenames a recording may carry, in
// PREFERENCE order. A recording with more than one format uses this order for
// deterministic diagnostics; internal/validate rejects that ambiguous shape.
//
// Exported because it is the catalog's rule rather than this function's: the
// replay gates' catalog walk pairs a sidecar with a transcript by exactly this
// list (cmd/replay/issue1517_pairing_test.go), and tools/replay-fixtures.sh
// walks it too, in a `find -name` its own test pins to this variable. Three
// hand-kept copies of the list is what #1517 was: the Go gates' copy said
// transcript.jsonl alone, so every aider recording was graded by the sweep and
// by no gate.
var TranscriptNames = []string{"transcript.jsonl", "transcript.jsonl.zstd", "transcript.md"}

// TranscriptPath returns the preferred transcript in dir, or an empty string
// when the directory is unsafe or contains no supported transcript format.
func TranscriptPath(dir string) string {
	if hasParentTraversal(dir) {
		return ""
	}
	for _, name := range TranscriptNames {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// Returns nil if no transcript is present at any expected name.
func SynthesizeEventsFromTranscript(scenarioDir, adapter string) []lifecycle.Event {
	if hasParentTraversal(scenarioDir) {
		return nil
	}
	for _, name := range TranscriptNames {
		path := filepath.Join(scenarioDir, name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if name == "transcript.md" {
			return synthesizeFromMarkdown(path)
		}
		return synthesizeViaEngine(path, adapter)
	}
	return nil
}

// synthesizeViaEngine replays a JSONL transcript through the shared
// classifier engine and maps its transitions to lifecycle events. The
// engine writes the transcript to a scratch file and tails it exactly as
// the daemon would, so claudecode / codex / pi / opencode all work via
// their real parser. Returns nil when the transcript yields no events.
func synthesizeViaEngine(path, adapter string) []lifecycle.Event {
	canonical, parser := resolveParser(adapter)
	res, err := replayengine.ReplayTranscript(path, replayengine.Options{
		Adapter:                    canonical,
		Parser:                     parser,
		DisableModelConfigFallback: true,
	})
	if err != nil || res == nil || len(res.Transitions) == 0 {
		return nil
	}

	sessionID := firstSessionID(path)
	if sessionID == "" {
		sessionID = "synthetic-" + filepath.Base(filepath.Dir(path))
	}

	var (
		out    []lifecycle.Event
		seq    int64 = 1
		prevTs       = res.FirstEventTime
	)
	emit := func(ts time.Time, kind lifecycle.Kind, prev, next, reason string) {
		clamped := clampMonotonic(ts, prevTs)
		out = append(out, lifecycle.Event{
			Seq: seq, Timestamp: clamped, Kind: kind,
			SessionID: sessionID, Adapter: canonical,
			PrevState: prev, NewState: next, Reason: reason,
			TranscriptPath: path,
		})
		seq++
		prevTs = clamped
	}

	emit(res.FirstEventTime, lifecycle.KindTranscriptNew, "", "", "")
	for _, t := range res.Transitions {
		emit(t.VirtualTime, lifecycle.KindStateTransition, t.PrevState, t.NewState, t.Reason)
	}
	emit(res.LastEventTime.Add(50*time.Millisecond), lifecycle.KindTranscriptRemoved, "", "", "")
	return out
}

// resolveParser maps a scenario's agent dir-slug to the canonical adapter
// name and its transcript parser, using the same shared parser map the
// daemon and viewer metrics collector use. Unknown/empty slugs fall back
// to Claude Code, matching the replay CLI's parserFor.
func resolveParser(adapter string) (string, tailer.TranscriptParser) {
	// "" is a pre-#319 recording with no adapter field. Every other column
	// that is not named after its adapter — claudecode, deepseek-harness, and
	// opencode-v2 (OpenCode 2.x, replayed by the opencode parser, #2109) —
	// goes through the one map, so an alias cannot fall silently to the
	// Claude Code parser below.
	canonical := shard.DaemonAdapterForSlug(adapter)
	if adapter == "" {
		canonical = claudecode.AdapterName
	}
	if f, ok := agentwiring.ParserFactories(agents.All())[canonical]; ok {
		return canonical, f()
	}
	return claudecode.AdapterName, &claudecode.Parser{}
}

// firstSessionID scans a JSONL transcript for the first session id it can
// find across the adapter-specific field names. Returns "" if none.
func firstSessionID(path string) string {
	if hasParentTraversal(path) {
		return ""
	}
	var found string
	err := replayengine.ScanTranscriptLines(path, func(line []byte) error {
		if found != "" {
			return nil
		}
		var raw map[string]any
		if err := json.Unmarshal(line, &raw); err != nil {
			return nil
		}
		if sid := extractLineSession(raw); sid != "" {
			found = sid
			return nil
		}
		if recordType, _ := raw["type"].(string); recordType == "session" {
			found, _ = raw["id"].(string)
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return found
}

// extractLineTime tries the two timestamp conventions we've seen:
// claudecode's RFC3339 `timestamp` and opencode's `_ts` unix-ms number.
func extractLineTime(raw map[string]any) (time.Time, bool) {
	if v, ok := raw["timestamp"].(string); ok && v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t, true
		}
	}
	if v, ok := raw["_ts"].(float64); ok {
		return time.UnixMilli(int64(v)).UTC(), true
	}
	if v, ok := raw["ts"].(string); ok && v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t, true
		}
	}
	for _, key := range []string{"time", "createdAt"} {
		if v, ok := raw[key].(float64); ok && v > 0 {
			return time.UnixMilli(int64(v)).UTC(), true
		}
	}
	return time.Time{}, false
}

// extractLineRole returns "user" / "assistant" / "" based on whichever
// adapter-specific role field is populated.
func extractLineRole(raw map[string]any) string {
	if role := conversationRole(raw["_role"]); role != "" {
		return role
	}
	if role := roleFromRecordType(raw); role != "" {
		return role
	}
	msg, _ := raw["message"].(map[string]any)
	return conversationRole(msg["role"])
}

// conversationRole returns v when it is one of the two roles a turn marker
// can have, and "" for anything else.
func conversationRole(v any) string {
	switch role, _ := v.(string); role {
	case "user", "assistant":
		return role
	}
	return ""
}

// roleFromRecordType reads the role off a line's type field. A "user/message"
// record counts as the user's only when its source is the user.
func roleFromRecordType(raw map[string]any) string {
	recordType, _ := raw["type"].(string)
	switch recordType {
	case "user/message":
		data, _ := raw["data"].(map[string]any)
		source, _ := data["source"].(map[string]any)
		if kind, _ := source["kind"].(string); kind == "user" {
			return "user"
		}
		return ""
	case "assistant/message":
		return "assistant"
	}
	return conversationRole(recordType)
}

// extractLineText returns the user-visible text content of a transcript
// line, or "" if none. Handles the three shapes we've seen:
//
//	opencode:   {"text": "..."}
//	claudecode: {"message": {"content": "..."}}                       (string)
//	claudecode: {"message": {"content": [{"type": "text", "text": "..."}, ...]}} (block array)
//
// For block arrays we concatenate the first two text blocks; tool_use
// and tool_result blocks are skipped so the lane shows the conversation
// the user actually wrote/read, not tool internals.
func extractLineText(raw map[string]any) string {
	if v, ok := raw["text"].(string); ok && v != "" {
		return v
	}
	if data, ok := raw["data"].(map[string]any); ok {
		if message, ok := data["message"].(map[string]any); ok {
			if content, ok := message["content"].([]any); ok {
				return extractTextFromBlocks(content)
			}
		}
		if content, ok := data["content"].([]any); ok {
			return extractTextFromBlocks(content)
		}
	}
	msg, ok := raw["message"].(map[string]any)
	if !ok {
		return ""
	}
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		return extractTextFromBlocks(c)
	}
	return ""
}

// extractTextFromBlocks concatenates the first two text blocks of a
// claudecode-style content array. tool_use and tool_result blocks are
// skipped so the lane shows the conversation the user actually wrote/read,
// not tool internals. Returns "" if there are no text blocks.
func extractTextFromBlocks(blocks []any) string {
	var parts []string
	for _, blk := range blocks {
		if len(parts) >= 2 {
			break
		}
		if s, ok := blockText(blk); ok {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// blockText returns the text of a single content block, and false if the
// block isn't a map, is a non-text block (tool_use/tool_result), or carries
// no text.
func blockText(blk any) (string, bool) {
	b, ok := blk.(map[string]any)
	if !ok {
		return "", false
	}
	if t, _ := b["type"].(string); t != "" && t != "text" {
		return "", false
	}
	s, _ := b["text"].(string)
	if s == "" {
		return "", false
	}
	return s, true
}

// extractLineSession picks up the session id from the various places
// adapters put it. Returns "" if none found (caller falls back to a
// synthetic id).
func extractLineSession(raw map[string]any) string {
	for _, key := range []string{"sessionId", "session_id"} {
		if v, ok := raw[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// synthesizeFromMarkdown handles aider's transcript.md. Aider lacks
// per-line JSON metadata, so we use the file's mtime range as a coarse
// approximation and emit one working→ready cycle.
func synthesizeFromMarkdown(path string) []lifecycle.Event {
	if hasParentTraversal(path) {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	end := st.ModTime()
	// Aider transcripts often span 30s–5min; without per-line ts we
	// guess a 60-second window so the user sees something animate.
	start := end.Add(-60 * time.Second)
	sessionID := "synthetic-" + filepath.Base(filepath.Dir(path))
	return []lifecycle.Event{
		{Seq: 1, Timestamp: start, Kind: lifecycle.KindTranscriptNew, SessionID: sessionID, Adapter: "aider", TranscriptPath: path},
		{Seq: 2, Timestamp: start.Add(100 * time.Millisecond), Kind: lifecycle.KindStateTransition, SessionID: sessionID, NewState: "ready", Reason: "synthetic"},
		{Seq: 3, Timestamp: start.Add(2 * time.Second), Kind: lifecycle.KindStateTransition, SessionID: sessionID, PrevState: "ready", NewState: "working", Reason: "synthetic user turn"},
		{Seq: 4, Timestamp: end.Add(-2 * time.Second), Kind: lifecycle.KindStateTransition, SessionID: sessionID, PrevState: "working", NewState: "ready", Reason: "synthetic assistant turn"},
		{Seq: 5, Timestamp: end, Kind: lifecycle.KindTranscriptRemoved, SessionID: sessionID},
	}
}

// hasParentTraversal reports whether p contains a literal ".." — the same
// check viewer.NewSafeArchiveName uses to reject path traversal on a single
// path segment, generalized here to the already-assembled directory/file
// paths (scenarioDir, and the transcript/turn/events paths built from it)
// this package's exported functions receive. Defense-in-depth: every real
// caller builds these paths via filepath.Join from an HTTP-validated
// agent/subtree/id or archive name (see the viewer's slugRE and
// SafeArchiveName), so a legitimate value here never contains ".." — but
// CodeQL's go/path-injection query doesn't connect that validation across
// the several function hops between the HTTP handler and this package, so
// each sink below gets its own local guard instead (same rationale as
// shard.sanitizePathComponent for single-segment values). A rejected value
// makes the caller fall through to the same "nothing found" result it
// already returns for an absent file, never a panic or a new error shape.
func hasParentTraversal(p string) bool {
	return strings.Contains(p, "..")
}

// openTaintGuarded is os.Open with the hasParentTraversal check folded in,
// collapsing what would otherwise be two separate early-return branches
// (traversal check, then the os.Open error check) in every caller into one.
func openTaintGuarded(path string) (*os.File, bool) {
	if hasParentTraversal(path) {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	return f, true
}

// clampMonotonic returns ts if ts > floor, else floor+1ms. Used inside
// synthesizeViaEngine to guarantee every event's timestamp strictly
// exceeds the last one — otherwise the state machine treats negative
// deltas as zero-wait and races through synthesized events.
func clampMonotonic(ts, floor time.Time) time.Time {
	if ts.After(floor) {
		return ts
	}
	return floor.Add(time.Millisecond)
}

// TurnMarker is one user prompt or assistant response, placed on the
// viewer's timeline track above the state band. Anchored to the same
// recording start the EventMarker stream uses so the lanes line up
// visually.
type TurnMarker struct {
	OffsetMs  int64  `json:"offset_ms"`
	Role      string `json:"role"` // "user" or "assistant"
	Text      string `json:"text,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// LoadTurnMarkers walks the scenario's transcript and emits one
// TurnMarker per user / assistant line. Offsets are computed against
// `anchor` (the EventMarker anchor) and clamped to >= 0 so a transcript
// line predating events[0] by a few ms still renders at position 0.
//
// Returns nil for transcripts without per-line timestamps (aider's
// transcript.md) and for transcripts with no user/assistant lines.
func LoadTurnMarkers(scenarioDir string, anchor time.Time) []TurnMarker {
	if hasParentTraversal(scenarioDir) {
		return nil
	}
	path := TranscriptPath(scenarioDir)
	if path == "" || strings.HasSuffix(path, ".md") {
		return nil
	}
	return loadTurnsFromJSONL(path, anchor)
}

const turnTextMax = 240

func loadTurnsFromJSONL(path string, anchor time.Time) []TurnMarker {
	if hasParentTraversal(path) {
		return nil
	}
	var out []TurnMarker
	var currentSessionID string
	err := replayengine.ScanTranscriptLines(path, func(line []byte) error {
		var raw map[string]any
		if err := json.Unmarshal(line, &raw); err != nil {
			return nil
		}
		if recordType, _ := raw["type"].(string); recordType == "session" {
			if id, _ := raw["id"].(string); id != "" {
				currentSessionID = id
			}
		}
		marker, ok := turnMarkerFromLine(raw, anchor)
		if !ok {
			return nil
		}
		if marker.SessionID == "" {
			marker.SessionID = currentSessionID
		}
		out = append(out, marker)
		return nil
	})
	if err != nil {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].OffsetMs < out[j].OffsetMs })
	return out
}

// turnMarkerFromLine builds the marker of one transcript line. It reports
// false for a line that is no user or assistant turn, or that carries no time
// or no text. SessionID is empty when the line itself names no session.
func turnMarkerFromLine(raw map[string]any, anchor time.Time) (TurnMarker, bool) {
	role := extractLineRole(raw)
	if role != "user" && role != "assistant" {
		return TurnMarker{}, false
	}
	ts, ok := extractLineTime(raw)
	if !ok {
		return TurnMarker{}, false
	}
	text := extractLineText(raw)
	if text == "" {
		return TurnMarker{}, false
	}
	return TurnMarker{
		OffsetMs:  max(ts.Sub(anchor).Milliseconds(), 0),
		Role:      role,
		Text:      truncateForTooltip(text, turnTextMax),
		SessionID: extractLineSession(raw),
	}, true
}

// truncateForTooltip caps text length and folds whitespace so a long
// multi-line prompt fits a single-line title attribute. Replaces both
// "\r\n" and "\n" with "↵ " so the user can still see paragraph breaks
// in the tooltip without it growing vertically.
func truncateForTooltip(s string, maxBytes int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\n", "↵ ")
	if len(s) > maxBytes {
		return s[:maxBytes-1] + "…"
	}
	return s
}

// LoadEventsOrSynthesize returns the daemon-recorded events.jsonl when it
// exists, otherwise synthesizes a degraded stream from the transcript.
//
// The returned degraded flag is true only for the synthesized case: there
// was no daemon-produced sidecar, so the timeline was reconstructed by
// replaying the transcript through the shared classifier engine. The UI
// surfaces this so a reconstructed arc is never mistaken for a recorded
// one. adapter is the scenario's agent dir-slug (selects the parser).
//
// scenarioDir is the directory containing events.jsonl / transcript.jsonl,
// transcript.jsonl.zstd, or transcript.md. Returns (nil, false, nil) if none exists.
func LoadEventsOrSynthesize(scenarioDir, adapter string) (events []lifecycle.Event, degraded bool, err error) {
	if hasParentTraversal(scenarioDir) {
		return nil, false, nil
	}
	eventsPath := filepath.Join(scenarioDir, "events.jsonl")
	if _, statErr := os.Stat(eventsPath); statErr == nil {
		ev, loadErr := LoadEvents(eventsPath)
		return ev, false, loadErr
	}
	if ev := SynthesizeEventsFromTranscript(scenarioDir, adapter); ev != nil {
		return ev, true, nil
	}
	return nil, false, nil
}
