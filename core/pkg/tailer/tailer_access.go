package tailer

import "irrlicht/core/domain/access"

// startAccessPass empties what the last pass collected about tool calls. fromStart
// says that this one reads from the transcript's first line.
func (t *TranscriptTailer) startAccessPass(fromStart bool) {
	t.metrics.PassAccess = nil
	if fromStart {
		t.metrics.PassAccess = &access.Pass{FromStart: true}
	}
}

// applyAccess collects what the event's tool calls touch (#2375). A new Pass is
// made for each pass, so a reader may keep the one it got.
func (t *TranscriptTailer) applyAccess(parsed *ParsedEvent) {
	if len(parsed.AccessCalls) == 0 && len(parsed.AccessDecisions) == 0 {
		return
	}
	if t.metrics.PassAccess == nil {
		t.metrics.PassAccess = &access.Pass{}
	}
	p := t.metrics.PassAccess
	p.Calls = append(p.Calls, parsed.AccessCalls...)
	p.Decisions = append(p.Decisions, parsed.AccessDecisions...)
}
