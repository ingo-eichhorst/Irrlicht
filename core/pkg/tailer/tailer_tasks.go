package tailer

import (
	"log"
	"strconv"
)

// reconcileTaskSnapshot applies a Claude Code task_reminder snapshot from
// parsed (when present) to the running tasks slice. Reminders are
// authoritative over local state:
//
//  1. Prune: a local task whose ID is missing from the snapshot is removed.
//     Claude Code's UI only shows the current batch — when it stops tracking
//     a task, we drop it too. This both fixes the phantom in_progress bug
//     from #282 (no entry means no stuck status) and prevents unbounded dot
//     accumulation in long sessions (#389).
//  2. Present divergence: for any ID present in the snapshot whose status
//     differs from local state, the snapshot's status wins. Claude's view
//     is authoritative whenever it speaks. Safe under transcript ordering
//     because reminders appear on user turns, after the assistant tool_use
//     that emitted any deltas for that turn.
//
// Snapshots that mention IDs we never saw a TaskCreate for are ignored;
// the reconcile only acts on pre-existing tasks. Task IDs come from the
// TaskCreate tool_result (assign_id delta), so they match Claude's
// numbering even when the tailer started mid-session (issue #615).
// See issues #282 and #389.
// eventUnix is the unix-seconds time of a parsed event, 0 when the event
// carries no timestamp (a 0 CompletedAt means "unstamped", never a stamp at
// the zero time).
func eventUnix(parsed *ParsedEvent) int64 {
	if parsed == nil || parsed.Timestamp.IsZero() {
		return 0
	}
	return parsed.Timestamp.Unix()
}

func (t *TranscriptTailer) reconcileTaskSnapshot(parsed *ParsedEvent) {
	if parsed == nil || parsed.TaskSnapshot == nil || len(t.tasks) == 0 {
		return
	}
	snapByID := make(map[string]TaskSnapshotEntry, len(*parsed.TaskSnapshot))
	for _, entry := range *parsed.TaskSnapshot {
		snapByID[entry.ID] = entry
	}
	kept := make([]Task, 0, len(t.tasks))
	for i := range t.tasks {
		entry, present := snapByID[t.tasks[i].ID]
		if !present {
			// Quiet on the common case (completed tasks pruned at batch
			// turnover). Pending/in_progress prunes still log — they're
			// the #282-style "Claude dropped a task it claimed to track"
			// signal worth surfacing.
			if t.tasks[i].Status != TaskStatusCompleted {
				log.Printf("irrlicht/tailer: pruning %s task id=%s subject=%q (absent from task_reminder snapshot) in %s", t.tasks[i].Status, t.tasks[i].ID, t.tasks[i].Subject, t.path)
			}
			continue
		}
		if entry.Status != "" && entry.Status != t.tasks[i].Status {
			log.Printf("irrlicht/tailer: reconciling task id=%s status %s → %s from task_reminder in %s", t.tasks[i].ID, t.tasks[i].Status, entry.Status, t.path)
			if entry.Status == TaskStatusCompleted {
				t.tasks[i].CompletedAt = eventUnix(parsed)
			}
			t.tasks[i].Status = entry.Status
		}
		kept = append(kept, t.tasks[i])
	}
	t.tasks = kept
}

// applyTaskDeltas folds the parser's TaskCreate/AssignID/Update deltas into
// the running tasks slice and records each applied delta on
// AppliedTaskDeltas for the detector's task_delta lifecycle events.
func (t *TranscriptTailer) applyTaskDeltas(parsed *ParsedEvent) {
	for _, d := range parsed.TaskDeltas {
		switch d.Op {
		case TaskOpCreate:
			t.applyTaskCreateDelta(d)
		case TaskOpAssignID:
			t.applyTaskAssignIDDelta(d)
		case TaskOpUpdate:
			t.applyTaskUpdateDelta(d, parsed)
		}
	}
	// A create's pending entry resolves when its tool_result arrives — via
	// the assign_id delta above when the result carried the ID, or here for
	// results that didn't (error results), so the map only ever holds
	// in-flight creates. Runs after the delta loop: the assign_id delta and
	// its ToolResultID arrive on the same parsed event.
	for _, id := range parsed.ToolResultIDs {
		delete(t.pendingTaskCreates, id)
	}
}

// applyTaskCreateDelta handles a TaskOpCreate delta: assigns a provisional
// ID (the authoritative one arrives in the create's tool_result as an
// assign_id delta and replaces it — the counter only carries transcripts
// whose results don't include toolUseResult.task.id, see issue #615),
// appends the new task, and records the pending create + applied delta.
func (t *TranscriptTailer) applyTaskCreateDelta(d TaskDelta) {
	t.taskSeq++
	provisional := strconv.Itoa(t.taskSeq)
	t.tasks = append(t.tasks, Task{
		ID:          provisional,
		Subject:     d.Subject,
		Description: d.Description,
		ActiveForm:  d.ActiveForm,
		Status:      TaskStatusPending,
	})
	if d.ToolUseID != "" {
		t.pendingTaskCreates[d.ToolUseID] = provisional
	}
	t.metrics.AppliedTaskDeltas = append(t.metrics.AppliedTaskDeltas, AppliedTaskDelta{
		Op: "create", ID: provisional, Subject: d.Subject, Status: TaskStatusPending,
	})
}

// applyTaskAssignIDDelta handles a TaskOpAssignID delta: replaces the
// still-provisional task's ID with Claude's authoritative one and keeps the
// provisional counter aligned with it.
func (t *TranscriptTailer) applyTaskAssignIDDelta(d TaskDelta) {
	provisional, ok := t.pendingTaskCreates[d.ToolUseID]
	if !ok || d.ID == "" {
		return
	}
	delete(t.pendingTaskCreates, d.ToolUseID)
	// Scan in reverse: when the provisional counter lags Claude's
	// numbering by less than a parallel-create batch, an already
	// assigned authoritative ID can collide with a later task's
	// provisional one. The authoritative holder was necessarily
	// created earlier (smaller provisional, earlier result), so the
	// last match is always the still-provisional task.
	for i := len(t.tasks) - 1; i >= 0; i-- {
		if t.tasks[i].ID == provisional {
			t.tasks[i].ID = d.ID
			break
		}
	}
	// Keep the provisional counter at least at Claude's numbering so
	// a create whose result never lands (interrupt) still gets a
	// non-colliding, aligned fallback ID.
	if n, err := strconv.Atoi(d.ID); err == nil && n > t.taskSeq {
		t.taskSeq = n
	}
}

// applyTaskUpdateDelta handles a TaskOpUpdate delta: updates the matching
// task's status (stamping CompletedAt on the first transition to completed)
// and records the applied delta.
func (t *TranscriptTailer) applyTaskUpdateDelta(d TaskDelta, parsed *ParsedEvent) {
	for i := range t.tasks {
		if t.tasks[i].ID != d.ID {
			continue
		}
		if d.Status != "" {
			if d.Status == TaskStatusCompleted && t.tasks[i].Status != TaskStatusCompleted {
				t.tasks[i].CompletedAt = eventUnix(parsed)
			}
			t.tasks[i].Status = d.Status
			t.metrics.AppliedTaskDeltas = append(t.metrics.AppliedTaskDeltas, AppliedTaskDelta{
				Op: "update", ID: t.tasks[i].ID, Subject: t.tasks[i].Subject, Status: d.Status,
			})
		}
		break
	}
}

// applyTaskEstimate runs the marker anchor bookkeeping shared by the
// transcript scan and the hook ingest path (#604): track the CURRENT task's
// first marker (re-anchored when completed_rounds goes backwards — an
// agent-initiated new count) and let the latest marker win. An estimate
// observed BEFORE the current latest is dropped — a late hook delivery must
// not regress a fresher transcript marker (and a stale re-delivery must not
// falsely re-anchor the rate base). The user-message reset stays in
// processParsedEvent: it is transcript-line-driven.
func (t *TranscriptTailer) applyTaskEstimate(est *TaskEstimate) {
	if est == nil {
		return
	}
	if t.lastTaskEstimate != nil && est.ObservedAt < t.lastTaskEstimate.ObservedAt {
		return
	}
	if t.firstTaskEstimate == nil ||
		(t.lastTaskEstimate != nil && est.CompletedRounds < t.lastTaskEstimate.CompletedRounds) {
		t.firstTaskEstimate = est
	}
	t.lastTaskEstimate = est
}

// IngestTaskEstimate feeds an out-of-band task-progress estimate into the
// same anchor/reset/ledger state as a transcript-scanned marker. Used by the
// Claude Code hook receiver (#604): markers carried in tool inputs reach the
// daemon via PreToolUse payloads, bypassing the transcript writer that drops
// mid-task text blocks on claude ≥2.1.162. Caller (the metrics adapter)
// holds the per-tailer lock, mirroring IngestRateLimit.
func (t *TranscriptTailer) IngestTaskEstimate(est *TaskEstimate) {
	t.applyTaskEstimate(est)
}

// applyTaskSummary keeps the latest task-summary marker, shared by the
// transcript scan and the hook ingest path (#738). A summary observed BEFORE
// the current latest is dropped so a late hook delivery can't regress a
// fresher transcript marker. The user-message reset stays in
// processParsedEvent: it is transcript-line-driven.
func (t *TranscriptTailer) applyTaskSummary(s *TaskSummary) {
	if s == nil || s.Text == "" {
		return
	}
	if t.lastTaskSummary != nil && s.ObservedAt < t.lastTaskSummary.ObservedAt {
		return
	}
	t.lastTaskSummary = s
}

// IngestTaskSummary feeds an out-of-band task-summary marker into the same
// state as a transcript-scanned one. Used by the Claude Code hook receiver
// (#738): a marker carried on a Bash description reaches the daemon via a
// PreToolUse payload, bypassing the transcript writer that drops mid-task
// text blocks on claude ≥2.1.162. Caller holds the per-tailer lock.
func (t *TranscriptTailer) IngestTaskSummary(s *TaskSummary) {
	t.applyTaskSummary(s)
}

// applyTaskQuestion keeps the latest task-question marker (issue #759). A
// question observed BEFORE the current latest is dropped so an out-of-order
// delivery can't regress a fresher marker. The user-message reset stays in
// processParsedEvent: it is transcript-line-driven.
func (t *TranscriptTailer) applyTaskQuestion(q *TaskQuestion) {
	if q == nil || q.Text == "" {
		return
	}
	if t.lastTaskQuestion != nil && q.ObservedAt < t.lastTaskQuestion.ObservedAt {
		return
	}
	t.lastTaskQuestion = q
}

// applyAwaySummary keeps the latest away_summary recap (issue #979). A recap
// observed BEFORE the current latest is dropped so an out-of-order delivery
// can't regress a fresher one. The user-message reset stays in
// processParsedEvent: it is transcript-line-driven.
func (t *TranscriptTailer) applyAwaySummary(s *AwaySummary) {
	if s == nil || s.Text == "" {
		return
	}
	if t.lastAwaySummary != nil && s.ObservedAt < t.lastAwaySummary.ObservedAt {
		return
	}
	t.lastAwaySummary = s
}
