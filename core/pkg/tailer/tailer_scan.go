package tailer

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"
)

func (t *TranscriptTailer) scanTranscript(file *os.File, startPos, fileSize int64) (transcriptScanResult, error) {
	if isZstdTranscript(t.path) {
		return t.scanZstdFrames(file, startPos, fileSize), nil
	}
	if _, err := file.Seek(startPos, io.SeekStart); err != nil {
		return transcriptScanResult{}, fmt.Errorf("failed to seek transcript: %w", err)
	}

	// bufio.Reader (not Scanner) lets the tailer skip an oversized JSONL line
	// and continue after it. See issue #270.
	reader := bufio.NewReaderSize(file, 64*1024)
	return t.scanNewLines(reader, startPos), nil
}

// transcriptScanResult carries the outcomes of one scanNewLines pass: how far
// the offset advanced and the per-pass signals TailAndProcess folds into the
// returned SessionMetrics.
type transcriptScanResult struct {
	endOffset             int64
	linesParsed           int
	substantive           bool
	sawManualCompact      bool
	sawUserBlockingClosed bool
	// sawMidPassTurnBoundary and turnDoneSeen implement
	// SessionMetrics.SawMidPassTurnBoundary's detection: turnDoneSeen is
	// scan-local bookkeeping (was the previous substantive event a
	// turn_done?), set by scanParsedLine after each event; sawMidPassTurnBoundary
	// latches true the first time a later substantive event follows one.
	sawMidPassTurnBoundary bool
	turnDoneSeen           bool
	err                    error
}

// scanNewLines reads and processes every complete line available from reader
// (starting at startPos), stopping at clean EOF, a partial trailing line, or
// a read error. Each line is parsed via parseTranscriptLine and then routed
// to applySkippedEvent (Skip=true or unparseable) or processParsedEvent
// (a real event) — the same split TailAndProcess used to perform inline.
func (t *TranscriptTailer) scanNewLines(reader *bufio.Reader, startPos int64) transcriptScanResult {
	return t.scanNewLinesAfter(reader, startPos, false)
}

// scanNewLinesAfter is scanNewLines with the prior frame's turn-boundary
// state. Framed transcripts call it once per independently validated frame.
func (t *TranscriptTailer) scanNewLinesAfter(reader *bufio.Reader, startPos int64, turnDoneSeen bool) transcriptScanResult {
	res := transcriptScanResult{endOffset: startPos, turnDoneSeen: turnDoneSeen}
	rawLineParser, isRawLine := t.parser.(RawLineParser)

	for {
		raw, consumed, lineErr := readLineCapped(reader, maxTranscriptLineSize)
		switch t.classifyLineReadError(lineErr, consumed, &res) {
		case lineReadStop:
			return res
		case lineReadSkip:
			continue
		}

		res.endOffset += consumed
		line := strings.TrimSpace(string(raw))
		if line == "" {
			continue
		}

		t.lastLineSeenAt = time.Now()
		t.scanParsedLine(line, isRawLine, rawLineParser, &res)
	}
}

// lineReadAction tells scanNewLines' loop what to do after readLineCapped
// returns, as classified by classifyLineReadError.
type lineReadAction int

const (
	// lineReadContinueProcessing means a full line was read (lineErr == nil);
	// the caller proceeds to trim and process it.
	lineReadContinueProcessing lineReadAction = iota
	// lineReadSkip means the line was handled in full (an oversized line was
	// discarded) and the loop should move on to the next one.
	lineReadSkip
	// lineReadStop means the scan is done: clean EOF, a partial trailing
	// line, or a real read error.
	lineReadStop
)

// classifyLineReadError interprets the error from readLineCapped and applies
// its side effects (advancing endOffset past a skipped oversized line,
// recording a real read error onto res), returning what the caller should do
// next.
func (t *TranscriptTailer) classifyLineReadError(lineErr error, consumed int64, res *transcriptScanResult) lineReadAction {
	switch {
	case errors.Is(lineErr, io.EOF) || errors.Is(lineErr, errPartialAtEOF):
		// EOF (clean) or partial trailing line — stop without advancing past
		// the partial bytes; they'll be re-read next tick once more data is
		// appended.
		return lineReadStop
	case errors.Is(lineErr, errLineTooLong):
		log.Printf("irrlicht/tailer: skipping oversized line at offset %d (%d bytes) in %s", res.endOffset, consumed, t.path)
		res.endOffset += consumed
		return lineReadSkip
	case lineErr != nil:
		res.err = lineErr
		return lineReadStop
	default:
		return lineReadContinueProcessing
	}
}

// scanParsedLine parses a single non-empty, already-offset-accounted
// transcript line and routes it to either applySkippedEvent (Skip=true or
// unparseable) or processParsedEvent (a real event), folding the outcome
// into res.
func (t *TranscriptTailer) scanParsedLine(line string, isRawLine bool, rawLineParser RawLineParser, res *transcriptScanResult) {
	parsed := t.parseTranscriptLine(line, isRawLine, rawLineParser)
	if parsed == nil || parsed.Skip {
		if parsed != nil {
			res.linesParsed++
			if t.applySkippedEvent(parsed) {
				res.substantive = true
			}
		}
		return
	}
	res.linesParsed++
	res.substantive = true
	if parsed.IsManualCompactBoundary {
		res.sawManualCompact = true
	}
	t.updateMidPassTurnBoundary(parsed, res)
	t.processParsedEvent(parsed, &res.sawUserBlockingClosed)
}

// updateMidPassTurnBoundary implements SessionMetrics.SawMidPassTurnBoundary's
// detection (see transcriptScanResult), gated on the parser's queuedTurnSplitter
// opt-in. Split out of scanParsedLine to keep that function's branching flat.
func (t *TranscriptTailer) updateMidPassTurnBoundary(parsed *ParsedEvent, res *transcriptScanResult) {
	qs, ok := t.parser.(queuedTurnSplitter)
	if !ok || !qs.SplitsQueuedFollowUpTurns() {
		return
	}
	if res.turnDoneSeen {
		res.sawMidPassTurnBoundary = true
	}
	res.turnDoneSeen = parsed.EventType == "turn_done"
}

// parseTranscriptLine converts a single trimmed transcript line into a
// ParsedEvent, or nil for a line that carries no event at all (JSONL noise
// that isn't even a JSON object, or a line the format-specific parser
// declined to interpret). A nil result is distinct from a non-nil Skip=true
// event: the latter still carries metadata applySkippedEvent must apply.
func (t *TranscriptTailer) parseTranscriptLine(line string, isRawLine bool, rawLineParser RawLineParser) *ParsedEvent {
	if isRawLine {
		// Markdown / non-JSONL formats: parser sees the trimmed line directly.
		return rawLineParser.ParseLineRaw(line)
	}
	// Quick JSON check.
	if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
		return nil
	}
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return nil
	}
	// Delegate to format-specific parser.
	return t.parser.ParseLine(raw)
}

// applySkippedEvent folds a Skip=true event's side effects into tailer state.
// Even skipped events carry metadata the tailer must apply: model changes,
// CWD, subagent completions, and authoritative task snapshots — task-
// notification lines are deliberately marked Skip=true so they don't
// pollute message-event tracking, but the signals they carry must still
// surface to the detector (issue #134). Likewise, task_reminder attachments
// are Skip=true but carry an authoritative TaskSnapshot the tailer must
// apply (issue #282). Returns true when the event counts as substantive
// activity for this pass.
func (t *TranscriptTailer) applySkippedEvent(parsed *ParsedEvent) bool {
	// applyMetadata's return reports whether THIS call retired a standing
	// session error (clearSessionErrorOnRecovery, via applySessionError) —
	// used below alongside the SessionError-ARRIVING check, its mirror image.
	clearedError := t.applyMetadata(parsed)
	substantive := false
	if len(parsed.SubagentCompletions) > 0 {
		t.metrics.SubagentCompletions = append(t.metrics.SubagentCompletions, parsed.SubagentCompletions...)
		substantive = true
	}
	if t.applyBackgroundProcessTerminations(parsed) {
		substantive = true
	}
	if parsed.TaskSnapshot != nil {
		substantive = true
	}
	// A session-level failure arriving on a skipped event must reach the
	// detector (#1799). claudecode's `system`/`api_error` is Skip=true, so a
	// poll whose only new bytes are error lines would otherwise set
	// NoSubstantiveActivity — which the detector short-circuits on (#329) — and
	// the session would never be re-classified. It would sit green for the whole
	// retry window while the tailer held the error, which is the failure the
	// fourth state exists to prevent rather than a cosmetic miss.
	//
	// Unlike AwaySummary below, this is not a passive data upgrade: it changes
	// what STATE the session is in, so it has to reset the idle clock the same
	// way a subagent completion or a background-process exit does.
	if parsed.SessionError != nil {
		substantive = true
	}
	// The mirror image of the block above, on the CLEARING side (#1858).
	// Retiring a standing error changes what STATE the session is in exactly
	// the same way a session error arriving does, so it must reach the
	// detector on the SAME pass rather than sit invisible until whatever
	// transcript activity happens to follow next. Without this, an
	// IsAgentResume event that clears t.sessionError (clearSessionErrorOnRecovery's
	// ClearedByAgentResume path, tailer_session_error.go) carries no OTHER
	// substantive content of its own — the resume prompt IS the whole event,
	// Skip=true and empty of tool calls or subagent signals — so
	// NoSubstantiveActivity would stay true, the detector's #329
	// short-circuit would skip re-classification, and the session would keep
	// READING error until the next real activity (measured against the
	// committed fixture before this line existed: 10-11s later in both
	// captures, the model's actual post-resume inference round-trip, not an
	// artifact of the fixture — and unbounded in the worst case, e.g. a long
	// tool call opening the resumed turn).
	//
	// Reads applyMetadata's return rather than re-deriving "did this event
	// clear an error" from parsed.IsAgentResume/t.sessionError a second time:
	// clearSessionErrorOnRecovery is the only place that knows whether it
	// actually mutated t.sessionError, so it is the only place that should
	// answer this. Any of its three clearing rules counts, not only the
	// IsAgentResume one — a clear is inherently substantive regardless of
	// which rule fired, so this generalizes rather than special-cases.
	if clearedError {
		substantive = true
	}
	// away_summary arrives on a Skip=true system event by design (it must
	// never be promoted to turn_done, issue #329) — but its content is still
	// worth reading, so it's applied here without flipping substantive: a
	// passive data upgrade, not activity that should reset any idle clock.
	if parsed.AwaySummary != nil {
		t.applyAwaySummary(parsed.AwaySummary)
	}
	t.reconcileTaskSnapshot(parsed)
	return substantive
}

// forceIdleFlushDuration is passed to IdleFlush from FlushIdle. Any
// reasonable parser threshold is comfortably below this, so the flusher
// returns its synthesized event whenever a turn is open.
const forceIdleFlushDuration = 24 * time.Hour

// FlushIdle forces the idleFlusher hook regardless of the parser's own
// wall-clock threshold, processing any synthesized event through the same
// pipeline TailAndProcess uses. Returns the updated metrics and a bool
// indicating whether the flusher actually emitted an event (true) or
// returned nil / wasn't implemented (false). Callers use the bool to
// decide whether to re-run downstream classification.
//
// Production daemons rely on the threshold check inside TailAndProcess;
// this method exists for callers (the replay tool, end-of-stream
// shutdown paths) that need to drain the parser's pending turn without
// waiting real wall-clock time.
func (t *TranscriptTailer) FlushIdle() (*SessionMetrics, bool) {
	flusher, ok := t.parser.(idleFlusher)
	if !ok {
		return t.metrics, false
	}
	ev := flusher.IdleFlush(forceIdleFlushDuration)
	if ev == nil {
		return t.metrics, false
	}
	sawUserBlockingClosed := false
	t.processParsedEvent(ev, &sawUserBlockingClosed)
	t.computeMetrics()
	t.trimPassEventTypes()
	if sawUserBlockingClosed {
		t.metrics.SawUserBlockingToolClosedThisPass = true
	}
	// Deliberately no getDefaultModelFromConfig fallback here (unlike
	// TailAndProcess): the replay tool is the primary caller and must stay
	// hermetic (issue #440). If a fallback is ever added, gate it on
	// disableModelConfigFallback so replay doesn't read operator config.
	t.computeContextUtilization()
	return t.metrics, true
}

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
