package vibe

import (
	"errors"
	"io/fs"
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
// A segment opened at a turn end was empty in one session and held, a second
// later, a record that only set the session's title in another
// (isTitleRecord). Two segments were on disk at a time, the older one unlinked
// when the next one appeared. A subagent's store, unified/child-*/, is not a
// session (transcript.VibeUnifiedSessionDir).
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
	entries, err := os.ReadDir(journal)
	if err != nil {
		return ""
	}
	if name := newestSegmentName(entries); name != "" {
		return filepath.Join(journal, name)
	}
	return ""
}

// sessionFolderSegment returns the current segment of the 3.x session whose
// folder is dir, <root>/unified/<session-id> — what Vibe 3.x's post_agent hook
// names as its transcript_path (#2189). It returns "" with no error when dir
// is not a top-level session's folder (a subagent's unified/child-*/ store
// included) or its journal holds no segment or is not there, and an error
// when the journal is there but cannot be listed beneath dir.
//
// dir is the folder a hook receiver confined; nothing inside it has been
// confined. So the journal is opened through an os.Root on dir, which refuses
// a journal/ symlink leading out of the folder ("path escapes from parent")
// rather than following it, and only a regular file is taken for a segment;
// the path returned is dir, journal/ and that file's name
// (TestPostAgentHook_A3xJournalSymlinkOutOfTheFolderIsRefused).
func sessionFolderSegment(dir string) (string, error) {
	if !transcript.IsVibeUnifiedSessionFolder(dir) {
		return "", nil
	}
	entries, err := listJournalBeneath(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	name := newestSegmentName(entries)
	if name == "" {
		return "", nil
	}
	return filepath.Join(dir, transcript.VibeJournalDirName, name), nil
}

// listJournalBeneath lists dir's journal/ through an os.Root opened on dir.
func listJournalBeneath(dir string) ([]os.DirEntry, error) {
	folder, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	journal, err := folder.Open(transcript.VibeJournalDirName)
	if err != nil {
		return nil, err
	}
	defer journal.Close()
	return journal.ReadDir(-1)
}

// newestSegmentName returns the name of the newest segment among a journal's
// entries, or "" when none is a regular file with a segment name. Segment
// names are fixed-width numbers, so the greatest name is the newest; the
// entries need not be sorted (an *os.File's ReadDir does not sort them).
func newestSegmentName(entries []os.DirEntry) string {
	newest := ""
	for _, e := range entries {
		if !e.Type().IsRegular() || !transcript.IsVibeSegmentName(e.Name()) {
			continue
		}
		newest = max(newest, e.Name())
	}
	return newest
}
