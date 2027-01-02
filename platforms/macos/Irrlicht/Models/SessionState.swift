import AppKit
import Foundation
import SwiftUI
import os

/// Verbose per-message/per-render debug logging, enabled with `IRRLICHT_DEBUG=1`.
/// A global initializes lazily exactly once, so the hot decode/render path — which
/// runs on every WebSocket push — reads a cached flag instead of re-checking the
/// environment per call (#690).
let irrlichtVerboseLogging = ProcessInfo.processInfo.environment["IRRLICHT_DEBUG"] == "1"

/// Branding for one inbound agent adapter, served by the daemon's
/// GET /api/v1/agents endpoint. Co-locating display name + icon SVGs with
/// the Go adapter (issue #260) lets a Go-only contributor add a new adapter
/// without touching Swift — `SessionState.adapterName` / `adapterIcon` look
/// the entry up dynamically.
struct AgentBranding: Decodable {
    let name: String
    let displayName: String
    let iconSVGLight: String
    let iconSVGDark: String
    enum CodingKeys: String, CodingKey {
        case name
        case displayName = "display_name"
        case iconSVGLight = "icon_svg_light"
        case iconSVGDark = "icon_svg_dark"
    }
}

/// File-scope holder for the adapter branding registry. Marked
/// `@MainActor` so the compiler enforces single-threaded access — writes
/// come from `SessionManager.hydrateAgents()` (already on main) and reads
/// come from `SessionState.adapterName` / `adapterIcon` (callers are all
/// SwiftUI views and other MainActor code, so we annotate those properties
/// MainActor too). This is the Swift-6 strict-concurrency-clean shape;
/// it costs nothing under Swift 5 mode and avoids a `nonisolated(unsafe)`
/// hatch later.
@MainActor
enum AgentRegistry {
    static var byName: [String: AgentBranding] = [:]
}

/// A single item in the Claude Code task list, derived from TaskCreate / TaskUpdate tool calls.
struct SessionTask: Codable, Hashable {
    let id: String
    let subject: String
    let description: String?
    let activeForm: String?
    let status: String  // "pending" | "in_progress" | "completed"

    enum CodingKeys: String, CodingKey {
        case id, subject, description, status
        case activeForm = "active_form"
    }

    var isCompleted: Bool { status == "completed" }
    var isInProgress: Bool { status == "in_progress" }

    var displayLabel: String {
        if isInProgress, let form = activeForm, !form.isEmpty {
            return form
        }
        return subject
    }
}

/// Subscription-quota window emitted by Anthropic / OpenAI subscription
/// providers. Two windows typically arrive together (5h primary, 7d
/// secondary). UsedPercent is the provider value as-is (may carry
/// floating-point noise like 14.000000000000002 — round at render time,
/// not at decode).
struct RateLimitWindowInfo: Codable, Hashable {
    let usedPercent: Double
    let windowMinutes: Int
    let resetsAt: Date

    enum CodingKeys: String, CodingKey {
        case usedPercent = "used_percent"
        case windowMinutes = "window_minutes"
        case resetsAt = "resets_at"
    }

    /// Explicit memberwise initializer for tests — `init(from:)` below
    /// suppresses Swift's synthesized one, mirroring the pattern already
    /// used on SessionMetrics for the same reason.
    init(usedPercent: Double, windowMinutes: Int, resetsAt: Date) {
        self.usedPercent = usedPercent
        self.windowMinutes = windowMinutes
        self.resetsAt = resetsAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        usedPercent = try c.decode(Double.self, forKey: .usedPercent)
        windowMinutes = try c.decode(Int.self, forKey: .windowMinutes)
        let epoch = try c.decode(Double.self, forKey: .resetsAt)
        resetsAt = Date(timeIntervalSince1970: epoch)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(usedPercent, forKey: .usedPercent)
        try c.encode(windowMinutes, forKey: .windowMinutes)
        try c.encode(resetsAt.timeIntervalSince1970, forKey: .resetsAt)
    }

    /// Nominal window length, snapping the Codex server-rounding quirk
    /// (299→300, 10079→10080) to the canonical 5h / 7d values so callers can
    /// match on exact minutes.
    var canonicalWindowMinutes: Int {
        switch windowMinutes {
        case 299, 300: return 300
        case 10079, 10080: return 10080
        default: return windowMinutes
        }
    }
}

/// Prepaid credits balance, populated only when the user is on the API-key
/// / usage path. Subscription users see `credits == nil`.
struct CreditsInfo: Codable, Hashable {
    let hasCredits: Bool
    let unlimited: Bool?
    let balance: Double?

    /// True when a `balance` was actually observed, including a real zero.
    /// `balance`'s own `omitempty` on the wire drops a genuine zero exactly
    /// like an absent value (core/domain/session/rate_limit.go), so this is
    /// the only field that survives the round trip to tell "observed zero"
    /// from "never observed". Additive (issue #1994/#1995); false for a
    /// legacy row, which reads as "not observed" for those rows too.
    let balanceObserved: Bool?

    /// The explicit currency or credit-unit label for `balance` (e.g.
    /// "USD", "CNY"), or nil for an unlabeled/legacy balance. Verified
    /// against DeepSeek's balance API — see the Go field's doc comment.
    let currency: String?

    /// What the balance is made of, where the provider breaks it down
    /// (DeepSeek does), each in `currency`; nil when it does not. `var` with a
    /// default so the memberwise initializer's existing callers keep compiling.
    /// `granted` and `toppedUp` go to the tooltip
    /// (`QuotaBalance.componentsLine`); no surface draws `total`, which repeats
    /// `balance`.
    var total: Double? = nil
    var granted: Double? = nil
    var toppedUp: Double? = nil

    /// The balance this reports, or nil when it reports none. A balance the
    /// wire dropped because it is zero reads as 0, by `balanceObserved`.
    var observedBalance: Double? { balance ?? (balanceObserved == true ? 0 : nil) }

    enum CodingKeys: String, CodingKey {
        case hasCredits = "has_credits"
        case unlimited, balance
        case balanceObserved = "balance_observed"
        case currency
        case total, granted
        case toppedUp = "topped_up"
    }
}

/// One subscription-quota snapshot for a session. Mirrors
/// session.RateLimitSnapshot in the Go daemon (issue #309). Carried under
/// SessionMetrics.rateLimit; nil for sessions that don't surface a quota
/// (API-key Claude Code, Bedrock, Vertex).
// Agent-authored task-progress estimate (issue #558), parsed read-only from
// an in-band marker in the agent's transcript. A "round" is the agent's own
// unit (≈ a task phase).
struct TaskEstimateInfo: Codable, Hashable {
    let totalRounds: Int
    let completedRounds: Int
    let risk: String?
    let confidence: Double?
    let updatedAt: Date?    // when the marker was last observed (staleness degrade)
    let source: String?     // "marker" | "tasks" — attribution for the tooltip (#604)

    enum CodingKeys: String, CodingKey {
        case totalRounds = "total_rounds"
        case completedRounds = "completed_rounds"
        case risk
        case confidence
        case updatedAt = "updated_at"
        case source
    }

    init(totalRounds: Int, completedRounds: Int, risk: String? = nil, confidence: Double? = nil, updatedAt: Date? = nil, source: String? = nil) {
        self.totalRounds = totalRounds
        self.completedRounds = completedRounds
        self.risk = risk
        self.confidence = confidence
        self.updatedAt = updatedAt
        self.source = source
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        totalRounds = try c.decodeIfPresent(Int.self, forKey: .totalRounds) ?? 0
        completedRounds = try c.decodeIfPresent(Int.self, forKey: .completedRounds) ?? 0
        risk = try c.decodeIfPresent(String.self, forKey: .risk)
        confidence = try c.decodeIfPresent(Double.self, forKey: .confidence)
        if let epoch = try c.decodeIfPresent(Double.self, forKey: .updatedAt), epoch > 0 {
            updatedAt = Date(timeIntervalSince1970: epoch)
        } else {
            updatedAt = nil
        }
        source = try c.decodeIfPresent(String.self, forKey: .source)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(totalRounds, forKey: .totalRounds)
        try c.encode(completedRounds, forKey: .completedRounds)
        try c.encodeIfPresent(risk, forKey: .risk)
        try c.encodeIfPresent(confidence, forKey: .confidence)
        try c.encodeIfPresent(updatedAt.map { $0.timeIntervalSince1970 }, forKey: .updatedAt)
        try c.encodeIfPresent(source, forKey: .source)
    }
}

struct RateLimitInfo: Codable, Hashable {
    let windows: [RateLimitWindowInfo]
    let planType: String?
    let credits: CreditsInfo?
    let reachedType: String?
    let sampledAt: Date

    // --- Additive billing-identity fields (issue #1994/#1995 / epic #1977
    // §7). Mirrors session.RateLimitSnapshot's own additive fields
    // (core/domain/session/rate_limit.go) — see that file's doc comment for
    // the full rationale. Populated today only by claudecode/statusline.go
    // and codex/parser_ratelimit.go; nil for a legacy row or an unstamped snapshot,
    // which reads as "not recorded" rather than "confirmed empty".

    /// The confirmed billing provider this snapshot is evidence for
    /// ("anthropic"/"openai"), or nil when unstamped. `providerKey`
    /// below is the only thing that should read this directly — everything
    /// else asks that property instead of switching on this field itself.
    let provider: String?

    /// Confidence in `provider` above — see `AttributionQuality.confirmed`'s
    /// doc. Only `"confirmed"` is trusted evidence; anything else (including
    /// nil, a legacy row's zero value) is treated as no resolvable identity.
    let attributionQuality: String?

    /// What established `provider` — e.g. "claude_code_statusline" or
    /// "codex_transcript_rate_limits". Decoded for forward compatibility;
    /// no client surface renders it yet.
    let attributionEvidence: String?

    /// The mechanism that produced this snapshot — "hook", "transcript",
    /// "store", "account_api", "browser_backed_api", "agent_cli", or "calculation".
    /// Decoded for forward compatibility; no client surface renders it yet.
    let observationSource: String?

    /// Classifies the most recent failed retrieval attempt (e.g.
    /// "auth_expired", "rate_limited", "network"), when one occurred.
    /// Provider-defined vocabulary, not an enum — see the Go field's doc.
    let retrievalFailure: String?

    /// Provider-issued account id this snapshot was observed against (#2095);
    /// nil/"" = unconfirmed. Wire: `confirmed_account_ref`. Only meaningful
    /// alongside a confirmed `provider` — `accountRef(adapter:)` is the one
    /// reader that enforces that.
    let confirmedAccountRef: String?

    /// Product/tier the account is on (Claude Code: `organizationType`, e.g.
    /// "claude_team"), or, on an OpenRouter reading, which limit is the tightest
    /// ("OpenRouter key limit"). Wire: `product`.
    let product: String?

    /// What a balance covers: `quotaScopeAPIKey` for one API key, "account"
    /// for a whole account (session.BalanceScope… in
    /// core/domain/session/balance_coverage.go). Wire: `quota_scope`.
    let quotaScope: String?

    /// Which key or account `quotaScope` means. For an API key it is the
    /// daemon's own salted fingerprint, which changes with every daemon start.
    /// Wire: `quota_id`; `keyQuotaID` is the one reader.
    let quotaID: String?

    enum CodingKeys: String, CodingKey {
        case windows
        case planType = "plan_type"
        case credits
        case reachedType = "reached_type"
        case sampledAt = "sampled_at"
        case provider
        case attributionQuality = "attribution_quality"
        case attributionEvidence = "attribution_evidence"
        case observationSource = "observation_source"
        case retrievalFailure = "retrieval_failure"
        case confirmedAccountRef = "confirmed_account_ref"
        case product
        case quotaScope = "quota_scope"
        case quotaID = "quota_id"
    }

    /// The only value `attributionQuality` treats as resolvable evidence —
    /// mirrors `session.AttributionQualityConfirmed`
    /// (core/domain/session/billing_provider.go). Hardcoded rather than shared
    /// because Swift can't import a Go constant; kept as one named value
    /// rather than a bare literal so every read site says what it means.
    static let attributionQualityConfirmed = "confirmed"

    /// Explicit memberwise initializer for tests — see RateLimitWindowInfo's
    /// for why one isn't synthesized. The new identity fields default to nil
    /// (unstamped) so every existing call site keeps compiling.
    init(
        windows: [RateLimitWindowInfo], planType: String? = nil, credits: CreditsInfo? = nil,
        reachedType: String? = nil, sampledAt: Date,
        provider: String? = nil, attributionQuality: String? = nil,
        attributionEvidence: String? = nil, observationSource: String? = nil,
        retrievalFailure: String? = nil,
        confirmedAccountRef: String? = nil, product: String? = nil,
        quotaScope: String? = nil, quotaID: String? = nil
    ) {
        self.windows = windows
        self.planType = planType
        self.credits = credits
        self.reachedType = reachedType
        self.sampledAt = sampledAt
        self.provider = provider
        self.attributionQuality = attributionQuality
        self.attributionEvidence = attributionEvidence
        self.observationSource = observationSource
        self.retrievalFailure = retrievalFailure
        self.confirmedAccountRef = confirmedAccountRef
        self.product = product
        self.quotaScope = quotaScope
        self.quotaID = quotaID
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        windows = try c.decodeIfPresent([RateLimitWindowInfo].self, forKey: .windows) ?? []
        planType = try c.decodeIfPresent(String.self, forKey: .planType)
        credits = try c.decodeIfPresent(CreditsInfo.self, forKey: .credits)
        reachedType = try c.decodeIfPresent(String.self, forKey: .reachedType)
        let epoch = try c.decode(Double.self, forKey: .sampledAt)
        sampledAt = Date(timeIntervalSince1970: epoch)
        provider = try c.decodeIfPresent(String.self, forKey: .provider)
        attributionQuality = try c.decodeIfPresent(String.self, forKey: .attributionQuality)
        attributionEvidence = try c.decodeIfPresent(String.self, forKey: .attributionEvidence)
        observationSource = try c.decodeIfPresent(String.self, forKey: .observationSource)
        retrievalFailure = try c.decodeIfPresent(String.self, forKey: .retrievalFailure)
        confirmedAccountRef = try c.decodeIfPresent(String.self, forKey: .confirmedAccountRef)
        product = try c.decodeIfPresent(String.self, forKey: .product)
        quotaScope = try c.decodeIfPresent(String.self, forKey: .quotaScope)
        quotaID = try c.decodeIfPresent(String.self, forKey: .quotaID)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(windows, forKey: .windows)
        try c.encodeIfPresent(planType, forKey: .planType)
        try c.encodeIfPresent(credits, forKey: .credits)
        try c.encodeIfPresent(reachedType, forKey: .reachedType)
        try c.encode(sampledAt.timeIntervalSince1970, forKey: .sampledAt)
        try c.encodeIfPresent(provider, forKey: .provider)
        try c.encodeIfPresent(attributionQuality, forKey: .attributionQuality)
        try c.encodeIfPresent(attributionEvidence, forKey: .attributionEvidence)
        try c.encodeIfPresent(observationSource, forKey: .observationSource)
        try c.encodeIfPresent(retrievalFailure, forKey: .retrievalFailure)
        try c.encodeIfPresent(confirmedAccountRef, forKey: .confirmedAccountRef)
        try c.encodeIfPresent(product, forKey: .product)
        try c.encodeIfPresent(quotaScope, forKey: .quotaScope)
        try c.encodeIfPresent(quotaID, forKey: .quotaID)
    }

    /// The window with the highest UsedPercent — the natural "next to hit
    /// the cap" pick for the header display. Returns nil when no windows
    /// carry a non-zero reading.
    var imminentWindow: RateLimitWindowInfo? {
        let nonZero = windows.filter { $0.usedPercent > 0 }
        return nonZero.max { $0.usedPercent < $1.usedPercent }
    }

    /// Tier words that are a brand name at the provider that sells the plan.
    /// The same words are plan names elsewhere (Copilot Pro and Max, Z.ai's
    /// levels), so a word is looked up under the confirmed provider only
    /// (#2011). Mirrors `BRANDED_TIERS` in the web's quotaChips.js.
    private static let brandedTiers = [
        "anthropic": ["max": "Claude Max", "pro": "Claude Pro"],
        "openai": ["plus": "ChatGPT Plus", "pro": "ChatGPT Pro"],
    ]

    /// The confirmed provider's own name for the plan, e.g. "Claude Max", or
    /// nil when it has none for this tier word.
    private var brandedTierLabel: String? {
        guard let provider = providerKey, let planType else { return nil }
        return Self.brandedTiers[provider]?[planType]
    }

    /// A label for the plan type alone: the confirmed provider's own name for
    /// it, else the tier word capitalised. nil when planType is empty/unset.
    var planTypeLabel: String? {
        guard let pt = planType, !pt.isEmpty else { return nil }
        return brandedTierLabel ?? pt.capitalized
    }

    /// Provider identity — the daemon's confirmed `provider` field is the
    /// only source (issue #1995 / epic #1977 §9). `planType` and `adapter`
    /// are deliberately NOT consulted: `pro`/`max`/`plus` are generic tier
    /// names several providers reuse (a GitHub Copilot Pro session used to
    /// brand as Anthropic because of this), and an adapter can run against
    /// more than one billing relationship (Bedrock/Vertex vs. a Claude Pro
    /// OAuth account) that only the daemon can tell apart.
    ///
    /// Returns "anthropic" / "openai" (or a future provider key) only when
    /// `attributionQuality` is confirmed, or nil otherwise. Callers fall
    /// back to `"unknown:<adapter>"` and the adapter icon when nil.
    var providerKey: String? {
        guard attributionQuality == Self.attributionQualityConfirmed,
              let provider, !provider.isEmpty else {
            return nil
        }
        return provider
    }

    /// The bucket's provider key: the confirmed provider, else
    /// `"unknown:<adapter>"` (an inferred provider never names a bucket).
    func bucketProviderKey(adapter: String?) -> String {
        providerKey ?? "unknown:\(adapter ?? "")"
    }

    /// The confirmed account ref, or "" when the provider is unconfirmed, the
    /// ref is absent/empty, or the snapshot reports on one API key. One quota
    /// bucket per confirmed account (#2095), plus one shared bucket per
    /// provider while unconfirmed (#2136).
    var accountRef: String {
        guard providerKey != nil, keyQuotaID.isEmpty else { return "" }
        return confirmedAccountRef ?? ""
    }

    /// The `quotaScope` of a reading that covers one API key.
    static let quotaScopeAPIKey = "api_key"

    /// Before the quota id in the ref half of an API key's bucket key.
    /// `HiddenQuotaAccounts` reads it back, because such a key does not outlive
    /// the daemon.
    static let keyQuotaPrefix = "api_key:"

    /// The quota id of a snapshot that reports on one API key, or "" for any
    /// other snapshot. Only counts under a confirmed provider, like
    /// `accountRef`.
    var keyQuotaID: String {
        guard quotaScope == Self.quotaScopeAPIKey, providerKey != nil else { return "" }
        return quotaID ?? ""
    }

    /// The `quotaScope` of a reading that covers one group of a plan's models,
    /// such as Antigravity's Gemini models (#2366). Mirrors
    /// `session.QuotaScopeModelGroup` (core/domain/session/rate_limit.go).
    static let quotaScopeModelGroup = "model_group"

    /// Before the group's name in the ref half of a model group's bucket key.
    static let modelGroupPrefix = "model_group:"

    /// The model group this snapshot reports on, or "" for any other snapshot.
    /// Only counts under a confirmed provider, like `accountRef`.
    var modelGroup: String {
        guard quotaScope == Self.quotaScopeModelGroup, providerKey != nil else { return "" }
        return quotaID ?? ""
    }

    /// The ref half of `accountBucketKey`: the API key's, else the model
    /// group's, else the account's, else "" (unconfirmed).
    var bucketRef: String {
        if !keyQuotaID.isEmpty { return Self.keyQuotaPrefix + keyQuotaID }
        return modelGroup.isEmpty ? accountRef : Self.modelGroupPrefix + modelGroup
    }

    /// The quota-chip bucket key shared by the popover (`mergeIntoBuckets`)
    /// and the menu bar (`QuotaMenuBarRenderer.selectedSnapshot`): one bucket
    /// per confirmed account (`<provider>|<ref>`), and ONE bucket per provider
    /// for every snapshot whose account is unconfirmed
    /// (`<provider>|unconfirmed`), so N sessions on one subscription show one
    /// chip, not N (#2136). That revises #2095's D3, which keyed an unconfirmed
    /// snapshot by its session; a confirmed account still never merges with
    /// the unconfirmed bucket or with another account.
    ///
    /// A reading scoped to one API key is that key's alone
    /// (`<provider>|api_key:<quota id>`, #2009), so one key's balance never
    /// stands for a session on another. A plan with a limit per group of models
    /// has a bucket per group (`<provider>|model_group:<group>`, #2366), so a
    /// limit that is used up is never behind another group's. The one plan that
    /// has such groups names no account, so neither does the key.
    func accountBucketKey(adapter: String?) -> String {
        let key = bucketProviderKey(adapter: adapter)
        let ref = bucketRef
        return "\(key)|\(ref.isEmpty ? Self.unconfirmedBucketRef : ref)"
    }

    /// The ref half of a provider's unconfirmed bucket key.
    static let unconfirmedBucketRef = "unconfirmed"

    /// The inverse of `accountBucketKey`, for a key with no live snapshot to
    /// read the parts off (a hidden account that stopped reporting, #2163).
    /// It splits at the FIRST `|`, because the provider half is a provider name
    /// or `unknown:<adapter>`, while the ref half is provider-issued.
    static func bucketKeyParts(_ key: String) -> (providerKey: String, accountRef: String) {
        guard let bar = key.firstIndex(of: "|") else { return (key, "") }
        let ref = String(key[key.index(after: bar)...])
        return (String(key[..<bar]), ref == unconfirmedBucketRef ? "" : ref)
    }

    /// Friendly label for `product`, mirroring the web's `productLabel`. A
    /// product spelled with a capital is already a name, "OpenRouter key limit"
    /// or "GLM Coding Plan", and is shown as it is; only an identifier such as
    /// "claude_free" is title-cased.
    var productLabel: String? { Self.productLabel(product) }

    static func productLabel(_ product: String?) -> String? {
        guard let p = product, !p.isEmpty else { return nil }
        switch p {
        case "claude_team": return "Claude Team"
        case "claude_max": return "Claude Max"
        case "claude_pro": return "Claude Pro"
        case "claude_enterprise": return "Claude Enterprise"
        case "mistral-vibe": return "Mistral Vibe"
        default: return p.contains(where: \.isUppercase) ? p : p.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }

    /// Tier label for chips/tooltips: the confirmed provider's own name for the
    /// plan, then the product, then the plain tier word.
    var tierLabel: String? { brandedTierLabel ?? productLabel ?? planTypeLabel }

    /// The provider's name for a chip with no tier label: its own spelling
    /// where that is not the capitalised key. Mirrors the web's
    /// `providerFallbackLabel`.
    static func providerDisplayName(_ key: String) -> String {
        providerNames[key] ?? key.capitalized
    }

    static let providerNames = ["deepseek": "DeepSeek", "github-copilot": "GitHub Copilot", "kimi": "Kimi Code",
                                "minimax": "MiniMax", "openrouter": "OpenRouter"]

    /// What a bucket stands for, from its `bucketRef`: "Account …<last4>",
    /// "Account unconfirmed", or "API key #<last6>".
    ///
    /// An API key names no account: the daemon knows the key, not who owns it.
    /// It is written with a "#" and never as "…abcd", which is how a provider's
    /// own dashboard masks a key; the id is Irrlicht's, not the key's
    /// characters. A model group names no account either; the product says which
    /// group it is.
    static func accountLine(ref: String) -> String {
        if ref.hasPrefix(keyQuotaPrefix) { return "API key #" + String(ref.suffix(6)) }
        return ref.isEmpty || ref.hasPrefix(modelGroupPrefix) ? "Account unconfirmed" : "Account …" + String(ref.suffix(4))
    }
}

/// Per-provider display preference, stored in @AppStorage under
/// `providerMode_<key>`. Issue #309's maintainer comment asked for an
/// explicit toggle so a user with multiple paths into the same provider
/// (e.g. Anthropic Pro **and** Bedrock API key) can pick which view the
/// chip should render. `auto` defers to snapshot detection — the
/// default and the right choice for the typical single-path user.
enum ProviderModePreference: String, CaseIterable, Identifiable {
    case auto         // infer from snapshot.planType / snapshot.credits
    case subscription // force the bars chip
    case usage        // force the spend chip

    var id: String { rawValue }

    var label: String {
        switch self {
        case .auto: return "Auto"
        case .subscription: return "Subscription"
        case .usage: return "Usage"
        }
    }

    /// AppStorage key for this provider. Stable across app launches.
    static func storageKey(providerKey: String) -> String {
        "providerMode_\(providerKey)"
    }

    /// Read the persisted preference for a provider. Falls back to
    /// `.auto` for unknown keys or unparseable values.
    static func current(for providerKey: String) -> ProviderModePreference {
        let raw = UserDefaults.standard.string(forKey: storageKey(providerKey: providerKey)) ?? ""
        return ProviderModePreference(rawValue: raw) ?? .auto
    }
}

/// Hardcoded provider-level icons, picked by RateLimitInfo.providerKey for
/// the quota chip. These are subscription-provider icons (Anthropic,
/// OpenAI) — distinct from the agent CLI icons in AgentRegistry, since
/// many CLIs can share one subscription.
///
/// Lives Swift-side rather than in the Go AgentRegistry because providers
/// don't have agent adapters in irrlicht; they are an orthogonal axis.
enum ProviderIconRegistry {
    /// Anthropic logomark — three angled strokes forming a stylized "A",
    /// matched to the mockup in issue #309. White-on-transparent so it
    /// inherits the foreground color when rendered as a template.
    static let anthropicSVG = """
    <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24">
      <path d="M14.83 4.5h-3.49l5.83 15h3.5l-5.84-15zM6.49 4.5l-5.83 15h3.57l1.19-3.13h6.09l1.2 3.13h3.57l-5.83-15H6.49zm-.05 8.98l1.99-5.2 1.99 5.2H6.44z" fill="currentColor"/>
    </svg>
    """

    /// OpenAI mark — a simplified knot/whirl glyph.
    static let openaiSVG = """
    <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24">
      <path d="M22.28 9.821a5.985 5.985 0 0 0-.515-4.91 6.046 6.046 0 0 0-6.51-2.9A6.065 6.065 0 0 0 4.981 4.18a5.985 5.985 0 0 0-3.998 2.9 6.046 6.046 0 0 0 .743 7.097 5.98 5.98 0 0 0 .51 4.911 6.051 6.051 0 0 0 6.515 2.9A5.985 5.985 0 0 0 13.26 24a6.056 6.056 0 0 0 5.772-4.206 5.99 5.99 0 0 0 3.997-2.9 6.056 6.056 0 0 0-.747-7.073zM13.26 22.43a4.476 4.476 0 0 1-2.876-1.04l.142-.08 4.774-2.758a.795.795 0 0 0 .392-.681v-6.737l2.018 1.168a.071.071 0 0 1 .038.052v5.583a4.504 4.504 0 0 1-4.488 4.493zM3.6 18.304a4.47 4.47 0 0 1-.535-3.014l.142.085 4.778 2.758a.795.795 0 0 0 .787 0l5.832-3.367v2.332a.08.08 0 0 1-.033.062L9.74 19.95a4.5 4.5 0 0 1-6.14-1.646zM2.34 7.896a4.485 4.485 0 0 1 2.366-1.973V11.6a.766.766 0 0 0 .388.676l5.815 3.355-2.02 1.168a.077.077 0 0 1-.062 0l-4.83-2.79A4.504 4.504 0 0 1 2.34 7.872zm16.597 3.855l-5.833-3.387L15.119 7.2a.077.077 0 0 1 .062 0l4.83 2.79a4.5 4.5 0 0 1-.676 8.05v-5.678a.79.79 0 0 0-.398-.66zm2.01-3.023l-.142-.085-4.774-2.782a.776.776 0 0 0-.787 0L9.409 9.23V6.897a.066.066 0 0 1 .028-.061l4.83-2.787a4.5 4.5 0 0 1 6.68 4.66zm-12.64 4.135l-2.02-1.164a.08.08 0 0 1-.038-.057V6.075a4.504 4.504 0 0 1 7.375-3.453l-.142.08L8.704 5.46a.795.795 0 0 0-.392.681v6.737zm1.097-2.365l2.602-1.5 2.607 1.5v2.999l-2.597 1.5-2.607-1.5z" fill="currentColor"/>
    </svg>
    """

    /// Meta logomark (Simple Icons' "meta" path, simple-icons 16.32.0) —
    /// the billing provider behind Muse Code's subscription (issue #2057).
    static let metaSVG = """
    <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24">
      <path d="M6.915 4.03c-1.968 0-3.683 1.28-4.871 3.113C.704 9.208 0 11.883 0 14.449c0 .706.07 1.369.21 1.973a6.624 6.624 0 0 0 .265.86 5.297 5.297 0 0 0 .371.761c.696 1.159 1.818 1.927 3.593 1.927 1.497 0 2.633-.671 3.965-2.444.76-1.012 1.144-1.626 2.663-4.32l.756-1.339.186-.325c.061.1.121.196.183.3l2.152 3.595c.724 1.21 1.665 2.556 2.47 3.314 1.046.987 1.992 1.22 3.06 1.22 1.075 0 1.876-.355 2.455-.843a3.743 3.743 0 0 0 .81-.973c.542-.939.861-2.127.861-3.745 0-2.72-.681-5.357-2.084-7.45-1.282-1.912-2.957-2.93-4.716-2.93-1.047 0-2.088.467-3.053 1.308-.652.57-1.257 1.29-1.82 2.05-.69-.875-1.335-1.547-1.958-2.056-1.182-.966-2.315-1.303-3.454-1.303zm10.16 2.053c1.147 0 2.188.758 2.992 1.999 1.132 1.748 1.647 4.195 1.647 6.4 0 1.548-.368 2.9-1.839 2.9-.58 0-1.027-.23-1.664-1.004-.496-.601-1.343-1.878-2.832-4.358l-.617-1.028a44.908 44.908 0 0 0-1.255-1.98c.07-.109.141-.224.211-.327 1.12-1.667 2.118-2.602 3.358-2.602zm-10.201.553c1.265 0 2.058.791 2.675 1.446.307.327.737.871 1.234 1.579l-1.02 1.566c-.757 1.163-1.882 3.017-2.837 4.338-1.191 1.649-1.81 1.817-2.486 1.817-.524 0-1.038-.237-1.383-.794-.263-.426-.464-1.13-.464-2.046 0-2.221.63-4.535 1.66-6.088.454-.687.964-1.226 1.533-1.533a2.264 2.264 0 0 1 1.088-.285z" fill="currentColor"/>
    </svg>
    """

    /// Initials drawn for Irrlicht (#2009), not DeepSeek's or OpenRouter's
    /// logo. Without them a prepaid key's chip would carry the agent's icon
    /// (Claude Code's, say) as if the agent's vendor billed it. The same paths
    /// as `PROVIDER_ICON_SVG` in the web's `quotaChips.js`.
    static let deepseekSVG = """
    <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24">
      <path d="M2.5 6v12h2.7a6 6 0 0 0 0-12zM21.3 8.2c-.7-1.4-2-2.2-3.7-2.2-2.1 0-3.6 1.2-3.6 3 0 4.2 7.6 2 7.6 6.1 0 1.8-1.6 2.9-3.8 2.9-1.9 0-3.3-.8-4-2.3" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/>
    </svg>
    """

    static let openrouterSVG = """
    <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24">
      <path d="M6.6 6a4.6 6 0 0 0 0 12a4.6 6 0 0 0 0-12zM14.8 18v-12h3.6a3.3 3.3 0 0 1 0 6.6h-3.6m3.3 0 3.5 5.4" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/>
    </svg>
    """

    /// Render the SVG for the given key into an NSImage sized to fit the
    /// chip icon slot. Returns nil for unknown keys; callers fall back to
    /// the adapter icon.
    @MainActor
    static func image(forKey key: String?) -> NSImage? {
        guard let key = key else { return nil }
        let svg: String
        switch key {
        case "anthropic": svg = anthropicSVG
        case "openai": svg = openaiSVG
        case "meta": svg = metaSVG
        case "deepseek": svg = deepseekSVG
        case "openrouter": svg = openrouterSVG
        default: return nil
        }
        guard let data = svg.data(using: .utf8),
              let img = NSImage(data: data) else { return nil }
        img.isTemplate = true
        img.size = NSSize(width: 14, height: 14)
        return img
    }
}

// Performance metrics from transcript analysis
struct SessionMetrics: Codable {
    let elapsedSeconds: Int64       // elapsed time when metrics were computed (for ready sessions)
    let totalTokens: Int64          // total token count from transcript (0 if not available)
    let modelName: String           // model name extracted from transcript ("" if not available)
    let contextWindow: Int64?       // model context window size (nil/0 if unknown)
    let contextUtilization: Double  // context utilization percentage (0-100) (0 if not available)
    let pressureLevel: String       // pressure level: "safe", "caution", "warning", "critical" ("unknown" if not available)
    let contextWindowUnknown: Bool? // true when daemon has no LiteLLM pricing for the model — render tokens-only, no percentage
    let estimatedCostUSD: Double?   // estimated session cost in USD (nil if not available)
    let estimatedCO2Grams: Double?  // estimated CO2e footprint in grams — always a model, never a measurement (issue #829)
    let co2Tier: String?            // confidence tier behind estimatedCO2Grams: "provider_disclosed" or "fallback"
    let lastAssistantText: String?  // last assistant message text, truncated (~200 chars) — full text for the question tooltip
    let taskSummary: String?        // human-readable "what is this session about" (issue #738) — decoded but not rendered by any UI since the intent pill was removed (#979)
    let intentHeadline: String?     // terse one-line version of taskSummary (issue #759) — same #979 note as taskSummary above
    let questionHeadline: String?   // terse one-line version of the pending question for the sidebar (issue #759)
    let tasks: [SessionTask]?              // Claude Code task list (nil when TaskCreate never called)
    let rateLimit: RateLimitInfo?          // subscription-quota snapshot (nil for API-key / Bedrock / Vertex)
    let rateLimitForecastEta: Date?        // projected wall-clock time when the imminent window hits 100% (nil when unforecastable)
    let modelLimits: [ModelLimitInfo]?     // weekly limits the plan has for this session's own model (#2410; nil for none)
    let taskEstimate: TaskEstimateInfo?    // agent-authored task progress from the in-band marker (issue #558)
    let taskCompletionEta: Date?           // projected task completion (nil when no marker / no progress yet)
    let cacheBloat: Bool?                  // cache-creation regression detected for this session (issue #374)
    let cacheBloatPercent: Int?            // how far above the project baseline, as a rounded percent (issue #946)
    let cacheBloatTooltip: String?         // hover text naming the regressing version (empty when no attribution)
    let cacheBloatExplanation: String?     // longer plain-language hover text, composed daemon-side (issue #827)
    let executionConfidence: Int?          // 0–100 hedging score, 100 = decisive; nil until the first scored assistant turn (issue #737)
    let executionConfidenceLow: Bool?      // daemon's verdict that the score is below its threshold — the only thing that shows the chip
    let executionConfidenceTooltip: String? // hover text composed daemon-side, rendered verbatim (same string the web shows)
    /// Why this session failed, when `state == "error"` (#1802).
    ///
    /// It lives on METRICS, not on the session, because that is where the
    /// daemon puts it — `session.SessionMetrics.SessionError` at
    /// `core/domain/session/metrics.go`, `json:"session_error"`. The
    /// session object carries no top-level `error` key and none is planned;
    /// the web client reads `agent.metrics.session_error` (#1801). Reading it
    /// anywhere else decodes nothing, silently, forever — and renders the
    /// bare "The session failed" fallback as though the daemon had said
    /// nothing, which looks exactly like working code.
    let sessionError: SessionError?
    /// The agent's own name for the session (#2210), `json:"session_title"` in
    /// `core/domain/session/metrics.go`. nil when the agent reports none.
    let sessionTitle: String?

    enum CodingKeys: String, CodingKey {
        case elapsedSeconds = "elapsed_seconds"
        case totalTokens = "total_tokens"
        case modelName = "model_name"
        case contextWindow = "context_window"
        case contextUtilization = "context_utilization_percentage"
        case pressureLevel = "pressure_level"
        case contextWindowUnknown = "context_window_unknown"
        case estimatedCostUSD = "estimated_cost_usd"
        case estimatedCO2Grams = "estimated_co2_grams"
        case co2Tier = "co2_tier"
        case lastAssistantText = "last_assistant_text"
        case taskSummary = "task_summary"
        case intentHeadline = "intent_headline"
        case questionHeadline = "question_headline"
        case tasks
        case rateLimit = "rate_limit"
        case rateLimitForecastEta = "rate_limit_forecast_eta"
        case modelLimits = "model_limits"
        case taskEstimate = "task_estimate"
        case taskCompletionEta = "task_completion_eta"
        case cacheBloat = "cache_bloat"
        case cacheBloatPercent = "cache_bloat_percent"
        case cacheBloatTooltip = "cache_bloat_tooltip"
        case cacheBloatExplanation = "cache_bloat_explanation"
        case executionConfidence = "execution_confidence"
        case executionConfidenceLow = "execution_confidence_low"
        case executionConfidenceTooltip = "execution_confidence_tooltip"
        case sessionError = "session_error"
        case sessionTitle = "session_title"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        elapsedSeconds = try c.decodeIfPresent(Int64.self, forKey: .elapsedSeconds) ?? 0
        totalTokens = try c.decodeIfPresent(Int64.self, forKey: .totalTokens) ?? 0
        modelName = try c.decodeIfPresent(String.self, forKey: .modelName) ?? ""
        contextWindow = try c.decodeIfPresent(Int64.self, forKey: .contextWindow)
        contextUtilization = try c.decodeIfPresent(Double.self, forKey: .contextUtilization) ?? 0
        pressureLevel = try c.decodeIfPresent(String.self, forKey: .pressureLevel) ?? "unknown"
        contextWindowUnknown = try c.decodeIfPresent(Bool.self, forKey: .contextWindowUnknown)
        estimatedCostUSD = try c.decodeIfPresent(Double.self, forKey: .estimatedCostUSD)
        estimatedCO2Grams = try c.decodeIfPresent(Double.self, forKey: .estimatedCO2Grams)
        co2Tier = try c.decodeIfPresent(String.self, forKey: .co2Tier)
        lastAssistantText = try c.decodeIfPresent(String.self, forKey: .lastAssistantText)
        taskSummary = try c.decodeIfPresent(String.self, forKey: .taskSummary)
        intentHeadline = try c.decodeIfPresent(String.self, forKey: .intentHeadline)
        questionHeadline = try c.decodeIfPresent(String.self, forKey: .questionHeadline)
        tasks = try c.decodeIfPresent([SessionTask].self, forKey: .tasks)
        rateLimit = try c.decodeIfPresent(RateLimitInfo.self, forKey: .rateLimit)
        if let epoch = try c.decodeIfPresent(Double.self, forKey: .rateLimitForecastEta) {
            rateLimitForecastEta = Date(timeIntervalSince1970: epoch)
        } else {
            rateLimitForecastEta = nil
        }
        // Lenient, like the next one: no metrics are lost over a limit.
        modelLimits = (try? c.decodeIfPresent([ModelLimitInfo].self, forKey: .modelLimits)) ?? nil
        // Lenient: a malformed task_estimate (e.g. an unexpected field type)
        // must degrade to "no estimate", never throw and nuke the whole
        // SessionMetrics decode (which would blank the row's elapsed/tokens/
        // cost/tasks too). issue #558.
        taskEstimate = (try? c.decodeIfPresent(TaskEstimateInfo.self, forKey: .taskEstimate)) ?? nil
        if let epoch = try c.decodeIfPresent(Double.self, forKey: .taskCompletionEta) {
            taskCompletionEta = Date(timeIntervalSince1970: epoch)
        } else {
            taskCompletionEta = nil
        }
        cacheBloat = try c.decodeIfPresent(Bool.self, forKey: .cacheBloat)
        cacheBloatPercent = try c.decodeIfPresent(Int.self, forKey: .cacheBloatPercent)
        cacheBloatTooltip = try c.decodeIfPresent(String.self, forKey: .cacheBloatTooltip)
        cacheBloatExplanation = try c.decodeIfPresent(String.self, forKey: .cacheBloatExplanation)
        executionConfidence = try c.decodeIfPresent(Int.self, forKey: .executionConfidence)
        executionConfidenceLow = try c.decodeIfPresent(Bool.self, forKey: .executionConfidenceLow)
        executionConfidenceTooltip = try c.decodeIfPresent(String.self, forKey: .executionConfidenceTooltip)
        sessionError = try c.decodeIfPresent(SessionError.self, forKey: .sessionError)
        sessionTitle = try c.decodeIfPresent(String.self, forKey: .sessionTitle)
    }

    /// Explicit memberwise initializer for SwiftUI previews and tests that
    /// build SessionMetrics in-process. New fields default to nil so existing
    /// call sites compile without changes.
    init(
        elapsedSeconds: Int64,
        totalTokens: Int64,
        modelName: String,
        contextWindow: Int64?,
        contextUtilization: Double,
        pressureLevel: String,
        contextWindowUnknown: Bool?,
        estimatedCostUSD: Double?,
        estimatedCO2Grams: Double? = nil,
        co2Tier: String? = nil,
        lastAssistantText: String?,
        taskSummary: String? = nil,
        intentHeadline: String? = nil,
        questionHeadline: String? = nil,
        tasks: [SessionTask]?,
        rateLimit: RateLimitInfo? = nil,
        rateLimitForecastEta: Date? = nil,
        modelLimits: [ModelLimitInfo]? = nil,
        taskEstimate: TaskEstimateInfo? = nil,
        taskCompletionEta: Date? = nil,
        cacheBloat: Bool? = nil,
        cacheBloatPercent: Int? = nil,
        cacheBloatTooltip: String? = nil,
        cacheBloatExplanation: String? = nil,
        executionConfidence: Int? = nil,
        executionConfidenceLow: Bool? = nil,
        executionConfidenceTooltip: String? = nil,
        sessionError: SessionError? = nil,
        sessionTitle: String? = nil
    ) {
        self.elapsedSeconds = elapsedSeconds
        self.totalTokens = totalTokens
        self.modelName = modelName
        self.contextWindow = contextWindow
        self.contextUtilization = contextUtilization
        self.pressureLevel = pressureLevel
        self.contextWindowUnknown = contextWindowUnknown
        self.estimatedCostUSD = estimatedCostUSD
        self.estimatedCO2Grams = estimatedCO2Grams
        self.co2Tier = co2Tier
        self.lastAssistantText = lastAssistantText
        self.taskSummary = taskSummary
        self.intentHeadline = intentHeadline
        self.questionHeadline = questionHeadline
        self.tasks = tasks
        self.rateLimit = rateLimit
        self.rateLimitForecastEta = rateLimitForecastEta
        self.modelLimits = modelLimits
        self.taskEstimate = taskEstimate
        self.taskCompletionEta = taskCompletionEta
        self.cacheBloat = cacheBloat
        self.cacheBloatPercent = cacheBloatPercent
        self.cacheBloatTooltip = cacheBloatTooltip
        self.cacheBloatExplanation = cacheBloatExplanation
        self.executionConfidence = executionConfidence
        self.executionConfidenceLow = executionConfidenceLow
        self.executionConfidenceTooltip = executionConfidenceTooltip
        self.sessionError = sessionError
        self.sessionTitle = sessionTitle
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(elapsedSeconds, forKey: .elapsedSeconds)
        try c.encode(totalTokens, forKey: .totalTokens)
        try c.encode(modelName, forKey: .modelName)
        try c.encodeIfPresent(contextWindow, forKey: .contextWindow)
        try c.encode(contextUtilization, forKey: .contextUtilization)
        try c.encode(pressureLevel, forKey: .pressureLevel)
        try c.encodeIfPresent(contextWindowUnknown, forKey: .contextWindowUnknown)
        try c.encodeIfPresent(estimatedCostUSD, forKey: .estimatedCostUSD)
        try c.encodeIfPresent(estimatedCO2Grams, forKey: .estimatedCO2Grams)
        try c.encodeIfPresent(co2Tier, forKey: .co2Tier)
        try c.encodeIfPresent(lastAssistantText, forKey: .lastAssistantText)
        try c.encodeIfPresent(taskSummary, forKey: .taskSummary)
        try c.encodeIfPresent(intentHeadline, forKey: .intentHeadline)
        try c.encodeIfPresent(questionHeadline, forKey: .questionHeadline)
        try c.encodeIfPresent(tasks, forKey: .tasks)
        try c.encodeIfPresent(rateLimit, forKey: .rateLimit)
        try c.encodeIfPresent(rateLimitForecastEta.map { $0.timeIntervalSince1970 }, forKey: .rateLimitForecastEta)
        try c.encodeIfPresent(modelLimits, forKey: .modelLimits)
        try c.encodeIfPresent(taskEstimate, forKey: .taskEstimate)
        try c.encodeIfPresent(taskCompletionEta.map { $0.timeIntervalSince1970 }, forKey: .taskCompletionEta)
        try c.encodeIfPresent(cacheBloat, forKey: .cacheBloat)
        try c.encodeIfPresent(cacheBloatPercent, forKey: .cacheBloatPercent)
        try c.encodeIfPresent(cacheBloatTooltip, forKey: .cacheBloatTooltip)
        try c.encodeIfPresent(cacheBloatExplanation, forKey: .cacheBloatExplanation)
        try c.encodeIfPresent(executionConfidence, forKey: .executionConfidence)
        try c.encodeIfPresent(executionConfidenceLow, forKey: .executionConfidenceLow)
        try c.encodeIfPresent(executionConfidenceTooltip, forKey: .executionConfidenceTooltip)
        try c.encodeIfPresent(sessionError, forKey: .sessionError)
        try c.encodeIfPresent(sessionTitle, forKey: .sessionTitle)
    }
    
    // Computed properties for UI display
    var formattedElapsedTime: String {
        let minutes = elapsedSeconds / 60
        let seconds = elapsedSeconds % 60
        
        if minutes >= 60 {
            let hours = minutes / 60
            let remainingMinutes = minutes % 60
            return String(format: "%dh %dm", hours, remainingMinutes)
        } else if minutes > 0 {
            return String(format: "%dm %ds", minutes, seconds)
        } else {
            return String(format: "%ds", seconds)
        }
    }
    
    var formattedTokenCount: String {
        if totalTokens == 0 { return "—" }
        
        if totalTokens < 1000 {
            return "\(totalTokens)"
        } else if totalTokens < 1000000 {
            return String(format: "%.1fK", Double(totalTokens) / 1000)
        } else {
            return String(format: "%.1fM", Double(totalTokens) / 1000000)
        }
    }
    
    var formattedTokenUsage: String {
        if totalTokens == 0 { return "—" }
        let used = formattedTokenCount
        if let cw = contextWindow, cw > 0 {
            let window: String
            if cw < 1000 {
                window = "\(cw)"
            } else if cw < 1000000 {
                window = String(format: "%.0fK", Double(cw) / 1000)
            } else {
                window = String(format: "%.0fM", Double(cw) / 1000000)
            }
            return "\(used) / \(window)"
        }
        return "\(used) / ?"
    }

    var formattedContextUtilization: String {
        if contextUtilization == 0 && pressureLevel == "unknown" { return "—" }
        return String(format: "%.1f%%", contextUtilization)
    }
    
    var contextPressureIcon: String {
        switch pressureLevel {
        case "safe":
            return "🟢"
        case "caution":
            return "🟡"
        case "warning":
            return "🔴"
        case "critical":
            return "⚠️"
        case "unknown", "":
            return "❓"
        default:
            return "❓"
        }
    }
    
    var contextPressureColor: Color {
        switch pressureLevel {
        case "safe":     return IrrColors.pressureLow
        case "caution":  return IrrColors.pressureMedium
        case "warning":  return IrrColors.pressureHigh
        case "critical": return IrrColors.pressureCritical
        default:         return IrrColors.cancelled
        }
    }
    
    // Check if context utilization data is available. Kiro reports how full the
    // window is and no token count, so either figure is enough.
    var hasContextData: Bool {
        return (totalTokens > 0 || contextUtilization > 0)
            && !modelName.isEmpty && pressureLevel != "unknown" && !pressureLevel.isEmpty
    }

    /// The text inside the context bar: the token count, or how full the window
    /// is when the agent reports no tokens. nil when `percentBesideBar` already
    /// shows that figure in the next column.
    func contextBarLabel(percentBesideBar: Bool) -> String? {
        if totalTokens > 0 { return formattedTokenCount }
        return percentBesideBar ? nil : formattedContextUtilization
    }

    var formattedCost: String? {
        // Hide entirely when there's no session activity yet.
        guard totalTokens > 0 else { return nil }
        let cost = estimatedCostUSD ?? 0
        if cost > 0 { return PlanCost.cellText(cost) }
        // Cost is zero with tokens flowing. We only render the explicit
        // "—" placeholder when the daemon has positively told us cost
        // can't be computed (model has no LiteLLM pricing entry, signaled
        // via contextWindowUnknown). For other adapters, returning nil
        // here keeps the historical "hide on transient zero-cost windows"
        // behavior — claudecode / codex / pi cost converges to a real
        // number within a turn, and we don't want a flicker through "—".
        if contextWindowUnknown == true { return "—" }
        return nil
    }

    // Estimated CO2e footprint, shown as an alternate view of the cost slot
    // (issue #829, click-to-cycle in SessionRowView). Unit-adaptive like the
    // web dashboard's formatCO2, but without the "CO2e" suffix — the row's
    // cost column is too narrow for it; co2TierTooltip carries that context.
    var formattedCO2: String? {
        guard totalTokens > 0 else { return nil }
        guard let grams = estimatedCO2Grams, grams > 0 else {
            if contextWindowUnknown == true { return "—" }
            return nil
        }
        if grams < 1 { return String(format: "%.0fmg", grams * 1000) }
        if grams < 1000 { return String(format: "%.1fg", grams) }
        return String(format: "%.1fkg", grams / 1000)
    }

    // co2TierTooltip explains the confidence behind the CO2 estimate — every
    // figure here is modeled from public disclosures, never measured (no
    // provider exposes per-request energy telemetry). Mirrors the web
    // dashboard's co2TierTitle.
    var co2TierTooltip: String {
        if co2Tier == "provider_disclosed" {
            return "Estimated CO2e, normalized from a provider-published energy/CO2 disclosure — not a live measurement."
        }
        return "Estimated CO2e — no public per-model figure exists for this model, so a cross-model fallback average is used. Not a live measurement."
    }

    // Real-time elapsed time for active sessions
    func formattedRealtimeElapsedTime(sessionFirstSeen: Date) -> String {
        let seconds = Int64(Date().timeIntervalSince(sessionFirstSeen))
        let minutes = seconds / 60
        let remainingSeconds = seconds % 60
        
        if minutes >= 60 {
            let hours = minutes / 60
            let remainingMinutes = minutes % 60
            return String(format: "%dh %dm", hours, remainingMinutes)
        } else if minutes > 0 {
            return String(format: "%dm %ds", minutes, remainingSeconds)
        } else {
            return String(format: "%ds", remainingSeconds)
        }
    }
}

/// Aggregate state of all child sessions for a parent session.
struct SubagentSummary: Codable {
    let total: Int
    let working: Int
    let waiting: Int
    let ready: Int
    /// Failed children (#1802). OPTIONAL, unlike its three siblings: #1801
    /// adds `Error int` to the daemon's `subagentSummary`, and until that
    /// lands the key is simply absent — a non-optional `Int` would make every
    /// summary fail to decode against today's daemon and take the whole
    /// session row down with it.
    ///
    /// Read by `erroredSubagentCount`, not by `activeSubagentCount`: a failed
    /// child is not working, and counting it as active would keep the parent's
    /// badge claiming work is in flight after everything under it has stopped.
    let error: Int?
}

/// BackgroundAgent marks a session as a background agent spawned via the agent's
/// own orchestration (Claude Code Agent View). Such an agent keeps running
/// detached in the daemon pool after its window/terminal is closed, so it shows
/// up as a live session with no terminal the user can see (#744). Nil for normal
/// interactive sessions.
struct BackgroundAgent: Codable, Hashable {
    /// Claude's human-readable label for the background job
    /// (e.g. "Add guiding colors to quest cards"); may be nil/empty.
    let name: String?
    /// True when the agent has no controlling terminal — i.e. no window/tab
    /// owns it. Computed by the daemon from the captured launcher TTY.
    let detached: Bool?
}

/// Launcher identifies the terminal or IDE that spawned the session's agent.
/// Captured by the daemon when the PID is first assigned. All fields optional —
/// clients must fall back to the session CWD when nothing identifies the host.
struct Launcher: Codable, Hashable {
    let termProgram: String?
    let itermSessionID: String?
    let termSessionID: String?
    let tmuxPane: String?
    let tmuxSocket: String?
    let tty: String?
    let kittyListenOn: String?
    let kittyWindowID: String?
    let kittyPID: Int?
    /// CFBundleIdentifier of the host app the daemon resolved by process
    /// ancestry when no curated `termProgram` matched (e.g. `md.obsidian` for a
    /// terminal embedded in Obsidian). Lets `SessionLauncher` build a generic
    /// title-match activator for hosts that have no registry entry.
    let hostBundleID: String?
    /// $HERDR_PANE_ID — the pane address to focus inside the herdr session
    /// (e.g. "w1:p2"). Present only for a session running in a herdr pane; the
    /// host fields above then describe the herdr *client* displaying it, which
    /// is a different process from the agent (see the daemon's session.Launcher).
    let herdrPaneID: String?
    /// $HERDR_SOCKET_PATH — addresses the herdr server that owns the pane.
    /// Required alongside the pane id: a bare pane address like "w1:p1" exists
    /// on every running server, so focusing without the socket could target a
    /// pane in an unrelated session.
    let herdrSocketPath: String?

    enum CodingKeys: String, CodingKey {
        case termProgram    = "term_program"
        case itermSessionID = "iterm_session_id"
        case termSessionID  = "term_session_id"
        case tmuxPane       = "tmux_pane"
        case tmuxSocket     = "tmux_socket"
        case tty            = "tty"
        case kittyListenOn  = "kitty_listen_on"
        case kittyWindowID  = "kitty_window_id"
        case kittyPID       = "kitty_pid"
        case hostBundleID   = "host_bundle_id"
        case herdrPaneID    = "herdr_pane_id"
        case herdrSocketPath = "herdr_socket_path"
    }
}

/// One session-level failure, as the daemon reports it (#1802).
///
/// Mirrors `session.SessionError` in `core/domain/session/session_error.go`
/// field for field — including the reason EVERY NUMERIC FIELD IS OPTIONAL,
/// which is load-bearing rather than stylistic. The recorded transcript shapes
/// disagree about which numbers exist at all: claudecode's retrying `api_error`
/// carries status/attempt/maxRetries, its TERMINAL `isApiErrorMessage` carries
/// none of them, and copilot's `session.error` carries a status only for
/// `rate_limit`. Decoding an absent number as 0 would render "attempt 0 of 0" —
/// a give-up invented out of data that said nothing.
///
/// DISTINCT FROM a failed tool call, permanently. A grep that matched nothing
/// or a build that broke is the agent working normally and never lands here.
struct SessionError: Codable, Equatable {
    /// Whether another attempt is known to be coming. `nil`/absent is an
    /// honest answer, not a missing one — the transcript reported a failure
    /// without saying whether the agent will try again — so it is deliberately
    /// NOT collapsed into `.terminal`.
    let phase: String?
    /// The adapter's normalized failure class: "rate_limit", "quota", "auth",
    /// "context_limit", "provider", "query". Free-form, because the
    /// vocabularies genuinely differ per agent.
    ///
    /// "process_death" is NOT in that list any more — #1860 removed the daemon
    /// producer that emitted it — but `classLabel` below still knows the string
    /// on purpose. See its comment.
    let errorClass: String?
    /// The agent's own failure text, verbatim. This is what the user reads.
    let message: String?
    let httpStatus: Int?
    /// 1-based attempt within ONE API call. Resets to 1 for the next call, so
    /// it must never be summed across errors.
    let attempt: Int?
    /// The agent's retry ceiling for this call, or nil when unreported.
    let maxAttempts: Int?
    /// Fractional milliseconds until the next attempt. The unit is in the key
    /// on purpose (`retry_in_ms`): the Go side refuses to serialize a bare
    /// Duration precisely so this client does not have to know, from nothing in
    /// the payload, that one field is unlabelled nanoseconds.
    let retryInMs: Double?

    enum CodingKeys: String, CodingKey {
        case phase, message, attempt
        case errorClass = "class"
        case httpStatus = "http_status"
        case maxAttempts = "max_attempts"
        case retryInMs = "retry_in_ms"
    }

    /// True only when the agent SAID another attempt is coming. An unreported
    /// phase is not a retry — mirrors `SessionError.IsRetrying` in Go, and the
    /// caller that needs "we were not told" reads `phase` itself.
    var isRetrying: Bool { phase == "retrying" }

    /// The one line the row shows. Prefers the agent's own wording; falls back
    /// to the class, then to a bare statement — never to an empty string,
    /// because an error line that renders blank is indistinguishable from no
    /// error at all, which is the failure this whole feature exists to end.
    var displayMessage: String {
        if let message, !message.isEmpty { return message }
        if let errorClass, !errorClass.isEmpty { return Self.classLabel(errorClass) }
        return "The session failed"
    }

    /// Trailing detail — "attempt 3 of 10", "HTTP 429", "retrying in 0.6s" —
    /// appended after the message. Empty when the transcript reported no
    /// numbers, which is a common shape rather than an exceptional one.
    var detailSuffix: String {
        var parts: [String] = []
        if let attempt {
            parts.append(maxAttempts.map { "attempt \(attempt) of \($0)" } ?? "attempt \(attempt)")
        }
        if let httpStatus { parts.append("HTTP \(httpStatus)") }
        if isRetrying {
            // Seconds, one decimal: the source is fractional milliseconds
            // (616.45 in the recordings) and "retrying in 616ms" reads as
            // false precision for something the user experiences as a pause.
            parts.append(retryInMs.map { String(format: "retrying in %.1fs", $0 / 1000) } ?? "retrying")
        } else if phase == "terminal" {
            // Said explicitly, because "wait or intervene?" is the whole
            // question a user has in front of a red row, and it is exactly
            // what `ErrorPhase` exists to answer. Silence here would render a
            // terminal failure identically to one whose phase went unreported
            // — collapsing the distinction the daemon took care to carry.
            parts.append("no further retries")
        }
        return parts.joined(separator: " · ")
    }

    /// Human label for a class code, used only when the agent supplied no
    /// message of its own.
    private static func classLabel(_ cls: String) -> String {
        switch cls {
        case "rate_limit":    return "Rate limited by the provider"
        case "quota":         return "Usage quota exhausted"
        case "auth":          return "Authentication was rejected"
        case "context_limit": return "Context window limit reached"
        case "provider":      return "The provider failed the request"
        // Kept after #1860 removed the producer, deliberately: a row persisted
        // by a <=0.6.1 daemon can still carry this class, and a staged upgrade
        // (new app, old daemon) can still send it. Falling through to `default`
        // would render the raw string "process_death" at the user, which is
        // strictly worse than the sentence. Delete it once no supported daemon
        // can emit it.
        case "process_death": return "The agent process exited mid-turn"
        // Unrecognized classes are shown verbatim rather than dropped: a class
        // this build has not heard of is still the most specific thing anyone
        // knows about the failure (the vocabularies are per-agent and grow).
        default:              return cls
        }
    }
}

struct SessionState: Identifiable, Codable {
    let id: String              // session_id
    let state: State            // working, waiting, ready, error
    let model: String           // claude-3.7-sonnet, etc.
    let cwd: String             // working directory
    let transcriptPath: String? // path to transcript.jsonl (optional for backwards compatibility)
    let gitBranch: String?      // git branch name (optional)
    let projectName: String?    // project folder name (optional)
    let firstSeen: Date         // when session was first created
    let updatedAt: Date         // last modified timestamp
    let eventCount: Int?        // number of events processed (optional)
    let lastEvent: String?      // last event type (optional)
    let metrics: SessionMetrics? // performance metrics from transcript analysis (optional)
    let pid: Int?               // Claude Code process PID (optional for backwards compatibility)
    let parentSessionId: String? // parent session ID for subagent sessions (optional)
    let subagents: SubagentSummary? // aggregate state of child sessions (optional)
    let adapter: String?        // source agent: "claude-code", "codex" (optional)
    let daemonVersion: String?  // irrlichd version that created this session (optional)
    var role: String?           // orchestrator role: "witness", "polecat", etc.
    var roleIcon: String?       // orchestrator role emoji
    var roleDescription: String? // orchestrator role description
    var workerName: String?     // orchestrator worker name
    var workerID: String?       // orchestrator worker/bead ID
    let children: [SessionState]? // nested child sessions from API (optional)
    let launcher: Launcher?     // terminal/IDE that spawned this session (optional)
    let background: BackgroundAgent? // detached background agent marker (#744)
    let yieldState: String?     // yield verdict: "productive"/"reverted"/"unknown" (#373)
    /// Why the daemon keeps no text of this session (#2372); nil when it does.
    /// A string rather than an enum, so a reason added later still counts.
    var numbersOnly: String? = nil

    /// The session's share of its subscription (#2369); nil without one.
    var planUsage: PlanUsageInfo? = nil

    // For duplicate handling (not stored in JSON, computed by SessionManager)
    var duplicateIndex: Int? = nil

    // Relay daemon that emitted this session (not stored in JSON; stamped by
    // SessionManager from the relay Push envelope `source`). Disambiguates two
    // daemons that share a session_id — see `rowID`. nil for local sessions.
    var daemonID: String? = nil

    /// Row tooltip for the state icon: the state's label, plus the failure
    /// reason when there is one (#1802).
    ///
    /// It exists for `SubagentRowView`, whose compact single-line HStack has
    /// no sub-line stack for `SessionRowView.errorBlock` to live in — so for a
    /// failed CHILD session this tooltip is the only channel carrying WHY, and
    /// a bare "Error — the session failed" tells the user nothing they cannot
    /// already see from the red icon.
    ///
    /// `SessionRowView` deliberately keeps the plain `state.label` on its own
    /// icon: that row renders the full error line two lines below, so
    /// repeating the message in the icon tooltip would be redundant.
    var stateTooltip: String {
        guard state == .error, let error else { return state.label }
        return "\(state.label) — \(error.displayMessage)"
    }

    /// Render/identity key (#537). Compound `(daemon, session_id)` for relay
    /// sessions with a known daemon, else the bare `id` — so local rows and the
    /// persisted session order are unchanged. Only ever compared/keyed, never
    /// split, so a "/" delimiter is safe.
    var rowID: String { daemonID.map { "\($0)/\(id)" } ?? id }

    /// The text a session row is named by (#2210): the agent's own session
    /// title when it reports one, else the git branch. nil when neither.
    /// Mirrors `sessionLabel` in platforms/web/formatters.js.
    var rowLabel: String? {
        if let title = metrics?.sessionTitle, !title.isEmpty { return title }
        return gitBranch
    }

    /// The row label's tooltip (#2210): the full title, the branch and the
    /// session id, so rows on one branch can be told apart. A numbers-only
    /// session says so, and why. Mirrors `sessionLabelTooltip` in
    /// platforms/web/formatters.js.
    var rowLabelTooltip: String {
        [metrics?.sessionTitle, gitBranch, id, numbersOnlyNote]
            .compactMap { $0 }
            .filter { !$0.isEmpty }
            .joined(separator: " · ")
    }

    /// Explains a session without text (#2372); nil for an ordinary one. The
    /// tests hold the three clients to platforms/web/snapshots/numbersOnlyNotes.json.
    var numbersOnlyNote: String? {
        switch numbersOnly {
        case nil, "": return nil
        case "folder": return "Numbers only: its folder is on your numbers-only list"
        case "parent": return "Numbers only: the session that started it is numbers-only"
        case "unknown": return "Numbers only: Irrlicht does not know its folder yet"
        case "settings": return "Numbers only: Irrlicht could not read your numbers-only list"
        default: return "Numbers only"
        }
    }

    /// Why this session failed, when `state == .error` (#1802).
    ///
    /// A PASSTHROUGH to `metrics.session_error`, not a field of its own: that
    /// is the only place the daemon writes it (`metrics.go`) and where the
    /// web client reads it. Computed rather than stored so there is exactly one
    /// copy — a second stored field would have to be threaded through
    /// `init(from:)`, the memberwise init, `withState` and `withChildren`, and
    /// dropping it from any one of those is this repo's recurring bug (#1797
    /// lost `children` in exactly that way).
    ///
    /// A session can be `.error` with a nil detail — the state is the daemon's
    /// verdict and this is what it managed to say about it. The row stays red
    /// either way; `SessionRowView.errorBlock` renders a bare "The session
    /// failed" rather than nothing.
    var error: SessionError? { metrics?.sessionError }

    private static let logger = Logger(subsystem: "io.irrlicht.app", category: "SessionState")

    // Custom coding keys to match JSON from irrlichd
    enum CodingKeys: String, CodingKey {
        case id = "session_id"
        case state, model, cwd, pid
        case gitBranch = "git_branch"
        case projectName = "project_name"
        case transcriptPath = "transcript_path"
        case firstSeen = "first_seen"
        case updatedAt = "updated_at"
        case eventCount = "event_count"
        case lastEvent = "last_event"
        case metrics
        case parentSessionId = "parent_session_id"
        case subagents
        case adapter
        case daemonVersion = "daemon_version"
        case role
        case roleIcon = "icon"
        case roleDescription = "description"
        case workerName = "worker_name"
        case workerID = "worker_id"
        case children
        case launcher
        case background
        case yieldState = "yield_state"
        case numbersOnly = "numbers_only"
        case planUsage = "plan_usage"
    }
    
    // Custom decoder to handle multiple date formats and missing fields
    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        
        id = try container.decode(String.self, forKey: .id)
        // Handle backwards compatibility: "finished" -> "ready". This branch is
        // a deliberate RENAME shim (the daemon's old spelling of `ready`), not
        // an unknown state — #1797 leaves it exactly as it was.
        let stateString = try container.decode(String.self, forKey: .state)
        if stateString == "finished" {
            state = .ready
        } else {
            // #1797: anything this build does not recognize becomes `.unknown`,
            // NEVER `.ready`. The old `?? .ready` painted a state we cannot
            // interpret green — the single worst wrong answer, because green
            // asserts "this session finished cleanly" at exactly the moment the
            // app has no idea what the daemon is reporting. `.unknown` renders
            // neutral grey and says so.
            state = State(rawValue: stateString) ?? .unknown
        }
        model = try container.decodeIfPresent(String.self, forKey: .model) ?? "unknown"
        cwd = try container.decodeIfPresent(String.self, forKey: .cwd) ?? ""
        transcriptPath = try container.decodeIfPresent(String.self, forKey: .transcriptPath)
        gitBranch = try container.decodeIfPresent(String.self, forKey: .gitBranch)
        projectName = try container.decodeIfPresent(String.self, forKey: .projectName)
        eventCount = try container.decodeIfPresent(Int.self, forKey: .eventCount)
        lastEvent = try container.decodeIfPresent(String.self, forKey: .lastEvent)
        metrics = try container.decodeIfPresent(SessionMetrics.self, forKey: .metrics)
        pid = try container.decodeIfPresent(Int.self, forKey: .pid)
        parentSessionId = try container.decodeIfPresent(String.self, forKey: .parentSessionId)
        subagents = try container.decodeIfPresent(SubagentSummary.self, forKey: .subagents)
        adapter = try container.decodeIfPresent(String.self, forKey: .adapter)
        daemonVersion = try container.decodeIfPresent(String.self, forKey: .daemonVersion)
        role = try container.decodeIfPresent(String.self, forKey: .role)
        roleIcon = try container.decodeIfPresent(String.self, forKey: .roleIcon)
        roleDescription = try container.decodeIfPresent(String.self, forKey: .roleDescription)
        workerName = try container.decodeIfPresent(String.self, forKey: .workerName)
        workerID = try container.decodeIfPresent(String.self, forKey: .workerID)
        children = try container.decodeIfPresent([SessionState].self, forKey: .children)
        launcher = try container.decodeIfPresent(Launcher.self, forKey: .launcher)
        background = try container.decodeIfPresent(BackgroundAgent.self, forKey: .background)
        yieldState = try container.decodeIfPresent(String.self, forKey: .yieldState)
        numbersOnly = try container.decodeIfPresent(String.self, forKey: .numbersOnly)
        planUsage = try container.decodeIfPresent(PlanUsageInfo.self, forKey: .planUsage)

        // Handle firstSeen date (unix timestamp format)
        if let timestamp = try? container.decode(Double.self, forKey: .firstSeen) {
            firstSeen = Date(timeIntervalSince1970: timestamp)
        } else if let timestamp = try? container.decode(Int.self, forKey: .firstSeen) {
            firstSeen = Date(timeIntervalSince1970: Double(timestamp))
        } else {
            // Fallback to now if no valid date found
            firstSeen = Date()
        }
        
        // Handle multiple date formats
        if let dateString = try? container.decode(String.self, forKey: .updatedAt) {
            // ISO8601 string format
            let formatter = DateFormatter()
            formatter.dateFormat = "yyyy-MM-dd'T'HH:mm:ss.SSS'Z'"
            formatter.timeZone = TimeZone(abbreviation: "UTC")
            
            if let date = formatter.date(from: dateString) {
                updatedAt = date
            } else {
                // Fallback to ISO8601 without milliseconds
                formatter.dateFormat = "yyyy-MM-dd'T'HH:mm:ss'Z'"
                updatedAt = formatter.date(from: dateString) ?? Date()
            }
        } else if let timestamp = try? container.decode(Double.self, forKey: .updatedAt) {
            // Unix timestamp format
            updatedAt = Date(timeIntervalSince1970: timestamp)
        } else if let timestamp = try? container.decode(Int.self, forKey: .updatedAt) {
            // Unix timestamp as integer
            updatedAt = Date(timeIntervalSince1970: Double(timestamp))
        } else {
            // Default to now if no valid date found
            updatedAt = Date()
        }
        
        // Log session data for debugging (after all properties are set). Gated:
        // this fires on every decode (one per WebSocket push), so leaving it
        // unconditional burns real CPU under many-agent load (#690).
        if irrlichtVerboseLogging {
            print("🔍 Decoded session: id=\(id), state=\(state.rawValue), topLevelModel=\(model), metricsModel=\(metrics?.modelName ?? "nil"), eventCount=\(eventCount ?? 0), lastEvent=\(lastEvent ?? "nil")")
        }
    }
    
    // Regular initializer for testing/preview purposes
    init(id: String, state: State, model: String, cwd: String, transcriptPath: String? = nil, gitBranch: String? = nil, projectName: String? = nil, firstSeen: Date, updatedAt: Date, eventCount: Int? = nil, lastEvent: String? = nil, metrics: SessionMetrics? = nil, pid: Int? = nil, parentSessionId: String? = nil, subagents: SubagentSummary? = nil, adapter: String? = nil, daemonVersion: String? = nil, role: String? = nil, roleIcon: String? = nil, roleDescription: String? = nil, workerName: String? = nil, workerID: String? = nil, children: [SessionState]? = nil, launcher: Launcher? = nil, background: BackgroundAgent? = nil, yieldState: String? = nil) {
        self.id = id
        self.state = state
        self.model = model
        self.cwd = cwd
        self.transcriptPath = transcriptPath
        self.gitBranch = gitBranch
        self.projectName = projectName
        self.firstSeen = firstSeen
        self.updatedAt = updatedAt
        self.eventCount = eventCount
        self.lastEvent = lastEvent
        self.metrics = metrics
        self.pid = pid
        self.parentSessionId = parentSessionId
        self.subagents = subagents
        self.adapter = adapter
        self.daemonVersion = daemonVersion
        self.role = role
        self.roleIcon = roleIcon
        self.roleDescription = roleDescription
        self.workerName = workerName
        self.workerID = workerID
        self.children = children
        self.launcher = launcher
        self.background = background
        self.yieldState = yieldState
    }

    /// The daemon's four-state lifecycle, plus a fifth case this app owns.
    ///
    /// `error` (#1802) IS a daemon state — `session.StateError`, added by
    /// #1798 — and means the session's own machinery failed: the provider
    /// refused or failed the call, credentials were rejected, the agent
    /// process died mid-turn, or Irrlicht could not read the session. It is
    /// NOT a tool failure; a grep that matched nothing is the agent working
    /// normally and stays `working`.
    ///
    /// `unknown` is NOT a daemon state and never comes off the wire as itself
    /// — it is where `init(from:)` puts a state string this build does not
    /// recognize (#1797), e.g. one written by a newer daemon during a staged
    /// upgrade. Every rendering below therefore has to answer for it, and the
    /// answer is always neutral: grey, a question mark, never green.
    ///
    /// ⚠️ `.unknown` must never be WRITTEN BACK to the daemon. It is `Codable`
    /// only because the enclosing type is, and nothing encodes a SessionState
    /// today; if something ever does, `"state":"unknown"` is a value the daemon
    /// does not recognize and would skip on its next load — silently removing
    /// the session. Encode the original state, or refuse.
    enum State: String, CaseIterable, Codable {
        case working, waiting, ready, error, unknown

        var glyph: String {
            switch self {
            case .working: return "hammer.fill"
            case .waiting: return "hourglass"
            case .ready: return "checkmark.circle.fill"
            // Circle-family, matching `ready`'s silhouette rather than the
            // `exclamationmark.triangle` the row's context-pressure line and
            // the error line itself use — the state icon and the alert line
            // sit two rows apart, and two identical triangles read as one
            // repeated warning instead of a state plus its explanation.
            case .error: return "exclamationmark.circle.fill"
            case .unknown: return "questionmark.circle"
            }
        }

        var color: Color {
            switch self {
            case .working: return IrrColors.working
            case .waiting: return IrrColors.waiting
            case .ready:   return IrrColors.ready
            case .error:   return IrrColors.error
            case .unknown: return IrrColors.unknown
            }
        }

        /// Hex without leading `#`, for inline SVG `fill="#..."` markup.
        var hexColor: String {
            switch self {
            case .working: return IrrSVG.working
            case .waiting: return IrrSVG.waiting
            case .ready:   return IrrSVG.ready
            case .error:   return IrrSVG.error
            case .unknown: return IrrSVG.unknown
            }
        }

        /// Ordering key for summaries that lay the states out in a fixed
        /// sequence (the menu bar's pie dot). A `switch` on purpose: it is the
        /// mechanism that stops a future 5th state from being silently left out
        /// of a hand-written array, which is exactly how `.unknown` came to be
        /// omitted from `segmentOrder` and fall through to green (#1797).
        var menuBarRank: Int {
            switch self {
            case .error:   return 0   // first: the only state that needs you now
            case .waiting: return 1
            case .working: return 2
            case .ready:   return 3
            case .unknown: return 4   // last: outranked by anything we can read
            }
        }

        /// Highest-priority state in a collection
        /// (error > waiting > working > ready > unknown).
        ///
        /// `error` on top is the settled decision of #1802, and it has an
        /// ACCEPTED COST worth stating where the ordering lives: while any
        /// session in a group is errored, that group's menu-bar dot is red, so
        /// the orange "a session is asking you a question" hint is not visible
        /// at a glance. The trade was made deliberately — a failed session is
        /// the one the user can least afford to miss, and unlike a waiting one
        /// it does not resolve itself by being ignored.
        ///
        /// `unknown` sits below all four: a group that contains even one
        /// session in a state we can read is better summarized by that. It only
        /// wins when there is nothing else to say — and then it must win, or a
        /// group of nothing but unreadable sessions summarizes as green (#1797).
        /// An EMPTY collection keeps its historical `.ready` answer.
        static func dominant<C: Collection>(in states: C) -> State where C.Element == State {
            if states.contains(.error) { return .error }
            if states.contains(.waiting) { return .waiting }
            if states.contains(.working) { return .working }
            if states.contains(.ready) { return .ready }
            return states.isEmpty ? .ready : .unknown
        }

        var emoji: String {
            switch self {
            case .working: return "🟣"   // purple circle
            case .waiting: return "🟠"   // orange circle
            case .ready: return "🟢"  // green circle
            case .error: return "🔴"  // red circle
            case .unknown: return "⚪️"  // white circle — neutral, not a verdict
            }
        }

        var label: String {
            switch self {
            case .working: return "Working"
            case .waiting: return "Waiting for input"
            case .ready: return "Ready"
            case .error: return "Error — the session failed"
            case .unknown: return "Unknown state"
            }
        }
    }
    
    /// Return a copy preserving role/icon/description from an existing session
    /// when the incoming WS update doesn't carry them.
    func preservingRole(from existing: SessionState) -> SessionState {
        if role != nil { return self }
        var copy = self
        copy.role = existing.role
        copy.roleIcon = existing.roleIcon
        copy.roleDescription = existing.roleDescription
        copy.workerName = existing.workerName
        copy.workerID = existing.workerID
        return copy
    }

    /// Return a copy with a replacement children list. Used when the incremental
    /// WS patch path updates a single agent inside `apiGroups` — WS payloads
    /// don't carry `children`, so the patch has to reattach them.
    func withChildren(_ newChildren: [SessionState]?) -> SessionState {
        var copy = SessionState(
            id: id, state: state, model: model, cwd: cwd,
            transcriptPath: transcriptPath, gitBranch: gitBranch,
            projectName: projectName, firstSeen: firstSeen, updatedAt: updatedAt,
            eventCount: eventCount, lastEvent: lastEvent, metrics: metrics,
            pid: pid, parentSessionId: parentSessionId, subagents: subagents,
            adapter: adapter, daemonVersion: daemonVersion,
            role: role, roleIcon: roleIcon, roleDescription: roleDescription,
            workerName: workerName, workerID: workerID,
            children: newChildren, launcher: launcher,
            yieldState: yieldState
        )
        copy.numbersOnly = numbersOnly
        copy.duplicateIndex = duplicateIndex
        copy.daemonID = daemonID
        copy.planUsage = planUsage
        return copy
    }

    /// Return a copy with `state` replaced and `updatedAt` set to now. All
    /// other fields are preserved — including children, subagents, role, and
    /// adapter — which a field-by-field reconstruction would silently drop.
    func withState(_ newState: State) -> SessionState {
        var copy = SessionState(
            id: id, state: newState, model: model, cwd: cwd,
            transcriptPath: transcriptPath, gitBranch: gitBranch,
            projectName: projectName, firstSeen: firstSeen, updatedAt: Date(),
            eventCount: eventCount, lastEvent: lastEvent, metrics: metrics,
            pid: pid, parentSessionId: parentSessionId, subagents: subagents,
            adapter: adapter, daemonVersion: daemonVersion,
            role: role, roleIcon: roleIcon, roleDescription: roleDescription,
            workerName: workerName, workerID: workerID,
            children: children, launcher: launcher,
            // The error detail rides along inside `metrics`, which is already
            // carried here — see `error`'s doc for why it is a passthrough
            // rather than a fifth field this copy could drop.
            yieldState: yieldState
        )
        copy.numbersOnly = numbersOnly
        copy.duplicateIndex = duplicateIndex
        copy.daemonID = daemonID
        copy.planUsage = planUsage
        return copy
    }

    /// Failed children (#1802). Absent on today's daemon — see
    /// `SubagentSummary.error` — so this is 0 until #1801 lands the wire.
    var erroredSubagentCount: Int { subagents?.error ?? 0 }

    var activeSubagentCount: Int {
        (subagents?.working ?? 0) + (subagents?.waiting ?? 0)
    }

    var shortId: String {
        String(id.suffix(6))  // Show last 6 chars of session ID
    }
    
    var friendlyName: String {
        // Create user-friendly name from project and branch
        let project = projectName ?? "unknown"
        let branch = gitBranch ?? "no-git"
        let baseName = "\(project)/\(branch)"
        
        // Add duplicate index if needed
        if let index = duplicateIndex, index > 1 {
            return "\(baseName) (\(index))"
        } else {
            return baseName
        }
    }
    
    var timeAgo: String {
        let formatter = RelativeDateTimeFormatter()
        formatter.unitsStyle = .abbreviated
        return formatter.localizedString(for: updatedAt, relativeTo: Date())
    }
    
    var effectiveModel: String {
        // Prefer metrics.model_name if available, otherwise fall back to top-level model
        let effective = metrics?.modelName.isEmpty == false ? metrics!.modelName : model
        if irrlichtVerboseLogging {
            print("🎯 effectiveModel for \(shortId): using '\(effective)' (metrics='\(metrics?.modelName ?? "nil")', topLevel='\(model)')")
        }
        return effective
    }
    
    var displayName: String {
        "\(friendlyName) · \(state.rawValue) · \(effectiveModel) · \(timeAgo)"
    }
    
    var safeEventCount: Int {
        eventCount ?? 0
    }

    var shortModelName: String {
        var short = effectiveModel
        // Strip LiteLLM provider/routing prefix, e.g.
        // "openai/google/gemma-4-26b-a4b" → "gemma-4-26b-a4b"
        // "anthropic/claude-opus-4-7"     → "claude-opus-4-7"
        if let lastSlash = short.lastIndex(of: "/") {
            short = String(short[short.index(after: lastSlash)...])
        }
        short = short.replacingOccurrences(of: "claude-", with: "")
        // "sonnet-4-6" → "sonnet-4.6"
        if let range = short.range(of: #"-(\d+)$"#, options: .regularExpression) {
            short = short.replacingCharacters(in: range, with: "." + short[range].dropFirst())
        }
        return short
    }

    @MainActor
    var adapterName: String {
        let key = adapter ?? ""
        if let entry = AgentRegistry.byName[key], !entry.displayName.isEmpty {
            return entry.displayName
        }
        return key.isEmpty ? "Unknown" : key
    }

    /// SVG icon for the adapter, looked up from the registry the daemon
    /// publishes at GET /api/v1/agents. Falls back to a neutral generic icon
    /// when the registry has no entry for this adapter — e.g. before the
    /// first hydration completes, or when an adapter is rolled out by a
    /// daemon newer than this app build.
    ///
    /// `isDark` selects the brand's light or dark tonal variant and is the
    /// caller's to supply, deliberately: every caller is a SwiftUI view, and
    /// the appearance that matters is the one **that view** is rendered under,
    /// which a view reads from `@Environment(\.colorScheme)`. This used to
    /// read `NSApp.effectiveAppearance` instead — the *process's* appearance —
    /// so an icon drawn into a host with a pinned appearance disagreed with
    /// the row around it, and on a machine with macOS auto-appearance
    /// (`AppleInterfaceStyleSwitchesAutomatically`) the rendered pixels
    /// changed with the time of day. That made the ghost-row snapshot tests
    /// red at night and green by day for months, twice misdiagnosed as
    /// toolchain antialiasing drift and "fixed" by regenerating the
    /// references (#1034, #1044). See `AdapterIconAppearanceTests` (#1509).
    ///
    /// A renderer with no view context of its own — the menu-bar image
    /// builder — legitimately still asks the process; see
    /// `QuotaMenuBarRenderer.isDarkAppearance`.
    @MainActor
    func adapterIcon(isDark: Bool) -> NSImage? {
        let svg: String
        if let entry = AgentRegistry.byName[adapter ?? ""] {
            svg = isDark ? entry.iconSVGDark : entry.iconSVGLight
        } else {
            svg = SessionState.genericAdapterSVG
        }
        guard let data = svg.data(using: .utf8),
              let img = NSImage(data: data) else { return nil }
        img.isTemplate = false
        img.size = NSSize(width: 14, height: 14)
        return img
    }

    // Neutral placeholder shown when the adapter registry has no entry for
    // this session's adapter (pre-hydration, or unknown adapter from a newer
    // daemon). Question mark in a circle reads as "unknown" so users don't
    // confuse a missing-branding icon with a real adapter; the gray
    // (#9CA3AF) is deliberately distinct from the cancelled-state gray
    // (#8E8E93) used elsewhere in the dashboard so the two never collide.
    // Per-adapter SVGs now live in their Go packages — see
    // core/adapters/inbound/agents/<name>/config.go.
    private static let genericAdapterSVG = """
    <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 100 100">
      <circle cx="50" cy="50" r="44" fill="none" stroke="#9CA3AF" stroke-width="8"/>
      <path d="M38 38 Q38 26 50 26 Q62 26 62 38 Q62 46 54 50 Q50 52 50 60" fill="none" stroke="#9CA3AF" stroke-width="8" stroke-linecap="round" stroke-linejoin="round"/>
      <circle cx="50" cy="74" r="5" fill="#9CA3AF"/>
    </svg>
    """
}
