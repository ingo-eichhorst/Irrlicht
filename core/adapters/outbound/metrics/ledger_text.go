// ledger_text.go keeps the conversation's text out of the ledgers of
// numbers-only sessions (#2372).
package metrics

import (
	"os"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// KeepLedgerText implements outbound.LedgerTextKeeper. A changed answer is
// written at once: the ledger on disk was saved under the old one, and the
// transcript may not grow again.
func (a *Adapter) KeepLedgerText(transcriptPath string, keep bool) {
	if !a.ledgersWithoutText {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.dropText == keep {
		lt.dropText = !keep
		lt.saveLedger()
	}
}

// saveLedger writes the session's ledger. The caller holds lt.mu.
func (lt *lockedTailer) saveLedger() {
	state := lt.t.GetLedgerState()
	if lt.dropText {
		dropText(&state)
	}
	saveLedger(lt.lp, state)
}

// DropLedgerText removes the text from the ledger already on disk for
// transcriptPath. A ledger that cannot be read is deleted: loadLedger would
// refuse it too, so it holds nothing but the text.
func DropLedgerText(transcriptPath string) error {
	path := ledgerPath(transcriptPath)
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	state := loadLedger(path)
	if state == nil {
		return os.Remove(path)
	}
	dropText(state)
	return writeLedger(path, *state)
}

// dropText clears every text of the conversation in s, without writing to what
// the live tailer shares with it. A restart classifies from the ledger, so what
// the text meant stays: for the last message as the cue flag that already says
// it for one longer than the stored tail, and for a question asked with the
// marker as the marker without its text. The two end at different times, so
// neither can stand for the other.
// TestDropText_LeavesNoUnlistedLedgerText fails for a string field that is
// neither cleared here nor listed there.
func dropText(s *tailer.LedgerState) {
	s.PendingWaitingCue = s.PendingWaitingCue || session.ProseIndicatesWaiting(s.LastAssistantText)
	s.LastAssistantText = ""
	if s.LastTaskQuestion != nil {
		s.LastTaskQuestion = &tailer.TaskQuestion{ObservedAt: s.LastTaskQuestion.ObservedAt, TextDropped: true}
	}
	s.LastTaskSummary = nil
	s.FirstUserText = ""
	s.SessionTitle = nil
	s.LastTaskEstimate = withoutRisk(s.LastTaskEstimate)
	s.FirstTaskEstimate = withoutRisk(s.FirstTaskEstimate)
	if s.SessionError != nil {
		e := *s.SessionError
		e.Message = ""
		s.SessionError = &e
	}
	tasks := make([]tailer.Task, len(s.Tasks))
	for i, t := range s.Tasks {
		tasks[i] = tailer.Task{ID: t.ID, Status: t.Status, CompletedAt: t.CompletedAt}
	}
	s.Tasks = tasks
}

func withoutRisk(e *tailer.TaskEstimate) *tailer.TaskEstimate {
	if e == nil {
		return nil
	}
	c := *e
	c.Risk = ""
	return &c
}
