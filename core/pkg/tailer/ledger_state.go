package tailer

import "irrlicht/core/domain/session"

// ParserLedger holds the durable state a stateful parser checkpoints across
// daemon restarts. Fields are parser-specific; unused ones stay zero.
type ParserLedger struct {
	// LastRequestID is the last requestId seen by the Claude Code parser.
	// Restored so the dedup cursor resumes at the right turn boundary.
	LastRequestID string `json:"last_request_id,omitempty"`
	// CumCursor is the last committed total_token_usage seen by the Codex parser.
	// Restored so per-turn deltas after a restart are computed correctly.
	CumCursor *UsageBreakdown `json:"cum_cursor,omitempty"`
	// UnsupportedFormatVersion keeps a parser's terminal format refusal active
	// when the tailer resumes after the rejected header.
	UnsupportedFormatVersion string `json:"unsupported_format_version,omitempty"`
	// Billing is what the Copilot parser knows about who was charged for the
	// session (issue #2011). A ledger written before this field restores as nil,
	// which reads as "not established" until the transcript shows it again.
	Billing *BillingEvidence `json:"billing,omitempty"`
	// OffPlan is what the Claude Code parser knows about its subscription not
	// paying for the session (issue #2369). A ledger written before this field
	// restores as false until an answer or a statusline shows it again.
	OffPlan bool `json:"off_plan,omitempty"`
	// UsageGaps is what the usage up to CumCursor did not count (issue #2374), as
	// the Codex parser saw it. nil in a ledger written before this field.
	UsageGaps *UsageGaps `json:"usage_gaps,omitempty"`
}

// UsageGaps is what the usage in a Codex session file did not count (issue
// #2374). See codex's usage_coverage.go for what follows from it.
type UsageGaps struct {
	// CacheWrites: some usage came without the count of cache writes. Codex began
	// to write it during 2026, and a session from before can go on after it.
	CacheWrites bool `json:"cache_writes,omitempty"`
	// Totals: some usage came without the session's totals. The cached part of
	// such an input is not read.
	Totals bool `json:"totals,omitempty"`
}

// BillingEvidence is a session-wide charge counter as last read, and what has
// happened since (issue #2011). See copilot's billing.go for the rules.
type BillingEvidence struct {
	// Total is the counter's last reading; Known says that there is one to
	// compare the next reading with.
	Total int64 `json:"total,omitempty"`
	Known bool  `json:"known,omitempty"`
	// Used says that a model call may have been made since that reading.
	Used bool `json:"used,omitempty"`
	// Charged says that the counter rose since the last model change, with no
	// subagent that may have caused it.
	Charged bool `json:"charged,omitempty"`
	// Subagent says that a subagent was at work since that reading, and
	// RunningSubagents how many have started and not reported their end.
	Subagent         bool `json:"subagent,omitempty"`
	RunningSubagents int  `json:"running_subagents,omitempty"`
}

// LedgerSchemaVersion is the current ledger schema. A persisted ledger with a
// different version is discarded on load, forcing a full transcript re-scan
// under the current parser. Bump it whenever a LedgerState change (or a parser
// fix) makes previously persisted state misleading.
//
// ADDITIVE-FIELD IS NOT THE TEST, and reading it as one is the mistake #1815
// made. Versions 4 and 5 are BOTH plain additive `omitempty` fields
// (last_event_type, last_assistant_text) and both bumped; ResumeFingerprint,
// PendingWaitingCue and PendingBackgroundAgentCount are also additive
// `omitempty` fields and correctly did not. The discriminator is what the
// CURRENT parser would make of the bytes the old ledger already consumed:
//
//   - Same reading, missing shortcut → NO BUMP. The old parser classified the
//     consumed prefix exactly as this one would; the field only spares a
//     re-derivation. A pre-field ledger is degraded, not wrong, and discarding
//     every live session's accumulated cost to reclaim a shortcut is the
//     bigger hammer. (#1104, #1150, #1076.)
//   - Different reading → BUMP. A parser change makes the old summary a
//     verdict reached by a parser that could not see what this one sees. The
//     re-scan is not a cost, it is the point. (#649, #705, #1815.)
//
// TestLedgerState_FieldSetChangeRequiresASchemaDecision pins the field set so
// the next field added has to answer this question rather than inherit an
// answer by silence — which is exactly how #1815 shipped without one.
//
// History: 3 — #615 (authoritative task IDs + TaskSeq);
// 4 — #649 (LastEventType persisted; the bump also heals sessions stranded
// in `working` by pre-#642 parsers, since the re-scan reclassifies them);
// 5 — #705 (LastAssistantText persisted; the bump also heals sessions
// mis-demoted from `waiting` to `ready` on restart, since the re-scan
// recovers the question text IsWaitingForUserInput needs);
// 6 — #1815 (SessionError persisted; the bump also heals sessions that failed
// under a pre-#1796 parser, which had NO session-error concept at all — v0.6.0's
// parser.go contains no SessionError whatsoever — since the re-scan re-derives
// the failure from lines that parser read as ordinary and settles them `error`
// instead of leaving them permanently `ready`);
// 7 — #1982 (BackgroundDeadlines persisted; the bump also heals sessions with a
// Monitor task already in flight at upgrade time, whose launch line a pre-#1982
// parser consumed without registering — without the re-scan that line is never
// re-read, so a `persistent` Monitor, which carries timeoutMs 0 and therefore no
// deadline of its own, would keep flipping the session to `ready` for the whole
// remaining life of the task);
// 8 — #737 (ExecutionConfidence persisted; a pre-#737 parser consumed every
// assistant message without measuring its hedge language, so an old ledger
// resumed at LastOffset would score an in-flight session from its NEXT message
// only — the re-scan derives the score from the whole transcript instead);
// 9 — #2184 (OpenBackgroundAgents, BackgroundAgentLaunchedThisTurn and
// TurnEndCountSeen persisted; a pre-#2184 parser consumed every
// background Agent launch line without registering it, so an old ledger
// resumed at LastOffset would never re-read the launch of an agent already in
// flight at upgrade time, and that agent's child would stay exposed to the
// quiet-window promotion and the stale-transcript reap the open set exempts it
// from — the re-scan registers it).
const LedgerSchemaVersion = 9

// LedgerState is the durable portion of a tailer's accumulation state, written
// to disk after every TailAndProcess pass so that daemon restarts don't reset
// cumulative cost to zero for in-flight sessions.
type LedgerState struct {
	SchemaVersion int   `json:"schema_version"`
	LastOffset    int64 `json:"last_offset"`
	// ResumeFingerprint hashes the consumed bytes ending at LastOffset so an
	// in-place rewrite that lands while the daemon is down is still detected
	// on the next pass — without it, a restart would trust LastOffset blindly
	// and resume inside rewritten content. Deliberately added WITHOUT a schema
	// bump: a pre-#1104 ledger simply lacks the field, and a zero value means
	// "no fingerprint", which the tailer already reads as "can't tell — resume
	// at the offset", exactly the pre-#1104 behavior. Discarding every live
	// session's ledger to force a re-scan would be a far bigger hammer than
	// this latent gap warrants. See issue #1104.
	ResumeFingerprint  uint64                     `json:"resume_fingerprint,omitempty"`
	CumByModel         map[string]*UsageBreakdown `json:"cum_by_model,omitempty"`
	CumProviderCostUSD float64                    `json:"cum_provider_cost_usd,omitempty"`
	ParserState        *ParserLedger              `json:"parser_state,omitempty"`
	Tasks              []Task                     `json:"tasks,omitempty"`
	// TaskSeq persists the provisional-ID counter. Claude Code's task IDs are
	// monotonic per session while completed batches are pruned from Tasks, so
	// len(Tasks) understates the counter after a restart and every subsequent
	// TaskUpdate would miss its target. See issue #615.
	TaskSeq int `json:"task_seq,omitempty"`
	// ProviderCostSeen persists TranscriptTailer.providerCostSeen (#2061).
	// Added WITHOUT a schema bump, the #1104/#1982 trade-off: a bump would
	// discard every live session's ledger and re-scan it. A ledger written
	// before this field lacks it, so SetLedgerState also reads a positive
	// CumProviderCostUSD as "seen". What that leaves uncovered is a session
	// in flight at upgrade time whose provider-cost turns all reported
	// exactly $0, until its next provider-cost turn sets the flag again.
	ProviderCostSeen bool `json:"provider_cost_seen,omitempty"`
	// PendingTaskCreates persists in-flight TaskCreate calls (tool_use id →
	// provisional task ID) so a restart between a create's tool_use and its
	// result can still apply the authoritative ID. See issue #615.
	PendingTaskCreates map[string]string `json:"pending_task_creates,omitempty"`
	// BackgroundProcs persists the open-background-process set (background id
	// → output path) so a daemon restart keeps holding the session `working`
	// for processes still alive. See issue #445.
	BackgroundProcs map[string]string `json:"background_procs,omitempty"`
	// BackgroundDeadlines persists the clock-bound subset of BackgroundProcs —
	// Claude Code Monitor tasks, keyed the same way, valued by the entry's
	// deadline as Unix seconds — so a daemon restart keeps holding the session
	// `working` for a Monitor task whose deadline hasn't passed yet, the same
	// way BackgroundProcs does for a still-alive Bash process.
	//
	// Shipped WITH the bump to 7, in the same commit as this field (bf9c07a50;
	// see LedgerSchemaVersion's history entry 7): an already-consumed Monitor
	// launch line registers differently under the current parser (the #1815
	// case), so the re-scan re-registers a Monitor already in flight at
	// upgrade time.
	//
	// A ledger written before this field existed simply lacks it —
	// SetLedgerState's restoreBackgroundDeadlines seeds a fresh deadline for
	// any clock-bound entry that needs one rather than reading the zero value
	// as "already expired".
	BackgroundDeadlines map[string]int64 `json:"background_deadlines,omitempty"`
	// OpenBackgroundAgents persists the open background-agent launches (agent
	// ids, sorted) so a daemon restart that resumes at LastOffset keeps
	// exempting a still-running background agent's child from the orphan
	// promotion and the stale-transcript reap. Bumped the schema to 9: see
	// LedgerSchemaVersion. See issue #2184.
	OpenBackgroundAgents []string `json:"open_background_agents,omitempty"`
	// BackgroundAgentLaunchedThisTurn persists the tailer's mark that a launch
	// arrived since the last turn end, for the same restart reason. Added in
	// schema 9 with OpenBackgroundAgents. See issue #2184.
	BackgroundAgentLaunchedThisTurn bool `json:"background_agent_launched_this_turn,omitempty"`
	// TurnEndCountSeen persists that this transcript has shown a turn end
	// carrying the pending count, after which only such a turn end clears the
	// mark. A restart resumes at LastOffset and never re-reads that
	// turn_duration, so without it the first stop_hook_summary after a restart
	// would clear the mark again. Added in schema 9 with the two fields above.
	// See issue #2184.
	TurnEndCountSeen bool `json:"turn_end_count_seen,omitempty"`
	// PendingBashPolls persists in-flight BashOutput polls (poll tool_use id →
	// background id) so a restart between a poll's tool_use and its terminated
	// tool_result can still attribute the termination and clear the process.
	// See issue #445.
	PendingBashPolls map[string]string `json:"pending_bash_polls,omitempty"`
	// LastTaskEstimate / FirstTaskEstimate persist the agent's task-progress
	// marker and the current task's rate baseline (issue #558). MergeMetrics
	// no longer carries the estimate across markerless passes (so a
	// user-message reset propagates), which means a daemon restart would
	// otherwise blank the ETA chip and lose the baseline until the next
	// marker — persisting them here keeps both across restarts. A reset
	// stores nil, so the reset survives a restart too.
	LastTaskEstimate  *TaskEstimate `json:"last_task_estimate,omitempty"`
	FirstTaskEstimate *TaskEstimate `json:"first_task_estimate,omitempty"`
	// LastTaskSummary persists the agent's task-summary marker and
	// FirstUserText persists the heuristic-fallback first user message
	// (issue #738), both so a daemon restart keeps surfacing the summary
	// before the next marker/message arrives. A reset stores a nil summary.
	LastTaskSummary *TaskSummary `json:"last_task_summary,omitempty"`
	FirstUserText   string       `json:"first_user_text,omitempty"`
	// LastTaskQuestion persists the agent's task-question marker (issue #759)
	// so a daemon restart keeps surfacing the waiting headline before the next
	// marker/message arrives. A reset stores nil.
	LastTaskQuestion *TaskQuestion `json:"last_task_question,omitempty"`
	// ModelName is the last observed model for the session. Persisted so that
	// applyContribution's fallback (used when a contribution event carries no
	// model — codex token_count) still routes to the right pricing bucket
	// after a daemon restart, before the next model-bearing event arrives.
	ModelName string `json:"model_name,omitempty"`
	// AgentVersion persists the upstream agent CLI version parsed from the
	// transcript header so a daemon restart that resumes at LastOffset (zero
	// new lines, header never re-read) keeps it for the cache-bloat detector's
	// version attribution. See issue #374.
	AgentVersion string `json:"agent_version,omitempty"`
	// LastEventType persists the most recent substantive event type so a
	// daemon restart that resumes at LastOffset (zero new lines) can still
	// answer IsAgentDone. Without it, a session persisted as `working` whose
	// transcript never grows again is stranded: the recomputed metrics carry
	// an empty LastEventType, IsAgentDone can never fire, and no future
	// activity arrives to re-classify. See issue #649.
	LastEventType string `json:"last_event_type,omitempty"`
	// LastAssistantText persists the tail of the most recent assistant message
	// so a daemon restart that resumes at LastOffset (zero new lines) can still
	// answer IsWaitingForUserInput. Without it, a session persisted as `waiting`
	// (turn ended on a question) loses the question text on restart and the seed
	// re-classification demotes it to `ready`. See issue #705.
	LastAssistantText string `json:"last_assistant_text,omitempty"`
	// PendingWaitingCue persists the full-text waiting-cue signal (issue #1150)
	// so a daemon restart that resumes at LastOffset (zero new lines) keeps a
	// session whose turn ended on a cue/question beyond the 200-rune tail in
	// `waiting` instead of demoting it to `ready` — the cue analogue of the
	// LastAssistantText heal above (#705). Deliberately added WITHOUT a schema
	// bump: a ledger written before this field simply lacks it and rehydrates to
	// false, which falls back to the tail-truncated scan (the pre-fix behaviour),
	// so discarding every live session's ledger to force a re-scan would be a
	// bigger hammer than this narrow gap warrants.
	PendingWaitingCue bool `json:"pending_waiting_cue,omitempty"`
	// PendingBackgroundAgentCount persists Claude Code's last-reported
	// background-agent count so a daemon restart that resumes at LastOffset
	// (zero new lines) keeps holding the parent `working` while agents are
	// still running. Without it the #1037 guard goes inert on every restart
	// and the parent is free to flip `ready` mid-run. See issue #1076.
	//
	// omitempty is safe here: the value it drops is 0, which is also the zero
	// value the field rehydrates to — so a ledger written before this field
	// existed restores exactly the (inert-guard) behaviour it had when it was
	// written, and no schema bump is needed to read it.
	PendingBackgroundAgentCount int `json:"pending_background_agent_count,omitempty"`
	// SessionError persists the tailer's sticky session-level failure (#1798)
	// so a DAEMON RESTART keeps an errored session red instead of quietly
	// re-classifying it green (#1815).
	//
	// THIS IS THE FIELD THE RESTART CASE TURNS ON, and its absence was the whole
	// of the first of that issue's two mechanisms. The sticky error lived only in
	// TranscriptTailer.sessionError, so a restart rebuilt the tailer with nil;
	// the post-restart pass resumes at LastOffset and reads ZERO new lines, so
	// nothing re-derived the failure, and the session settled through agent_done
	// to `ready` off a transcript frozen at the moment it failed. Measured
	// against a real restarted daemon before the fix:
	//
	//	go test ./core/cmd/irrlichd/ -run TestErrorStateSurvivesDaemonRestart
	//	  -> reads "ready", want "error"
	//
	// Exactly the LastAssistantText (#705) and PendingBackgroundAgentCount
	// (#1076) heals above, on the same resume-at-EOF pass and for the same
	// reason: a verdict that cannot be re-derived from zero new bytes has to be
	// carried, not recomputed.
	//
	// SCHEMA BUMP TO 6. #1815 originally shipped this field WITHOUT one, reasoning
	// from ResumeFingerprint and PendingWaitingCue that an additive field never
	// needs a bump. That reasoning was wrong twice over, and both corrections are
	// worth keeping because each was load-bearing on its own:
	//
	//   - Additive is not the test. Versions 4 and 5 are additive `omitempty`
	//     fields that bumped. See LedgerSchemaVersion for the actual rule.
	//   - "A re-scan could not recover the verdict anyway, since
	//     clearSessionErrorOnRecovery would replay the same lines to the same
	//     result" — the original text — has the conclusion backwards. Replaying
	//     the same lines to the same result IS recovery: this sticky error has
	//     exactly one non-ledger writer, applySessionError, fed only by
	//     parsed.SessionError off the transcript, so it is a pure function of the
	//     consumed lines and a full re-scan re-derives it exactly.
	//
	// The bump is what makes the re-scan happen at all. Without it a session that
	// failed under a v0.6.0 daemon — whose parser.go has no SessionError anywhere,
	// so the failure was never derived once — keeps its v5 ledger, resumes at
	// LastOffset, reads ZERO new lines, and stays green forever under a daemon
	// that can now see the failure sitting in bytes it will never re-read.
	//
	// A CLEARED ERROR IS PERSISTED AS CLEARED. The field stores nil when the
	// tailer's sticky error is nil, so the clearing rule survives a restart too;
	// this is a snapshot of the verdict, never a carry-forward that could
	// resurrect one (see SessionMetrics.SessionError for why that distinction is
	// load-bearing).
	SessionError *SessionError `json:"session_error,omitempty"`
	// ExecutionConfidence persists the decayed hedge accumulator behind the
	// execution-confidence score (issue #737) so a daemon restart that resumes
	// at LastOffset keeps the score instead of starting it over from the
	// first new message. nil until an assistant message has been scored.
	ExecutionConfidence *session.ExecutionConfidenceAccumulator `json:"execution_confidence,omitempty"`
	// SessionTitle persists the tailer's session title together with its kind
	// (issue #2210). The kind is the part a restart cannot re-derive: a resume
	// at LastOffset reads only the bytes after it, so without the persisted
	// Custom flag the next `ai-title` would replace a custom title the
	// restarted tailer never saw.
	//
	// Added WITHOUT a schema bump although this is a different reading, not a
	// missing shortcut: a pre-field ledger has consumed title records that the
	// old parser skipped and this one reads. Declined because the field is a
	// display label and never a state verdict — a session in flight at upgrade
	// time shows its branch (the renderers' fallback) until its next title
	// record, while a bump would discard and re-scan every live session's
	// ledger. Claude Code 2.1.348 wrote no further `ai-title` in two turns after
	// a /rename (observed for #2210), so for a session renamed before the
	// upgrade that gap can last until its next /rename.
	SessionTitle *SessionTitle `json:"session_title,omitempty"`
}
