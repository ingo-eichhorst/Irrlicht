package kimiaccountapi

import (
	"encoding/json"
	"errors"
	"time"

	"irrlicht/core/domain/session"
)

// Product is the billed product a Kimi snapshot reports: the subscription, never
// the pay-as-you-go platform. The tier is not read.
const Product = "Kimi Code"

var (
	// ErrUnreadable: the body is not a JSON object whose known fields have the
	// expected structure.
	ErrUnreadable = errors.New("kimiaccountapi: the answer does not have the expected structure")
	// ErrNoShape: the body has neither used ratios nor counters.
	ErrNoShape = errors.New("kimiaccountapi: the answer has neither known shape")
	// ErrTwoFiveHourLimits: two counters claim to be the 5-hour limit's.
	ErrTwoFiveHourLimits = errors.New("kimiaccountapi: the answer has two 5-hour limits")
	// ErrNoWindow: the answer has no window that can be shown.
	ErrNoWindow = errors.New("kimiaccountapi: no quota window to show in the answer")
)

// The lengths of the plan's windows in minutes. A month's length follows from its
// reset.
const (
	fiveHours = 5 * 60
	oneWeek   = 7 * 24 * 60
	oneMonth  = 0
)

// sameReset is how far apart, in seconds, two resets of one limit may be to be the
// same one. In the published answers they differ by up to 1.5 seconds, and two
// periods of a limit are hours apart.
const sameReset = 60

// BuildSnapshot reads body into the snapshot that a session routed to Kimi carries.
// fetchedAt is when the body was fetched.
//
// PlanType, ConfirmedAccountRef and ReachedType stay empty: nothing that
// usagesAnswer reads names a plan, an account or a limit that is reached.
func BuildSnapshot(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	var a usagesAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		return session.RateLimitSnapshot{}, ErrUnreadable
	}
	limits, err := a.limits()
	if err != nil {
		return session.RateLimitSnapshot{}, err
	}
	var windows []session.RateLimitWindow
	for _, l := range limits {
		if w, ok := l.window(fetchedAt); ok {
			windows = append(windows, w)
		}
	}
	if len(windows) == 0 {
		return session.RateLimitSnapshot{}, ErrNoWindow
	}
	return session.RateLimitSnapshot{
		Windows:             windows,
		SampledAt:           fetchedAt.Unix(),
		Provider:            session.ProviderKimi,
		Product:             Product,
		AttributionEvidence: "kimi_account_api",
		ObservationSource:   "account_api",
		AttributionQuality:  session.AttributionQualityConfirmed,
		LastSuccessAt:       fetchedAt.Unix(),
		LastAttemptAt:       fetchedAt.Unix(),
	}, nil
}

// limit is one limit of the plan, with every figure that the answer has for it: a
// ratio, a counter or both.
type limit struct {
	minutes int
	figures []figure
}

// figure is the used part of a limit, 1 being all of it. known is false when the
// answer does not say it.
type figure struct {
	used   float64
	known  bool
	resets *timestamp
}

func (a usagesAnswer) limits() ([]limit, error) {
	if a.Usages == nil && a.Usage == nil && a.Limits == nil {
		return nil, ErrNoShape
	}
	fiveHour, err := a.fiveHourCounter()
	if err != nil {
		return nil, err
	}
	var ratios usagesJSON
	if a.Usages != nil {
		ratios = *a.Usages
	}
	return []limit{
		{fiveHours, append(ratios.FiveHour.figures(), fiveHour.figures()...)},
		{oneWeek, append(ratios.SevenDay.figures(), a.Usage.figures()...)},
		{oneMonth, ratios.MonthTotal.figures()},
	}, nil
}

// fiveHourCounter is the 5-hour limit's counter, nil when there is none. A listed
// limit of any other length is left out.
func (a usagesAnswer) fiveHourCounter() (*countersJSON, error) {
	var found *countersJSON
	for _, l := range a.Limits {
		if l.Window.minutes() != fiveHours || l.Detail == nil {
			continue
		}
		if found != nil {
			return nil, ErrTwoFiveHourLimits
		}
		found = l.Detail
	}
	return found, nil
}

// figures is the entry's figure, or nothing when the answer does not have the entry.
func (r *ratioJSON) figures() []figure {
	if r == nil {
		return nil
	}
	used, known := r.UsedRatio.value()
	return []figure{{used: used, known: known, resets: r.ResetTime}}
}

// figures is the counter's figure, or nothing when the answer does not have the
// counter. It reads the used part from used, or from what remains when used is not
// in the answer at all. A used figure that cannot be read is not replaced by the
// other one.
func (c *countersJSON) figures() []figure {
	if c == nil {
		return nil
	}
	allowed, ok := c.Limit.value()
	used, known := c.Used.value()
	if c.Used == nil {
		var left float64
		left, known = c.Remaining.value()
		used = allowed - left
	}
	return []figure{{used: used / allowed, known: ok && known && allowed > 0, resets: c.ResetTime}}
}

// window maps l to a window. Of two figures it shows the higher one: in the
// published answers the ratio is 0 beside a counter that is not (usagesAnswer). ok is
// false when l has no figure, when one of its figures cannot be shown, or when the
// two are for different periods. Such a limit is left out, never filled in.
func (l limit) window(fetchedAt time.Time) (shown session.RateLimitWindow, ok bool) {
	for i, f := range l.figures {
		w, ok := f.window(l.minutes, fetchedAt)
		if !ok {
			return session.RateLimitWindow{}, false
		}
		if i == 0 {
			shown = w
			continue
		}
		if apart := w.ResetsAt - shown.ResetsAt; apart > sameReset || apart < -sameReset {
			return session.RateLimitWindow{}, false
		}
		if w.UsedPercent > shown.UsedPercent {
			shown = w
		}
	}
	return shown, len(l.figures) > 0
}

// window maps f to a window of the given length. ok is false when the used part is
// missing or outside 0 to 1, or when the reset is missing, past or further ahead than
// any window lasts.
func (f figure) window(minutes int, fetchedAt time.Time) (w session.RateLimitWindow, ok bool) {
	if !f.known || f.used < 0 || f.used > 1 {
		return session.RateLimitWindow{}, false
	}
	reset, ok := f.resets.value()
	if !ok || !reset.After(fetchedAt) || session.ResetTooFarAhead(reset.Unix(), fetchedAt) {
		return session.RateLimitWindow{}, false
	}
	if minutes == oneMonth {
		minutes = session.MonthMinutes(reset)
	}
	return session.RateLimitWindow{
		UsedPercent:   f.used * 100,
		WindowMinutes: minutes,
		ResetsAt:      reset.Unix(),
		LimitKind:     session.LimitKindAllowance,
	}, true
}
