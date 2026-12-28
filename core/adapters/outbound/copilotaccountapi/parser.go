package copilotaccountapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"irrlicht/core/domain/session"
)

// Snapshot stamps. The answer names no stable account id (login can change, and
// is personal), so what links a reading to a session's account is the user's
// assertion, made by granting the permission: the GitHub CLI and the Copilot
// CLI use the same GitHub account.
const (
	AttributionEvidence = "user-asserted"
	ObservationSource   = "account_api"
)

var (
	// ErrUnreadable: the body is not JSON of the typed shape.
	ErrUnreadable = errors.New("copilotaccountapi: the response does not have the expected shape")
	// ErrUnknownPlan: the pair of access_type_sku and copilot_plan is not in
	// the plan table, so neither the product nor its bucket is known.
	ErrUnknownPlan = errors.New("copilotaccountapi: not a plan Irrlicht knows")
	// ErrNotTheUsersPlan: somebody else pays for the plan. Whether Irrlicht may
	// show such a quota is not decided (issue #2011 §9.2), so it is not shown.
	ErrNotTheUsersPlan = errors.New("copilotaccountapi: an organization or enterprise pays for this plan, so its quota is not shown")
	// ErrNoWindow: the plan is known and the user's own, and its bucket holds
	// no allowance that can be shown.
	ErrNoWindow = errors.New("copilotaccountapi: no quota window to show")
)

// userJSON is the STRICT allowlist this package reads from an answer, and the
// redaction boundary: decoding into it drops every field not named here. The
// published types and the answer carry more, among it the login, the
// organization and enterprise lists, analytics_tracking_id and endpoints.
// Pointers keep an absent field apart from a zero one.
type userJSON struct {
	AccessTypeSKU     string `json:"access_type_sku"`
	CopilotPlan       string `json:"copilot_plan"`
	TokenBasedBilling *bool  `json:"token_based_billing,omitempty"`
	// BillableOwner says that a payer was named, and nothing about who.
	BillableOwner     *struct{}    `json:"billable_owner,omitempty"`
	QuotaResetDateUTC string       `json:"quota_reset_date_utc,omitempty"`
	QuotaResetDate    string       `json:"quota_reset_date,omitempty"`
	QuotaSnapshots    *bucketsJSON `json:"quota_snapshots,omitempty"`
}

type bucketsJSON struct {
	Chat                *bucketJSON `json:"chat,omitempty"`
	Completions         *bucketJSON `json:"completions,omitempty"`
	PremiumInteractions *bucketJSON `json:"premium_interactions,omitempty"`
}

// bucketJSON leaves out has_quota (VS Code's source says it is always false
// under token-based billing; the recorded answer has it true), credits_used
// (which has no denominator) and percent_remaining (which has no unit).
type bucketJSON struct {
	Entitlement       *number `json:"entitlement,omitempty"`
	QuotaRemaining    *number `json:"quota_remaining,omitempty"`
	QuotaResetAt      *number `json:"quota_reset_at,omitempty"`
	TokenBasedBilling *bool   `json:"token_based_billing,omitempty"`
	Unlimited         *bool   `json:"unlimited,omitempty"`
}

// number is a JSON number, or the same number as a string: VS Code types
// entitlement as a string, and the recorded answer has a number.
type number float64

func (n *number) UnmarshalJSON(b []byte) error {
	var quoted string
	if json.Unmarshal(b, &quoted) == nil {
		b = []byte(quoted)
	}
	var f *float64
	if err := json.Unmarshal(b, &f); err != nil || f == nil {
		return ErrUnreadable
	}
	*n = number(*f)
	return nil
}

// The quota buckets a plan's allowance can sit in.
const (
	bucketChat    = "chat"
	bucketPremium = "premium_interactions"
)

// plan is one row of the plan table: which product a pair of sku and
// copilot_plan is, and which bucket holds its allowance.
type plan struct {
	sku          string
	copilotPlans []string
	product      string
	bucket       string
}

// plans is the closed table. The sku comes first, because copilot_plan alone
// does not name the product: the recorded Copilot Free answer says
// "individual", and so does Copilot Pro in VS Code's source.
//
// Only the first row has been seen in an answer. The others come from VS Code's
// source (chatEntitlementService.ts at 6fe227983f68): individual_edu from
// getChatEntitlement, the other pairs from SIMULATED_PLANS, the answers it makes
// up for its own testing. That table is weak evidence. It gives Copilot Free the
// copilot_plan "free", and the recorded answer has "individual". A pair that is
// not here is refused, so a plan whose pair differs from its row shows nothing.
// Nothing guards against a row whose pair GitHub uses for another product.
// The yearly plans are not here: no source names their sku.
var plans = []plan{
	{"free_limited_copilot", []string{"individual"}, "Copilot Free", bucketChat},
	{"free_educational_quota", []string{"individual", "individual_edu"}, "Copilot Student", bucketPremium},
	{"monthly_subscriber_quota", []string{"individual"}, "Copilot Pro", bucketPremium},
	{"plus_monthly_subscriber_quota", []string{"individual_pro"}, "Copilot Pro+", bucketPremium},
	{"max_monthly_subscriber_quota", []string{"individual_max"}, "Copilot Max", bucketPremium},
}

// organizationPlans are the copilot_plan values of a plan bought for the user.
var organizationPlans = []string{"business", "enterprise"}

// planOf names the plan u is on, or refuses it. The payer comes first: an
// organization's plan is refused for what it is, not as an unknown one.
func (u userJSON) planOf() (plan, error) {
	if u.BillableOwner != nil || slices.Contains(organizationPlans, u.CopilotPlan) {
		return plan{}, ErrNotTheUsersPlan
	}
	for _, p := range plans {
		if p.sku == u.AccessTypeSKU && slices.Contains(p.copilotPlans, u.CopilotPlan) {
			return p, nil
		}
	}
	return plan{}, fmt.Errorf("%w: access_type_sku %.60q, copilot_plan %.60q", ErrUnknownPlan, u.AccessTypeSKU, u.CopilotPlan)
}

// bucket is the named bucket, or nil when the answer does not have it.
func (u userJSON) bucket(name string) *bucketJSON {
	if u.QuotaSnapshots == nil {
		return nil
	}
	switch name {
	case bucketChat:
		return u.QuotaSnapshots.Chat
	case bucketPremium:
		return u.QuotaSnapshots.PremiumInteractions
	default:
		return nil
	}
}

// BuildSnapshot parses body into the snapshot a session Copilot charged
// carries: the plan's product and its one monthly allowance. PlanType stays "",
// because a tier word is not evidence of a product (#2011), and
// ConfirmedAccountRef stays "", because the answer has no stable account id.
func BuildSnapshot(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	var u userJSON
	if err := json.Unmarshal(body, &u); err != nil {
		return session.RateLimitSnapshot{}, ErrUnreadable
	}
	p, err := u.planOf()
	if err != nil {
		return session.RateLimitSnapshot{}, err
	}
	w, err := u.window(p.bucket, fetchedAt)
	if err != nil {
		return session.RateLimitSnapshot{}, err
	}
	return session.RateLimitSnapshot{
		Windows:             []session.RateLimitWindow{w},
		SampledAt:           fetchedAt.Unix(),
		Provider:            session.ProviderGitHubCopilot,
		Product:             p.product,
		AttributionEvidence: AttributionEvidence,
		ObservationSource:   ObservationSource,
		// Confirmed by the user's grant; AttributionEvidence says so
		// (session.AttributionQualityConfirmed's doc).
		AttributionQuality: session.AttributionQualityConfirmed,
		LastSuccessAt:      fetchedAt.Unix(),
		LastAttemptAt:      fetchedAt.Unix(),
	}, nil
}

// window maps the plan's bucket to a window. Every field it needs must be
// there: a missing one is ErrNoWindow with its reason, never a figure filled in.
func (u userJSON) window(name string, fetchedAt time.Time) (session.RateLimitWindow, error) {
	none := func(why string) (session.RateLimitWindow, error) {
		return session.RateLimitWindow{}, fmt.Errorf("%w: %s %s", ErrNoWindow, name, why)
	}
	b := u.bucket(name)
	switch {
	case b == nil:
		return none("is not in the answer")
	case b.Unlimited == nil || *b.Unlimited:
		return none("is unlimited, or does not say")
	case b.Entitlement == nil || b.QuotaRemaining == nil:
		return none("does not say how much there was, or is left")
	case *b.Entitlement <= 0:
		return none("has nothing in it")
	case *b.QuotaRemaining > *b.Entitlement:
		return none("has more left than there was")
	}
	measure := measureOf(b.TokenBasedBilling, u.TokenBasedBilling)
	if measure == "" {
		return none("does not say what it counts")
	}
	reset, err := u.resetOf(b)
	if err != nil {
		return session.RateLimitWindow{}, err
	}
	if !reset.After(fetchedAt) {
		return none("has no reset to come")
	}
	if session.ResetTooFarAhead(reset.Unix(), fetchedAt) {
		return none("has its reset more than a year ahead")
	}
	return session.RateLimitWindow{
		UsedPercent:   usedPercent(float64(*b.Entitlement), float64(*b.QuotaRemaining)),
		WindowMinutes: monthMinutes(reset),
		ResetsAt:      reset.Unix(),
		Measure:       measure,
		LimitKind:     session.LimitKindAllowance,
	}, nil
}

// usedPercent is the share of the entitlement that is gone. Less than nothing
// left is an allowance used up: what goes beyond it is not part of the plan.
func usedPercent(entitlement, remaining float64) float64 {
	return min((entitlement-remaining)/entitlement*100, 100)
}

// measureOf is the unit a bucket counts, from token_based_billing alone: true is
// AI credits, false is premium requests. The bucket's own flag and the
// account's must agree where both are present. The bucket's name says nothing:
// premium_interactions keeps it when it counts AI credits.
func measureOf(bucket, account *bool) string {
	if bucket == nil {
		bucket = account
	}
	if bucket == nil || (account != nil && *account != *bucket) {
		return ""
	}
	if *bucket {
		return session.MeasureAICredits
	}
	return session.MeasurePremiumRequests
}

// resetOf is when the bucket's window ends: the bucket's own time, else the
// account's UTC time, else the account's date at 00:00 UTC. A time of 0 is a
// missing one: the recorded answer has it on every bucket. With none of the
// three it is the zero time.
func (u userJSON) resetOf(b *bucketJSON) (time.Time, error) {
	if b.QuotaResetAt != nil && *b.QuotaResetAt > 0 {
		return time.Unix(int64(*b.QuotaResetAt), 0).UTC(), nil
	}
	for _, reported := range []struct{ value, layout string }{
		{u.QuotaResetDateUTC, time.RFC3339},
		{u.QuotaResetDate, time.DateOnly},
	} {
		if reported.value == "" {
			continue
		}
		t, err := time.Parse(reported.layout, reported.value)
		if err != nil {
			return time.Time{}, ErrUnreadable
		}
		return t.UTC(), nil
	}
	return time.Time{}, nil
}

// monthMinutes is the length of the month that ends at reset. GitHub's
// allowances are monthly and reset at 00:00 UTC on the first
// (docs.github.com, "Usage-based billing for individuals").
func monthMinutes(reset time.Time) int {
	return int(reset.Sub(reset.AddDate(0, -1, 0)).Minutes())
}
