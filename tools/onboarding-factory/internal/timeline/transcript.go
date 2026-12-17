package timeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"irrlicht/core/application/replayengine"
	"irrlicht/tools/onboarding-factory/internal/replay"
)

// The staged fixture's transcripts, as tools/curate-lifecycle-fixture.sh lays
// them out: the transcript under one of the catalog's own names
// (replay.TranscriptNames, whose hand-kept copies were #1517), and the
// subagent transcripts it copies flat into subagents/.
const (
	scenarioDir     = "replaydata/agents/*/scenarios/*/"
	subagentPattern = scenarioDir + "subagents/*.jsonl"
)

// transcriptLookedFor is what an absent transcript lane names as looked for.
func transcriptLookedFor() string {
	return scenarioDir + "{" + strings.Join(replay.TranscriptNames, ",") + "}"
}

// readTranscripts reads the staged transcripts. JSONL transcripts (plain or
// zstd) are timed line by line with replay's own extractor; a line it finds no
// time in is counted as untimed, never back-filled from its neighbours the
// way replay's fillMissingTimestamps does. Other formats (aider's .md) have no
// per-line time and are reported untimed as a whole.
//
// The run's session is credited only to the one main transcript of a run that
// drove one session: a run that drove several stages one transcript
// concatenating all of them (run-cell.sh's IRRLICHT_EXTRA_TRANSCRIPTS), a
// multi run stages one per adapter, and a subagent's lines are its own.
func (b *bundle) readTranscripts() laneRead {
	patterns := make([]string, 0, len(replay.TranscriptNames))
	for _, name := range replay.TranscriptNames {
		patterns = append(patterns, scenarioDir+name)
	}
	files, failed := b.find(patterns...)
	subagents, subFailed := b.find(subagentPattern)
	lr := laneRead{sources: append(failed, subFailed...)}
	// One transcript found is only known to be the only one when every
	// scenarios directory could be read.
	session := ""
	if len(files) == 1 && len(failed) == 0 && b.creditable {
		session = b.session
	}
	for _, rel := range files {
		lr.sources = append(lr.sources, b.readTranscript(&lr, rel, session, ""))
	}
	for _, rel := range subagents {
		lr.sources = append(lr.sources, b.readTranscript(&lr, rel, "", "subagents/"+path.Base(rel)+": "))
	}
	return lr
}

func (b *bundle) readTranscript(lr *laneRead, rel, session, prefix string) Source {
	if !strings.HasSuffix(rel, ".jsonl") && !strings.HasSuffix(rel, ".jsonl.zstd") {
		return Source{Path: rel, Note: "no per-line timestamps (" + path.Ext(rel) + ")", wholeFileUntimed: true}
	}
	return readSource(rel, b.eachTranscriptLine, func(n int, line []byte) lineResult {
		ts := replayengine.ParseEventTimestamp(line)
		switch {
		case !ts.IsZero():
			lr.entries = append(lr.entries, Entry{
				TS: ts.UnixMilli(), Lane: LaneTranscript, Session: session, Source: rel,
				Summary: fmt.Sprintf("%sline %d%s", prefix, n, transcriptType(line)),
			})
			return lineTimed
		case json.Valid(line):
			return lineUntimed
		default:
			return lineMalformed
		}
	})
}

// eachTranscriptLine is the lineScanner for transcripts: replay's own reader,
// which also decompresses .jsonl.zstd. Its scanner caps a line at 8 MiB; a
// longer one stops the read with bufio.ErrTooLong, which marks the source
// unreadable (exit 1) and loses the lines after it.
func (b *bundle) eachTranscriptLine(rel string, fn func(n int, line []byte)) error {
	n := 0
	return replayengine.ScanTranscriptLines(b.abs(rel), func(line []byte) error {
		n++
		if line = bytes.TrimSpace(line); len(line) > 0 {
			fn(n, line)
		}
		return nil
	})
}

// transcriptType is a line's own type field, the one most transcript shapes
// carry under one of these names.
func transcriptType(line []byte) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil {
		return ""
	}
	for _, key := range []string{"type", "kind", "role", "event"} {
		var v string
		if json.Unmarshal(fields[key], &v) == nil && v != "" {
			return ": " + v
		}
	}
	return ""
}
