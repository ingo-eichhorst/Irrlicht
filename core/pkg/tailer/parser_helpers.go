package tailer

import (
	"regexp"
	"strings"
	"time"
)

// --- Shared helpers used by multiple parsers ---

// isUserEventType reports whether a ParsedEvent.EventType represents a user
// turn across any of the supported transcript formats.
func isUserEventType(eventType string) bool {
	switch eventType {
	case "user", "user_message", "user_input":
		return true
	}
	return false
}

// Normalized Claude model names referenced more than once by
// NormalizeModelName below (as both an alias target and a switch case).
const (
	modelClaudeOpus41   = "claude-opus-4-1"
	modelClaudeSonnet46 = "claude-sonnet-4-6"
	modelClaudeHaiku45  = "claude-haiku-4-5"
)

// NormalizeModelName normalizes model names by removing date suffixes, extended
// context markers, and handling aliases. Exported for use by adapter parsers.
func NormalizeModelName(rawModel string) string {
	if rawModel == "" {
		return ""
	}

	// Strip extended context suffix (e.g. "claude-opus-4-6[1m]")
	rawModel = strings.TrimSuffix(rawModel, "[1m]")

	// Handle common aliases first
	aliases := map[string]string{
		"opusplan": modelClaudeOpus41,
		"sonnet":   modelClaudeSonnet46,
		"haiku":    modelClaudeHaiku45,
	}
	if normalized, exists := aliases[rawModel]; exists {
		return normalized
	}

	// Remove date suffixes (e.g., "claude-opus-4-6-20250715" -> "claude-opus-4-6")
	datePattern := regexp.MustCompile(`-\d{8}$`)
	normalized := datePattern.ReplaceAllString(rawModel, "")

	// Match most-specific patterns first (longer model IDs before shorter)
	switch {
	case strings.Contains(normalized, "claude-opus-4-6"):
		return "claude-opus-4-6"
	case strings.Contains(normalized, modelClaudeSonnet46):
		return modelClaudeSonnet46
	case strings.Contains(normalized, "claude-sonnet-4-5"):
		return "claude-sonnet-4-5"
	case strings.Contains(normalized, modelClaudeHaiku45):
		return modelClaudeHaiku45
	case strings.Contains(normalized, modelClaudeOpus41):
		return modelClaudeOpus41
	case strings.Contains(normalized, "claude-sonnet-4"):
		return "claude-4-sonnet"
	case strings.Contains(normalized, "claude-3.5-sonnet"):
		return "claude-3.5-sonnet"
	case strings.Contains(normalized, "claude-3.5-haiku"):
		return "claude-3.5-haiku"
	}
	return normalized
}

// ExtractAssistantText extracts the assistant message's text blocks, truncated
// to ~200 runes for waiting-state display. It is the display form of
// ExtractAssistantFullText.
func ExtractAssistantText(raw map[string]interface{}) string {
	return TruncateAssistantText(ExtractAssistantFullText(raw))
}

// ExtractAssistantFullText concatenates the text blocks of an assistant message
// WITHOUT the ~200-rune display truncation ExtractAssistantText applies. Checks
// both Claude Code (message.content[].text) and Codex (content[].text /
// content[].output_text) formats. The prose waiting-state heuristics need the
// full text so a cue or question sitting before the trailing 200 runes is still
// visible; the truncated form is display-only. See issue #1150.
func ExtractAssistantFullText(raw map[string]interface{}) string {
	var parts []string

	// Claude Code: message.content[]
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if arr, ok := msg["content"].([]interface{}); ok {
			collectAssistantTextBlocks(arr, &parts)
		}
	}
	// Codex: top-level content[]
	if arr, ok := raw["content"].([]interface{}); ok {
		collectAssistantTextBlocks(arr, &parts)
	}

	return strings.Join(parts, " ")
}

// collectAssistantTextBlocks appends the text of each "text"/"output_text"
// content block in arr to *parts, in order. Shared by both content sources
// ExtractAssistantText scans (Claude Code's message.content[] and Codex's
// top-level content[]).
func collectAssistantTextBlocks(arr []interface{}, parts *[]string) {
	for _, item := range arr {
		if block, ok := item.(map[string]interface{}); ok {
			bt := block["type"]
			if bt == "text" || bt == "output_text" {
				if text, ok := block["text"].(string); ok && text != "" {
					*parts = append(*parts, text)
				}
			}
		}
	}
}

// ExtractUserText extracts the prose of a genuine user prompt from a parsed
// line, handling the common transcript shapes: a plain string content
// (message.content or top-level content) or an array of text blocks. It
// deliberately returns "" for a user line that carries only tool_result
// blocks (a tool response, not a prompt) so the heuristic-fallback summary
// (issue #738) is anchored on the real opening prompt, not on tool output.
// Untruncated — the caller (tailer) cleans and caps.
func ExtractUserText(raw map[string]interface{}) string {
	var parts []string
	// Claude Code: message.content (string or []block).
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		appendContentText(msg["content"], &parts)
	}
	// Codex / others: top-level content (string or []block).
	appendContentText(raw["content"], &parts)
	return strings.TrimSpace(strings.Join(parts, " "))
}

// appendContentText appends content's text to *parts: a plain non-empty
// string is appended directly; a []interface{} is scanned block-by-block via
// collectUserTextBlocks. Any other shape (nil, object, number) is ignored.
// Shared by the two content sources ExtractUserText scans.
func appendContentText(content interface{}, parts *[]string) {
	switch c := content.(type) {
	case string:
		if c != "" {
			*parts = append(*parts, c)
		}
	case []interface{}:
		collectUserTextBlocks(c, parts)
	}
}

// collectUserTextBlocks appends the text of each "text"/"input_text" content
// block in arr to *parts, in order.
func collectUserTextBlocks(arr []interface{}, parts *[]string) {
	for _, item := range arr {
		if block, ok := item.(map[string]interface{}); ok {
			switch block["type"] {
			case "text", "input_text":
				if text, ok := block["text"].(string); ok && text != "" {
					*parts = append(*parts, text)
				}
			}
		}
	}
}

// MaxAssistantTextRunes caps the assistant text kept for waiting-state display.
const MaxAssistantTextRunes = 200

// MaxWaitingScanRunes bounds how much of an assistant message's tail the prose
// waiting-state heuristics scan (issue #1150). It is deliberately larger than
// MaxAssistantTextRunes (the display cap) so a cue or question pushed past the
// 200-rune display tail by trailing text is still seen — but still bounded, so a
// long declarative or creative-writing turn can't manufacture a spurious cue
// from mid-message prose. ExtractWaitingCue's false-positive rate grows with
// scan length (see issue #381 and the 2-16 oversized-transcript-line fixture,
// an 18k-rune poem that reads as a cue once the whole message is scanned), so
// the detection window stays coupled to a bound — just a larger one than
// display. Twice the display cap.
const MaxWaitingScanRunes = 2 * MaxAssistantTextRunes

// WaitingScanWindow returns the trailing MaxWaitingScanRunes runes of s — the
// bounded input the prose waiting-state heuristics scan. Unlike
// TruncateAssistantText it adds no ellipsis: the result feeds the detectors, not
// the UI. See issue #1150.
func WaitingScanWindow(s string) string {
	tail, _ := tailRunes(s, MaxWaitingScanRunes)
	return tail
}

// tailRunes trims s and returns its trailing n runes (all of it when shorter),
// plus whether any leading runes were dropped. "Keep the tail, not the head"
// preserves the agent's most recent words — where a waiting question/cue lands.
// Shared by the two tail-keeping helpers: TruncateAssistantText (display) and
// WaitingScanWindow (detection).
func tailRunes(s string, n int) (tail string, truncated bool) {
	text := strings.TrimSpace(s)
	runes := []rune(text)
	if len(runes) > n {
		return string(runes[len(runes)-n:]), true
	}
	return text, false
}

// TruncateAssistantText reduces s to the assistant text kept for waiting-state
// display: trimmed, then at most the trailing MaxAssistantTextRunes runes with a
// leading ellipsis when it drops text. Keeping the tail (not the head) preserves
// the agent's most recent words — the part that signals whether it is waiting on
// the user, and where a trailing question mark lands.
//
// This is the single display-truncation rule shared by every agent adapter.
// Adapters MUST scan the full text for markers (ScanTaskEstimate) BEFORE calling
// this — the dropped head can carry a task-estimate marker.
func TruncateAssistantText(s string) string {
	tail, truncated := tailRunes(s, MaxAssistantTextRunes)
	if truncated {
		return "…" + tail
	}
	return tail
}

// ExtractUsage pulls token breakdown fields from a usage map.
// Handles both standard (Claude/Codex) and Pi field naming conventions.
func ExtractUsage(usage map[string]interface{}) *TokenSnapshot {
	snap := &TokenSnapshot{}
	hasBreakdown := false

	if v, ok := usage["input_tokens"].(float64); ok {
		snap.Input = int64(v)
		hasBreakdown = true
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		snap.Output = int64(v)
		hasBreakdown = true
	}
	// Pi uses shorter field names as fallback.
	if !hasBreakdown {
		if v, ok := usage["input"].(float64); ok {
			snap.Input = int64(v)
			hasBreakdown = true
		}
		if v, ok := usage["output"].(float64); ok {
			snap.Output = int64(v)
			hasBreakdown = true
		}
	}
	// Standard cache field names.
	if v, ok := usage["cache_read_input_tokens"].(float64); ok {
		snap.CacheRead = int64(v)
	}
	if v, ok := usage["cache_creation_input_tokens"].(float64); ok {
		snap.CacheCreation = int64(v)
	}
	// Pi cache field names.
	if v, ok := usage["cacheRead"].(float64); ok {
		snap.CacheRead = int64(v)
	}
	if v, ok := usage["cacheWrite"].(float64); ok {
		snap.CacheCreation = int64(v)
	}
	snap.Total = snap.Input + snap.Output + snap.CacheRead + snap.CacheCreation
	// total_tokens override
	if total, ok := usage["total_tokens"].(float64); ok {
		snap.Total = int64(total)
	}
	// Pi totalTokens field.
	if total, ok := usage["totalTokens"].(float64); ok {
		snap.Total = int64(total)
	}

	if !hasBreakdown && snap.Total == 0 {
		return nil
	}
	return snap
}

// ParseTimestamp extracts a timestamp from a raw JSON map, trying RFC3339
// and millisecond-precision formats, then numeric Unix timestamps.
func ParseTimestamp(raw map[string]interface{}) time.Time {
	if ts, ok := raw["timestamp"]; ok {
		if tsStr, ok := ts.(string); ok {
			if parsed, err := time.Parse(time.RFC3339, tsStr); err == nil {
				return parsed
			}
			if parsed, err := time.Parse("2006-01-02T15:04:05.000Z", tsStr); err == nil {
				return parsed
			}
		} else if tsNum, ok := ts.(float64); ok && tsNum > 0 {
			return time.Unix(int64(tsNum), 0)
		}
	}
	return time.Now()
}
