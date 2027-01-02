import Foundation

/// The daemon's answer to `GET /api/v1/history?chart=plans` (#2378), from
/// core/cmd/irrlichd/history_plans.go: how well each subscription was used in the
/// past.
struct PlanHistoryResponse: Codable, Equatable {
    let range: String
    let chart: String
    let start: Int64
    let end: Int64
    /// When the daemon began to record, 0 when it cannot store readings.
    let recordingSince: Int64
    let subscriptions: [PlanSubscription]

    enum CodingKeys: String, CodingKey {
        case range, chart, start, end, subscriptions
        case recordingSince = "recording_since"
    }

    /// Where a piece of time lies on the axis, as fractions of its width, cut off
    /// at the ends of the range.
    func place(start from: Int64, end to: Int64) -> (start: Double, width: Double) {
        func at(_ ts: Int64) -> Double { Double(min(max(ts, start), end) - start) / Double(max(end - start, 1)) }
        return (at(from), at(to) - at(from))
    }
}

/// One subscription, `session.PlanHistory` in core/domain/session/plan_history.go.
struct PlanSubscription: Codable, Equatable {
    struct Window: Codable, Equatable {
        let start: Int64
        let end: Int64
        let usedPercent: Double
        let lastReading: Int64
        var atLeast: Bool? = nil
        var running: Bool? = nil

        enum CodingKeys: String, CodingKey {
            case start, end, running
            case usedPercent = "used_percent", lastReading = "last_reading", atLeast = "at_least"
        }
    }

    struct Gap: Codable, Equatable {
        let start: Int64
        let end: Int64
    }

    let provider: String
    var accountRef: String? = nil
    var quotaScope: String? = nil
    var quotaID: String? = nil
    var product: String? = nil
    var planType: String? = nil
    let windowMinutes: Int
    let firstReading: Int64
    let lastReading: Int64
    var filledInUntil: Int64? = nil
    /// nil without a finished window.
    var averagePercent: Double? = nil
    var averageAtLeast: Bool? = nil
    let finishedWindows: Int
    let fullWindows: Int
    let daysWithoutReading: Int
    let windows: [Window]
    let gaps: [Gap]

    enum CodingKeys: String, CodingKey {
        case provider, product, windows, gaps
        case accountRef = "account_ref", quotaScope = "quota_scope", quotaID = "quota_id", planType = "plan_type"
        case windowMinutes = "window_minutes", firstReading = "first_reading", lastReading = "last_reading"
        case filledInUntil = "filled_in_until", averagePercent = "average_percent", averageAtLeast = "average_at_least"
        case finishedWindows = "finished_windows", fullWindows = "full_windows", daysWithoutReading = "days_without_reading"
    }
}

/// What the chart "Plans" says. The daemon works out every figure; this type puts
/// them in words.
///
/// platforms/web/planHistory.js says the same on the dashboard. Both are held to
/// platforms/web/snapshots/planHistoryCases.json, by `PlanHistoryTests` here and by
/// planHistory.test.js there.
enum PlanHistory {
    enum Text {
        static let running = "Running window, not in the average"
        static let gap = "No reading"
        static let atLeast = "≥ means at least: no reading is stored from the last hour of the window, so more may have been used."
        static let unconfirmed = "These readings name no account, so they can come from more than one."
        static let noLog = "Nothing is recorded: the Irrlicht daemon cannot store the readings of your plans."
    }

    /// Everything the chart says about one subscription.
    struct Block: Equatable, Decodable {
        struct Window: Equatable, Decodable {
            /// Stands above the bar.
            let label: String
            /// The tooltip.
            let text: String
        }

        let label: String
        let length: String
        /// The figure for the list of subscriptions, "—" without a finished window.
        let average: String
        let summary: String
        let note: String
        let windows: [Window]
        let gaps: [String]
    }

    private static let quotaScopeLimit = "limit" // session.QuotaScopeLimit

    static func block(_ s: PlanSubscription, timeZone: TimeZone) -> Block {
        let label = PlanCost.accountLabel(provider: s.provider, accountRef: s.accountRef ?? "",
                                          product: s.product ?? s.planType)
        let limit = s.quotaScope == quotaScopeLimit ? " · Limit \(s.quotaID ?? "")" : ""
        let averageAtLeast = s.averageAtLeast == true
        let note = [
            s.accountRef == nil ? Text.unconfirmed : nil,
            s.filledInUntil.map { "Readings up to \(day($0, timeZone)) are from old session files." },
        ]
        return Block(
            label: label + limit,
            length: windowsText(s.windowMinutes),
            average: s.averagePercent.map { percent($0, atLeast: averageAtLeast) } ?? "—",
            summary: [
                s.averagePercent.map { "Average \(averageAtLeast ? "at least " : "")\(number($0))%" } ?? "No finished window",
                count(s.fullWindows, "window", "windows") + " reached 100%",
                count(s.daysWithoutReading, "day", "days") + " without a reading",
                "Readings since " + day(s.firstReading, timeZone),
            ].joined(separator: " · "),
            note: note.compactMap { $0 }.joined(separator: " "),
            windows: s.windows.map {
                .init(label: percent($0.usedPercent, atLeast: $0.atLeast == true), text: windowText($0, timeZone))
            },
            gaps: s.gaps.map { "\(time($0.start, timeZone)) – \(time($0.end, timeZone)): no reading" })
    }

    /// What the chart says in place of subscriptions, "" when there are some.
    static func emptyText(_ data: PlanHistoryResponse, timeZone: TimeZone) -> String {
        guard data.subscriptions.isEmpty else { return "" }
        guard data.recordingSince > 0 else { return Text.noLog }
        return "Recording since \(day(data.recordingSince, timeZone)). No agent has reported yet how much of a plan is used."
    }

    /// "3 plans", the headline of the summary.
    static func countText(_ data: PlanHistoryResponse) -> String { count(data.subscriptions.count, "plan", "plans") }

    static func recordingText(_ data: PlanHistoryResponse, timeZone: TimeZone) -> String {
        "recording since " + day(data.recordingSince, timeZone)
    }

    static func day(_ ts: Int64, _ timeZone: TimeZone) -> String {
        HistoryFormat.day(Date(timeIntervalSince1970: TimeInterval(ts)), timeZone: timeZone)
    }

    private static func time(_ ts: Int64, _ timeZone: TimeZone) -> String {
        HistoryFormat.dayAndTime(Date(timeIntervalSince1970: TimeInterval(ts)), timeZone: timeZone)
    }

    private static func count(_ n: Int, _ one: String, _ many: String) -> String {
        (n == 0 ? "No" : String(n)) + " " + (n > 1 ? many : one)
    }

    /// The daemon sends a figure with one decimal at most.
    static func number(_ v: Double) -> String { v == v.rounded() ? String(Int(v)) : String(v) }

    private static func percent(_ v: Double, atLeast: Bool) -> String { (atLeast ? "≥" : "") + number(v) + "%" }

    /// "7-day windows". Codex reports 10079 minutes for 10080.
    private static func windowsText(_ minutes: Int) -> String {
        let hours = Int((Double(minutes) / 60).rounded())
        return (hours % 24 == 0 ? "\(hours / 24)-day" : "\(hours)-hour") + " windows"
    }

    private static func windowText(_ w: PlanSubscription.Window, _ timeZone: TimeZone) -> String {
        let used = (w.atLeast == true ? "at least " : "") + number(w.usedPercent) + "% used" + (w.running == true ? " so far" : "")
        return "\(time(w.start, timeZone)) – \(time(w.end, timeZone)): \(used), last reading \(time(w.lastReading, timeZone))"
    }
}
