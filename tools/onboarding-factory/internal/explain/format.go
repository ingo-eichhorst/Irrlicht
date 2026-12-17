package explain

import (
	"fmt"
	"io"
	"strings"
	"time"

	"irrlicht/core/domain/lifecycle"
)

// clock is how times print inside a report; the header carries the date.
const clock = "15:04:05.000"

// Format writes the report for a person reading a terminal. Every time prints
// in T's zone: the daemon stamps local time, and a T given in UTC beside lines
// in local time reads as an hour's gap that is not there.
func Format(w io.Writer, r Report) error {
	loc := r.At.Location()
	var b strings.Builder
	fmt.Fprintf(&b, "session %s at %s\n", r.SessionID, r.At.Format(time.RFC3339Nano))
	fmt.Fprintf(&b, "  recording: %s\n  trace:     %s\n", r.Recording, r.Trace)
	if r.Malformed > 0 {
		fmt.Fprintf(&b, "  WARNING: %d line(s) of the recording or trace could not be parsed and are not shown\n", r.Malformed)
	}

	b.WriteString("\nlast transition at or before T:\n")
	if r.LastTransition == nil {
		b.WriteString("  (none recorded — the session had not changed state yet)\n")
	} else {
		b.WriteString("  " + formatTransition(*r.LastTransition, loc) + "\n")
	}

	fmt.Fprintf(&b, "\npasses from it to T (%d):\n", len(r.Passes))
	if len(r.Passes) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, l := range r.Passes {
		b.WriteString("  " + FormatLine(l, loc) + "\n")
	}

	b.WriteString("\nfirst pass after T:\n")
	if r.FirstAfter == nil {
		b.WriteString("  (none — the trace ends first)\n")
	} else {
		b.WriteString("  " + FormatLine(*r.FirstAfter, loc) + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func formatTransition(ev lifecycle.Event, loc *time.Location) string {
	s := fmt.Sprintf("seq %d  %s  %s", ev.Seq, ev.Timestamp.In(loc).Format(clock), edge(ev.PrevState, ev.NewState, ev.Reason))
	if in := ev.Inputs; in != nil && (in.DecidedByRule != "" || in.DecidedByTier != "") {
		s += fmt.Sprintf("  [%s, %s]", in.DecidedByRule, in.DecidedByTier)
	}
	return s
}

// FormatLine renders one trace line: where the pass came from, what it found,
// what it decided and what it left, then its hops and parsed event types.
// Times print in loc.
func FormatLine(l lifecycle.PassTrace, loc *time.Location) string {
	pass := l.Pass
	if l.Debounce != "" {
		pass += "/" + l.Debounce
	}
	s := fmt.Sprintf("seq %d  %s  %s  ", l.Seq, l.Timestamp.In(loc).Format(clock), pass)

	switch {
	case strings.HasPrefix(l.Pass, lifecycle.BypassPrefix):
		return s + edge(l.PrevState, l.State, l.Reason)
	case l.Skip != "":
		s += fmt.Sprintf("%s  skipped: %s", orNone(l.PrevState), l.Skip)
	default:
		s += orNone(l.PrevState) + "  " + formatDecision(l)
	}
	if hops := formatHops(l, loc); hops != "" {
		s += "  hops: " + hops
	}
	if len(l.EventTypes) > 0 {
		s += "  events: " + strings.Join(l.EventTypes, ",")
		if l.EventCount > len(l.EventTypes) {
			s += fmt.Sprintf(" (last %d of %d)", len(l.EventTypes), l.EventCount)
		}
	}
	return s
}

func formatDecision(l lifecycle.PassTrace) string {
	var s string
	if v := l.Verdict; v != nil {
		s = fmt.Sprintf("verdict %s [%s, %s", v.State, orNone(v.Rule), orNone(v.Tier))
		if v.Authoritative {
			s += ", authoritative"
		}
		s += "]"
	}
	if l.Candidate != "" && (l.Verdict == nil || l.Candidate != l.Verdict.State) {
		s += "  candidate " + l.Candidate
	}
	if d := l.Dwell; d != nil {
		switch {
		case d.Held:
			s += fmt.Sprintf("  dwell: HELD %.1fs left", float64(d.RemainingMS)/1000)
		case d.Admitted:
			s += "  dwell: admitted"
		default:
			s += "  dwell: nothing to publish"
		}
	}
	return s + "  → " + l.State
}

// formatHops shows each hop relative to the first one stamped.
func formatHops(l lifecycle.PassTrace, loc *time.Location) string {
	type hop struct {
		name string
		at   *time.Time
	}
	hops := []hop{{"observed", l.ObservedAt}, {"activity", l.ActivityAt}, {"pass", l.PassAt}, {"verdict", l.VerdictAt}}
	var base *time.Time
	var parts []string
	for _, h := range hops {
		if h.at == nil {
			continue
		}
		if base == nil {
			base = h.at
			parts = append(parts, h.name+" "+h.at.In(loc).Format(clock))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s +%s", h.name, h.at.Sub(*base).Round(time.Millisecond)))
	}
	return strings.Join(parts, ", ")
}

// edge renders a state change: `prev → next  "reason"`.
func edge(prev, next, reason string) string {
	s := orNone(prev) + " → " + next
	if reason != "" {
		s += fmt.Sprintf("  %q", reason)
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "∅"
	}
	return s
}
