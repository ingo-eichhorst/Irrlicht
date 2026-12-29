package codex

import (
	"strings"

	"irrlicht/core/pkg/tailer"
)

// assistantContentContainsBlock returns true when a single `text` /
// `output_text` content block contains both openTag and closeTag, with
// closeTag appearing after openTag. Bypasses tailer.ExtractAssistantText's
// 200-rune tail truncation, which would drop the leading tag.
func assistantContentContainsBlock(raw map[string]interface{}, openTag, closeTag string) bool {
	if arr, ok := raw["content"].([]interface{}); ok && codexBlockHasOpenClose(arr, openTag, closeTag) {
		return true
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if arr, ok := msg["content"].([]interface{}); ok && codexBlockHasOpenClose(arr, openTag, closeTag) {
			return true
		}
	}
	return false
}

// codexBlockHasOpenClose reports whether any `text` / `output_text` content
// block in arr contains openTag followed later (within the same block) by closeTag.
func codexBlockHasOpenClose(arr []interface{}, openTag, closeTag string) bool {
	for _, item := range arr {
		block, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		bt, _ := block["type"].(string)
		if bt != "text" && bt != "output_text" {
			continue
		}
		text, _ := block["text"].(string)
		openIdx := strings.Index(text, openTag)
		if openIdx < 0 {
			continue
		}
		if strings.Contains(text[openIdx+len(openTag):], closeTag) {
			return true
		}
	}
	return false
}

// scanCodexTaskEstimate scans the FULL assistant text blocks for the
// task-estimate marker (issue #558) and sets ev.TaskEstimate to the latest
// valid one. It walks the same two content paths as ExtractAssistantText
// (top-level content[] and message.content[]) but over the untruncated text —
// AssistantText keeps only the last 200 runes and would lose early markers.
func scanCodexTaskEstimate(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	if arr, ok := raw["content"].([]interface{}); ok {
		scanCodexTaskEstimateBlocks(arr, ev)
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if arr, ok := msg["content"].([]interface{}); ok {
			scanCodexTaskEstimateBlocks(arr, ev)
		}
	}
}

// scanCodexTaskEstimateBlocks scans one content array for task-estimate /
// task-summary markers. Split out of scanCodexTaskEstimate (go:S3776) since
// it walks both the top-level content[] and message.content[] paths.
func scanCodexTaskEstimateBlocks(arr []interface{}, ev *tailer.ParsedEvent) {
	for _, item := range arr {
		block, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		bt, _ := block["type"].(string)
		if bt != "text" && bt != "output_text" {
			continue
		}
		text, ok := block["text"].(string)
		if !ok {
			continue
		}
		applyCodexTaskEstimateMarkers(text, ev)
	}
}

// applyCodexTaskEstimateMarkers scans a single text block for the
// task-estimate and task-summary markers and applies whichever are found.
func applyCodexTaskEstimateMarkers(text string, ev *tailer.ParsedEvent) {
	if est := tailer.ScanTaskEstimate(text, ev.Timestamp); est != nil {
		ev.TaskEstimate = est
	}
	if s := tailer.ScanTaskSummary(text, ev.Timestamp); s != nil {
		ev.TaskSummary = s
	}
}
