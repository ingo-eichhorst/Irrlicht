package claudeusage

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"irrlicht/core/domain/session"
)

var (
	// ErrUnreadable: the answer is not the JSON of the expected shape.
	ErrUnreadable = errors.New("the answer of claude does not have the expected shape")
	// ErrNoPlan: claude is not signed in with a subscription in this folder.
	ErrNoPlan = errors.New("claude is not signed in with a subscription")
	// ErrNoLimits: claude has a subscription, but could not read its limits just now.
	ErrNoLimits = errors.New("claude could not read the limits of the subscription")
	// ErrNotUnderstood: the answer has a limit for a model that cannot be read.
	ErrNotUnderstood = errors.New("the answer of claude has limits for models in a form Irrlicht does not know")
)

// kindWeeklyOfModel is the kind of a weekly limit for a single model. The other kinds
// seen with 2.1.358 are session and weekly_all, the two that the status line has too.
// Anthropic's SDK says of the field: "Classify a row on this, never on a label."
const kindWeeklyOfModel = "weekly_scoped"

const oneWeek = 7 * 24 * 60 // minutes

// answerJSON is the STRICT allowlist this package reads from an answer, which has a
// dozen other fields about the account.
type answerJSON struct {
	Available  *bool `json:"rate_limits_available"`
	RateLimits *struct {
		Limits *[]json.RawMessage `json:"limits"`
	} `json:"rate_limits"`
}

// rowJSON has pointers to keep an absent value apart from a real 0.
type rowJSON struct {
	Kind     string   `json:"kind"`
	Percent  *float64 `json:"percent"`
	ResetsAt *string  `json:"resets_at"`
	Scope    *struct {
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

// keptJSON is all that is kept of an answer: the limits for single models, and whether
// there was one more that could not be read.
type keptJSON struct {
	Limits        []keptLimit `json:"limits"`
	NotUnderstood bool        `json:"not_understood,omitempty"`
}

type keptLimit struct {
	Name     string  `json:"name"`
	Percent  float64 `json:"percent"`
	ResetsAt string  `json:"resets_at"`
}

// Keep reads the body of an answer and returns what is kept of it. An account without
// a limit for a single model gives an empty list, and no error.
func Keep(answer []byte) ([]byte, error) {
	var a answerJSON
	if json.Unmarshal(answer, &a) != nil || a.Available == nil {
		return nil, ErrUnreadable
	}
	switch {
	case a.RateLimits == nil && !*a.Available:
		return nil, ErrNoPlan
	case a.RateLimits == nil || a.RateLimits.Limits == nil:
		return nil, ErrNoLimits
	}
	kept := keptJSON{Limits: []keptLimit{}}
	for _, raw := range *a.RateLimits.Limits {
		limit, forModel, ok := keep(raw)
		if ok {
			kept.Limits = append(kept.Limits, limit)
		}
		kept.NotUnderstood = kept.NotUnderstood || (forModel && !ok)
	}
	if len(kept.Limits) == 0 && kept.NotUnderstood {
		return nil, ErrNotUnderstood
	}
	return json.Marshal(kept)
}

// keep reads one row. forModel says that it is a limit for a model, or cannot be read
// at all; ok that it is a weekly one with everything a client shows. A value that is
// missing is never filled in.
func keep(raw json.RawMessage) (limit keptLimit, forModel, ok bool) {
	var row rowJSON
	if json.Unmarshal(raw, &row) != nil {
		return keptLimit{}, true, false
	}
	if row.Scope == nil || row.Scope.Model == nil {
		return keptLimit{}, false, false
	}
	name := strings.TrimSpace(row.Scope.Model.DisplayName)
	if row.Kind != kindWeeklyOfModel || name == "" || row.ResetsAt == nil ||
		row.Percent == nil || *row.Percent < 0 || *row.Percent > 100 {
		return keptLimit{}, true, false
	}
	if _, err := time.Parse(time.RFC3339, *row.ResetsAt); err != nil {
		return keptLimit{}, true, false
	}
	return keptLimit{Name: name, Percent: *row.Percent, ResetsAt: *row.ResetsAt}, true, true
}

// Limits are the limits in body, which is what Keep kept. One that was reset before
// the answer came, or that ends further ahead than any window lasts, is left out. When
// one was left out, here or by Keep, the others come with ErrNotUnderstood.
func Limits(body []byte, fetchedAt time.Time) ([]session.ModelLimit, error) {
	var kept keptJSON
	if json.Unmarshal(body, &kept) != nil || kept.Limits == nil {
		return nil, ErrUnreadable
	}
	var limits []session.ModelLimit
	for _, l := range kept.Limits {
		reset, err := time.Parse(time.RFC3339, l.ResetsAt)
		if err != nil || !reset.After(fetchedAt) || session.ResetTooFarAhead(reset.Unix(), fetchedAt) {
			kept.NotUnderstood = true
			continue
		}
		limits = append(limits, session.ModelLimit{
			Name: l.Name, UsedPercent: l.Percent, WindowMinutes: oneWeek,
			ResetsAt: reset.Unix(), SampledAt: fetchedAt.Unix(),
		})
	}
	if kept.NotUnderstood {
		return limits, ErrNotUnderstood
	}
	return limits, nil
}
