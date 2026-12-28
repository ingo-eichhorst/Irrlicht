package timeline

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxSummary caps an entry's summary, in runes, so one long transcript line or
// log line cannot turn the view into a wall.
const maxSummary = 160

// Format writes the text view: the lane header, the untimed sources, the
// filter, then one line per entry.
func Format(w io.Writer, r *Report) error {
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "run bundle: %s — %s\n", r.Bundle, r.Run.describe())
	writeLanes(bw, r.Lanes)
	writeUntimedSources(bw, r.UntimedSources)
	fmt.Fprintf(bw, "filter: %s\n\n", r.Filter.describe())
	writeEntries(bw, r.Entries)
	return bw.Flush()
}

// writeLanes writes the lane header: each lane's status and entry count, then
// the sources it was read from, or where it was looked for when it has none.
func writeLanes(bw *bufio.Writer, lanes []LaneReport) {
	fmt.Fprintln(bw, "lanes, in tie-break order:")
	for _, l := range lanes {
		if l.Status == StatusPresent {
			fmt.Fprintf(bw, "  %-10s  present  %s\n", l.Lane, plural(l.Entries, "entry", "entries"))
		} else {
			fmt.Fprintf(bw, "  %-10s  %s\n", l.Lane, l.Status)
		}
		if len(l.Sources) == 0 {
			fmt.Fprintf(bw, "              %s\n", l.LookedFor)
		}
		for _, s := range l.Sources {
			fmt.Fprintf(bw, "              %s\n", s.describe())
		}
	}
}

func writeUntimedSources(bw *bufio.Writer, sources []UntimedSource) {
	if len(sources) == 0 {
		fmt.Fprintln(bw, "untimed sources, listed and never interleaved: none")
		return
	}
	fmt.Fprintln(bw, "untimed sources, listed and never interleaved:")
	for _, u := range sources {
		if u.Error != "" {
			fmt.Fprintf(bw, "  %s: could not look: %s\n", u.Path, u.Error)
			continue
		}
		fmt.Fprintf(bw, "  %s: %s\n", u.Path, u.Note)
	}
}

// writeEntries writes one line per entry, the session column as wide as the
// longest session id.
func writeEntries(bw *bufio.Writer, entries []Entry) {
	if len(entries) == 0 {
		fmt.Fprintln(bw, "(no entry inside the filter)")
		return
	}
	width := 1
	for _, e := range entries {
		width = max(width, len(e.Session))
	}
	for _, e := range entries {
		session := e.Session
		if session == "" {
			session = "-"
		}
		fmt.Fprintf(bw, "%s  %-10s  %-*s  %s\n", e.Time, e.Lane, width, session, oneLine(e.Summary))
	}
}

func (ri RunInfo) describe() string {
	if ri.Note != "" {
		return ri.Note
	}
	who := strings.TrimSpace(ri.Adapter + " " + ri.Scenario)
	if who == "" {
		who = "run-manifest.json names no adapter or scenario"
	}
	if ri.Verdict != "" {
		who += ", verdict " + ri.Verdict
	}
	return who
}

func (s Source) describe() string {
	if s.Error != "" {
		return s.Path + ": unreadable: " + s.Error
	}
	parts := []string{plural(s.Entries, "entry", "entries")}
	if len(s.UntimedFiles) > 0 {
		parts = append(parts, fmt.Sprintf("%d untimed (no timed driver step names it): %s", s.Untimed, listed(s.UntimedFiles)))
	} else if s.Untimed > 0 {
		parts = append(parts, plural(s.Untimed, "untimed line", "untimed lines"))
	}
	if s.Malformed > 0 {
		parts = append(parts, plural(s.Malformed, "malformed line", "malformed lines"))
	}
	if s.Note != "" {
		parts = append(parts, s.Note)
	}
	return s.Path + ": " + strings.Join(parts, "; ")
}

func (f Filter) describe() string {
	session := "every session"
	if f.Session != "" {
		session = "session " + f.Session + " (entries that carry no session are kept)"
	}
	window := "the whole run"
	switch {
	case f.From != nil && f.To != nil:
		window = "from " + FormatMS(*f.From) + " to " + FormatMS(*f.To)
	case f.From != nil:
		window = "from " + FormatMS(*f.From)
	case f.To != nil:
		window = "to " + FormatMS(*f.To)
	}
	return session + ", " + window
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// listed names up to three files, and how many more there are.
func listed(files []string) string {
	if len(files) <= 3 {
		return strings.Join(files, ", ")
	}
	return strings.Join(files[:3], ", ") + fmt.Sprintf(" and %d more", len(files)-3)
}

// oneLine keeps a summary on its line: control bytes become spaces, runs of
// whitespace collapse, and it is capped at maxSummary runes.
func oneLine(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if utf8.RuneCountInString(s) > maxSummary {
		return string([]rune(s)[:maxSummary-1]) + "…"
	}
	return s
}
