package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Issue #2190: a recording of several Vibe 3.x sessions. Its transcript is the
// sessions' merged journals one after the other, and its segments.json
// (schema_version 2, written by tools/curate-lifecycle-fixture.sh) names each
// segment's session. The sidecar replay follows one session, so it must read
// that session's part of the transcript and nothing else. These tests join two
// copies of the #2199 corpus, whose helpers they use.

const issue2190OtherID = "0dbd0fee-9d9c-1edb-e427-88209472ae00"

// issue2190Part is one session's merged journal and its segments, the last of
// them empty at its end, as Vibe leaves a session after a turn.
type issue2190Part struct {
	id     string
	merged []byte
	segs   []issue2199Segment
}

func issue2190Parts(t *testing.T) (primary, other issue2190Part) {
	t.Helper()
	merged, segs := issue2199Merge(t)
	segs = append(segs, issue2199EmptySegmentAtEOF(merged))
	return issue2190Part{issue2199SessionID, merged, segs}, issue2190Part{issue2190OtherID, merged, segs}
}

// issue2190Join lays parts end to end: the transcript, and its records with
// each part's offsets moved to where the part starts.
func issue2190Join(parts ...issue2190Part) ([]byte, []map[string]any) {
	var transcript bytes.Buffer
	var records []map[string]any
	for _, p := range parts {
		base := int64(transcript.Len())
		for _, s := range p.segs {
			records = append(records, map[string]any{"name": s.name, "offset": base + s.offset, "session": p.id})
		}
		transcript.Write(p.merged)
	}
	return transcript.Bytes(), records
}

func issue2190Layout(t *testing.T, version int, records []map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"schema_version": version, "segments": records})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// issue2190Sidecar is the primary session's events and then the other's, so
// the primary is the first session the recording names.
func issue2190Sidecar(primary, other issue2190Part) string {
	first := issue2199Sidecar(primary.segs)
	return first + strings.ReplaceAll(issue2199Sidecar(other.segs), primary.id, other.id)
}

// TestReplayWithSidecar_Issue2190_ReadsOneSessionOfSeveral is the red-first
// test: before the change a recording of two sessions had no layout it could
// carry, and the reader refused this one (as run: `unknown field "session"`).
// The state path
// must be the primary session's own, wherever its part lies in the transcript
// and however far past its end its last event reaches: without the cut, that
// event would read the next session's turns.
func TestReplayWithSidecar_Issue2190_ReadsOneSessionOfSeveral(t *testing.T) {
	primary, other := issue2190Parts(t)
	alone, aloneSidecar := issue2199Recording(t, primary.merged, issue2199Sidecar(primary.segs), issue2199Layout(primary.segs))
	base, err := replayWithSidecar(alone, aloneSidecar, issue2199Settings())
	if err != nil {
		t.Fatalf("one-session replay: %v", err)
	}
	if n := issue2199TurnEnds(base.Transitions); n != 4 {
		t.Fatalf("one-session replay ends %d turns, want 4: %s", n, issue2199StatePath(base.Transitions))
	}

	sidecar := issue2190Sidecar(primary, other)
	last := primary.segs[3]
	lastEvent := func(size int64) string {
		return fmt.Sprintf(`%s%s","file_size":%d}`, issue2199LiveJournal, last.name, size)
	}
	lastEnd := last.lineEnd[len(last.lineEnd)-1]
	// The layout ends at the primary's empty segment, which has no next one of
	// its own, so an event on it is placed however far it reaches.
	emptyEvent := issue2199MustReplace(t, lastEvent(lastEnd), last.name, primary.segs[4].name)
	cases := []struct {
		name    string
		parts   []issue2190Part
		sidecar string
	}{
		{"the primary session's part is first", []issue2190Part{primary, other}, sidecar},
		{"the primary session's part is last", []issue2190Part{other, primary}, sidecar},
		{"the primary's last event reaches past its part", []issue2190Part{primary, other},
			issue2199MustReplace(t, sidecar, lastEvent(lastEnd), emptyEvent)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transcript, records := issue2190Join(tc.parts...)
			transcriptPath, sidecarPath := issue2199Recording(t, transcript, tc.sidecar, issue2190Layout(t, 2, records))
			got, err := replayWithSidecar(transcriptPath, sidecarPath, issue2199Settings())
			if err != nil {
				t.Fatalf("replay refused a layout of two sessions: %v", err)
			}
			if g, w := issue2199StatePath(got.Transitions), issue2199StatePath(base.Transitions); g != w {
				t.Errorf("state path is not the primary session's own\n got: %s\nwant: %s", g, w)
			}
		})
	}
}

// TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly: every session's
// part must be a sound layout of its own bytes, the followed one or not, and
// the versions do not mix.
func TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly(t *testing.T) {
	primary, other := issue2190Parts(t)
	size := int64(len(primary.merged))
	cases := []struct {
		name       string
		version    int
		edit       func(r []map[string]any) []map[string]any
		wantReason string
	}{
		{"the primary session is not listed", 2, func(r []map[string]any) []map[string]any {
			for i := range r {
				r[i]["session"] = issue2190OtherID
				r[i]["name"] = fmt.Sprintf("%016d.jsonl", i)
			}
			// Without the two segments that start where the parts meet, the
			// rest ascends as one session's.
			return append(r[:4:4], r[6:]...)
		}, "lists no segments for session " + issue2199SessionID},
		{"a session listed in two places", 2, func(r []map[string]any) []map[string]any {
			r[9]["session"] = issue2199SessionID
			return r
		}, "lists session " + issue2199SessionID + " in two places"},
		{"a segment without a session", 2, func(r []map[string]any) []map[string]any {
			delete(r[7], "session")
			return r
		}, `names session "", which schema_version 2 does not allow`},
		{"a version 1 layout that names sessions", 1, func(r []map[string]any) []map[string]any { return r },
			"which schema_version 1 does not allow"},
		{"no segments", 2, func([]map[string]any) []map[string]any { return []map[string]any{} }, "lists no segments"},
		{"bytes before the first session", 2, func(r []map[string]any) []map[string]any { return r[1:] },
			"the first segment starts at byte"},
		{"another session's offsets do not ascend", 2, func(r []map[string]any) []map[string]any {
			r[6]["offset"], r[7]["offset"] = r[7]["offset"], r[6]["offset"]
			return r
		}, "not after the previous segment's"},
		{"another session starts inside a line", 2, func(r []map[string]any) []map[string]any {
			r[5]["offset"] = size + 1
			return r
		}, "not the start of a line"},
		{"another session starts past the end", 2, func(r []map[string]any) []map[string]any {
			for i := 5; i < 10; i++ {
				r[i]["offset"] = r[i]["offset"].(int64) + size + 1
			}
			return r
		}, "-byte transcript"},
		{"another session starts before the primary", 2, func(r []map[string]any) []map[string]any {
			r[5]["offset"] = int64(-1)
			return r
		}, "-byte transcript"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transcript, records := issue2190Join(primary, other)
			layout := issue2190Layout(t, tc.version, tc.edit(records))
			transcriptPath, sidecarPath := issue2199Recording(t, transcript, issue2190Sidecar(primary, other), layout)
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
