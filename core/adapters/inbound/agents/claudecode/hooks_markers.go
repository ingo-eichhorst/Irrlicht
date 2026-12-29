package claudecode

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/outbound"
)

// MarkerTarget is the narrow interface for hook-carried task-estimate
// markers (#604) — the same method shape as the MetricsCollector port, so
// the metrics adapter satisfies it directly (mirrors RateLimitIngester in
// statusline.go). Nil disables the scan (tests).
type MarkerTarget interface {
	IngestTaskEstimate(transcriptPath string, est *session.TaskEstimate)
	IngestTaskSummary(transcriptPath, text string, observedAt int64)
}

// scanToolInput walks the decoded tool_input once, scanning every string value
// for both an in-band task-estimate marker (#604) and a task-summary marker
// (#738) — they share the same carrier (e.g. a Bash description), so a single
// walk picks up both, and they reach the daemon even when the transcript drops
// the surrounding prose. The raw JSON can't be scanned directly: inside a JSON
// string the marker's quotes are escaped (\"marker\") and the captured comment
// body would not unmarshal. Tool inputs are small, shallow objects — the walk
// recurses into nested objects/arrays for completeness. Latest valid of each
// wins, matching the transcript scan.
func scanToolInput(raw json.RawMessage, observedAt time.Time) (*tailer.TaskEstimate, *tailer.TaskSummary, *tailer.TaskQuestion) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	// Fast reject before decoding. The comment opener survives JSON string
	// escaping (a backslash-quote doesn't touch "<!--"), but HTML-escaping
	// encoders write "<" as a unicode escape — Go's json.Marshal does,
	// Claude Code's JSON.stringify doesn't. Accept both encodings; the
	// raw-string needle below is the escaped opener byte-for-byte.
	htmlEscapedOpener := `\u003c!--`
	if s := string(raw); !strings.Contains(s, "<!--") && !strings.Contains(s, htmlEscapedOpener) {
		return nil, nil, nil
	}
	var decoded interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, nil, nil
	}
	return scanValueForMarkers(decoded, observedAt)
}

// scanValueForMarkers walks a decoded JSON value, scanning every string for
// task-estimate, task-summary and task-question markers; latest valid of each
// wins. Shared by the PostToolUse hook (scanToolInput) and the transcript
// parser so a marker emitted inside a tool input — e.g. the Bash `description`
// carrier (#617) — is found by both the live hook and the transcript/replay
// path. The per-string fast-reject lives inside the Scan* functions.
func scanValueForMarkers(v interface{}, observedAt time.Time) (*tailer.TaskEstimate, *tailer.TaskSummary, *tailer.TaskQuestion) {
	var est *tailer.TaskEstimate
	var sum *tailer.TaskSummary
	var q *tailer.TaskQuestion
	walkMarkerValue(v, observedAt, &est, &sum, &q)
	return est, sum, q
}

// walkMarkerValue is the recursive walk behind scanValueForMarkers, pulled out
// of the closure it used to be so the switch/loops below aren't scored as
// nested inside an enclosing function literal. est/sum/q are accumulated by
// pointer since the walk must propagate a find back up through recursive
// map/slice traversal; latest valid of each wins, matching the transcript scan.
func walkMarkerValue(v interface{}, observedAt time.Time, est **tailer.TaskEstimate, sum **tailer.TaskSummary, q **tailer.TaskQuestion) {
	switch val := v.(type) {
	case string:
		if found := tailer.ScanTaskEstimate(val, observedAt); found != nil {
			*est = found // latest valid wins, matching the transcript scan
		}
		if found := tailer.ScanTaskSummary(val, observedAt); found != nil {
			*sum = found
		}
		if found := tailer.ScanTaskQuestion(val, observedAt); found != nil {
			*q = found
		}
	case map[string]interface{}:
		for _, child := range val {
			walkMarkerValue(child, observedAt, est, sum, q)
		}
	case []interface{}:
		for _, child := range val {
			walkMarkerValue(child, observedAt, est, sum, q)
		}
	}
}

// scanAndIngestMarkers scans a PreToolUse payload's tool input for
// task-estimate (#604) and task-summary (#738) markers and forwards any found
// to markers. The question marker rides end-of-turn assistant prose, not a
// tool-input carrier, so the hook path (tool inputs only) drops it (#759):
// the transcript text-block scan delivers it, and the deterministic
// compactor covers the no-marker case regardless.
func scanAndIngestMarkers(markers MarkerTarget, log outbound.Logger, sessionID string, payload hookPayload) {
	est, sum, _ := scanToolInput(payload.ToolInput, time.Now())
	if est != nil {
		log.LogInfo(logComponentHookReceiver, sessionID,
			fmt.Sprintf("task-estimate marker via %s tool input: %d/%d", payload.ToolName, est.CompletedRounds, est.TotalRounds))
		markers.IngestTaskEstimate(payload.TranscriptPath, &session.TaskEstimate{
			TotalRounds:     est.TotalRounds,
			CompletedRounds: est.CompletedRounds,
			Risk:            est.Risk,
			Confidence:      est.Confidence,
			UpdatedAt:       est.ObservedAt,
		})
	}
	if sum != nil {
		log.LogInfo(logComponentHookReceiver, sessionID,
			fmt.Sprintf("task-summary marker via %s tool input", payload.ToolName))
		markers.IngestTaskSummary(payload.TranscriptPath, sum.Text, sum.ObservedAt)
	}
}
