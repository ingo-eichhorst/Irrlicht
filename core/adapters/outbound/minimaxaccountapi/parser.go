package minimaxaccountapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// Product is the billed product a MiniMax snapshot reports. The response does
// not say whether the plan is an M Plan or an older Token Plan, and names no
// tier.
const Product = "MiniMax Coding Plan"

// The identities of the plan's two quotas. An exhausted one is named by it in
// session.RateLimitSnapshot.ReachedType.
const (
	QuotaFiveHour = "5h"
	QuotaWeekly   = "1w"
)

// planPool is the only documented model_name: "always `general` for M Plan and
// Token Plan". An entry with another name is dropped, not guessed at.
const planPool = "general"

// The documented values of a window's status. windowNoLimit and any
// undocumented value publish no window: a window that does not exist is not one
// at 0 %.
const (
	windowActive    = 1
	windowExhausted = 2
	windowNoLimit   = 3
)

// The documented values of base_resp.status_code.
const (
	statusSuccess = 0
	// statusKeyNotAllowed is "key not allowed or GroupId mismatch", on the
	// Chinese page "Key 无权限", a key without the permission. No GroupId is
	// sent.
	statusKeyNotAllowed = 1003
	statusInvalidKey    = 1016
)

var (
	// ErrUnreadable: the body is not JSON of the documented shape.
	ErrUnreadable = errors.New("minimaxaccountapi: the response does not have the documented shape")
	// ErrNoQuotaWindows: the response has no window this package can publish.
	ErrNoQuotaWindows = errors.New("minimaxaccountapi: no readable quota window in the response")
	// ErrAmbiguousPool: two entries claim to be the plan's one quota pool.
	ErrAmbiguousPool = errors.New("minimaxaccountapi: the response has two general quota pools")
)

// quotaResponse is the STRICT allowlist this package reads from a
// remains_percent body, and the first half of the redaction boundary: decoding
// into it drops every field not named here. Pointers keep an absent field apart
// from a zero one. status_msg and the two remains_time fields are left out:
// nothing reads them.
type quotaResponse struct {
	ModelRemains []poolJSON    `json:"model_remains,omitempty"`
	BaseResp     *baseRespJSON `json:"base_resp,omitempty"`
}

type baseRespJSON struct {
	StatusCode *int `json:"status_code,omitempty"`
}

type poolJSON struct {
	ModelName string `json:"model_name,omitempty"`

	IntervalUsed   *string `json:"current_interval_used_percent,omitempty"`
	IntervalTotal  *string `json:"current_interval_total_percent,omitempty"`
	IntervalStatus *int    `json:"current_interval_status,omitempty"`
	IntervalEnd    *int64  `json:"end_time,omitempty"`

	WeeklyUsed   *string `json:"current_weekly_used_percent,omitempty"`
	WeeklyTotal  *string `json:"current_weekly_total_percent,omitempty"`
	WeeklyStatus *int    `json:"current_weekly_status,omitempty"`
	WeeklyEnd    *int64  `json:"weekly_end_time,omitempty"`
}

// CheckBody reports whether a 200 body says the request succeeded, for
// services.PollRequest.CheckBody. MiniMax answers 200 also when it refuses:
// a request with no key got HTTP 200 and status_code 1016 from both hosts on
// 2026-12-25. Only an explicit 0 is a success. A refused key is
// QuotaFailureAuthRejected, the reason of a 401 or 403; anything else, a body
// without a readable status included, is QuotaFailureProvider. The error
// repeats the status code and nothing else from the body.
func CheckBody(body []byte) error {
	var resp struct {
		BaseResp *baseRespJSON `json:"base_resp"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.BaseResp == nil || resp.BaseResp.StatusCode == nil {
		return &outbound.QuotaError{Reason: outbound.QuotaFailureProvider, Detail: "the body reports no status"}
	}
	code := *resp.BaseResp.StatusCode
	refused := &outbound.QuotaError{Reason: outbound.QuotaFailureProvider, Detail: fmt.Sprintf("base_resp.status_code %d", code)}
	switch code {
	case statusSuccess:
		return nil
	case statusKeyNotAllowed, statusInvalidKey:
		refused.Reason = outbound.QuotaFailureAuthRejected
	}
	return refused
}

// Quota is a parsed response: the windows that can be published.
type Quota struct {
	Windows []Window
}

// Window is one of the plan's two quotas, as the provider reported it.
type Window struct {
	// ID is QuotaFiveHour or QuotaWeekly.
	ID      string
	Minutes int
	// UsedPercent is the *_used_percent field: the share already used, not
	// the share left.
	UsedPercent float64
	Exhausted   bool
	ResetsAt    time.Time
}

// reportedWindow is one interval's fields, before anything is decided about
// them.
type reportedWindow struct {
	id          string
	minutes     int
	used, total *string
	status      *int
	endMilli    *int64
}

// Parse decodes body through the allowlist. fetchedAt is when the body was
// fetched: a window whose reset is not after it has no reset to publish.
func Parse(body []byte, fetchedAt time.Time) (Quota, error) {
	if err := CheckBody(body); err != nil {
		return Quota{}, fmt.Errorf("minimaxaccountapi: the response does not report success: %w", err)
	}
	var resp quotaResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return Quota{}, ErrUnreadable
	}
	var plan *poolJSON
	for i := range resp.ModelRemains {
		if resp.ModelRemains[i].ModelName != planPool {
			continue
		}
		if plan != nil {
			return Quota{}, ErrAmbiguousPool
		}
		plan = &resp.ModelRemains[i]
	}
	if plan == nil {
		return Quota{}, ErrNoQuotaWindows
	}
	q := Quota{}
	for _, r := range []reportedWindow{
		{QuotaFiveHour, 5 * 60, plan.IntervalUsed, plan.IntervalTotal, plan.IntervalStatus, plan.IntervalEnd},
		{QuotaWeekly, 7 * 24 * 60, plan.WeeklyUsed, plan.WeeklyTotal, plan.WeeklyStatus, plan.WeeklyEnd},
	} {
		w, ok, err := r.window(fetchedAt)
		if err != nil {
			return Quota{}, err
		}
		if ok {
			q.Windows = append(q.Windows, w)
		}
	}
	if len(q.Windows) == 0 {
		return Quota{}, ErrNoQuotaWindows
	}
	return q, nil
}

// hasLimit reports whether the status is one of the two documented ones under
// which a limit applies.
func (r reportedWindow) hasLimit() bool {
	return r.status != nil && (*r.status == windowActive || *r.status == windowExhausted)
}

// window maps one interval. ok is false for one that is not published: no
// limit applies to it, a field is missing, its reset is not in the future, or
// its total is not 100 %. A missing figure is never filled in. err is set for
// a percentage that is present but cannot be one, which makes the whole
// reading untrusted, also when the window would not be published anyway. Only
// under windowNoLimit are the percentages not looked at: the page does not say
// what they hold there.
func (r reportedWindow) window(fetchedAt time.Time) (Window, bool, error) {
	if r.status != nil && *r.status == windowNoLimit {
		return Window{}, false, nil
	}
	for _, p := range []*string{r.used, r.total} {
		if p != nil && !percentRE.MatchString(*p) {
			return Window{}, false, fmt.Errorf("minimaxaccountapi: the %s window reports a malformed percentage", r.id)
		}
	}
	if !r.hasLimit() {
		return Window{}, false, nil
	}
	if r.used == nil || r.total == nil {
		return Window{}, false, nil
	}
	used, total := percent(*r.used), percent(*r.total)
	// The page shows only a total of 100% and does not say what another one
	// would do to the used figure, so with another one there is no reading.
	if total != 100 {
		return Window{}, false, nil
	}
	if used > 100 {
		return Window{}, false, fmt.Errorf("minimaxaccountapi: the %s window reports more than 100 %% used", r.id)
	}
	if r.endMilli == nil || *r.endMilli <= fetchedAt.UnixMilli() {
		return Window{}, false, nil
	}
	reset := time.UnixMilli(*r.endMilli)
	if session.ResetTooFarAhead(reset.Unix(), fetchedAt) {
		return Window{}, false, fmt.Errorf("minimaxaccountapi: the %s window reports a reset more than a year ahead", r.id)
	}
	return Window{ID: r.id, Minutes: r.minutes, UsedPercent: used,
		Exhausted: *r.status == windowExhausted, ResetsAt: reset}, true, nil
}

// percentRE is a percentage the way the page writes it: "8%". A fraction is
// accepted; a sign, an exponent, a space or a missing % is not.
var percentRE = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,6})?%$`)

// percent is the figure in a string that matches percentRE, which leaves
// ParseFloat nothing to fail on.
func percent(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
	return v
}

// BuildSnapshot parses body into the session snapshot a MiniMax-routed session
// carries. fetchedAt is when the body was fetched.
//
// ConfirmedAccountRef and PlanType stay "": the response names neither an
// account nor a tier. A fingerprint of the key is credential identity, not
// account identity (#1977 §3.2), and keys only the poll
// (services.routedAccountQuotaKey).
func BuildSnapshot(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	q, err := Parse(body, fetchedAt)
	if err != nil {
		return session.RateLimitSnapshot{}, err
	}
	windows := make([]session.RateLimitWindow, 0, len(q.Windows))
	var exhausted []string
	for _, w := range q.Windows {
		windows = append(windows, session.RateLimitWindow{
			UsedPercent:   w.UsedPercent,
			WindowMinutes: w.Minutes,
			ResetsAt:      w.ResetsAt.Unix(),
			LimitKind:     session.LimitKindAllowance,
		})
		if w.Exhausted {
			exhausted = append(exhausted, w.ID)
		}
	}
	return session.RateLimitSnapshot{
		Windows:             windows,
		ReachedType:         strings.Join(exhausted, ", "),
		SampledAt:           fetchedAt.Unix(),
		Provider:            session.ProviderMinimax,
		Product:             Product,
		AttributionEvidence: "minimax_account_api",
		ObservationSource:   "account_api",
		AttributionQuality:  session.AttributionQualityConfirmed,
		LastSuccessAt:       fetchedAt.Unix(),
		LastAttemptAt:       fetchedAt.Unix(),
	}, nil
}
