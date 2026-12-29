package main

import (
	"sort"

	"irrlicht/core/ports/outbound"
)

// autonomyProjectTotals is one project's window-wide roll-up, accumulated in the
// single pass that groups the window's spans.
type autonomyProjectTotals struct {
	spans          []outbound.AutonomySpan
	totalSeconds   float64
	longest        float64
	longestRunning bool
	runs           int
}

// buildAutonomyProjectsResponse groups the window's spans by project, ranks the
// projects by total autonomous time, and reduces each of them — up to the
// autonomyPanelCount safety cap — to a panel.
func buildAutonomyProjectsResponse(window string, bucketSeconds, start, end int64, res *outbound.AutonomySpanResult) historyAutonomyProjectsResponse {
	n := 0
	if bucketSeconds > 0 && end > start {
		n = int((end - start + bucketSeconds - 1) / bucketSeconds)
	}
	bucketStarts := make([]int64, n)
	for i := range bucketStarts {
		bucketStarts[i] = start + int64(i)*bucketSeconds
	}

	byProject := groupAutonomySpans(res.Spans)
	ranked := rankAutonomyProjects(byProject)

	panels := make([]historyAutonomyPanel, 0, min(autonomyPanelCount, len(ranked)))
	for _, project := range ranked[:min(autonomyPanelCount, len(ranked))] {
		panels = append(panels, buildAutonomyPanel(project, byProject[project], start, bucketSeconds, n))
	}

	return historyAutonomyProjectsResponse{
		Window:        window,
		Chart:         chartAutonomyProjects,
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  bucketStarts,
		Panels:        panels,
		PanelLimit:    autonomyPanelCount,
		MoreProjects:  max(0, len(ranked)-autonomyPanelCount),
		Summary:       autonomySummaryFrom(ranked, byProject, start, end),
		EarliestSpan:  res.EarliestStart,
		TotalRecorded: res.TotalRecorded,
		Provenance:    autonomyProvenanceFrom(res.Provenance),
		Kinds:         autonomyKindsFrom(res.Kinds),
		Measurement:   autonomyMeasurementFrom(res.Measurement),
	}
}

// groupAutonomySpans buckets the window's spans by project and accumulates each
// project's window-wide roll-up in the same pass.
//
// A RUNNING RUN'S SECONDS SO FAR COUNT towards its project's total, and towards
// its longest. The rank is "which projects had the most autonomous time", and
// three hours still going is three hours of it; leaving it out would rank the
// busiest project below one that merely finished first.
func groupAutonomySpans(spans []outbound.AutonomySpan) map[string]*autonomyProjectTotals {
	out := map[string]*autonomyProjectTotals{}
	for _, s := range spans {
		t := out[s.Project]
		if t == nil {
			t = &autonomyProjectTotals{}
			out[s.Project] = t
		}
		t.spans = append(t.spans, s)
		t.runs++
		d := float64(s.Duration())
		t.totalSeconds += d
		if d > t.longest {
			t.longest = d
			t.longestRunning = s.Running
		}
	}
	return out
}

// rankAutonomyProjects orders projects by TOTAL AUTONOMOUS SECONDS, most first,
// with the project name breaking a tie so the same window ranks the same way on
// every request rather than following map iteration order.
//
// Not by longest run, and the difference is the whole point of ranking at all:
// a project with one lucky overnight run and nothing else would outrank a
// project that worked every day of the window.
func rankAutonomyProjects(byProject map[string]*autonomyProjectTotals) []string {
	out := make([]string, 0, len(byProject))
	for project := range byProject {
		out = append(out, project)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := byProject[out[i]], byProject[out[j]]
		if a.totalSeconds != b.totalSeconds {
			return a.totalSeconds > b.totalSeconds
		}
		return out[i] < out[j]
	})
	return out
}

// buildAutonomyPanel reduces one project's spans to its panel.
func buildAutonomyPanel(project string, t *autonomyProjectTotals, start, bucketSeconds int64, n int) historyAutonomyPanel {
	longest, running := autonomyBucketLongest(t.spans, start, bucketSeconds, n)
	peaks := autonomyPeaks(t.spans, start, bucketSeconds, n)
	windowPeak := autonomyWindowPeak(t.spans, start, start+bucketSeconds*int64(n))

	buckets := make([]historyAutonomyPanelBucket, 0, n)
	for i := 0; i < n; i++ {
		// The gap rule: nothing finished here AND nothing was working here, so
		// the bucket is omitted rather than sent as a pair of measured zeros.
		if longest[i] <= 0 && peaks[i].peak <= 0 {
			continue
		}
		buckets = append(buckets, historyAutonomyPanelBucket{
			TS:        start + int64(i)*bucketSeconds,
			Longest:   longest[i],
			Running:   running[i],
			Peak:      peaks[i].peak,
			PeakTop:   peaks[i].topLevel,
			PeakSub:   peaks[i].subagent,
			PeakSplit: peaks[i].splitKnown,
		})
	}

	return historyAutonomyPanel{
		Project:        project,
		Longest:        t.longest,
		LongestRunning: t.longestRunning,
		TotalSeconds:   t.totalSeconds,
		Runs:           t.runs,
		Peak:           windowPeak.peak,
		PeakTop:        windowPeak.topLevel,
		PeakSub:        windowPeak.subagent,
		PeakSplit:      windowPeak.splitKnown,
		Buckets:        buckets,
	}
}

// autonomyBucketLongest returns, per bucket, the length of the longest run that
// ENDED in it and whether that run was still going.
//
// A run's bucket is the one its END falls in — the store selects spans by their
// end for the same reason (it is the only timestamp every row is guaranteed to
// have). A run whose end lands exactly on the window's closing instant is
// credited to the last bucket rather than dropped: the buckets tile [start, end)
// so `end` itself is out of range by construction, and a run that finished this
// very second is not a run that did not happen.
func autonomyBucketLongest(spans []outbound.AutonomySpan, start, bucketSeconds int64, n int) (longest []float64, running []bool) {
	longest = make([]float64, n)
	running = make([]bool, n)
	if n == 0 || bucketSeconds <= 0 {
		return longest, running
	}
	for _, s := range spans {
		d := float64(s.Duration())
		if d <= 0 {
			continue
		}
		idx := int((s.End - start) / bucketSeconds)
		if idx < 0 {
			continue
		}
		if idx >= n {
			idx = n - 1
		}
		if d > longest[idx] {
			longest[idx] = d
			running[idx] = s.Running
		}
	}
	return longest, running
}

// autonomySummaryFrom reduces every project in the window — including any past
// the panel cap, and every one the reader is not currently looking at — to the
// section's two headline figures.
func autonomySummaryFrom(ranked []string, byProject map[string]*autonomyProjectTotals, start, end int64) historyAutonomySummary {
	out := historyAutonomySummary{Projects: len(ranked)}
	for _, project := range ranked {
		t := byProject[project]
		out.Runs += t.runs
		if t.longest > out.Longest {
			out.Longest = t.longest
			out.LongestRunning = t.longestRunning
			out.LongestProject = project
		}
		// One sweep per project, over the whole window as a single bucket: the
		// figure is "the widest any ONE project went", never a sum across
		// projects, which would be a different and much larger number.
		if peak := autonomyWindowPeak(t.spans, start, end); peak.peak > out.Peak {
			out.Peak = peak.peak
			out.PeakProject = project
		}
	}
	return out
}
