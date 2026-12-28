package session

// SubagentCompletion is the domain mirror of tailer.SubagentCompletion. The
// detector uses these to transition child sessions to ready as soon as their
// parent transcript records the authoritative task-notification event.
type SubagentCompletion struct {
	AgentID   string
	ToolUseID string
	Status    string
}

// AppliedTaskDelta is the domain mirror of tailer.AppliedTaskDelta — one
// task-list change the tailer folded in during a pass. The detector records a
// task_delta lifecycle event per entry, making task tracking an assertable
// observable in onboarding fixtures.
type AppliedTaskDelta struct {
	Op      string // create | update
	ID      string
	Subject string
	Status  string
}

// Task is the domain mirror of tailer.Task. It represents one item in the
// Claude Code task list, accumulated from TaskCreate / TaskUpdate tool calls.
type Task struct {
	ID          string `json:"id"`
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
	ActiveForm  string `json:"active_form,omitempty"`
	Status      string `json:"status"` // "pending" | "in_progress" | "completed"
	// CompletedAt is the unix-seconds transcript-event time the task was
	// observed transitioning to "completed" (0 = unstamped, e.g. completed
	// before stamping existed). Feeds the tasks-derived ETA rate (#604).
	CompletedAt int64 `json:"completed_at,omitempty"`
}
