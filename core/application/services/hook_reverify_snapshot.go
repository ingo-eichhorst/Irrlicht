package services

import "time"

// ReverifyOutcome is what one pass decided about one target. The set is closed,
// which is why its counters (HookEntryVerifier.counts) can be a fixed array
// rather than a map: same shape as hookjson's PathConfiner rejection counters
// (#1361).
type ReverifyOutcome string

const (
	// ReverifyIntact: the entries are present and current. The common answer.
	ReverifyIntact ReverifyOutcome = "intact"
	// ReverifyRepaired: entries were missing or stale and were re-installed.
	ReverifyRepaired ReverifyOutcome = "repaired"
	// ReverifyRepairFailed: the re-install was attempted and errored. Also
	// recorded as the permission's EffectError (#1362).
	ReverifyRepairFailed ReverifyOutcome = "repair_failed"
	// ReverifyNoConsent: the permission is not granted, so nothing was read and
	// nothing was written. Counted rather than silent, because "not watched"
	// and "watched and healthy" are different answers to the same question.
	ReverifyNoConsent ReverifyOutcome = "skipped_no_consent"
	// ReverifyBackoff: a repair is in force's cooling-off window, so this pass
	// did not even read the file.
	ReverifyBackoff ReverifyOutcome = "skipped_backoff"
	// ReverifyUnreadable: the config could not be parsed. Not damage and not
	// health — repairing would spin against a file EnsureInstalled also refuses
	// to overwrite.
	ReverifyUnreadable ReverifyOutcome = "unreadable"
)

// reverifyOutcomes is every outcome in a fixed order, so each has a stable
// counter slot. An array (not a slice) so len() is a constant.
var reverifyOutcomes = [...]ReverifyOutcome{
	ReverifyIntact, ReverifyRepaired, ReverifyRepairFailed,
	ReverifyNoConsent, ReverifyBackoff, ReverifyUnreadable,
}

// HookEntryHealth is one target's row in the diagnostics bundle.
//
// Every declared target gets a row whether or not anything has happened to it,
// for the reason #1368's Snapshot gives: a missing row is indistinguishable
// from a bundle collected before the feature existed.
type HookEntryHealth struct {
	Adapter    string `json:"adapter"`
	Permission string `json:"permission"`
	// ConfigPath is the file being verified. Without it the finding is not
	// actionable — the reader cannot go look.
	ConfigPath string `json:"config_path,omitempty"`
	// Watched is whether the last pass actually examined this target — i.e.
	// consent was granted then. False also covers "no pass has run yet", which
	// LastOutcome distinguishes. A false row is published, not omitted.
	Watched bool `json:"watched"`
	// Missing and Stale are the last verdict's detail, empty when intact.
	Missing []string `json:"missing,omitempty"`
	Stale   []string `json:"stale,omitempty"`
	// Repairs is the lifetime count for this target in this process.
	Repairs uint64 `json:"repairs"`
	// ConsecutiveRepairs is how many passes in a row have had to repair. A
	// number climbing here is the "something is fighting us" signal; it resets
	// on the first intact pass.
	ConsecutiveRepairs int    `json:"consecutive_repairs"`
	LastOutcome        string `json:"last_outcome,omitempty"`
	// BackoffSeconds is the deferral currently in force, not the time left in
	// it: a remaining-time field would need a clock in Snapshot and would read
	// as zero whenever the bundle happened to be collected late.
	BackoffSeconds int `json:"backoff_seconds,omitempty"`
	// LastError is the reason the last repair or read failed, if it did.
	LastError string `json:"last_error,omitempty"`
}

// HookEntryReverifySnapshot is the whole loop's view at one instant.
type HookEntryReverifySnapshot struct {
	Targets  []HookEntryHealth
	Outcomes map[ReverifyOutcome]uint64
}

// count bumps one outcome's counter. Linear scan over a six-element array, the
// same shape hookjson.PathConfiner uses — a map would need a lock on the hot
// path to buy nothing.
func (v *HookEntryVerifier) count(o ReverifyOutcome) {
	for i, name := range reverifyOutcomes {
		if name == o {
			v.counts[i].Add(1)
			return
		}
	}
}

// Snapshot returns one row per target plus the outcome counters, with zero
// counters OMITTED — the idiom #1361 and #1364 established in hookjson. A map
// full of zeros reads as an all-clear from a loop that may never have run once.
func (v *HookEntryVerifier) Snapshot() HookEntryReverifySnapshot {
	if v == nil {
		return HookEntryReverifySnapshot{}
	}
	out := HookEntryReverifySnapshot{Outcomes: map[ReverifyOutcome]uint64{}}
	for i, name := range reverifyOutcomes {
		if n := v.counts[i].Load(); n > 0 {
			out.Outcomes[name] = n
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	out.Targets = make([]HookEntryHealth, 0, len(v.targets))
	for _, t := range v.targets {
		st := v.state[t.id()]
		row := HookEntryHealth{
			Adapter:    t.adapter,
			Permission: t.permKey,
			ConfigPath: t.configPath,
		}
		if st != nil {
			// Derived, never stored. hook_liveness.go's hookChannelState carries
			// the same rule and the reason: a second field that has to agree with
			// the first forever eventually does not, and the row it then prints
			// ("watched": true beside "last_outcome": "skipped_no_consent") is an
			// assertion no pass ever made.
			row.Watched = st.lastOutcome != "" && st.lastOutcome != ReverifyNoConsent
			// An empty lastOutcome means no pass has run yet. Published as its
			// own word rather than omitted: every other field is then at its
			// zero value too, and "watched:false, repairs:0, nothing missing"
			// is indistinguishable from a healthy unconsented row unless
			// something says the loop has not looked.
			if st.lastOutcome == "" {
				row.LastOutcome = reverifyNoPassYet
			}
			row.Missing = append([]string(nil), st.missing...)
			row.Stale = append([]string(nil), st.stale...)
			row.Repairs = st.repairs
			row.ConsecutiveRepairs = st.consecutiveRepairs
			row.LastOutcome = string(st.lastOutcome)
			row.BackoffSeconds = int(st.backoff / time.Second)
			row.LastError = st.lastError
		}
		out.Targets = append(out.Targets, row)
	}
	return out
}
