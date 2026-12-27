package services

import (
	"fmt"
	"os"
	"path/filepath"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// Rolling transcript segments (#2187): the session detector's handling for an
// adapter that declares agent.FilesUnderRoot.CurrentTranscript. The two entry
// points stay with the code they extend — handleTranscriptEvent's Remove case
// and followRolledTranscript's opt-in branch — and everything they call is
// here.

// onSegmentRotated handles the Remove of a segment while the session still has
// a segment on disk (#2187): next is the one the adapter's resolver names. A
// rolling-segment adapter unlinks its old segment once the new one exists, and
// the resolver reads the disk, so this holds whichever of the Create and the
// Remove the watcher delivered first. handleTranscriptEvent records no
// transcript_removed for it: nothing ended, and the tools that read recordings
// take that event as the session's end. It
// re-points the session there unless a create or activity event already did.
// It runs instead of onRemoved, so none of a real removal's steps happen —
// including the cancel of a pending debounced activity event, deliberately:
// the coalesced event may carry the old segment's last writes, and
// retargetToCurrentSegment processes it against the segment the session is on.
func (d *SessionDetector) onSegmentRotated(ev agent.Event, next string) {
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		fmt.Sprintf("transcript segment %s removed — session continues in %s, not marking ready",
			filepath.Base(ev.TranscriptPath), filepath.Base(next)))

	// The Load is inside the session-state lock, as processActivity's is
	// (#2161): the debounce goroutine's activity pass can follow the session
	// to next, read the turn end and save it ready while this Remove is on the
	// watcher loop, and a copy loaded before that save would pass the check
	// below and put the older state back
	// (TestOnSegmentRotated_NeverOverwritesAConcurrentFollow, seen red with the
	// Load outside). onRelocated still loads outside; it is claude-code's path
	// and left as it was.
	d.pidMgr.WithSessionStateLock(func() {
		state, err := d.repo.Load(ev.SessionID)
		if err != nil || state == nil {
			return
		}
		if state.TranscriptPath == next {
			return // a create or activity event already followed the rotation
		}
		d.switchSegment(state, next)
		state.UpdatedAt = d.nowFn().Unix()
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetector, ev.SessionID,
				fmt.Sprintf("failed to save rotated transcript path: %v", err))
			return
		}
		d.broadcast(outbound.PushTypeUpdated, state)
	})
}

// rollsSegments reports whether adapter declares a rolling-segment resolver
// (#2187), the opt-in every piece of segment handling is gated on.
func (d *SessionDetector) rollsSegments(adapter string) bool {
	return d.currentTranscripts[adapter] != nil
}

// currentSegment asks adapter's rolling-segment resolver (#2187) for the
// current segment of the session that path belongs to. It returns "" for an
// adapter that declares no resolver, for an empty path, and when the resolver
// finds no segment left on disk.
func (d *SessionDetector) currentSegment(adapter, path string) string {
	resolve := d.currentTranscripts[adapter]
	if resolve == nil || path == "" {
		return ""
	}
	return resolve(path)
}

// followSegment is followRolledTranscript's rule for an adapter that declares
// a rolling-segment resolver (#2187): it moves state onto candidate only when
// the resolver names candidate as the session's current segment, so a late
// event from an older segment never moves the session back, whatever its
// mtime. It reports whether it moved the session.
func (d *SessionDetector) followSegment(state *session.SessionState, candidate string) bool {
	if !d.isCurrentSegment(state, candidate) {
		return false
	}
	d.switchSegment(state, candidate)
	return true
}

// isCurrentSegment reports whether candidate is a different file of the
// session than the one it is on, and the one the adapter's resolver names as
// current. It compares no mtimes: the resolver decides.
func (d *SessionDetector) isCurrentSegment(state *session.SessionState, candidate string) bool {
	return candidate != "" && candidate != state.TranscriptPath &&
		d.currentSegment(state.Adapter, candidate) == candidate
}

// switchSegment moves state onto next, the segment the adapter's resolver
// names as current (#2187), and drops the tailer cache of the segment the
// session leaves. Callers hold PIDManager.WithSessionStateLock and persist
// state themselves. Two of its steps exist for a failure measured without
// them; tools/lib/segment-rotation-mutations_test.sh removes each and re-runs
// the named test:
//
//   - It reads what is left of the segment the session leaves before dropping
//     that segment's tailer. The agent writes the end of a turn there just
//     before it rotates, so that write's event can still be coalesced in the
//     debounce window; once the tailer is gone, nothing reads it again, and
//     the session stayed working
//     (TestSessionDetector_SegmentRotation_OldSegmentTailIsRead). It only
//     helps while the old segment is still on disk with bytes in it, so it is
//     skipped otherwise — on the Remove path the old segment is already
//     unlinked, and its unread tail is lost.
//   - It reads the segments in between the same way, when the agent rolled more
//     than once before a pass followed it, or while no daemon ran. The turn can
//     have ended in one of them, and the current segment does not say so: Vibe's
//     title record is skipped (#2334;
//     TestVibeTitleRecord_TurnEndedInASegmentBetween, and that test's mutation
//     is in turn-end-window-mutations_test.sh).
//   - It resets LastTranscriptSize, which measured the file the session
//     leaves. Compared against the new segment's size it read as growth and
//     bounced a ready session to working
//     (TestSessionDetector_SegmentRotation_NoBounceAfterRotation).
func (d *SessionDetector) switchSegment(state *session.SessionState, next string) {
	d.log.LogInfo(logComponentSessionDetector, state.SessionID,
		fmt.Sprintf("transcript continued in segment %s — following it", filepath.Base(next)))
	for _, segment := range append([]string{state.TranscriptPath}, d.segmentsBetween(state, next)...) {
		state.TranscriptPath = segment
		if fi, err := os.Stat(segment); err == nil && fi.Size() > 0 {
			d.enricher.RefreshMetrics(state)
			d.stashEventTypes(state) // the old segment's tail, for the next pass line (#2222)
		}
		d.enricher.PruneMetrics(segment)
	}
	state.TranscriptPath = next
	state.LastTranscriptSize = 0
}

// segmentsBetween lists the segments on disk that the session rolled through
// between the one it is on and next, oldest first.
func (d *SessionDetector) segmentsBetween(state *session.SessionState, next string) []string {
	dir, last := filepath.Split(next)
	if filepath.Dir(state.TranscriptPath) != filepath.Clean(dir) {
		return nil
	}
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		return nil
	}
	var between []string
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.Name() > filepath.Base(state.TranscriptPath) && e.Name() < last &&
			d.currentSegment(state.Adapter, path) == next {
			between = append(between, path)
		}
	}
	return between
}

// turnEndedUnjudged reports whether a session still counted as working is known
// to have finished its turn, for an adapter whose transcript rolls. The turn
// end was then read by switchSegment, which judges nothing, and the next pass
// has to, even when all it reads itself is a skipped record. Without this a
// session with no turn-end hook stayed working until the refresh of stale
// working sessions got to it, 10 s later in one measured run
// (TestVibeTitleRecord_InTheTurnEndsOwnWindow is red without it).
func (d *SessionDetector) turnEndedUnjudged(state *session.SessionState) bool {
	return d.rollsSegments(state.Adapter) && state.State == session.StateWorking && state.Metrics.IsAgentDone()
}

// unwrittenSegment reports whether path is a zero-byte segment of an adapter
// that declares a rolling-segment resolver (#2187) — a segment the agent has
// created and not yet written, which is what a rotation at the end of a turn
// leaves the session on. A metrics pass over it is skipped: the tailer for a
// path it has not read before returns zero-valued metrics rather than nil, and
// MergeMetrics copies the per-pass fields verbatim, so the pass erased the
// LastEventType the session's state was classified from
// (TestSessionDetector_SegmentRotation_UnwrittenSegmentKeepsMetrics). A file
// that cannot be stat'ed is not reported, so its pass runs as before.
//
// Zero bytes approximates "the tailer has read no complete line" from
// outside the tailer. It misses a segment whose first line is still partly
// written, or whose first lines the parser all skips. A pass over either keeps
// what is known of a finished turn (SessionMetrics.KeepFinishedTurn, #2334) and
// erases the fields of one that is still running. The first kind reads as
// growth with a finished turn, so it bounces a ready session through working
// when no hook ended that turn. Vibe hands each record to one unbuffered write
// (source-read, 3.2.9 _storage.py _append_journal_record), so a pass should not
// meet that kind there; another adapter that opts in has to check both.
func (d *SessionDetector) unwrittenSegment(adapter, path string) bool {
	if !d.rollsSegments(adapter) {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Size() == 0
}

// retargetToCurrentSegment points every activity pass of an adapter that
// declares a rolling-segment resolver at the segment the session is on
// (#2187), so such a session is always read at state.TranscriptPath. The case
// that needs it is a late event from a segment the session has left: a
// coalesced debounce event or a background-probe nudge that captured the old
// path. Processed against
// its own path it re-created a tailer for an unlinked file and, because the
// growth check treats a file it cannot stat as grown, bounced a ready session
// to working (TestSessionDetector_SegmentRotation_NoBounceAfterRotation,
// "unlinked old segment"). Runs after followRolledTranscript, so an event from
// the newest segment has already moved the session and is left as it is.
func (d *SessionDetector) retargetToCurrentSegment(state *session.SessionState, ev agent.Event) agent.Event {
	if !d.rollsSegments(state.Adapter) || ev.TranscriptPath == "" {
		return ev
	}
	if state.TranscriptPath != "" {
		ev.TranscriptPath = state.TranscriptPath
	}
	return ev
}
