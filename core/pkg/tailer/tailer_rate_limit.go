package tailer

// rateLimitHistoryCap caps the rolling history at a small number of changed
// samples. Larger windows blur the slope across burn-rate regime changes; a
// 5-sample window is responsive to recent activity without being thrown off
// by a single jumpy reading.
const rateLimitHistoryCap = 5

// IngestRateLimit accepts an externally-sourced snapshot (the Claude Code
// statusline hook receiver calls this with each POST payload). Identical to
// the parser-driven path that runs inside applyMetadata; broken out so the
// HTTP handler can update a session without driving the parser.
func (t *TranscriptTailer) IngestRateLimit(snap *RateLimitSnapshot) {
	if snap == nil {
		return
	}
	t.ingestRateLimit(snap)
}

// ingestRateLimit updates the latest snapshot and appends to the rolling
// history when the reading has actually changed. Sample-on-change is critical
// for Claude Code's statusline path where the hook fires on every assistant
// message regardless of whether the rate-limit counters moved — a naive
// every-tick append would dilute the slope with zero-delta noise (issue #309).
//
// When a window's ResetsAt changes (the window rolled over and used_percent
// snapped back to zero), the pre-rollover slope no longer applies to the new
// window — the history is reset so the next forecast rebuilds from clean
// post-rollover samples. A brief "no forecast yet" gap is preferable to a
// nonsense projection that mixes two distinct windows.
func (t *TranscriptTailer) ingestRateLimit(snap *RateLimitSnapshot) {
	t.rateLimit = snap
	if t.rateLimitRolledOver(snap) {
		t.rateLimitHistory = nil
	}
	if t.rateLimitChanged(snap) {
		t.rateLimitHistory = append(t.rateLimitHistory, *snap)
		if len(t.rateLimitHistory) > rateLimitHistoryCap {
			t.rateLimitHistory = t.rateLimitHistory[len(t.rateLimitHistory)-rateLimitHistoryCap:]
		}
	}
}

// rateLimitChanged returns true when snap differs materially from the most
// recent history entry. Comparison is on (UsedPercent, WindowMinutes,
// ResetsAt) for every window — anything else (plan_type, credits) doesn't
// affect the forecast.
func (t *TranscriptTailer) rateLimitChanged(snap *RateLimitSnapshot) bool {
	if len(t.rateLimitHistory) == 0 {
		return true
	}
	prev := t.rateLimitHistory[len(t.rateLimitHistory)-1]
	if len(prev.Windows) != len(snap.Windows) {
		return true
	}
	for i := range prev.Windows {
		pw := prev.Windows[i]
		nw := snap.Windows[i]
		if pw.UsedPercent != nw.UsedPercent || pw.WindowMinutes != nw.WindowMinutes || pw.ResetsAt != nw.ResetsAt {
			return true
		}
	}
	return false
}

// rateLimitRolledOver returns true when any window's ResetsAt has advanced
// since the most recent history entry — the signal that the provider rolled
// over to a fresh quota window and previous slope data is stale.
func (t *TranscriptTailer) rateLimitRolledOver(snap *RateLimitSnapshot) bool {
	if len(t.rateLimitHistory) == 0 {
		return false
	}
	prev := t.rateLimitHistory[len(t.rateLimitHistory)-1]
	for i := range snap.Windows {
		if i >= len(prev.Windows) {
			break
		}
		if snap.Windows[i].ResetsAt > prev.Windows[i].ResetsAt {
			return true
		}
	}
	return false
}
