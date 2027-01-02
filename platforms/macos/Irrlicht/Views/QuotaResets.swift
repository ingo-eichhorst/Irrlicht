import SwiftUI

/// What the quota chip says about an account's open limit resets (#2380), as a function
/// of the reading and the clock. The wording is checked by the `resets` cases of
/// `platforms/web/snapshots/quotaBalanceCases.json`, which the dashboard
/// (`resetsView` in quotaChips.js) and the Claude Code panel run too.
struct QuotaResets: Equatable {
    /// A chip is marked from this long before the next reset expires.
    static let soonSeconds: Double = 48 * 3600

    let count: Int
    let list: [LimitResetInfo]
    /// When the next one expires; nil when none has a date.
    let first: Double?
    /// The time left, "31h" or "25m", once the next one expires soon.
    let left: String?

    /// nil when the daemon sent none: that says "unknown", never 0.
    init?(_ snapshot: RateLimitInfo, now: Date) {
        guard let resets = snapshot.resets else { return nil }
        count = resets.available
        list = resets.list ?? []
        first = list.first?.expiresAt
        left = first.map { $0 - now.timeIntervalSince1970 }
            .flatMap { $0 <= Self.soonSeconds ? Self.timeLeft($0) : nil }
    }

    private static func timeLeft(_ seconds: Double) -> String {
        let s = Int(max(0, seconds))
        return s >= 3600 ? "\(s / 3600)h" : "\(s / 60)m"
    }

    private var counted: String { count == 1 ? "1 reset" : "\(count) resets" }

    /// The line under the chip's bars, nil for none. The narrow tiers shorten it, so
    /// that it stays within the narrowest row of bars (#2063).
    func chipText(_ density: QuotaChipDensity) -> String? {
        guard count > 0 else { return nil }
        switch density {
        case .regular, .compact: return counted + (left.map { " · \($0) left" } ?? "")
        case .tight: return counted + (left.map { " \($0)" } ?? "")
        case .dense: return "\(count)↻" + (left.map { " \($0)" } ?? "")
        }
    }

    /// The tooltip's lines: the count with the next expiry, then each reset. `date`
    /// formats an expiry in the view's own time zone.
    func tooltipLines(date: (Date) -> String) -> [String] {
        guard count > 0 else { return ["No resets open"] }
        func text(_ at: Double) -> String { date(Date(timeIntervalSince1970: at)) }
        var head = (left == nil ? "" : "⚠️ ") + counted + " open"
        if let first {
            head += (count == 1 ? " · expires " : " · first expires ") + text(first)
                + (left.map { " (\($0) left)" } ?? "")
        }
        var lines = [head] + list.map { reset in
            (reset.title ?? "Reset") + (reset.expiresAt.map { " · expires " + text($0) } ?? " · does not expire")
        }
        if count > list.count { lines.append("\(count - list.count) without details") }
        return lines
    }
}

/// The resets' line under a chip's bars, marked when the next one expires soon. A view
/// of its own for the reason `QuotaResetLabel` is one: it reads the clock.
struct QuotaResetsLine: View {
    let snapshot: RateLimitInfo
    let density: QuotaChipDensity

    @Environment(\.formatNow) private var formatNow

    var body: some View {
        let resets = QuotaResets(snapshot, now: formatNow())
        if let resets, let text = resets.chipText(density) {
            Text(text)
                .font(.system(size: density == .dense ? 8 : 9, weight: resets.left == nil ? .regular : .semibold, design: .monospaced))
                .foregroundColor(resets.left == nil ? .secondary : .orange)
                // The bars above keep their width when the header offers less, so the line does.
                .fixedSize()
        }
    }
}
