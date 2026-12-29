package main

// historyAutonomyPanelBucket is one time bucket of one project's panel.
//
// A BUCKET WITH NOTHING IN IT IS OMITTED, never emitted with zeros — a day with
// no runs is a gap, not a run of length zero next to nobody working. The line
// breaks there and the histogram draws nothing, because a zero bar sitting on
// the axis looks measured and a zero point pulls the line down to it. So a
// bucket that is PRESENT has Longest > 0 or Peak > 0.
type historyAutonomyPanelBucket struct {
	TS int64 `json:"ts"`

	// Longest is the length in seconds of the longest run that ENDED in this
	// bucket, and 0 when no run ended here.
	//
	// BY END, matching the store's own window semantics (a span is selected by
	// where it ended, since that is the only timestamp every row is guaranteed
	// to have). The consequence is worth stating: a run that merely passed
	// THROUGH a bucket raises that bucket's concurrency without putting a point
	// on its line, so a bucket can carry a bar and no line point. That is the
	// honest pair of facts — something was working, nothing finished — and the
	// alternative, crediting a run to every bucket it touched, would draw one
	// 11-hour run as two 11-hour days.
	Longest float64 `json:"longest"`

	// Running marks a bucket whose longest run HAS NOT ENDED: its length is how
	// long it has lasted so far, a floor rather than a measurement. It is still
	// the longest — "already lasted 3h" is a true statement about the longest
	// run — and it is marked so nobody reads a floor as final.
	Running bool `json:"running,omitempty"`

	// Peak is the greatest number of runs working AT THE SAME INSTANT anywhere
	// in this bucket. PEAK, not average: peak answers "how wide did I go", where
	// an average over a day is dominated by the hours nothing ran.
	Peak int `json:"peak"`

	// PeakTop and PeakSub split Peak at the instant it was reached. Meaningful
	// only when PeakSplit is true.
	PeakTop int `json:"peak_top"`
	PeakSub int `json:"peak_sub"`

	// PeakSplit reports that every run alive at the peak instant said which kind
	// it was, so PeakTop + PeakSub is a derivation rather than a guess.
	//
	// False is the normal case for old data: rows written before #1916, and rows
	// the back-fill rebuilt from a source with no parent information, carry
	// session.AutonomyKindUnknown. A client shows the total alone there — never
	// a split with an invented denominator.
	PeakSplit bool `json:"peak_split,omitempty"`
}

// historyAutonomyPanel is one project's panel: its two window-wide figures and
// its per-bucket series.
type historyAutonomyPanel struct {
	Project string `json:"project"`

	// Longest is the longest run in the whole window, in seconds, and
	// LongestRunning marks it as one that has not ended.
	//
	// A STILL-RUNNING RUN COUNTS TOWARDS IT, unlike its old effect on a
	// percentile. "The longest run already lasted 3h" is true and useful; a p95
	// that folded the same floor in would have claimed the top 5% of runs were
	// shorter than they were.
	Longest        float64 `json:"longest"`
	LongestRunning bool    `json:"longest_running,omitempty"`

	// TotalSeconds is the sum of every run's length — the figure the panels are
	// RANKED by. On the wire so the ranking can be checked against the panels
	// rather than taken on trust.
	TotalSeconds float64 `json:"total_seconds"`

	// Runs is how many runs the window holds for this project, of every kind.
	Runs int `json:"runs"`

	// Peak is the most runs this project had working at once anywhere in the
	// window, split the same way a bucket's is when the split is derivable.
	Peak      int  `json:"peak"`
	PeakTop   int  `json:"peak_top"`
	PeakSub   int  `json:"peak_sub"`
	PeakSplit bool `json:"peak_split,omitempty"`

	Buckets []historyAutonomyPanelBucket `json:"buckets"`
}

// historyAutonomySummary is the window-wide figure row: the section's two
// headline numbers across EVERY project in the window, including any beyond the
// panel cap and every one the reader has not selected.
type historyAutonomySummary struct {
	// Longest is the longest run anywhere in the window, and LongestProject
	// names where it happened.
	Longest        float64 `json:"longest"`
	LongestRunning bool    `json:"longest_running,omitempty"`
	LongestProject string  `json:"longest_project,omitempty"`

	// Peak is the highest per-project concurrency in the window — the widest any
	// ONE project went, never a sum across projects, which would be a different
	// and much larger number.
	Peak        int    `json:"peak"`
	PeakProject string `json:"peak_project,omitempty"`

	// Runs and Projects count the window.
	Runs     int `json:"runs"`
	Projects int `json:"projects"`
}

// historyAutonomyProjectsResponse is the chart=autonomy_projects payload.
type historyAutonomyProjectsResponse struct {
	Window        string  `json:"window"`
	Chart         string  `json:"chart"`
	Start         int64   `json:"start"`
	End           int64   `json:"end"`
	BucketSeconds int64   `json:"bucket_seconds"`
	BucketStarts  []int64 `json:"bucket_starts"`

	// Panels is EVERY project with a run in the window, most autonomous time
	// first, up to autonomyPanelCount.
	//
	// Every one of them, because the client draws ONE at a time and offers the
	// rest in a dropdown: a payload that carried only the top five would leave
	// the picker unable to show a project the summary above it counts.
	Panels []historyAutonomyPanel `json:"panels"`
	// PanelLimit is the safety cap the daemon applied — on the wire so a client
	// reports what it was sent rather than re-deciding the number itself.
	PanelLimit int `json:"panel_limit"`
	// MoreProjects is how many projects the window holds beyond the panels, all
	// of them with less autonomous time than every panel above. 0 on every
	// machine that stays under the cap, which is every machine seen so far.
	MoreProjects int `json:"more_projects"`

	Summary historyAutonomySummary `json:"summary"`

	// EarliestSpan is the earliest span on record across the WHOLE log, not this
	// window — 0 when nothing has ever been recorded. It is what lets both
	// clients say "collecting since <date>" instead of leaving an empty section
	// to be read as "you did nothing" (#1905).
	EarliestSpan  int64 `json:"earliest_span"`
	TotalRecorded int   `json:"total_recorded"`

	// Provenance marks how much of THIS window was reconstructed rather than
	// measured (#1905 back-fill), and carries the source boundaries the panels
	// draw a rule at. Always present, zero-valued when the whole window was
	// measured live.
	Provenance historyAutonomyProvenance `json:"provenance"`
	// Kinds says what this payload is made of, by run kind (#1905 subagents).
	Kinds historyAutonomyKinds `json:"kinds"`
	// Measurement says how many of the runs in view have a duration that is a
	// floor rather than a measurement (#1905 recording).
	Measurement historyAutonomyMeasurement `json:"measurement"`
}
