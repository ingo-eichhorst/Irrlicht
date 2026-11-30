package vibe

import (
	"os"
	"path/filepath"
	"regexp"
)

// Vibe 3.x keeps a session as a "unified" session store (#2188), not as a
// messages.jsonl:
//
//	<root>/unified/<session-id>/
//	    journal/<16 digits>.jsonl   the session's journal, in rolling segments
//	    meta.json                   working directory, active model
//	    CURRENT, generations/, chunks/, …   not read
//
// Measured on Vibe 3.1.5 (2026-11-29 capture, see unified_test.go): Vibe wrote
// no messages.jsonl at all; the journal rolled into a new, empty segment at
// every turn end, named by the sequence number of its first record; and two
// segments were on disk at a time, the older one unlinked when the next one
// appeared. Some 2.25 and 2.26 installs run the same backend behind the
// server-assigned experiment vibe_cli_unified_harness_rollout (2.26.1
// vibe/core/experiments/active.py, source-read), so the layout is told apart
// by path shape, never by version.
const (
	unifiedDirName = "unified"
	journalDirName = "journal"
)

// segmentNameRegex matches a journal segment's file name: the zero-padded,
// 16-digit sequence number of its first record (0000000000000042.jsonl in the
// capture). Fixed width, so the names sort in sequence order.
var segmentNameRegex = regexp.MustCompile(`^[0-9]{16}\.jsonl$`)

// unifiedSessionID returns the <session-id> of a 3.x journal segment,
// <root>/unified/<session-id>/journal/<16 digits>.jsonl, and "" for any other
// path — meta.json, CURRENT, generations/, chunks/ and anything outside
// unified/ included, so one session is minted per unified/<id>/ folder.
func unifiedSessionID(path string) string {
	if !segmentNameRegex.MatchString(filepath.Base(path)) {
		return ""
	}
	journal := filepath.Dir(path)
	if filepath.Base(journal) != journalDirName {
		return ""
	}
	sessionDir := filepath.Dir(journal)
	if filepath.Base(filepath.Dir(sessionDir)) != unifiedDirName {
		return ""
	}
	id := filepath.Base(sessionDir)
	if isEmptyOrRootDirName(id) {
		return ""
	}
	return id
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
	entries, err := os.ReadDir(journal)
	if err != nil {
		return ""
	}
	// os.ReadDir returns the entries sorted by name, and segment names are
	// fixed-width numbers, so the last segment in the listing is the newest.
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Type().IsRegular() && segmentNameRegex.MatchString(e.Name()) {
			return filepath.Join(journal, e.Name())
		}
	}
	return ""
}

// sessionDirOf returns the folder that holds a session's meta.json: for a 3.x
// journal segment the unified/<session-id>/ folder two levels up, for a 2.x
// messages.jsonl the folder it sits in.
func sessionDirOf(transcriptPath string) string {
	if unifiedSessionID(transcriptPath) != "" {
		return filepath.Dir(filepath.Dir(transcriptPath))
	}
	return filepath.Dir(transcriptPath)
}
