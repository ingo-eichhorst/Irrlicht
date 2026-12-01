package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/vibe"
	"irrlicht/core/domain/lifecycle"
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
// segment-relative size after each of its lines — the file_size the daemon
// records for a write that ends that line.
type issue2199Segment struct {
	name    string
	offset  int64
	lineEnd []int64
}

// issue2199Merge merges the committed 3.1.5 journal the way journal_merge
// does: segments in name order, every line newline-terminated (`awk 1`), and
// only lines that parse as a JSON object kept (`jq -rR 'select((fromjson? |
// type) == "object")'`). A segment's offset is where its first kept line
// starts in the merged output, which is how journal_merge computes it.
func issue2199Merge(t *testing.T) ([]byte, []issue2199Segment) {
	t.Helper()
	dir := mustAbs(t, filepath.Join("..", "..", "..", "..", "core", "adapters", "inbound", "agents",
		"vibe", "testdata", "vibe-3.1.5", "unified", issue2199SessionID, "journal"))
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
		seg := issue2199Segment{name: filepath.Base(p), offset: int64(merged.Len())}
		var rel int64
		for _, line := range strings.SplitAfter(string(body), "\n") {
			if line == "" {
				continue
			}
			rel += int64(len(line))
			text := strings.TrimSuffix(line, "\n")
			if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimSpace(text), "{") {
				continue
			}
			merged.WriteString(text + "\n")
			seg.lineEnd = append(seg.lineEnd, rel)
		}
		segs = append(segs, seg)
	}
	return merged.Bytes(), segs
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

func issue2199StatePath(trs []transition) []string {
	out := make([]string, 0, len(trs))
	for _, tr := range trs {
		out = append(out, fmt.Sprintf("%s->%s@%d", tr.PrevState, tr.NewState, tr.EventIndex))
	}
	return out
}

// TestReplayWithSidecar_Issue2199_SegmentedJournalReachesEveryTurn is the
// red-first test for #2199. The four-segment journal holds four turns, the
// fourth interrupted; a sidecar replay that read every recorded size as an
// offset into the merged file consumed nothing once a later segment's sizes
// fell below what it had already read, and lost the later turns' transitions.
// With segments.json the sidecar replay must reach every turn, and since each
// line is classified on its own in both modes, its state path must be the
// transcript-only replay's, line for line.
func TestReplayWithSidecar_Issue2199_SegmentedJournalReachesEveryTurn(t *testing.T) {
	merged, segs := issue2199Merge(t)
	// Each earlier segment's last event ends exactly at the next segment's
	// offset, so the good path also runs the "past that segment's end"
	// refusal's boundary and must not trip it.
	for i := 0; i+1 < len(segs); i++ {
		if last := segs[i].lineEnd[len(segs[i].lineEnd)-1]; last != segs[i+1].offset-segs[i].offset {
			t.Fatalf("segment %s ends at %d, but the next starts %d bytes after it", segs[i].name, last, segs[i+1].offset-segs[i].offset)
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
	readies := 0
	for _, tr := range want.Transitions {
		if tr.PrevState == "working" && tr.NewState == "ready" {
			readies++
		}
	}
	if readies != 4 {
		t.Fatalf("transcript-only replay of the merged journal ends %d turns, want 4: %v",
			readies, issue2199StatePath(want.Transitions))
	}

	// The transcript-only engine indexes lines; the sidecar replay indexes its
	// transcript_activity events. Both are one per kept line, in order, so the
	// two indices name the same line.
	wantPath, gotPath := issue2199StatePath(want.Transitions), issue2199StatePath(got.Transitions)
	if strings.Join(gotPath, " ") != strings.Join(wantPath, " ") {
		t.Errorf("sidecar replay over %d segments diverges from the transcript-only replay of the same merged file\n got: %v\nwant: %v",
			len(segs), gotPath, wantPath)
	}
}

// TestReplayWithSidecar_Issue2199_LayoutFailsLoudly pins the refusals: a
// layout that cannot be trusted, or an event it cannot place, makes the
// sidecar not drivable — the replay falls back to transcript-only and says why
// — rather than replaying against the wrong bytes. Each case is one defect in
// otherwise good data.
func TestReplayWithSidecar_Issue2199_LayoutFailsLoudly(t *testing.T) {
	merged, segs := issue2199Merge(t)
	goodSidecar := issue2199Sidecar(segs)
	withOffsets := func(offsets ...int64) string {
		mut := append([]issue2199Segment(nil), segs...)
		for i := range mut {
			mut[i].offset = offsets[i]
		}
		return issue2199Layout(mut)
	}
	cases := []struct {
		name, layout, sidecar, wantReason string
	}{
		{
			name:       "a sized event on a segment the layout does not list",
			layout:     issue2199Layout(segs[:3]),
			sidecar:    goodSidecar,
			wantReason: "segment 0000000000000071.jsonl, which segments.json does not list",
		},
		{
			name:       "a sized event with no transcript_path",
			layout:     issue2199Layout(segs),
			sidecar:    strings.Replace(goodSidecar, `"transcript_path":"`+issue2199LiveJournal+`0000000000000015.jsonl","file_size"`, `"file_size"`, 1),
			wantReason: "no transcript_path",
		},
		{
			name:       "the first offset is not 0",
			layout:     withOffsets(segs[1].offset, segs[1].offset, segs[2].offset, segs[3].offset),
			sidecar:    goodSidecar,
			wantReason: "the first segment starts at byte",
		},
		{
			name:       "offsets that do not ascend",
			layout:     withOffsets(0, segs[2].offset, segs[1].offset, segs[3].offset),
			sidecar:    goodSidecar,
			wantReason: "not after the previous segment's",
		},
		{
			name:       "an offset past the end of the transcript",
			layout:     withOffsets(0, segs[1].offset, segs[2].offset, int64(len(merged))+1),
			sidecar:    goodSidecar,
			wantReason: "past the end of the transcript",
		},
		{
			name:       "an offset that is not a line start",
			layout:     withOffsets(0, segs[1].offset+1, segs[2].offset, segs[3].offset),
			sidecar:    goodSidecar,
			wantReason: "not the start of a line",
		},
		{
			name:       "a sized event past its segment's end",
			layout:     issue2199Layout(segs),
			sidecar:    strings.Replace(goodSidecar, fmt.Sprintf(`0000000000000015.jsonl","file_size":%d`, segs[1].lineEnd[0]), fmt.Sprintf(`0000000000000015.jsonl","file_size":%d`, segs[2].offset-segs[1].offset+1), 1),
			wantReason: "past that segment's end",
		},
		{
			name:       "a duplicated segment",
			layout:     issue2199Layout([]issue2199Segment{segs[0], segs[1], {name: segs[1].name, offset: segs[2].offset}, segs[3]}),
			sidecar:    goodSidecar,
			wantReason: "lists segment 0000000000000015.jsonl twice",
		},
		{
			name:       "no segments",
			layout:     `{"schema_version":1,"segments":[]}`,
			sidecar:    goodSidecar,
			wantReason: "lists no segments",
		},
		{
			name:       "an unknown schema version",
			layout:     strings.Replace(issue2199Layout(segs), `"schema_version":1`, `"schema_version":2`, 1),
			sidecar:    goodSidecar,
			wantReason: "schema_version 2",
		},
		{
			name:       "a layout that is not JSON",
			layout:     "not json\n",
			sidecar:    goodSidecar,
			wantReason: "segments.json: ",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.sidecar == goodSidecar && tc.layout == issue2199Layout(segs) {
				t.Fatal("the case changes nothing — it would test the good path")
			}
			if tc.name == "a sized event with no transcript_path" && tc.sidecar == goodSidecar {
				t.Fatal("the sidecar edit did not apply")
			}
			if tc.name == "a sized event past its segment's end" && tc.sidecar == goodSidecar {
				t.Fatal("the sidecar edit did not apply")
			}
			transcriptPath, sidecarPath := issue2199Recording(t, merged, tc.sidecar, tc.layout)
			_, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
			if !errors.Is(err, errSidecarNotDrivable) {
				t.Fatalf("replay error = %v, want errSidecarNotDrivable", err)
			}
			if !strings.Contains(err.Error(), tc.wantReason) {
				t.Errorf("reason %q does not name the defect (want %q)", err, tc.wantReason)
			}
			// Through the dispatcher the refusal is the recorded fallback, not
			// a replay against misplaced bytes.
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
	if err != nil || drove || !strings.Contains(report.SidecarFallback, wantReason) {
		t.Fatalf("dispatchReplay = (drove %v, err %v), want a transcript-only fallback naming %q",
			drove, err, wantReason)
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
	transcriptPath, sidecarPath := issue2199Recording(t, merged, issue2199Sidecar(segs), issue2199Layout(segs))
	base, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
	if err != nil {
		t.Fatalf("four-segment replay: %v", err)
	}
	empty := issue2199Segment{name: "0000000000000079.jsonl", offset: int64(len(merged))}
	last := segs[len(segs)-1]
	pastEOF := fmt.Sprintf(`0000000000000071.jsonl","file_size":%d}`, last.lineEnd[len(last.lineEnd)-1])
	cases := []struct{ name, layout, sidecar string }{
		{
			name:    "an empty last segment at EOF",
			layout:  issue2199Layout(append(append([]issue2199Segment(nil), segs...), empty)),
			sidecar: issue2199Sidecar(segs),
		},
		{
			name:    "a last-segment event past EOF",
			layout:  issue2199Layout(segs),
			sidecar: strings.Replace(issue2199Sidecar(segs), pastEOF, strings.Replace(pastEOF, fmt.Sprint(last.lineEnd[len(last.lineEnd)-1]), fmt.Sprint(last.lineEnd[len(last.lineEnd)-1]+500), 1), 1),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.layout == issue2199Layout(segs) && tc.sidecar == issue2199Sidecar(segs) {
				t.Fatal("the case changes nothing — it would test the good path")
			}
			transcriptPath, sidecarPath := issue2199Recording(t, merged, tc.sidecar, tc.layout)
			got, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
			if err != nil {
				t.Fatalf("replay refused a valid layout: %v", err)
			}
			if g, w := strings.Join(issue2199StatePath(got.Transitions), " "), strings.Join(issue2199StatePath(base.Transitions), " "); g != w {
				t.Errorf("state path changed\n got: %s\nwant: %s", g, w)
			}
		})
	}
}
