package kimiaccountapi

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// usagesAnswer is the STRICT allowlist this package reads from an answer, and the
// redaction boundary: decoding into it drops every field not named here. Its leaves
// are number, timestamp and timeUnit, which keep a value only when it is one of
// theirs, so no other text survives the decoding either.
//
// An answer has used ratios, counters, or both. Three answers that users of CodexBar
// got with an API key and published have both, and the 5-hour ratio is 0 in each
// while its counter is not (issues 3694, 3754 and 4306 of steipete/CodexBar,
// September and October 2026).
//
// Left out on purpose: limit_month_code, the coding part of the month total and not
// a limit of its own (monthlyBreakdown in
// apps/kimi-code/src/utils/usage/usage-format.ts, MoonshotAI/kimi-code at
// fb9d7e33f5c6), the booster wallet, the membership and the parallel limit.
type usagesAnswer struct {
	// Usages has the ratios. Kimi's own coding agent reads only these.
	Usages *usagesJSON `json:"usages,omitempty"`
	// Usage and Limits are the counters, which codeburn and Kimi's archived client
	// read. Usage is the weekly limit's.
	Usage  *countersJSON `json:"usage,omitempty"`
	Limits []limitJSON   `json:"limits,omitzero"`
}

type usagesJSON struct {
	FiveHour   *ratioJSON `json:"limit_5h,omitempty"`
	SevenDay   *ratioJSON `json:"limit_7d,omitempty"`
	MonthTotal *ratioJSON `json:"limit_month_total,omitempty"`
}

type ratioJSON struct {
	UsedRatio *number    `json:"used_ratio,omitempty"`
	ResetTime *timestamp `json:"reset_time,omitempty"`
}

type countersJSON struct {
	Limit     *number    `json:"limit,omitempty"`
	Used      *number    `json:"used,omitempty"`
	Remaining *number    `json:"remaining,omitempty"`
	ResetTime *timestamp `json:"resetTime,omitempty"`
}

type limitJSON struct {
	Window *windowJSON   `json:"window,omitempty"`
	Detail *countersJSON `json:"detail,omitempty"`
}

type windowJSON struct {
	Duration *number   `json:"duration,omitempty"`
	TimeUnit *timeUnit `json:"timeUnit,omitempty"`
}

// undocumented stands for a value that is not of its field's kind. It keeps the
// evidence that something else was there without keeping what it said, and it is no
// number, no time and no unit, so a field that holds it is read as unusable and
// never as zero.
const undocumented = "undocumented"

// number is a figure as it was sent: a JSON number, or a string holding one, quotes
// included. Both have been seen in published clients' tests. An empty string is not
// a number, although Kimi's client reads it as 0.
type number string

func (n *number) UnmarshalJSON(raw []byte) error {
	// json.Number takes a string too, if it holds a number of the JSON grammar.
	var v json.Number
	if *n = number(raw); json.Unmarshal(raw, &v) != nil {
		*n = `"` + undocumented + `"`
	}
	return nil
}

func (n number) MarshalJSON() ([]byte, error) { return []byte(n), nil }

// value is the figure. ok is false when the field is missing or no finite number.
func (n *number) value() (v float64, ok bool) {
	if n == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.Trim(string(*n), `"`), 64)
	return v, err == nil
}

// timestamp is a time in RFC 3339, the form in Kimi's test and in the published
// answers. codeburn also reads seconds since 1970 and the name reset_at; neither is
// read here.
type timestamp string

func (s *timestamp) UnmarshalJSON(raw []byte) error {
	err := json.Unmarshal(raw, (*string)(s))
	if _, ok := s.value(); err != nil || !ok {
		*s = undocumented
	}
	return nil
}

// value is the time. ok is false when the field is missing or not in RFC 3339.
func (s *timestamp) value() (v time.Time, ok bool) {
	if s == nil {
		return time.Time{}, false
	}
	v, err := time.Parse(time.RFC3339, string(*s))
	return v, err == nil
}

// timeUnit is the unit of a window's duration, one of unitMinutes.
type timeUnit string

// unitMinutes has the three units that Kimi's archived client knows
// (_limit_label in src/kimi_cli/ui/shell/usage.py, MoonshotAI/kimi-cli at
// 9ab1286b8fe4), in the two spellings that codeburn's reader names
// ("TIME_UNIT_MINUTE" and "hour").
var unitMinutes = map[timeUnit]float64{
	"TIME_UNIT_MINUTE": 1, "TIME_UNIT_HOUR": 60, "TIME_UNIT_DAY": 24 * 60,
	"minute": 1, "hour": 60, "day": 24 * 60,
}

func (u *timeUnit) UnmarshalJSON(raw []byte) error {
	var v timeUnit
	// A plain string type has no method, so this does not call itself.
	if err := json.Unmarshal(raw, (*string)(&v)); err != nil || unitMinutes[v] == 0 {
		v = undocumented
	}
	*u = v
	return nil
}

// minutes is the window's length, 0 when a part of it is missing or unknown.
func (w *windowJSON) minutes() float64 {
	if w == nil || w.TimeUnit == nil {
		return 0
	}
	duration, _ := w.Duration.value()
	return duration * unitMinutes[*w.TimeUnit]
}

// RedactUsages re-marshals raw through the allowlist that BuildSnapshot reads. The
// live probe writes its result, and of the rest of the answer only the names of the
// top-level fields.
func RedactUsages(raw []byte) ([]byte, error) {
	var a usagesAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, ErrUnreadable
	}
	return json.MarshalIndent(a, "", "  ")
}
