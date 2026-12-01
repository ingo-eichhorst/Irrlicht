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

// segmentLayoutSchemaVersion is the only schema_version this replay reads.
const segmentLayoutSchemaVersion = 1

// segmentLayout is segments.json: the segments in merged order, each with the
// byte offset of its first line in the merged transcript.
type segmentLayout struct {
	SchemaVersion int            `json:"schema_version"`
	Segments      []layoutRecord `json:"segments"`
}

type layoutRecord struct {
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
}

// loadSegmentLayout reads segments.json from the transcript's own directory
// and checks it against the transcript's bytes. It returns (nil, nil) only
// when the file does not exist, which is every recording made before #2199 and
// every adapter but mistral-vibe-v3; anything else it cannot read or trust is
// an error, never a silent fall-through to the single-file reading. No error
// names a path: the reason can land in a committed golden.
func loadSegmentLayout(transcriptPath string, src []byte) (*segmentLayout, error) {
	body, err := os.ReadFile(filepath.Join(filepath.Dir(transcriptPath), segmentLayoutName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: cannot be read: %v", segmentLayoutName, withoutPath(err))
	}
	layout, err := decodeSegmentLayout(body)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", segmentLayoutName, err)
	}
	if err := layout.check(src); err != nil {
		return nil, err
	}
	return layout, nil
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

// check refuses a layout that cannot describe src: an unknown schema, no
// segments, a name listed twice, a first segment not at byte 0, offsets that
// do not strictly ascend, or an offset past EOF or inside a line. An offset AT
// EOF is accepted: it is a last segment with no kept lines yet, the empty
// segment Vibe opens at a turn end. A middle segment cannot be empty in a
// driver-accepted archive (journal_gaps would report the hole), so strict
// ascent costs no valid layout.
func (l *segmentLayout) check(src []byte) error {
	if l.SchemaVersion != segmentLayoutSchemaVersion {
		return fmt.Errorf("%s: schema_version %d, want %d", segmentLayoutName, l.SchemaVersion, segmentLayoutSchemaVersion)
	}
	if len(l.Segments) == 0 {
		return fmt.Errorf("%s lists no segments", segmentLayoutName)
	}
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
