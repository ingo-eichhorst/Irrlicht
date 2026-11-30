package vibe

import (
	"os"
	"path/filepath"

	"irrlicht/core/pkg/transcript"
)

// Vibe 3.x keeps a session as a "unified" session store (#2188), not as a
// messages.jsonl:
//
//	<root>/unified/<session-id>/
//	    journal/<16 digits>.jsonl   the session's journal, in rolling segments
//	    meta.json                   working directory, active model
//	    CURRENT, generations/, chunks/, …   not read
//
// Measured on Vibe 3.1.5 (the #2188 captures, see unified_test.go): Vibe wrote
// no messages.jsonl at all. The journal rolled into a new segment, named by
// the sequence number of its first record, at every turn end — and also
// mid-turn: a turn that delegated to a subagent rolled the parent's journal
// five times in 3 s (0001 → 0027 → 0030 → 0040 → 0042 → 0060, only the last
// at the turn end). So a segment is not a turn: it may start with any record.
// A segment opened at a turn end was empty in one session and held the idle
// envelope a second later in another. Two segments were on disk at a time,
// the older one unlinked when the next one appeared. A subagent's store,
// unified/child-*/, is not a session (transcript.VibeUnifiedSessionDir).
//
// Some 2.25 and 2.26 installs run the same backend behind the server-assigned
// experiment vibe_cli_unified_harness_rollout (2.26.1
// vibe/core/experiments/active.py, source-read), so the layout is told apart
// by path shape, never by version.
//
// The path shape — and the 16-digit segment name, the zero-padded sequence
// number of the segment's first record — is stated once, in
// transcript.VibeUnifiedSessionDir, which the daemon's cwd fallback for
// discovery reads too (#2188 review: that fallback had not been taught the
// 3.x layout, so a stale 3.x segment found no cwd).

// unifiedSessionID returns the <session-id> of a 3.x journal segment,
// <root>/unified/<session-id>/journal/<16 digits>.jsonl, and "" for any other
// path — meta.json, CURRENT, generations/, chunks/ and anything outside
// unified/ included, so one session is minted per unified/<id>/ folder.
func unifiedSessionID(path string) string {
	if dir := transcript.VibeUnifiedSessionDir(path); dir != "" {
		return filepath.Base(dir)
	}
	return ""
}

// currentSegment is the Source's CurrentTranscript (#2187): given any segment
// path of a 3.x session, including one Vibe has just unlinked, it returns the
// newest segment of that session still on disk, or "" when none is left. It
// lists the session's journal/ folder rather than trusting the order of
// watcher events.
//
// It answers "" for every path that is not a 3.x journal segment. The opt-in
// is per adapter, so the detector asks it about 2.x messages.jsonl paths too;
// "" is what keeps a 2.x transcript's Remove ending its session and stops the
// detector following a 2.x session anywhere else
// (TestCurrentTranscript_IgnoresNonSegments,
// TestSessionDetector_VibeLegacySessionUnchangedByTheOptIn).
func currentSegment(path string) string {
	if unifiedSessionID(path) == "" {
		return ""
	}
	journal := filepath.Dir(path)
	return newestSegment(journal)
}

// sessionFolderSegment returns the current segment of the 3.x session whose
// folder is dir, <root>/unified/<session-id> — what Vibe 3.x's post_agent hook
// names as its transcript_path (#2189) — and "" when dir is not a top-level
// session's folder (a subagent's unified/child-*/ store included) or its
// journal holds no segment.
func sessionFolderSegment(dir string) string {
	if !transcript.IsVibeUnifiedSessionFolder(dir) {
		return ""
	}
	return newestSegment(transcript.VibeUnifiedJournalDir(dir))
}

// newestSegment returns the newest segment in a 3.x journal folder, or "" when
// it holds none or cannot be listed.
func newestSegment(journal string) string {
	entries, err := os.ReadDir(journal)
	if err != nil {
		return ""
	}
	// os.ReadDir returns the entries sorted by name, and segment names are
	// fixed-width numbers, so the last segment in the listing is the newest.
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Type().IsRegular() && transcript.IsVibeSegmentName(e.Name()) {
			return filepath.Join(journal, e.Name())
		}
	}
	return ""
}
