package main

import (
	"fmt"
	"io"
	"time"

	"irrlicht/tools/onboarding-factory/internal/explain"
	"irrlicht/tools/onboarding-factory/internal/replay"
)

// runExplain answers "why was session S in state X at time T?" from one
// --record run (#2222): the last recorded transition at or before T, every
// decision-trace line between it and T — held and unchanged passes included —
// and the first pass after T.
//
// <run> is a recording-rig run directory, a recordings directory, or the
// recording file; the trace is found beside the recording
// (recordings/trace/<stem>.jsonl). <session> is an id or a unique prefix of
// one. <ts> is RFC 3339.
//
// Exit codes: 0 answered; 1 the run cannot answer (no trace, no such session,
// several recordings to choose from); 2 usage.
func runExplain(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of explain")
	asJSON := fs.Bool("json", false, "emit the report as JSON")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 3 {
		fmt.Fprintln(stderr, "of explain: want <run> <session> <ts>")
		return exitUsage
	}
	run, session, rawTS := fs.Arg(0), fs.Arg(1), fs.Arg(2)
	at, err := time.Parse(time.RFC3339Nano, rawTS)
	if err != nil {
		fmt.Fprintf(stderr, "of explain: <ts> %q is not RFC 3339 (e.g. 2026-12-17T10:00:05Z): %v\n", rawTS, err)
		return exitUsage
	}

	// Absolute first: replay.LoadEvents refuses any path holding "..", as a
	// missing file (see absRoot).
	paths, err := explain.Resolve(absRoot(run))
	if err != nil {
		fmt.Fprintf(stderr, "of explain: %v\n", err)
		return exitFail
	}
	events, err := replay.LoadEvents(paths.Recording)
	if err != nil {
		fmt.Fprintf(stderr, "of explain: %v\n", err)
		return exitFail
	}
	trace, malformed, err := explain.LoadTrace(paths.Trace)
	if err != nil {
		fmt.Fprintf(stderr, "of explain: read %s: %v\n", paths.Trace, err)
		return exitFail
	}
	report, err := explain.Explain(events, trace, session, at)
	if err != nil {
		fmt.Fprintf(stderr, "of explain: %v\n", err)
		return exitFail
	}
	report.Paths, report.Malformed = paths, malformed

	if *asJSON {
		err = writeJSON(stdout, report)
	} else {
		err = explain.Format(stdout, report)
	}
	if err != nil {
		fmt.Fprintf(stderr, "of explain: write: %v\n", err)
		return exitUsage
	}
	return exitOK
}
