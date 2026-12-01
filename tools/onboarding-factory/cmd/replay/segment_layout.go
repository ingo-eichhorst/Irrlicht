package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"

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
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("%s: cannot be read: %v", segmentLayoutName, err)
	}
	var layout segmentLayout
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&layout); err != nil {
		return nil, fmt.Errorf("%s: %v", segmentLayoutName, err)
	}
	if err := layout.check(src); err != nil {
		return nil, err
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
	seen := make(map[string]bool, len(l.Segments))
	for i, s := range l.Segments {
		if seen[s.Name] {
			return fmt.Errorf("%s lists segment %s twice", segmentLayoutName, s.Name)
		}
		seen[s.Name] = true
		switch {
		case i == 0 && s.Offset != 0:
			return fmt.Errorf("%s: the first segment starts at byte %d, not 0", segmentLayoutName, s.Offset)
		case i > 0 && s.Offset <= l.Segments[i-1].Offset:
			return fmt.Errorf("%s: segment %s starts at byte %d, not after the previous segment's %d",
				segmentLayoutName, s.Name, s.Offset, l.Segments[i-1].Offset)
		case s.Offset > int64(len(src)):
			return fmt.Errorf("%s: segment %s starts at byte %d, past the end of the transcript (%d bytes)",
				segmentLayoutName, s.Name, s.Offset, len(src))
		case s.Offset > 0 && src[s.Offset-1] != '\n':
			return fmt.Errorf("%s: segment %s starts at byte %d, which is not the start of a line",
				segmentLayoutName, s.Name, s.Offset)
		}
	}
	return nil
}

// mapToTranscript rewrites each sized transcript_activity's segment-relative
// file_size to an offset in the merged transcript: the segment's offset plus
// the size. After it, readTo, readBoundaryFor, clusterBoundary and the
// debounce's pendingSize all keep working against one file. A nil layout
// changes nothing — the reading every recording without segments.json gets.
//
// An event it cannot place is an error: one with no transcript_path, one
// whose segment the layout does not list, and one that reaches past its
// segment's end (the next segment's offset), which would read the next
// segment's bytes as its own. The last segment has no next offset; an event
// past EOF there is clamped by classifyAt exactly as in a single-file
// recording, whose transcript can also end before the daemon's last stat.
func (l *segmentLayout) mapToTranscript(fswatches []lifecycle.Event) error {
	if l == nil {
		return nil
	}
	index := make(map[string]int, len(l.Segments))
	for i, s := range l.Segments {
		index[s.Name] = i
	}
	for k := range fswatches {
		ev := &fswatches[k]
		if ev.TranscriptPath == "" {
			return fmt.Errorf("a sized transcript_activity (seq %d) has no transcript_path, so %s cannot place it",
				ev.Seq, segmentLayoutName)
		}
		// path, not filepath: a recorded path is a slash path whatever
		// machine replays it.
		name := path.Base(ev.TranscriptPath)
		i, ok := index[name]
		if !ok {
			return fmt.Errorf("a sized transcript_activity (seq %d) names segment %s, which %s does not list",
				ev.Seq, name, segmentLayoutName)
		}
		seg := l.Segments[i]
		if i+1 < len(l.Segments) {
			if end := l.Segments[i+1].Offset - seg.Offset; ev.FileSize > end {
				return fmt.Errorf("a sized transcript_activity (seq %d) on segment %s reaches byte %d, past that segment's end (%d bytes)",
					ev.Seq, name, ev.FileSize, end)
			}
		}
		ev.FileSize += seg.Offset
	}
	return nil
}
