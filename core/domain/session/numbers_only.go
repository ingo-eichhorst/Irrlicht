// numbers_only.go is the domain half of the numbers-only folders (#2372): for
// a session in such a folder Irrlicht keeps state, timing, tokens, cost, model,
// quota and ids, and no text of the conversation. Here is which fields carry
// such text and how a session gives them up. Who is covered is decided in
// application/services/numbers_only.go.
package session

// Why a session is numbers-only: the values of SessionState.NumbersOnly.
const (
	// NumbersOnlyFolder: its directory is in a folder the user listed.
	NumbersOnlyFolder = "folder"
	// NumbersOnlyParent: the session that started it is numbers-only.
	NumbersOnlyParent = "parent"
	// NumbersOnlyUnknown: its directory, or the session that started it, is
	// not known, so it may belong to a listed folder.
	NumbersOnlyUnknown = "unknown"
	// NumbersOnlySettings: the list of folders cannot be read, so every
	// session may belong to one.
	NumbersOnlySettings = "settings"
)

// NumbersOnlySettled reports whether reason is one a session keeps until it
// ends. A session that was in a listed folder has that folder's text in its
// transcript, so moving to another directory does not lift it. The other two
// reasons stand for missing knowledge and go away with it.
func NumbersOnlySettled(reason string) bool {
	return reason == NumbersOnlyFolder || reason == NumbersOnlyParent
}

// DropText removes the conversation's text from the session and leaves
// everything else as it is. Calling it again changes nothing.
func (s *SessionState) DropText() {
	if s == nil {
		return
	}
	s.Metrics.DropText()
	if s.Background != nil && s.Background.Name != "" {
		// The label says what the job works on.
		s.Background = &BackgroundAgent{Detached: s.Background.Detached}
	}
}

// DropText removes the conversation's text from the metrics. What the last
// message means for the session's state is kept first, in LastTextAsks, so the
// classifier decides as it would have with the text. Structs the metrics point
// to are replaced, never written to: a caller may share them.
//
// TestDropText_LeavesNoUnlistedText fails for a string field that is neither
// dropped here nor listed there as not being conversation text.
func (m *SessionMetrics) DropText() {
	if m == nil {
		return
	}
	if m.LastTextAsks == nil || m.LastAssistantText != "" {
		asks := ProseIndicatesWaiting(m.LastAssistantText)
		m.LastTextAsks = &asks
	}
	m.LastAssistantText = ""
	m.SessionTitle = ""
	m.TaskSummary = ""
	m.IntentHeadline = ""
	m.QuestionHeadline = ""
	if m.SessionError != nil && m.SessionError.Message != "" {
		e := *m.SessionError
		e.Message = ""
		m.SessionError = &e
	}
	if m.TaskEstimate != nil && m.TaskEstimate.Risk != "" {
		e := *m.TaskEstimate
		e.Risk = ""
		m.TaskEstimate = &e
	}
	if m.Tasks != nil {
		tasks := make([]Task, len(m.Tasks))
		for i, t := range m.Tasks {
			tasks[i] = Task{ID: t.ID, Status: t.Status, CompletedAt: t.CompletedAt}
		}
		m.Tasks = tasks
	}
	if m.AppliedTaskDeltas != nil {
		deltas := make([]AppliedTaskDelta, len(m.AppliedTaskDeltas))
		for i, d := range m.AppliedTaskDeltas {
			deltas[i] = AppliedTaskDelta{Op: d.Op, ID: d.ID, Status: d.Status}
		}
		m.AppliedTaskDeltas = deltas
	}
	m.PassAccess = m.PassAccess.WithoutNames()
}

// SetLastAssistantText replaces the last message's text. On metrics whose text
// was dropped it replaces only what the text meant, so a text that reaches a
// numbers-only session by a hook is not kept either.
func (m *SessionMetrics) SetLastAssistantText(text string) {
	if m.LastTextAsks == nil {
		m.LastAssistantText = text
		return
	}
	asks := ProseIndicatesWaiting(text)
	m.LastTextAsks = &asks
}
