package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"

	"irrlicht/core/domain/lifecycle"
)

// segmentLayoutName is the optional file beside a recording's transcript that
// says where each of a session's rolling transcript segments starts in it
// (#2199). Vibe 3.x keeps a session as unified/<id>/journal/<16 digits>.jsonl
// segments and rolls to a new one at every turn end and mid-turn, so the
// daemon records each transcript_activity's file_size relative to the segment
// it fired on, while the mistral-vibe-v3 driver hands the rig one transcript:
// the archived segments merged by
// replaydata/agents/mistral-vibe-v3/journal-archive.sh's journal_merge, which
// also writes this file.
//
// It is named outside transcript.* on purpose: cmd/of/write.go derives a
// transcript's extension with strings.TrimPrefix(name, "transcript."), and
// replayengine stages a transcript's <base>.json as a parser sidecar.
const segmentLayoutName = "segments.json"

// The two schema_versions this replay reads. Version 1 is journal_merge's: the
// transcript is one session's. Version 2 is what
// tools/curate-lifecycle-fixture.sh writes for a recording of several sessions,
// whose transcript is theirs one after the other: every record also names its
// session (#2190).
const (
	segmentLayoutOneSession      = 1
	segmentLayoutSeveralSessions = 2
)

// segmentLayout is segments.json: the segments in merged order, each with the
// byte offset of its first line in the merged transcript.
type segmentLayout struct {
	SchemaVersion int            `json:"schema_version"`
	Segments      []layoutRecord `json:"segments"`
}

type layoutRecord struct {
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
	// Session is the session the segment belongs to: required in version 2,
	// refused in version 1.
	Session string `json:"session,omitempty"`
}

// loadSegmentLayout reads segments.json from the transcript's own directory,
// checks it against the transcript's bytes, and returns sessionID's part of
// both: its bytes, and its segments with offsets into those bytes. A version 1
// layout has only the one part. It returns (src, nil, nil) only when the file
// does not exist, which is every recording made before #2199 and every adapter
// but mistral-vibe-v3; anything else it cannot read or trust is an error, never
// a silent fall-through to the single-file reading. No error names a path: the
// reason can land in a committed golden.
func loadSegmentLayout(transcriptPath string, src []byte, sessionID string) ([]byte, *segmentLayout, error) {
	body, err := os.ReadFile(filepath.Join(filepath.Dir(transcriptPath), segmentLayoutName))
	if errors.Is(err, fs.ErrNotExist) {
		return src, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: cannot be read: %v", segmentLayoutName, withoutPath(err))
	}
	layout, err := decodeSegmentLayout(body)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %v", segmentLayoutName, err)
	}
	if err := layout.checkVersion(); err != nil {
		return nil, nil, err
	}
	if layout.SchemaVersion == segmentLayoutOneSession {
		return src, layout, layout.check(src)
	}
	return layout.sessionPart(src, sessionID)
}

// withoutPath drops the path an *fs.PathError carries, keeping its cause.
func withoutPath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// decodeSegmentLayout reads exactly one layout object and nothing else: a
// field this reader does not know could change where events belong, and a
// second value after the first is not a layout this reader can vouch for.
func decodeSegmentLayout(body []byte) (*segmentLayout, error) {
	var layout segmentLayout
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&layout); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("content after the layout object")
	}
	return &layout, nil
}

// checkVersion refuses a schema_version this reader does not know, a layout
// with no segments, and a record whose session contradicts the version.
func (l *segmentLayout) checkVersion() error {
	if l.SchemaVersion != segmentLayoutOneSession && l.SchemaVersion != segmentLayoutSeveralSessions {
		return fmt.Errorf("%s: schema_version %d, want %d or %d", segmentLayoutName, l.SchemaVersion,
			segmentLayoutOneSession, segmentLayoutSeveralSessions)
	}
	if len(l.Segments) == 0 {
		return fmt.Errorf("%s lists no segments", segmentLayoutName)
	}
	for _, s := range l.Segments {
		named := s.Session != ""
		if named != (l.SchemaVersion == segmentLayoutSeveralSessions) {
			return fmt.Errorf("%s: segment %s names session %q, which schema_version %d does not allow",
				segmentLayoutName, s.Name, s.Session, l.SchemaVersion)
		}
	}
	return nil
}

// sessionPart cuts a version 2 layout and src into one part per session, checks
// every part as a layout of its own, and returns sessionID's. A part ends where
// the next session's first segment starts, so the empty segment a session ended
// on lies at that part's end, as it does at the end of a transcript of one
// session. A session listed in two places is refused: its bytes are not one
// range.
func (l *segmentLayout) sessionPart(src []byte, sessionID string) ([]byte, *segmentLayout, error) {
	var bytesOf []byte
	var layoutOf *segmentLayout
	seen := map[string]bool{}
	for from := 0; from < len(l.Segments); {
		id := l.Segments[from].Session
		if seen[id] {
			return nil, nil, fmt.Errorf("%s lists session %s in two places", segmentLayoutName, id)
		}
		seen[id] = true
		to := from + 1
		for to < len(l.Segments) && l.Segments[to].Session == id {
			to++
		}
		part, layout, err := l.cut(src, from, to)
		if err != nil {
			return nil, nil, err
		}
		if id == sessionID {
			bytesOf, layoutOf = part, layout
		}
		from = to
	}
	if layoutOf == nil {
		return nil, nil, fmt.Errorf("%s lists no segments for session %s", segmentLayoutName, sessionID)
	}
	return bytesOf, layoutOf, nil
}

// cut returns segments [from, to), one session's, as a checked layout of its
// own bytes. The first part must start at byte 0, or the bytes before it would
// belong to no session; every later one starts where the part before it ended.
func (l *segmentLayout) cut(src []byte, from, to int) ([]byte, *segmentLayout, error) {
	start, end := l.Segments[from].Offset, int64(len(src))
	if to < len(l.Segments) {
		end = l.Segments[to].Offset
	}
	if from == 0 && start != 0 {
		return nil, nil, fmt.Errorf("%s: the first segment starts at byte %d, not 0", segmentLayoutName, start)
	}
	if end < start || end > int64(len(src)) {
		return nil, nil, fmt.Errorf("%s: session %s spans bytes %d to %d of a %d-byte transcript",
			segmentLayoutName, l.Segments[from].Session, start, end, len(src))
	}
	if err := l.Segments[from].checkWithin(src); err != nil {
		return nil, nil, err
	}
	part := &segmentLayout{SchemaVersion: l.SchemaVersion, Segments: slices.Clone(l.Segments[from:to])}
	for i := range part.Segments {
		part.Segments[i].Offset -= start
	}
	return src[start:end], part, part.check(src[start:end])
}

// check refuses a layout that cannot describe src (checkOrder and
// checkWithin list how). An offset AT EOF is accepted: it is a last segment
// with no kept lines yet, the empty segment Vibe opens at a turn end. A middle
// segment cannot be empty in a driver-accepted archive (journal_gaps would
// report the hole), so strict ascent costs no valid layout.
func (l *segmentLayout) check(src []byte) error {
	for i := range l.Segments {
		if err := l.checkSegment(i, src); err != nil {
			return err
		}
	}
	return nil
}

// checkSegment refuses segment i when it is out of order or out of src.
func (l *segmentLayout) checkSegment(i int, src []byte) error {
	if err := l.checkOrder(i); err != nil {
		return err
	}
	return l.Segments[i].checkWithin(src)
}

// checkOrder refuses segment i when its name was listed before, when it is
// the first and does not start at byte 0, or when it does not start after the
// segment before it.
func (l *segmentLayout) checkOrder(i int) error {
	s := l.Segments[i]
	if slices.ContainsFunc(l.Segments[:i], func(p layoutRecord) bool { return p.Name == s.Name }) {
		return fmt.Errorf("%s lists segment %s twice", segmentLayoutName, s.Name)
	}
	if i == 0 {
		if s.Offset != 0 {
			return fmt.Errorf("%s: the first segment starts at byte %d, not 0", segmentLayoutName, s.Offset)
		}
		return nil
	}
	if prev := l.Segments[i-1].Offset; s.Offset <= prev {
		return fmt.Errorf("%s: segment %s starts at byte %d, not after the previous segment's %d",
			segmentLayoutName, s.Name, s.Offset, prev)
	}
	return nil
}

// checkWithin refuses a segment that starts past the end of src or inside one
// of its lines. The EOF check comes first, so src[s.Offset-1] is in range.
func (s layoutRecord) checkWithin(src []byte) error {
	if s.Offset > int64(len(src)) {
		return fmt.Errorf("%s: segment %s starts at byte %d, past the end of the transcript (%d bytes)",
			segmentLayoutName, s.Name, s.Offset, len(src))
	}
	if s.Offset > 0 && src[s.Offset-1] != '\n' {
		return fmt.Errorf("%s: segment %s starts at byte %d, which is not the start of a line",
			segmentLayoutName, s.Name, s.Offset)
	}
	return nil
}

// mapToTranscript rewrites each sized transcript_activity's segment-relative
// file_size to an offset in the merged transcript: the segment's offset plus
// the size. After it, readTo, readBoundaryFor, clusterBoundary and the
// debounce's pendingSize all keep working against one file. A nil layout
// changes nothing — the reading every recording without segments.json gets.
func (l *segmentLayout) mapToTranscript(fswatches []lifecycle.Event) error {
	if l == nil {
		return nil
	}
	for k := range fswatches {
		offset, err := l.place(fswatches[k])
		if err != nil {
			return err
		}
		fswatches[k].FileSize = offset
	}
	return nil
}

// place returns ev's offset in the merged transcript. It refuses an event it
// cannot place: one with no transcript_path, one whose segment the layout does
// not list, and one that reaches past its segment's end (the next segment's
// offset), which would read the next segment's bytes as its own.
func (l *segmentLayout) place(ev lifecycle.Event) (int64, error) {
	if ev.TranscriptPath == "" {
		return 0, fmt.Errorf("a sized transcript_activity (seq %d) has no transcript_path, so %s cannot place it",
			ev.Seq, segmentLayoutName)
	}
	// path, not filepath: a recorded path is a slash path whatever machine
	// replays it.
	name := path.Base(ev.TranscriptPath)
	i := slices.IndexFunc(l.Segments, func(s layoutRecord) bool { return s.Name == name })
	if i < 0 {
		return 0, fmt.Errorf("a sized transcript_activity (seq %d) names segment %s, which %s does not list",
			ev.Seq, name, segmentLayoutName)
	}
	if size := l.segmentSize(i); ev.FileSize > size {
		return 0, fmt.Errorf("a sized transcript_activity (seq %d) on segment %s reaches byte %d, past that segment's end (%d bytes)",
			ev.Seq, name, ev.FileSize, size)
	}
	return l.Segments[i].Offset + ev.FileSize, nil
}

// segmentSize is how many bytes segment i spans in the merged transcript. The
// last segment has no next offset, so it is unbounded here: an event past EOF
// on it is clamped by classifyAt exactly as in a single-file recording, whose
// transcript can also end before the daemon's last stat.
func (l *segmentLayout) segmentSize(i int) int64 {
	if i+1 == len(l.Segments) {
		return math.MaxInt64
	}
	return l.Segments[i+1].Offset - l.Segments[i].Offset
}
