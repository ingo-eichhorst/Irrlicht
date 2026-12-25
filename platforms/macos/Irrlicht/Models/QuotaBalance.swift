import Foundation

/// What a prepaid API key's quota chip shows (#2009): the balance in its own
/// unit, never converted, never added up across units, and never with a "$"
/// that the reading did not claim.
///
/// Mirrors the balance section of `platforms/web/quotaChips.js`. The two are
/// held to one table, `platforms/web/snapshots/quotaBalanceCases.json`, by
/// `QuotaBalanceTests` here and `quotaBalance.test.js` there.
enum QuotaBalance {
    /// The two lines of a balance chip's body.
    struct BodyLines: Equatable {
        let headline: String
        let sublabel: String
    }

    /// The balance `snapshot`'s chip shows, or nil when the chip keeps the
    /// spend body: any scope but one API key, and a key whose balance is
    /// unlimited or was not observed.
    static func amountLeft(_ snapshot: RateLimitInfo) -> Double? {
        guard !snapshot.keyQuotaID.isEmpty, let credits = snapshot.credits, credits.unlimited != true else { return nil }
        return credits.observedBalance
    }

    /// "110.00 CNY" over "left", or, where that is too wide (always in the
    /// dense tier), the amount over its unit. The amount is shortened before it
    /// would be cut off, and the unit always has a place. nil when the chip
    /// shows no balance.
    static func bodyLines(_ snapshot: RateLimitInfo, density: QuotaChipDensity) -> BodyLines? {
        guard let balance = amountLeft(snapshot) else { return nil }
        let limit = density.balanceCharacters
        let amount = shortAmount(balance, limit: limit)
        let currency = snapshot.credits?.currency ?? ""
        let headline = withUnit(amount, currency: currency)
        if density != .dense && headline.count <= limit {
            return BodyLines(headline: headline, sublabel: "left")
        }
        return BodyLines(headline: amount, sublabel: currency.isEmpty ? "$" : currency)
    }

    /// `value` in at most `limit` characters where one of these forms allows
    /// it: to the cent, as in the tooltip, then whole units, thousands,
    /// millions or billions. The shortened forms round down, so they never
    /// show more money than the cent form does: 199.99 is 199, and a debt of
    /// 12.50 is -13.
    static func shortAmount(_ value: Double, limit: Int) -> String {
        // `%.0f` of a floored value rather than `Int(_:)`, which traps on a
        // value past `Int.max`.
        func down(_ size: Double) -> String { String(format: "%.0f", (value / size).rounded(.down)) }
        var forms = [cents(value), down(1)]
        let scales: [(Double, String)] = [(1e9, "B"), (1e6, "M"), (1e3, "K")]
        if let (unit, suffix) = scales.first(where: { abs(value) >= $0.0 }) {
            forms.append(String(format: "%.1f", (value / (unit / 10)).rounded(.down) / 10) + suffix)
            forms.append(down(unit) + suffix)
        }
        return forms.first { $0.count <= limit } ?? forms[forms.count - 1]
    }

    /// `value` with two decimals. An exact half cent goes away from zero, as
    /// JavaScript's `toFixed` sends it; `%.2f` alone sends it to the even
    /// digit, and 12.625 would read 12.63 on the dashboard and 12.62 here. A
    /// half cent is exact only for an odd number of eighths.
    static func cents(_ value: Double) -> String {
        let size = abs(value)
        let isHalfCent = (size * 8).truncatingRemainder(dividingBy: 2) == 1
        return (value < 0 ? "-" : "") + String(format: "%.2f", isHalfCent ? size.nextUp : size)
    }

    /// The whole balance with its unit, "110.00 CNY", or nil when the chip
    /// shows none. For a line of text, where nothing needs shortening.
    static func fullText(_ snapshot: RateLimitInfo) -> String? {
        amountLeft(snapshot).map { withUnit(cents($0), currency: snapshot.credits?.currency) }
    }

    /// An amount in the snapshot's own currency or credit unit rather than an
    /// assumed USD (#1995): DeepSeek's balance API reports CNY, for example.
    /// Only USD and an unlabelled legacy balance take the "$".
    static func withUnit(_ amount: String, currency: String?) -> String {
        if let currency, !currency.isEmpty, currency != "USD" { return "\(amount) \(currency)" }
        return amount.hasPrefix("-") ? "-$" + amount.dropFirst() : "$" + amount
    }

    /// "Granted: 10.00 CNY · topped up: 100.00 CNY", or nil when the provider
    /// does not break the balance down.
    static func componentsLine(_ credits: CreditsInfo?) -> String? {
        guard let credits else { return nil }
        func part(_ name: String, _ value: Double?) -> String? {
            value.map { "\(name): " + withUnit(cents($0), currency: credits.currency) }
        }
        let parts = [part("granted", credits.granted), part("topped up", credits.toppedUp)].compactMap { $0 }
        guard let first = parts.first else { return nil }
        return first.prefix(1).uppercased() + parts.joined(separator: " · ").dropFirst()
    }
}
