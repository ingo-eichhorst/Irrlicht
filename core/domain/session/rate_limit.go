package session

import "time"

// RateLimitSnapshot is one provider-emitted reading of subscription quota.
// Codex's schema is the superset; Claude Code's statusline JSON is a strict
// subset that maps to a five-hour and/or seven-day snapshot with no credits
// and no reached-type.
//
// Snapshots are per-account: a Claude Pro/Max user running multiple sessions
// on the same OAuth account sees identical Windows in every snapshot — the
// bucket is account-scoped, not per-session.
type RateLimitSnapshot struct {
	// Windows holds the provider-emitted rate-limit windows. Providers may
	// report one, both, or neither of the commonly observed 5-hour and 7-day
	// windows; an absent window was not reported and must not be synthesized.
	// Order is provider-defined; callers pick the most-imminent for display.
	Windows []RateLimitWindow `json:"windows"`

	// PlanType identifies the subscription tier when the provider supplies
	// one ("plus", "pro", "max", "team", "enterprise"). Empty for the
	// API-key / usage path where Credits is populated instead.
	PlanType string `json:"plan_type,omitempty"`

	// Credits, when non-nil, indicates the user is on a prepaid / API-key
	// path and the bucket is balance-based rather than time-window-based.
	// Claude Code never populates this; Codex does on API-key auth.
	Credits *CreditsSnapshot `json:"credits,omitempty"`

	// Resets are the limit resets the account has open (issue #2380). nil means
	// that the number is not known. No transcript carries it: the daemon puts it on
	// the readings of a confirmed account (services.AccountLimitResets).
	Resets *LimitResets `json:"resets,omitempty"`

	// ReachedType, when non-empty, signals that one of the windows has
	// hit its cap. UI uses this to switch the display into a warning state.
	ReachedType string `json:"reached_type,omitempty"`

	// SampledAt is the wall-clock time at which the snapshot was observed,
	// stored as Unix seconds. Used as the x-axis when computing burn rate.
	SampledAt int64 `json:"sampled_at"`

	// --- Additive billing-identity fields (issue #1994 / epic #1977 §7). ---
	//
	// Provider, ObservationSource, AttributionEvidence, and AttributionQuality
	// are stamped at creation by the two adapters that observe native quota
	// evidence today: claudecode/statusline.go (Claude Code's statusline
	// hook) and codex/parser_ratelimit.go (Codex's transcript rate_limits). Product
	// and ConfirmedAccountRef are stamped afterwards, not by those adapters, by
	// the AccountBinder (core/application/services/account_binder.go,
	// stampSnapshot) from the account the session's own agent home is logged
	// into (#2095; readers: claudecode/account.go, codex/account.go).
	// LastSuccessAt, LastAttemptAt and RetrievalFailure are populated only on
	// a snapshot polled from an account API, a browser session or a command of
	// the agent, and
	// QuotaScope and QuotaID only on a balance the routed-account sweep polled
	// (DeepSeek and OpenRouter, #2009) and on a reading of one model group
	// (Antigravity, #2366). Every field here is additive and
	// omitempty, so a legacy row (or one written before the corresponding
	// stamp existed) decodes with the unpopulated ones at their zero value —
	// which means "not recorded", never "confirmed empty" or "confirmed
	// unknown". No stored row is rewritten and no migration runs.
	//
	// Deliberately kept as separate fields rather than one mutually
	// exclusive enum: ObservationSource and AttributionQuality answer
	// different questions (a polled value is still provider-reported; a
	// reported value can still go stale) and conflating them would lose
	// that distinction — see docs/testing-philosophy.md.

	// Provider is the confirmed billing provider this snapshot is evidence
	// for ("anthropic"/"openai" — the Provider* constants in billing_provider.go —
	// or "" when unstamped). This is what makes the snapshot self-describing:
	// core/application/services/quotainherit.go's ProviderForSession reads
	// this field directly instead of switching on the session's adapter
	// name, which is what let a claude-code session running against
	// Bedrock/Vertex (a different billing relationship entirely, and one
	// that never populates this field) get misattributed to Anthropic
	// before #1994.
	Provider string `json:"provider,omitempty"`

	// Product identifies the specific commercial product this quota belongs
	// to (e.g. "claude_pro_max", "chatgpt_plus"), distinct from the coarser
	// Provider field above — one provider can offer several products with
	// independently-scoped quotas.
	Product string `json:"product,omitempty"`

	// ConfirmedAccountRef is the provider account identifier this snapshot
	// was actually observed against (e.g. an OAuth account id), stamped by the
	// AccountBinder only for a session bound to its home's account (#2095).
	// Empty means no account identity could be confirmed for this snapshot
	// specifically (no consent, no readable identity file, or the session
	// began before the account was current).
	// Cross-session sharing must never bridge two snapshots whose
	// ConfirmedAccountRef differ, and must never bridge when either is
	// empty — see AccountKey and applyDonors in
	// core/application/services/quotainherit.go, which enforce this for the
	// inheritance path.
	ConfirmedAccountRef string `json:"confirmed_account_ref,omitempty"`

	// QuotaScope names what the quota is scoped to, for a provider that
	// exposes more than one shape (e.g. "individual", "workspace"). Empty
	// means the provider does not distinguish, or the scope was not
	// observed. On a snapshot carrying Credits it is one of the
	// BalanceScope* constants (balance_coverage.go, issue #2009), and
	// BalanceScopeRef reads the matching reference: ConfirmedAccountRef for
	// "account", QuotaID for "api_key". On a plan with a limit per group of
	// models it is QuotaScopeModelGroup, on a separate limit QuotaScopeLimit.
	QuotaScope string `json:"quota_scope,omitempty"`

	// AttributionEvidence names what established Provider (and
	// ConfirmedAccountRef, which the AccountBinder stamps later) for this
	// snapshot — today "claude_code_statusline" or
	// "codex_transcript_rate_limits". An adapter name alone is never valid
	// evidence — see ProviderForSession's doc comment in
	// core/application/services/quotainherit.go.
	AttributionEvidence string `json:"attribution_evidence,omitempty"`

	// QuotaID is an opaque name for the specific quota bucket this snapshot
	// reports on, which tells it from another bucket of the same provider and
	// says nothing else. For a credits snapshot whose QuotaScope is
	// BalanceScopeAPIKey the bucket IS the key the balance was fetched with,
	// and session.BalanceCovers matches sessions on it (issue #2009). For
	// QuotaScopeModelGroup it is the group's name; the rest of this comment is
	// about an API key's.
	//
	// It is not provider-issued. DeepSeek's documented balance response names
	// no key, and OpenRouter's names it by a shortened form of the key, which
	// must not be kept. So Irrlicht makes the reference itself: the first 16
	// hex digits of an HMAC-SHA256 of the key under a random salt drawn at
	// daemon start (routedkey.Credential.Ref). So it is not stable across a daemon restart,
	// and it is never the key, a part of the key, or a masked key label. A
	// producer with no such reference leaves it empty, which binds a balance
	// to no session.
	QuotaID string `json:"quota_id,omitempty"`

	// ObservationSource names the mechanism that produced this snapshot:
	// "transcript" (parsed from the agent's own transcript/output), "hook"
	// (a first-party hook payload), "store" (an on-disk store the agent
	// itself writes), "account_api", "browser_backed_api", "agent_cli" (the
	// output of a command of the agent that Irrlicht ran), or "calculation"
	// (derived rather than observed).
	ObservationSource string `json:"observation_source,omitempty"`

	// AttributionQuality is the confidence in the attribution above: one of
	// the AttributionQuality* constants — AttributionQualityConfirmed
	// (session-specific evidence established the provider, or, with
	// AttributionEvidence "user-asserted", the user's consent-time assertion,
	// #2012) or
	// AttributionQualityEstimated (a heuristic, not evidence; nothing sets
	// this yet). ProviderForSession treats anything other than
	// AttributionQualityConfirmed — including "", the zero value — as no
	// resolvable evidence.
	AttributionQuality string `json:"attribution_quality,omitempty"`

	// LastSuccessAt and LastAttemptAt are Unix seconds for the most recent
	// successful and most recent attempted retrieval, for an observation
	// source that polls rather than receiving a push. Equal to SampledAt
	// for a transcript/hook source that only ever "succeeds" (there is no
	// failed attempt to distinguish).
	LastSuccessAt int64 `json:"last_success_at,omitempty"`
	LastAttemptAt int64 `json:"last_attempt_at,omitempty"`

	// RetrievalFailure classifies the most recent failed attempt, when
	// LastAttemptAt is after LastSuccessAt (e.g. "auth_expired",
	// "rate_limited", "network"). Empty means the last attempt succeeded, or
	// no attempt has failed yet.
	RetrievalFailure string `json:"retrieval_failure,omitempty"`
}

// QuotaScopeModelGroup is the QuotaScope of a reading that covers one group of a
// plan's models, which QuotaID names: an Antigravity plan has separate limits for
// its Gemini models and for its Claude and GPT models (#2366). The clients give each
// group a chip of its own, so that a limit that is used up is never behind another.
const QuotaScopeModelGroup = "model_group"

// QuotaScopeLimit is the QuotaScope of a reading that is not about the plan's
// general limits but about a separate one, which QuotaID names as the agent
// does. Codex reports such limits for some models (codex/parser_ratelimit.go,
// #2378). The clients show it like any reading of the plan.
const QuotaScopeLimit = "limit"

// RateLimitWindow is a single time-windowed bucket reading.
type RateLimitWindow struct {
	// UsedPercent is the provider-reported utilization for this window
	// expressed as a percentage in [0, 100]. Floats are preserved as-is —
	// providers occasionally return values with floating-point noise (e.g.
	// 14.000000000000002) which the UI should round, not the parser.
	UsedPercent float64 `json:"used_percent"`

	// WindowMinutes is the nominal window length. Codex emits the duration
	// explicitly; Claude Code's flat five_hour / seven_day fields map to 300
	// and 10080 respectively. Some Codex v1 samples emit 299 / 10079 due to
	// a server-side rounding quirk — the parser must tolerate both.
	WindowMinutes int `json:"window_minutes"`

	// ResetsAt is the wall-clock time (Unix seconds) at which the window
	// rolls over and UsedPercent returns to zero.
	//
	// Both clients treat ResetsAt <= now — including 0 — as a stale
	// snapshot (platforms/web/quotaChips.js bucketChips; the macOS app's
	// SessionListView.snapshotIsStale), so 0 does not read as "not
	// reported". zaiaccountapi.BuildSnapshot therefore omits a window whose
	// provider reports no reset (issue #2010); museaccountapi still
	// publishes 0 for an absent resets_at.
	ResetsAt int64 `json:"resets_at"`

	// Measure names the explicit unit this window's usage is counted in
	// when a provider exposes one. Additive (issue #1994 / epic #1977 §7).
	// Copilot's windows carry one of the Measure* constants (issue #2011),
	// because the same plan can be counted in either of two units; Z.ai's
	// carry zaiaccountapi's own "credits". An empty Measure means that no unit
	// was named: UsedPercent is a percentage whatever the counter behind it.
	Measure string `json:"measure,omitempty"`

	// LimitKind says whether this window is a SUBSCRIPTION ALLOWANCE (what
	// the plan includes) or a THROUGHPUT ceiling (how fast the service will
	// answer). Additive (issue #2013 / epic #1977 §7: "Do not interpret a
	// throughput limit as a subscription allowance without evidence").
	//
	// Measure alone cannot make this distinction: "requests" is the unit of
	// both a requests-per-minute service limit and a requests-per-month
	// plan allowance, so a second field is what #1977 §7's "field group /
	// required meaning" table needs here. That is the concrete way #1994's
	// field set turned out to be insufficient, which #2013 §3 requires
	// before this struct may change at all.
	//
	// The zero value is "" and reads as an allowance. Every window any
	// adapter emits today is one — Claude Code's statusline five_hour /
	// seven_day and Codex's transcript rate_limits are plan allowances, and
	// nothing in this repository emits a throughput ceiling yet:
	// `grep -rn LimitKindThroughput .` at the time of writing matched only
	// this file and rate_limit_throughput_test.go, no adapter and no
	// fixture. So no stored row and no live reading changes behaviour, the
	// same additive pattern #1994 used. The first adapter to
	// observe a throughput ceiling sets LimitKindThroughput explicitly; an
	// adapter that forgets is the residual risk this default buys, and it is
	// the cheaper of the two — the alternative default would silently drop
	// every allowance window that predates this field.
	LimitKind string `json:"limit_kind,omitempty"`
}

// maxResetAhead is far more than any window lasts: the longest a quota
// parser here knows is a month.
const maxResetAhead = 366 * 24 * time.Hour

// ResetTooFarAhead reports whether resetsAt, the end of a quota window in Unix
// seconds, lies further after the answer that names it than any window lasts.
// Such an answer is not a reading: the clients would show a reset in millions
// of hours. It takes seconds and no time.Time, because time.Unix wraps round to
// the past for the largest numbers.
func ResetTooFarAhead(resetsAt int64, fetchedAt time.Time) bool {
	return resetsAt > fetchedAt.Add(maxResetAhead).Unix()
}

// MonthMinutes is the length of the month that ends at reset, for
// RateLimitWindow.WindowMinutes of a monthly limit. It begins on the same day of the
// month before, or on that month's last day when it is shorter.
func MonthMinutes(reset time.Time) int {
	start := reset.AddDate(0, -1, 0)
	if start.Day() != reset.Day() { // AddDate went on into the month of reset
		start = start.AddDate(0, 0, -start.Day())
	}
	return int(reset.Sub(start).Minutes())
}

// Units for RateLimitWindow.Measure (issue #2011). They are different
// counters: a number of one is never comparable with a number of the other,
// nor with a token count.
const (
	// MeasureAICredits: GitHub AI credits, what a Copilot plan includes since
	// 2026-06-01.
	MeasureAICredits = "ai_credits"
	// MeasurePremiumRequests: Copilot premium requests, the unit before that.
	MeasurePremiumRequests = "premium_requests"
)

// Limit kinds for RateLimitWindow.LimitKind (issue #2013).
const (
	// LimitKindAllowance: what the subscription includes over the window.
	LimitKindAllowance = "allowance"
	// LimitKindThroughput: a service ceiling on rate — Bedrock, Vertex and
	// Azure meter requests per minute and enforce service limits, which are
	// not plan allowances however similar the percentage looks. #2013 §1.4:
	// presenting one as an allowance "would be worse than showing nothing".
	LimitKindThroughput = "throughput"
)

// LimitKinds is the closed set. "" is not a member: it is the legacy
// zero value, and IsSubscriptionAllowance — not this list — is what decides
// how it reads.
var LimitKinds = []string{LimitKindAllowance, LimitKindThroughput}

// IsSubscriptionAllowance reports whether this window may be presented as a
// plan allowance. It FAILS CLOSED: only "" (the legacy zero value every
// window shipped today carries) and an explicit LimitKindAllowance read as
// an allowance, and every other value — including one this package does not
// recognise — does not.
//
// The obvious spelling, `w.LimitKind != LimitKindThroughput`, was the first
// version and it was wrong: a window carrying "throughtput" is outside
// LimitKinds, so nothing recognises it, and yet it would have been surfaced
// by ImminentWindow at whatever percentage it reported. A one-character typo
// in a future adapter would produce exactly the rendering #2013 §1.4 says is
// "worse than showing nothing". AGENTS.md draws the same line for a
// validator: an input it cannot read with confidence is the last place to
// drop checks. Measured on the typo, and guarded by the committed mutation
// "an unrecognised LimitKind must not read as an allowance" in
// tools/lib/cloud-attribution-mutations_test.sh.
func (w *RateLimitWindow) IsSubscriptionAllowance() bool {
	if w == nil {
		return false
	}
	// "" is not a member of LimitKinds — it is the legacy zero value, and
	// excluding it would drop every allowance window written before this
	// field existed.
	return w.LimitKind == "" || w.LimitKind == LimitKindAllowance
}

// CreditsSnapshot describes a prepaid balance, populated only on the
// API-key / usage path. Subscription users see Credits=nil.
type CreditsSnapshot struct {
	HasCredits bool    `json:"has_credits"`
	Unlimited  bool    `json:"unlimited,omitempty"`
	Balance    float64 `json:"balance,omitempty"`

	// --- Additive fields (issue #1994 / epic #1977 §7). ---
	//
	// Balance's own `omitempty` drops a real zero exactly like an absent
	// value, so a genuinely-observed zero balance is indistinguishable from
	// "never observed" on the wire. BalanceObserved is the only place that
	// distinction survives a round trip; it is false (its zero value) for
	// every row written before this field existed, which reads as "not
	// observed" for those rows too — matching this ticket's evidence rule
	// that absence must never be reported as a guessed zero.
	BalanceObserved bool `json:"balance_observed,omitempty"`

	// Currency is the explicit currency or credit-unit label for Balance
	// (e.g. "USD", "CNY", or a provider's own credit-unit name). Empty means
	// unlabeled — a legacy row, or a provider that reports a unitless
	// credit count. Verified against DeepSeek's balance API, whose response
	// carries `currency` ("CNY" or "USD") alongside total/granted/topped-up
	// components that the previous unitless Balance field could not hold:
	// https://api-docs.deepseek.com/api/get-user-balance/
	Currency string `json:"currency,omitempty"`

	// Total, Granted, and ToppedUp are Balance's components when a provider
	// reports them separately (DeepSeek's total_balance / granted_balance /
	// topped_up_balance, cited above). nil means the provider doesn't break
	// the balance down this way.
	Total    *float64 `json:"total,omitempty"`
	Granted  *float64 `json:"granted,omitempty"`
	ToppedUp *float64 `json:"topped_up,omitempty"`
}

// IsUnattributed reports whether the snapshot carries no AttributionQuality
// at all — the "" state described on the AttributionQuality constants in
// billing_provider.go.
// The filesystem repository drops such a snapshot when it restores a session
// from disk (#2030). This differs from the cost tracker's legacy-row rule
// (rowAttributionQuality in filesystem/cost_tracker.go), which keeps an
// unstamped row and reads it as guessed when it names a provider: a cost row is history to sum, but a restored quota snapshot is a
// stale reading that the next live sample replaces.
func (s *RateLimitSnapshot) IsUnattributed() bool {
	return s != nil && s.AttributionQuality == ""
}
