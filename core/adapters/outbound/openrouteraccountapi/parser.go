package openrouteraccountapi

import (
	"encoding/json"
	"errors"
	"math"
	"time"

	"irrlicht/core/domain/session"
)

// The schemas read here are the ones on the two pages named in
// destination.go and in OpenRouter's published OpenAPI file
// (.speakeasy/in.openapi.yaml in github.com/OpenRouterTeam/typescript-sdk at
// 6065f2e87c1c), all read 2026-12-25. Every amount is in USD.
//
// Decoding into the types below is the redaction boundary. /key also returns
// label, creator_user_id, organization_id, workspace_id and, inside each
// budget, guardrail_id and budget_id; none of them has a field here, so
// json.Unmarshal drops them.

// The names of the bound a reading shows, for session.RateLimitSnapshot.Product.
const (
	ProductKeyLimit = "OpenRouter key limit"
	ProductBudget   = "OpenRouter budget"
	ProductCredits  = "OpenRouter credits"
)

// scopeKeyLimit is the effective_budget scope for the key's own limit.
const scopeKeyLimit = "key_limit"

// Bound is one amount that ends what a key can still spend.
type Bound struct {
	Product   string
	Remaining float64
}

// Key is what /key says about the key it was asked with.
type Key struct {
	// Bounds are the known ones: the key's own limit, then the budget that
	// blocks it first.
	Bounds    []Bound
	byokUsage number
}

// The parse errors hold no part of the response, because the sweep logs them.
var (
	ErrUnreadableKey     = errors.New("openrouteraccountapi: the /key response is not the documented object")
	ErrUnreadableCredits = errors.New("openrouteraccountapi: the /credits response has no readable total_credits and total_usage")
)

// ParseKey reads a /key response. A bound is known only when its number is
// there: a missing amount is never a zero, and a key with no limit has no key
// bound, which is not the same as an unlimited balance.
func ParseKey(body []byte) (Key, error) {
	var resp struct {
		Data *struct {
			Limit           number          `json:"limit"`
			LimitRemaining  number          `json:"limit_remaining"`
			ByokUsage       number          `json:"byok_usage"`
			EffectiveBudget effectiveBudget `json:"effective_budget"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Data == nil {
		return Key{}, ErrUnreadableKey
	}
	key := Key{byokUsage: resp.Data.ByokUsage}
	if resp.Data.Limit.known && resp.Data.LimitRemaining.known {
		key.Bounds = append(key.Bounds, Bound{ProductKeyLimit, resp.Data.LimitRemaining.value})
	}
	if budget := resp.Data.EffectiveBudget; budget.remaining.known {
		key.Bounds = append(key.Bounds, Bound{budget.product(), budget.remaining.value})
	}
	return key, nil
}

// Arrangement returns the session.BillingArrangement* that /key establishes
// for the key's requests, or "" and why none is established.
//
// byok_usage is the key's total "external BYOK usage": what was billed to the
// owner's own account at another provider, through a provider key stored at
// OpenRouter. Exactly 0 means no request on this key has been billed that
// way. Above 0, some were, and nothing on this route says which session sent
// them. It is a lifetime total, so one such request keeps the key without a
// balance from then on.
func (k Key) Arrangement() (arrangement, why string) {
	switch {
	case !k.byokUsage.known || k.byokUsage.value < 0:
		return "", "OpenRouter does not report byok_usage for this key, so nothing shows whose account pays for its requests"
	case k.byokUsage.value == 0:
		return session.BillingArrangementProviderCredits, ""
	default:
		return "", "this key has also spent through the owner's own provider key (BYOK), and nothing says which requests did, so OpenRouter's balance may not be what pays for this session"
	}
}

// ParseCredits reads a /credits response: the documented balance is
// total_credits minus total_usage. A negative result is kept as reported,
// because OpenRouter documents negative balances.
//
// grant_credits and grant_usage are left out. Neither page says whether
// total_credits already includes them, so adding them could count a grant
// twice.
func ParseCredits(body []byte) (Bound, error) {
	var resp struct {
		Data struct {
			TotalCredits number `json:"total_credits"`
			TotalUsage   number `json:"total_usage"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || !resp.Data.TotalCredits.known || !resp.Data.TotalUsage.known {
		return Bound{}, ErrUnreadableCredits
	}
	left := resp.Data.TotalCredits.value - resp.Data.TotalUsage.value
	if math.IsInf(left, 0) { // a snapshot holding it could not be sent as JSON
		return Bound{}, ErrUnreadableCredits
	}
	return Bound{ProductCredits, left}, nil
}

// Tightest selects the bound with the least left, and false when none is
// known. The bounds are never added up: one request counts against all of
// them at once. An exact tie keeps the earlier bound, so the name does
// not change between two polls that report the same amounts.
func Tightest(bounds []Bound) (Bound, bool) {
	if len(bounds) == 0 {
		return Bound{}, false
	}
	tightest := bounds[0]
	for _, b := range bounds[1:] {
		if b.Remaining < tightest.Remaining {
			tightest = b
		}
	}
	return tightest, true
}

// BuildSnapshot is the reading that shows bound, or, when no bound is known,
// the "unknown" one: credits with nothing observed and not unlimited. That is
// what a key with no limit and no budget gets when /credits refuses it.
func BuildSnapshot(bound Bound, known bool, sampledAt time.Time) session.RateLimitSnapshot {
	credits := &session.CreditsSnapshot{}
	product := ProductCredits
	if known {
		product = bound.Product
		credits.HasCredits = bound.Remaining > 0
		credits.Balance = bound.Remaining
		credits.BalanceObserved = true
		credits.Currency = "USD"
	}
	return session.RateLimitSnapshot{
		// Empty rather than nil, so the wire says [] and not null.
		Windows:   []session.RateLimitWindow{},
		Credits:   credits,
		SampledAt: sampledAt.Unix(),

		Provider: session.ProviderOpenRouter,
		Product:  product,
		// All three bounds limit what this one key can spend, the account's
		// credits included. The caller names the key in QuotaID; until it
		// does, session.BalanceCovers lets the reading cover no session.
		QuotaScope:          session.BalanceScopeAPIKey,
		AttributionEvidence: "openrouter_key_api",
		ObservationSource:   "account_api",
		AttributionQuality:  session.AttributionQualityConfirmed,
		LastSuccessAt:       sampledAt.Unix(),
		LastAttemptAt:       sampledAt.Unix(),
	}
}

// number is a JSON number that knows whether it was there. An absent field,
// a null and anything that is not a number all leave it unknown, and none of
// them fails the decode: each caller decides what an unknown amount means.
type number struct {
	value float64
	known bool
}

func (n *number) UnmarshalJSON(raw []byte) error {
	*n = number{}
	var v *float64
	if json.Unmarshal(raw, &v) == nil && v != nil {
		*n = number{value: *v, known: true}
	}
	return nil
}

// effectiveBudget is /key's effective_budget: "the budget that blocks requests
// first" of the budgets on the member, the workspace and the key itself. That
// is the one requests are rejected on when one is already spent, otherwise the
// one with the least remaining_usd; it is null when nothing is budgeted.
// limit_remaining describes only the key's own limit, so without this field a
// key inside a tighter budget would show more than it can spend.
type effectiveBudget struct {
	remaining number
	keyLimit  bool
}

func (b *effectiveBudget) UnmarshalJSON(raw []byte) error {
	*b = effectiveBudget{}
	var budget struct {
		Scope        any    `json:"scope"`
		RemainingUSD number `json:"remaining_usd"`
	}
	if json.Unmarshal(raw, &budget) == nil {
		b.remaining = budget.RemainingUSD
		b.keyLimit = budget.Scope == scopeKeyLimit
	}
	return nil
}

// product names the bound. Every scope but the key's own limit reads as a
// budget, a scope this package does not know included.
func (b effectiveBudget) product() string {
	if b.keyLimit {
		return ProductKeyLimit
	}
	return ProductBudget
}
