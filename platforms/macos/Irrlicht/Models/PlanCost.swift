import Foundation

/// A session's share of its subscription (#2369), `session.PlanUsage` in
/// core/domain/session/plan_usage.go.
struct PlanUsageInfo: Codable, Equatable {
    let provider: String
    let accountRef: String
    /// The share of a month of the plan used so far; 0.01 is 1%.
    let monthShare: Double
    /// That share at the plan's price. nil while the account has no price.
    let costUSD: Double?

    enum CodingKeys: String, CodingKey {
        case provider
        case accountRef = "account_ref"
        case monthShare = "month_share"
        case costUSD = "cost_usd"
    }
}

/// The cost of a session on a subscription (#2369): its share of the plan's
/// monthly price, or its API token price. The daemon works out the shares; this
/// type only chooses between two figures it sent and says which one is shown.
///
/// platforms/web/planCost.js says the same on the dashboard. Both are held to
/// platforms/web/snapshots/planCostCases.json, by `PlanCostTests` here and by
/// planCost.test.js there.
enum PlanCost {
    /// The "Cost of subscription sessions" setting.
    enum Basis: String, CaseIterable {
        case plan, api

        static let storageKey = "subscriptionCostBasis"

        static func from(_ raw: String) -> Basis { Basis(rawValue: raw) ?? .plan }

        var label: String {
            switch self {
            case .plan: return "Share of plan price"
            case .api: return "API token price"
            }
        }
    }

    enum Text {
        static let title = "Cost of subscription sessions"
        static let hint = "A session on a subscription costs the share of the plan it used, an estimate. It keeps its API token price until you enter the monthly price of the plan below."
        static let placeholder = "$ per month"
        static let noAccounts = "No subscription account is known yet. A price can be entered once an agent has reported how much of a signed-in account is used."
        static let unavailable = "Plan prices could not be read from the Irrlicht daemon."
        static let invalid = "Not saved: enter an amount above 0, such as 100 or 99.50."
        static let refused = "Not saved: plan prices can only be changed on the computer that runs Irrlicht."
        static let failed = "Not saved: the Irrlicht daemon did not accept the price."
    }

    struct Figure: Equatable {
        let usd: Double
        let isShare: Bool
        /// The tooltip, without the view's own words about a click.
        let note: String
    }

    /// An amount in a note.
    static func amount(_ usd: Double) -> String {
        usd > 0 && usd < 0.01 ? "<$0.01" : String(format: "$%.2f", usd)
    }

    /// An amount in a row or group header, whose columns have no room for the
    /// cents of a three-digit figure.
    static func cellText(_ usd: Double) -> String {
        usd >= 100 ? String(format: "$%.0f", usd) : amount(usd)
    }

    /// The figure for one session: its API token price, or its share where the
    /// daemon sent a priced one and the setting asks for it.
    static func session(apiUSD: Double?, usage: PlanUsageInfo?, basis: Basis) -> Figure {
        let api = apiUSD ?? 0
        if basis == .api {
            let other = usage?.costUSD.map { " Share of the plan price, an estimate: \(amount($0))." } ?? ""
            return Figure(usd: api, isShare: false, note: "API token price." + other)
        }
        if let share = usage?.costUSD {
            return Figure(usd: share, isShare: true,
                          note: "Share of the plan price since the account's first reading, an estimate. API token price: \(amount(api)).")
        }
        return Figure(usd: api, isShare: false,
                      note: "API token price. " + (usage == nil
                          ? "No share of a plan is recorded for this session."
                          : "No plan price is entered for this account."))
    }

    /// The figure for a total over several sessions: a project, or a history
    /// chart. The daemon sends no `planUSD` without a plan price, and one equal
    /// to `apiUSD` when no session in the total has a share. Two sums of the
    /// same amounts may differ in the last digits, hence the tolerance. The
    /// yield chart adds up whole sessions (`wholeSessions`), so the last
    /// sentence is not true of it.
    static func total(apiUSD: Double?, planUSD: Double?, basis: Basis, wholeSessions: Bool = false) -> Figure {
        let api = apiUSD ?? 0
        let plan = planUSD.flatMap { abs($0 - api) > 1e-6 ? $0 : nil }
        if basis == .api {
            let other = plan.map { " With subscription sessions at their share of the plan price, an estimate: \(amount($0))." } ?? ""
            return Figure(usd: api, isShare: false, note: "API token price." + other)
        }
        guard let plan else {
            return Figure(usd: api, isShare: false, note: "API token price. There is no share of a plan price to show.")
        }
        let before = wholeSessions ? "" : " Time before a session's first recorded share counts at the API token price."
        return Figure(usd: plan, isShare: true,
                      note: "Subscription sessions at their share of the plan price, an estimate. API token price: \(amount(api))." + before)
    }

    /// The tooltip of a history answer's amount, "" for a chart that shows no
    /// cost. The daemon sends `apiTotal` only with `cost_basis=plan`, so on the
    /// API setting there is no second figure to name. Mirrors the web's
    /// `syncHistoryCostNote`.
    static func historyNote(chart: HistoryChart, total: Double, apiTotal: Double?, basis: Basis) -> String {
        guard chart.followsCostBasis else { return "" }
        let onPlan = basis == .plan ? apiTotal : nil
        return Self.total(apiUSD: onPlan ?? total, planUSD: onPlan == nil ? nil : total,
                          basis: basis, wholeSessions: chart == .yieldRatio).note
    }

    /// A price as typed.
    enum PriceEntry: Equatable {
        case amount(Double)
        /// An empty field, which removes the price.
        case remove
        /// Anything that is not an amount above 0.
        case invalid
    }

    /// Both decimal signs are read, but no thousands separator: "1,000" could
    /// mean either 1 or 1000.
    static func parsePrice(_ text: String) -> PriceEntry {
        let t = text.trimmingCharacters(in: .whitespacesAndNewlines)
            .replacingOccurrences(of: #"^\$\s*"#, with: "", options: .regularExpression)
        if t.isEmpty { return .remove }
        guard t.range(of: #"^[0-9]+([.,][0-9]{1,2})?$"#, options: .regularExpression) != nil,
              let usd = Double(t.replacingOccurrences(of: ",", with: ".")), usd > 0 else { return .invalid }
        return .amount(usd)
    }

    /// An account in the price list: provider, plan, account. Mirrors the web's
    /// `planAccountLabel`.
    static func accountLabel(provider: String, accountRef: String, product: String?) -> String {
        let name = provider == "openai" ? "OpenAI" : RateLimitInfo.providerDisplayName(provider)
        return [name, RateLimitInfo.productLabel(product), RateLimitInfo.accountLine(ref: accountRef)]
            .compactMap { $0 }
            .joined(separator: " · ")
    }
}
