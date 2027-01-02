package session

// Canonical billing-provider keys for RateLimitSnapshot.Provider. Centralised
// here (the domain layer both adapters and application/services already
// depend on) so a typo at any stamping or reading site fails the build
// instead of silently creating a phantom provider bucket — the same failure
// mode core/application/services/quotainherit.go's own provider constants
// guard against for the account-key map.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
	// ProviderMeta is Muse Code's billing provider (issue #2007, epic #1977
	// §10 work package B) — Meta, distinct from the "muse" adapter name:
	// RateLimitSnapshot.Product carries the specific commercial plan
	// ("Muse Code Everyday Usage", observed on the #2007 live probe) that
	// Provider alone does not distinguish.
	ProviderMeta = "meta"
	// ProviderDeepSeek is DeepSeek's prepaid API balance (issue #2009, epic
	// #1977 §10 work package D) — the BILLING product, distinct from the
	// "dsh" coding-agent adapter (core/adapters/inbound/agents/dsh), which is
	// an agent that can be pointed at DeepSeek or at any other provider. The
	// adapter name is never evidence for this provider.
	ProviderDeepSeek = "deepseek"
	// ProviderMistral is the Mistral Vibe plan's billing provider (issue
	// #2012, epic #1977 §10 work package E), distinct from the
	// "mistral-vibe" coding-agent adapter name. Its one source is the
	// browser-session route (core/adapters/outbound/mistralvibe), which
	// stamps Product with the Vibe plan, never Mistral's API usage or
	// prepaid credits.
	ProviderMistral = "mistral"
	// ProviderZai is Z.ai's GLM Coding Plan (issue #2010, epic #1977 §10
	// work package F) — a billing product, attributed to a session by an
	// observed route to api.z.ai, or by the provider that Pi's transcript names
	// (TranscriptProvider, issue #2396). No adapter is named "zai". Claude Code
	// reaches Z.ai with ANTHROPIC_BASE_URL, and its transcript then still names
	// the requested Claude model (#2010 probe §2), so neither the adapter nor
	// the model is evidence for it.
	ProviderZai = "zai"
	// ProviderMinimax is MiniMax's coding plan (issue #2010, epic #1977 §10
	// work package F), sold as M Plan and earlier as Token Plan: a billing
	// product, attributed to a session only by an observed route to
	// api.minimax.io or api.minimax.cn, and only for a key of the plan. The
	// same hosts serve MiniMax's pay-as-you-go API. No adapter is named
	// "minimax".
	ProviderMinimax = "minimax"
	// ProviderKimi is the Kimi Code subscription (issue #2367): a billing
	// product, attributed to a session by an observed route to api.kimi.com or
	// api.kimi.ai, or by the provider that Pi's transcript names
	// (TranscriptProvider, issue #2396). Kimi's pay-as-you-go platform has other
	// hosts and is not read. No adapter is named "kimi".
	ProviderKimi = "kimi"
	// ProviderGitHubCopilot is a GitHub Copilot plan (issue #2011, epic #1977
	// §10 work package F), the BILLED product, distinct from the "copilot"
	// coding-agent adapter: that CLI can also run on the user's own model key,
	// which the plan does not pay for. A session gets this provider only on
	// evidence that Copilot billed it (AllowanceCovers), never by its adapter.
	ProviderGitHubCopilot = "github-copilot"
	// ProviderOpenRouter is OpenRouter's prepaid credits (issue #2009, epic
	// #1977 §10 work package D), attributed to a session only by an observed
	// route to openrouter.ai and only for a key whose requests OpenRouter
	// itself bills: OpenRouter also forwards requests billed to the user's
	// own key at another provider. No adapter is named "openrouter".
	ProviderOpenRouter = "openrouter"
	// ProviderGoogle is the Google plan that Antigravity runs on (issue #2366),
	// stamped with Product "Antigravity". A session gets it on the user's word,
	// given with the permission, that agy's one login pays for it: agy's answer
	// names no account. No adapter is named "google".
	ProviderGoogle = "google"
)

// ProviderOther is SessionMetrics.TranscriptProvider when the transcript names a
// provider that its parser does not map to a constant above, or names one in a
// form it cannot read (issue #2396). Pi's parser maps only the providers of a
// quota that a Pi session can show: on Pi's "openai" or "openrouter" the session
// has this one. No snapshot is stamped with it, so no reading fits a
// session that has it.
const ProviderOther = "other"

// AttributionQualityConfirmed is the only AttributionQuality value that
// ProviderForSession (core/application/services/quotainherit.go) treats as
// resolvable evidence. AttributionQualityEstimated exists for a future
// heuristic source; nothing sets it yet, and until something does, the only
// two states a snapshot's AttributionQuality is ever seen in are "confirmed"
// (stamped by an adapter that observed native evidence) and "" (unstamped —
// unpopulated fields, or a legacy row). Since #2012 "confirmed" also covers a
// link the user asserted by granting a consent row (Mistral Vibe's browser
// session, whose response names no account); AttributionEvidence
// "user-asserted" is what tells that apart from native evidence, and its
// ConfirmedAccountRef stays empty.
const (
	AttributionQualityConfirmed = "confirmed"
	AttributionQualityEstimated = "estimated"
)
