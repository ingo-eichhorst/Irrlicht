package main

import (
	"sort"

	"irrlicht/core/ports/outbound"
)

// historyAutonomyProvenance is the wire shape of
// outbound.AutonomySpanProvenance.
//
// It ships even though the back-fill tool never does: the tool is a one-off the
// maintainer runs by hand on one machine, but the rows it writes are read by
// every daemon and both clients afterwards, and a reconstructed number rendered
// as a measured one is precisely the "wrong figure with nothing on screen saying
// so" this feature was built to avoid.
type historyAutonomyProvenance struct {
	// Reconstructed is how many of the runs in this window were rebuilt from a
	// log rather than measured as they happened.
	Reconstructed int `json:"reconstructed"`
	// CostDerived is the subset of those whose end reason is unknown and cannot
	// be recovered — the source records activity, not outcome.
	CostDerived int `json:"cost_derived"`
	// LiveSince is the earliest MEASURED span across the whole log: the instant
	// before which everything on record is reconstructed. 0 when nothing has
	// ever been measured live.
	LiveSince int64 `json:"live_since"`
	// Boundaries are the instants where the PROVENANCE of the data changes,
	// oldest first. Empty when everything on record came from one source.
	Boundaries []historyAutonomyBoundary `json:"boundaries"`
}

// autonomyEraLive is the wire name for the measured era, whose rows carry no
// `source` at all. It exists only on the wire and in a label — nothing writes it
// to a row, and it is deliberately absent from session.AutonomySources() so it
// can never be mistaken for one.
const autonomyEraLive = "live"

// historyAutonomyBoundary is one instant where the data's provenance changes —
// a run drawn to the left of it came from `from`, one to the right from `to`.
//
// It exists because the provenance PARAGRAPH cannot fix what the eye reads off
// the LINE (#1905 back-fill, QA-2). The cost log cannot see a run shorter than
// its 60 s write interval; the event log records one-second runs. So the line
// steps at the source boundary and a reader takes a change of instrument for a
// change of behaviour. The marker puts the explanation where the artefact is.
//
// It survives the redesign for the same reason it was built, and the redesign
// makes it MORE necessary rather than less: five stacked panels sharing one x
// axis all step at the same instant, which looks like five findings and is one
// instrument change. Both clients draw the rule through every panel and caption
// it once (see the caption rules in each client).
//
// TS is the earliest start of the NEWER era. The rules that build the rows
// guarantee the older source stops there — the cost era ends at the event log's
// first transition, and the reconstruction refuses to write into the era the
// daemon has already measured — so one instant separates them rather than an
// overlap that would have no single boundary to draw.
type historyAutonomyBoundary struct {
	TS   int64  `json:"ts"`
	From string `json:"from"`
	To   string `json:"to"`
}

// autonomyProvenanceFrom converts the store's provenance block to the wire
// shape.
func autonomyProvenanceFrom(p outbound.AutonomySpanProvenance) historyAutonomyProvenance {
	return historyAutonomyProvenance{
		Reconstructed: p.Reconstructed,
		CostDerived:   p.CostDerived,
		LiveSince:     p.LiveSince(),
		Boundaries:    autonomyBoundariesFrom(p.EraStarts),
	}
}

// autonomyBoundariesFrom turns the log's per-source era starts into the instants
// where one era hands over to the next.
//
// ONE MECHANISM, not a case per pair. Today there are two handovers on a
// back-filled machine — cost→log and log→live — but nothing here names either:
// the eras are sorted by when they start and a boundary is emitted between each
// adjacent pair. A third source, or a machine that only ever had two of them,
// falls out without another branch.
//
// A single era yields no boundary, which is the normal install: nothing to mark,
// so nothing is drawn.
func autonomyBoundariesFrom(eraStarts map[string]int64) []historyAutonomyBoundary {
	type era struct {
		source string
		start  int64
	}
	eras := make([]era, 0, len(eraStarts))
	for source, start := range eraStarts {
		if start <= 0 {
			continue
		}
		eras = append(eras, era{source: source, start: start})
	}
	// Sorted by start; the source name breaks a tie, so two eras that begin in
	// the same second still order the same way on every request rather than
	// following map iteration order.
	sort.Slice(eras, func(i, j int) bool {
		if eras[i].start != eras[j].start {
			return eras[i].start < eras[j].start
		}
		return eras[i].source < eras[j].source
	})

	out := make([]historyAutonomyBoundary, 0, max(0, len(eras)-1))
	for i := 1; i < len(eras); i++ {
		out = append(out, historyAutonomyBoundary{
			TS:   eras[i].start,
			From: autonomyEraName(eras[i-1].source),
			To:   autonomyEraName(eras[i].source),
		})
	}
	return out
}

// autonomyEraName is a row's `source` as the wire spells it: "" — the absence
// that means measured — becomes "live".
func autonomyEraName(source string) string {
	if source == "" {
		return autonomyEraLive
	}
	return source
}

// historyAutonomyKinds is the wire shape of outbound.AutonomySpanKinds: what the
// window is made of, by run kind (#1905 subagents).
//
// THERE IS NO MODE ANY MORE (#1905 recording). Subagent runs are always counted
// — they are runs Irrlicht itself recorded — so "42 runs" means one thing and a
// client has nothing to remember it asked for. The three counts stay because
// they still say something a reader wants: how much of a window was subagent
// work, and how much of it predates the classification. The concurrency figure
// leans on the same field, and the Unknown count is what tells a reader why a
// panel's `at once` figure sometimes carries no split.
type historyAutonomyKinds struct {
	// TopLevel, Subagent and Unknown count the window, and — nothing being
	// dropped for its kind — the rows returned with them.
	TopLevel int `json:"top_level"`
	Subagent int `json:"subagent"`
	Unknown  int `json:"unknown"`
}

// autonomyKindsFrom converts the store's kind census to the wire shape.
func autonomyKindsFrom(k outbound.AutonomySpanKinds) historyAutonomyKinds {
	return historyAutonomyKinds{
		TopLevel: k.TopLevel,
		Subagent: k.Subagent,
		Unknown:  k.Unknown,
	}
}

// historyAutonomyMeasurement is the wire shape of
// outbound.AutonomySpanMeasurement: how many of the runs in view have a duration
// that is a LOWER BOUND rather than a measurement (#1905 recording).
//
// It ships beside Provenance and answers a different question. Provenance asks
// where a number came from; this asks whether the number is finished. A run
// still going, and a run Irrlicht met already in progress, are both real runs
// with real durations — floors, not measurements. Both are counted, returned and
// named on screen rather than quietly dropped, because dropping them is what
// left 5 of a day's 35 runs on the record.
type historyAutonomyMeasurement struct {
	// Running is how many of the runs in view have not ended.
	//
	// They ARE counted towards the longest run now — see historyAutonomyPanel.
	// What they must never do is pass as finished, which is why they are counted
	// separately and marked wherever one is the figure being shown.
	Running int `json:"running"`

	// LowerBoundStart is how many began before Irrlicht was watching, so their
	// recorded start is when it started watching and not when the run began.
	LowerBoundStart int `json:"start_lower_bound"`
}

// autonomyMeasurementFrom converts the store's measurement census to the wire
// shape.
func autonomyMeasurementFrom(m outbound.AutonomySpanMeasurement) historyAutonomyMeasurement {
	return historyAutonomyMeasurement{
		Running:         m.Running,
		LowerBoundStart: m.LowerBoundStart,
	}
}
