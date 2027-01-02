package session

import (
	"slices"
	"strings"
	"time"
	"unicode"
)

// ModelLimit is a weekly limit that a plan has for one model, next to its general
// limits (issue #2410). It is the account's, and a session shows it only while its
// own model is the one the limit is for.
//
// It is not one of RateLimitSnapshot.Windows on purpose. Those are the plan's
// general limits, the same on every session of the account, and the forecast, the
// share of the plan and the quota log read them as that: a second weekly window
// among them would be taken for the plan's own.
type ModelLimit struct {
	// Name is the provider's own name for the model, "Fable".
	Name string `json:"name"`
	// UsedPercent, WindowMinutes and ResetsAt are RateLimitWindow's. A limit that is
	// not used yet has a real 0.
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
	// SampledAt is when the provider said so, in Unix seconds.
	SampledAt int64 `json:"sampled_at"`
}

// ModelLimitMaxAge is how long a limit is shown when there is no newer answer.
const ModelLimitMaxAge = 24 * time.Hour

// IsFor reports whether l is the limit of model, a model id such as
// claude-fable-5-2[1m]. The name has to be in the id, word for word and in one
// piece: "Fable" and "Fable 5" are in that one, "Opus" and "Fable 4" are not. A name
// without a letter says no model, and neither does one that is only "Claude", which
// every id has.
func (l ModelLimit) IsFor(model string) bool {
	name := words(strings.ToLower(l.Name))
	if len(name) > 0 && name[0] == "claude" {
		name = name[1:]
	}
	if !slices.ContainsFunc(name, func(w string) bool { return strings.ContainsFunc(w, unicode.IsLetter) }) {
		return false
	}
	id := words(strings.ToLower(model))
	for i := 0; i+len(name) <= len(id); i++ {
		if slices.Equal(id[i:i+len(name)], name) {
			return true
		}
	}
	return false
}

// words are the runs of letters and digits in s.
func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// ModelLimitsOf are those of limits that are for model and can be shown at now: not
// reset since, and not older than ModelLimitMaxAge. nil means none.
func ModelLimitsOf(limits []ModelLimit, model string, now time.Time) []ModelLimit {
	var shown []ModelLimit
	for _, l := range limits {
		if l.IsFor(model) && l.ResetsAt > now.Unix() && now.Sub(time.Unix(l.SampledAt, 0)) < ModelLimitMaxAge {
			shown = append(shown, l)
		}
	}
	return shown
}
