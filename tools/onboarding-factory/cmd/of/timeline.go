package main

import (
	"flag"
	"fmt"
	"io"
	"time"

	"irrlicht/tools/onboarding-factory/internal/timeline"
)

// runTimeline merges one run bundle's evidence into a single time-sorted view
// (#2224): driver steps, pane snapshots, transcript lines, daemon events,
// decision-trace passes, websocket updates and daemon.log lines, each at its
// own source's time.
//
//	of timeline <bundle-dir> [--session id] [--from ts] [--to ts] [--json] [--log-tz zone]
//
// The header names every lane as present, absent, untimed or unreadable.
// --session keeps that session's entries and every entry that carries no
// session. --from and --to take epoch milliseconds or RFC 3339, inclusive.
// --log-tz is the zone daemon.log's zoneless stamps are read in (default the
// local zone, which is right when the bundle was recorded on this host).
//
// Exit codes: 0 printed; 1 the bundle cannot answer (not a bundle, an unknown
// session, or a source that could not be read, which the header names) or the
// view could not be written; 2 usage, including a --from later than --to.
func runTimeline(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of timeline")
	session := fs.String("session", "", "keep one session's entries (an id or a unique prefix), plus entries with no session")
	from := fs.String("from", "", "earliest entry to print: epoch ms or RFC 3339")
	to := fs.String("to", "", "latest entry to print: epoch ms or RFC 3339")
	asJSON := fs.Bool("json", false, "emit the view as JSON")
	logTZ := fs.String("log-tz", "Local", "zone daemon.log's stamps are read in (an IANA name, UTC or Local)")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return exitUsage
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "of timeline: want exactly one <bundle-dir>")
		return exitUsage
	}
	zone, err := time.LoadLocation(*logTZ)
	if err != nil {
		fmt.Fprintf(stderr, "of timeline: --log-tz %q: %v\n", *logTZ, err)
		return exitUsage
	}
	filter := timeline.Filter{Session: *session}
	parseBound := func(name, value string) (*int64, bool) {
		if value == "" {
			return nil, true
		}
		ms, err := timeline.ParseStamp(value)
		if err != nil {
			fmt.Fprintf(stderr, "of timeline: %s: %v\n", name, err)
			return nil, false
		}
		return &ms, true
	}
	var okFrom, okTo bool
	filter.From, okFrom = parseBound("--from", *from)
	filter.To, okTo = parseBound("--to", *to)
	if !okFrom || !okTo {
		return exitUsage
	}
	if filter.Validate() != nil {
		fmt.Fprintf(stderr, "of timeline: --from %s is later than --to %s\n", timeline.FormatMS(*filter.From), timeline.FormatMS(*filter.To))
		return exitUsage
	}

	report, err := timeline.Load(absRoot(positional[0]), timeline.Options{LogZone: zone, Filter: filter})
	if err != nil {
		fmt.Fprintf(stderr, "of timeline: %v\n", err)
		return exitFail
	}
	if *asJSON {
		err = writeJSON(stdout, report)
	} else {
		err = timeline.Format(stdout, report)
	}
	if err != nil {
		fmt.Fprintf(stderr, "of timeline: write: %v\n", err)
		return exitFail
	}
	if report.Unreadable() {
		fmt.Fprintln(stderr, "of timeline: a source could not be read, so the view is incomplete; the header names it")
		return exitFail
	}
	return exitOK
}

// parseInterspersed parses flags given before or after the positional
// arguments: `of timeline <bundle-dir> --json` as well as `of timeline --json
// <bundle-dir>`. flag.Parse alone stops at the first positional.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}
