package tailer

// applySessionTitle keeps the session's title (issue #2210). A custom title
// wins by kind, not by recency: a later generated title never replaces it, a
// newer custom title does. Otherwise the latest title wins. A title that
// cleans to nothing is ignored, so it can neither blank the current title nor
// claim the custom kind. Claude Code repeats one ai-title record many times
// per session, so an unchanged title is not reallocated.
func (t *TranscriptTailer) applySessionTitle(s *SessionTitle) {
	held := SessionTitle{}
	if t.sessionTitle != nil {
		held = *t.sessionTitle
	}
	if held.Custom && !s.Custom {
		return
	}
	next := SessionTitle{Text: cleanSummaryText(s.Text), Custom: s.Custom}
	if next.Text == "" || next == held {
		return
	}
	t.sessionTitle = &next
}
