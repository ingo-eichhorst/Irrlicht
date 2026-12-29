package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/vibe"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// Issue #2199: Vibe 3.x keeps a session's journal as rolling segments
// (unified/<id>/journal/<16 digits>.jsonl), and the daemon records every
// transcript_activity's file_size relative to the segment it fired on. The
// mistral-vibe-v3 driver hands the rig ONE transcript — the archived segments
// merged by journal-archive.sh's journal_merge — plus segments.json, the byte
// offset at which each segment starts in that merge. These tests build both
// from the #2188 capture's four committed 3.1.5 segments, the corpus
// journal-archive_test.sh and driver-stub_test.sh also use.

const issue2199SessionID = "6fa8ed43-24d0-e578-676b-b084370488a3"

// issue2199LiveJournal is where the daemon saw the segments: the paths the
// synthetic sidecar's events carry. Only the basename is ever matched.
const issue2199LiveJournal = "/vibe-home/logs/session/unified/" + issue2199SessionID + "/journal/"

// issue2199Segment is one archived segment after the merge: its basename, the
// offset of its first kept line in the merged transcript, and the
// segment-relative size after each of its kept lines — the file_size the
// daemon records for a write that ends that line.
type issue2199Segment struct {
	name    string
	offset  int64
	lineEnd []int64
}

func issue2199CorpusDir(t *testing.T) string {
	t.Helper()
	return mustAbs(t, filepath.Join("..", "..", "..", "..", "core", "adapters", "inbound", "agents",
		"vibe", "testdata", "vibe-3.1.5", "unified", issue2199SessionID, "journal"))
}

// issue2199Merge is the test's own oracle for journal_merge (whose comment in
// replaydata/agents/mistral-vibe-v3/journal-archive.sh is the specification):
// segments in name order, every line newline-terminated, only lines that parse
// as a JSON object kept, byte for byte, and each segment's offset the number
// of bytes kept before it. TestIssue2199_JournalMergeWritesWhatReplayReads
// holds the real journal_merge to this oracle.
func issue2199Merge(t *testing.T) ([]byte, []issue2199Segment) {
	t.Helper()
	dir := issue2199CorpusDir(t)
	paths, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	sort.Strings(paths)
	if len(paths) != 4 {
		t.Fatalf("expected the 4 committed 3.1.5 journal segments under %s, found %d", dir, len(paths))
	}
	var merged bytes.Buffer
	segs := make([]issue2199Segment, 0, len(paths))
	for _, p := range paths {
		body, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		seg, kept := issue2199MergeSegment(filepath.Base(p), body, merged.Len())
		merged.Write(kept)
		segs = append(segs, seg)
	}
	return merged.Bytes(), segs
}

// issue2199MergeSegment returns one segment's kept lines and its entry, given
// how many bytes the merge already holds.
func issue2199MergeSegment(name string, body []byte, offset int) (issue2199Segment, []byte) {
	seg := issue2199Segment{name: name, offset: int64(offset)}
	var kept bytes.Buffer
	var rel int64
	for _, line := range strings.SplitAfter(string(body), "\n") {
		rel += int64(len(line))
		if issue2199KeepsLine(line) {
			kept.WriteString(strings.TrimSuffix(line, "\n") + "\n")
			seg.lineEnd = append(seg.lineEnd, rel)
		}
	}
	return seg, kept.Bytes()
}

// issue2199KeepsLine is the merge's filter: a line that parses as a JSON object.
func issue2199KeepsLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "{") && json.Valid([]byte(line))
}

// issue2199Layout renders segments.json for the given segments.
func issue2199Layout(segs []issue2199Segment) string {
	var b strings.Builder
	b.WriteString(`{"schema_version":1,"segments":[`)
	for i, s := range segs {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"name":%q,"offset":%d}`, s.name, s.offset)
	}
	b.WriteString("]}\n")
	return b.String()
}

// issue2199Sidecar renders the events.jsonl a daemon would record for the
// segments: a transcript_new for each segment as it appears, and one
// transcript_activity per line carrying the SEGMENT-RELATIVE size and the
// segment's own path. The events are spaced wider than the replay's 2 s
// debounce, so every one of them is classified on its own, the way a
// transcript-only replay with a zero debounce classifies every line.
func issue2199Sidecar(segs []issue2199Segment) string {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var b strings.Builder
	seq := int64(0)
	emit := func(ev lifecycle.Event) {
		seq++
		ev.Seq = seq
		ev.Timestamp = t0.Add(time.Duration(seq) * 3 * time.Second)
		ev.SessionID = issue2199SessionID
		ev.Adapter = vibe.AdapterName
		line, _ := json.Marshal(ev)
		b.Write(line)
		b.WriteString("\n")
	}
	for _, s := range segs {
		emit(lifecycle.Event{Kind: lifecycle.KindTranscriptNew, TranscriptPath: issue2199LiveJournal + s.name})
		for _, end := range s.lineEnd {
			emit(lifecycle.Event{Kind: lifecycle.KindTranscriptActivity, TranscriptPath: issue2199LiveJournal + s.name, FileSize: end})
		}
	}
	return b.String()
}

// issue2199Recording lays a recording directory out the way the rig promotes
// one: transcript.jsonl, events.jsonl and, when layout is non-empty,
// segments.json. It returns the transcript and sidecar paths.
func issue2199Recording(t *testing.T, transcript []byte, sidecar, layout string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	transcriptPath := filepath.Join(dir, "transcript.jsonl")
	sidecarPath := filepath.Join(dir, eventsSidecarName)
	writeFile(t, transcriptPath, string(transcript))
	writeFile(t, sidecarPath, sidecar)
	if layout != "" {
		// The literal, not the production constant: the name is the stored
		// format, and a test that read it from the code would follow a rename.
		writeFile(t, filepath.Join(dir, "segments.json"), layout)
	}
	return transcriptPath, sidecarPath
}

// issue2199Settings is the configuration both replays below run with. A zero
// debounce makes the transcript-only engine classify every line on its own
// (batchByDebounce); the sidecar replay reads it as its 2 s default, which the
// sidecar's 3 s spacing never coalesces.
func issue2199Settings() reportSettings {
	return reportSettings{Adapter: vibe.AdapterName, FlickerMaxDuration: 10 * time.Second}
}

func issue2199StatePath(trs []transition) string {
	out := make([]string, 0, len(trs))
	for _, tr := range trs {
		out = append(out, fmt.Sprintf("%s->%s@%d", tr.PrevState, tr.NewState, tr.EventIndex))
	}
	return strings.Join(out, " ")
}

// issue2199MustReplace edits s once, failing the test when oldText is not in it,
// so a case can never silently test the unedited input.
func issue2199MustReplace(t *testing.T, s, oldText, newText string) string {
	t.Helper()
	if !strings.Contains(s, oldText) {
		t.Fatalf("test edit does not apply: %q not found", oldText)
	}
	return strings.Replace(s, oldText, newText, 1)
}

// issue2199EmptySegmentAtEOF is the segment Vibe opens at a turn end, before
// it holds a line: journal_merge lists it at the end of the merged journal.
func issue2199EmptySegmentAtEOF(merged []byte) issue2199Segment {
	return issue2199Segment{name: "0000000000000079.jsonl", offset: int64(len(merged))}
}

// issue2199TurnEnds counts working → ready transitions.
func issue2199TurnEnds(trs []transition) int {
	n := 0
	for _, tr := range trs {
		if tr.PrevState == session.StateWorking && tr.NewState == session.StateReady {
			n++
		}
	}
	return n
}

// TestReplayWithSidecar_Issue2199_SegmentedJournalReachesEveryTurn is the
// red-first test for #2199. The four-segment journal holds four turns, the
// fourth interrupted. Before the change, the sidecar replay read every later
// segment's sizes as offsets into the merged file: turn 1 replayed, then its
// transitions landed on the wrong lines and turns 3 and 4 never appeared
// (as run: `->ready@-1 ready->working@0 working->ready@12 ready->working@27
// working->ready@27 ready->working@28`). With segments.json it must reach every
// turn, and since each line is classified on its own in both modes, its state
// path must be the transcript-only replay's, line for line.
func TestReplayWithSidecar_Issue2199_SegmentedJournalReachesEveryTurn(t *testing.T) {
	merged, segs := issue2199Merge(t)
	// Each earlier segment's last event ends exactly at the next segment's
	// offset, so the good path also runs the "past that segment's end"
	// refusal's boundary and must not trip it.
	for i := 0; i+1 < len(segs); i++ {
		if last, span := segs[i].lineEnd[len(segs[i].lineEnd)-1], segs[i+1].offset-segs[i].offset; last != span {
			t.Fatalf("segment %s ends at %d, but the next starts %d bytes after it", segs[i].name, last, span)
		}
	}
	transcriptPath, sidecarPath := issue2199Recording(t, merged, issue2199Sidecar(segs), issue2199Layout(segs))

	want, err := replay(transcriptPath, issue2199Settings())
	if err != nil {
		t.Fatalf("transcript-only replay: %v", err)
	}
	got, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
	if err != nil {
		t.Fatalf("sidecar replay: %v", err)
	}

	// The transcript-only path is the reference, so it must itself show the
	// four turns, or an agreement below would prove nothing.
	if n := issue2199TurnEnds(want.Transitions); n != 4 {
		t.Fatalf("transcript-only replay of the merged journal ends %d turns, want 4: %s",
			n, issue2199StatePath(want.Transitions))
	}

	// The transcript-only engine indexes lines; the sidecar replay indexes its
	// transcript_activity events. Both are one per kept line, in order, so the
	// two indices name the same line.
	if g, w := issue2199StatePath(got.Transitions), issue2199StatePath(want.Transitions); g != w {
		t.Errorf("sidecar replay over %d segments diverges from the transcript-only replay of the same merged file\n got: %s\nwant: %s",
			len(segs), g, w)
	}
}

// issue2199Refusal is one defect in otherwise good data, and the words the
// not-drivable reason must name it by.
type issue2199Refusal struct {
	name, layout, sidecar, wantReason string
}

// issue2199Refusals builds the refusal cases from the good merge. The
// line-start case moves the LAST segment, which has no next offset: moving an
// earlier one would also make it shorter than its own events, and the
// segment-end check would refuse it whatever the line-start check did.
func issue2199Refusals(t *testing.T, merged []byte, segs []issue2199Segment) []issue2199Refusal {
	good, sidecar := issue2199Layout(segs), issue2199Sidecar(segs)
	withOffsets := func(offsets ...int64) string {
		mut := append([]issue2199Segment(nil), segs...)
		for i := range mut {
			mut[i].offset = offsets[i]
		}
		return issue2199Layout(mut)
	}
	seg15 := issue2199LiveJournal + segs[1].name
	firstOn15 := fmt.Sprintf(`%s","file_size":%d`, seg15, segs[1].lineEnd[0])
	return []issue2199Refusal{
		{"a sized event on a segment the layout does not list", issue2199Layout(segs[:3]), sidecar, "segment 0000000000000071.jsonl, which segments.json does not list"},
		{"a sized event with no transcript_path", good, issue2199MustReplace(t, sidecar, `"transcript_path":"`+firstOn15, fmt.Sprintf(`"file_size":%d`, segs[1].lineEnd[0])), "no transcript_path"},
		{"a sized event past its segment's end", good, issue2199MustReplace(t, sidecar, firstOn15, fmt.Sprintf(`%s","file_size":%d`, seg15, segs[2].offset-segs[1].offset+1)), "past that segment's end"},
		{"the first offset is not 0", withOffsets(segs[1].offset, segs[1].offset, segs[2].offset, segs[3].offset), sidecar, "the first segment starts at byte"},
		{"offsets that do not ascend", withOffsets(0, segs[2].offset, segs[1].offset, segs[3].offset), sidecar, "not after the previous segment's"},
		{"an offset past the end of the transcript", withOffsets(0, segs[1].offset, segs[2].offset, int64(len(merged))+1), sidecar, "past the end of the transcript"},
		{"an offset that is not a line start", withOffsets(0, segs[1].offset, segs[2].offset, segs[3].offset+1), sidecar, "not the start of a line"},
		{"a duplicated segment", issue2199Layout([]issue2199Segment{segs[0], segs[1], {name: segs[1].name, offset: segs[2].offset}, segs[3]}), sidecar, "lists segment 0000000000000015.jsonl twice"},
		{"no segments", `{"schema_version":1,"segments":[]}`, sidecar, "lists no segments"},
		{"an unknown schema version", issue2199MustReplace(t, good, `"schema_version":1`, `"schema_version":2`), sidecar, "schema_version 2"},
		{"a field this reader does not know", issue2199MustReplace(t, good, `"offset":0}`, `"offset":0,"extra":1}`), sidecar, `unknown field "extra"`},
		{"content after the layout object", good + good, sidecar, "content after the layout object"},
		{"a layout that is not JSON", "not json\n", sidecar, "segments.json: "},
	}
}

// TestReplayWithSidecar_Issue2199_LayoutFailsLoudly pins the refusals: a
// layout that cannot be trusted, or an event it cannot place, makes the
// sidecar not drivable — the replay falls back to transcript-only and says why
// — rather than replaying against the wrong bytes.
func TestReplayWithSidecar_Issue2199_LayoutFailsLoudly(t *testing.T) {
	merged, segs := issue2199Merge(t)
	for _, tc := range issue2199Refusals(t, merged, segs) {
		t.Run(tc.name, func(t *testing.T) {
			transcriptPath, sidecarPath := issue2199Recording(t, merged, tc.sidecar, tc.layout)
			_, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
			if !errors.Is(err, errSidecarNotDrivable) {
				t.Fatalf("replay error = %v, want errSidecarNotDrivable", err)
			}
			if !strings.Contains(err.Error(), tc.wantReason) {
				t.Errorf("reason %q does not name the defect (want %q)", err, tc.wantReason)
			}
			assertIssue2199Fallback(t, transcriptPath, sidecarPath, tc.wantReason)
		})
	}
}

// assertIssue2199Fallback requires the dispatcher to turn a refusal into the
// recorded transcript-only fallback, naming the defect and no path: the
// reason lands in a committed golden, and an absolute path would make that
// golden differ between clones.
func assertIssue2199Fallback(t *testing.T, transcriptPath, sidecarPath, wantReason string) {
	t.Helper()
	report, drove, err := dispatchReplay(transcriptPath, sidecarPath, true, issue2199Settings())
	if err != nil {
		t.Fatalf("dispatchReplay: %v, want a transcript-only fallback", err)
	}
	if drove {
		t.Fatalf("dispatchReplay drove the sidecar, want a transcript-only fallback naming %q", wantReason)
	}
	if !strings.Contains(report.SidecarFallback, wantReason) {
		t.Errorf("SidecarFallback %q does not name %q", report.SidecarFallback, wantReason)
	}
	if strings.Contains(report.SidecarFallback, "/") {
		t.Errorf("SidecarFallback %q contains a path — goldens would differ between clones", report.SidecarFallback)
	}
}

// TestReplayWithSidecar_Issue2199_UnreadableLayoutFailsLoudly: a segments.json
// that exists but cannot be read is a refusal, not the "no layout" reading —
// only a missing file means a recording has none.
func TestReplayWithSidecar_Issue2199_UnreadableLayoutFailsLoudly(t *testing.T) {
	merged, segs := issue2199Merge(t)
	transcriptPath, sidecarPath := issue2199Recording(t, merged, issue2199Sidecar(segs), "")
	if err := os.Mkdir(filepath.Join(filepath.Dir(transcriptPath), "segments.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
	if !errors.Is(err, errSidecarNotDrivable) || !strings.Contains(err.Error(), "segments.json: cannot be read") {
		t.Fatalf("replay error = %v, want errSidecarNotDrivable naming an unreadable segments.json", err)
	}
	assertIssue2199Fallback(t, transcriptPath, sidecarPath, "segments.json: cannot be read")
}

// TestReplayWithSidecar_Issue2199_LayoutBoundariesAreAccepted locks the two
// edges the refusals must leave alone:
//   - a last segment with no lines yet, listed at the transcript's end — the
//     empty segment Vibe opens at a turn end, which journal_merge lists at EOF;
//   - an event on the last segment past the end of the transcript, which has
//     no next segment to overrun and is clamped to EOF as in any single-file
//     recording.
//
// Both must replay the same state path as the plain four-segment layout.
func TestReplayWithSidecar_Issue2199_LayoutBoundariesAreAccepted(t *testing.T) {
	merged, segs := issue2199Merge(t)
	layout, sidecar := issue2199Layout(segs), issue2199Sidecar(segs)
	transcriptPath, sidecarPath := issue2199Recording(t, merged, sidecar, layout)
	base, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
	if err != nil {
		t.Fatalf("four-segment replay: %v", err)
	}
	empty := issue2199EmptySegmentAtEOF(merged)
	last := segs[len(segs)-1]
	lastEnd := last.lineEnd[len(last.lineEnd)-1]
	lastEvent := func(size int64) string {
		return fmt.Sprintf(`%s%s","file_size":%d}`, issue2199LiveJournal, last.name, size)
	}
	cases := []struct{ name, layout, sidecar string }{
		{"an empty last segment at EOF", issue2199Layout(append(append([]issue2199Segment(nil), segs...), empty)), sidecar},
		{"a last-segment event past EOF", layout, issue2199MustReplace(t, sidecar, lastEvent(lastEnd), lastEvent(lastEnd+500))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transcriptPath, sidecarPath := issue2199Recording(t, merged, tc.sidecar, tc.layout)
			got, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
			if err != nil {
				t.Fatalf("replay refused a valid layout: %v", err)
			}
			if g, w := issue2199StatePath(got.Transitions), issue2199StatePath(base.Transitions); g != w {
				t.Errorf("state path changed\n got: %s\nwant: %s", g, w)
			}
		})
	}
}

// TestIssue2199_JournalMergeWritesWhatReplayReads is the contract between the
// producer and the reader: it runs the real journal_merge over the corpus plus
// an empty last segment, requires the merged journal to be the oracle's bytes,
// and requires loadSegmentLayout to accept the layout it wrote with the
// oracle's offsets (the empty segment at EOF). Without bash or jq it fails
// rather than skips: a contract nobody checked is not a contract that held.
func TestIssue2199_JournalMergeWritesWhatReplayReads(t *testing.T) {
	merged, segs := issue2199Merge(t)
	segs = append(segs, issue2199EmptySegmentAtEOF(merged))
	transcriptPath := issue2199RunJournalMerge(t, segs)

	got, err := os.ReadFile(transcriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, merged) {
		t.Fatalf("journal_merge wrote %d bytes, the oracle merges %d", len(got), len(merged))
	}
	_, layout, err := loadSegmentLayout(transcriptPath, got, issue2199SessionID)
	if err != nil {
		t.Fatalf("replay refuses the layout journal_merge wrote: %v", err)
	}
	if g, w := fmt.Sprint(layout.Segments), issue2199LayoutRecords(segs); g != w {
		t.Errorf("journal_merge's layout\n got: %s\nwant: %s", g, w)
	}
}

// issue2199RunJournalMerge archives segs (each corpus segment by name, any
// other name as an empty segment) and runs the real journal_merge over them,
// returning the merged journal's path; segments.json is beside it.
func issue2199RunJournalMerge(t *testing.T, segs []issue2199Segment) string {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required to run journal_merge: %v", tool, err)
		}
	}
	archive := t.TempDir()
	segDir := filepath.Join(archive, "s", "segments")
	if err := os.MkdirAll(segDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range segs {
		body, _ := os.ReadFile(filepath.Join(issue2199CorpusDir(t), s.name))
		writeFile(t, filepath.Join(segDir, s.name), string(body))
	}
	lib := filepath.Join(replaydataRoot(t), "mistral-vibe-v3", "journal-archive.sh")
	cmd := exec.Command("bash", "-c", `source "$1" && JOURNAL_ARCHIVE="$2" && journal_merge s`, "bash", lib, archive)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("journal_merge: %v\n%s", err, out)
	}
	return filepath.Join(archive, "s", "transcript.jsonl")
}

func issue2199LayoutRecords(segs []issue2199Segment) string {
	out := make([]layoutRecord, 0, len(segs))
	for _, s := range segs {
		out = append(out, layoutRecord{Name: s.name, Offset: s.offset})
	}
	return fmt.Sprint(out)
}
