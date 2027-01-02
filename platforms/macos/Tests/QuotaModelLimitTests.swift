import SwiftUI
import XCTest
@testable import Irrlicht

/// #2410: a plan can have a weekly limit for one model. The daemon puts it on the
/// sessions that run on that model, and an account's chip shows those of its sessions.
/// The dashboard's half is quotaModelLimits.test.js.
@MainActor
final class QuotaModelLimitTests: XCTestCase {
    private let now = PinnedNowSnapshot.referenceNow
    private var windows: [RateLimitWindowInfo] {
        [RateLimitWindowInfo(usedPercent: 20, windowMinutes: 300, resetsAt: now.addingTimeInterval(3_600)),
         RateLimitWindowInfo(usedPercent: 20, windowMinutes: 10080, resetsAt: now.addingTimeInterval(86_400))]
    }

    private func limit(_ name: String, _ used: Double, resetsIn: TimeInterval = 86_400, sampledAgo: TimeInterval = 60) -> ModelLimitInfo {
        ModelLimitInfo(name: name,
                       window: RateLimitWindowInfo(usedPercent: used, windowMinutes: 10080, resetsAt: now.addingTimeInterval(resetsIn)),
                       sampledAt: now.addingTimeInterval(-sampledAgo))
    }

    private func session(_ id: String, account: String, _ limits: [ModelLimitInfo]?) -> SessionState {
        SessionState(
            id: id, state: .ready, model: "claude-fable-5-2", cwd: "/tmp",  // NOSONAR (swift:S1075) — test fixture value
            firstSeen: now, updatedAt: now,
            metrics: SessionMetrics(
                elapsedSeconds: 0, totalTokens: 0, modelName: "claude-fable-5-2", contextWindow: nil,
                contextUtilization: 0, pressureLevel: "safe", contextWindowUnknown: nil,
                estimatedCostUSD: nil, lastAssistantText: nil, tasks: nil,
                rateLimit: RateLimitInfo(windows: windows, sampledAt: now, provider: "anthropic",
                                         attributionQuality: RateLimitInfo.attributionQualityConfirmed,
                                         confirmedAccountRef: account),
                modelLimits: limits),
            adapter: "claude-code")
    }

    private func chips(_ sessions: [SessionState]) -> [SessionListView.QuotaWidgetData] {
        SessionListView.quotaChipData(sessions: sessions, hiddenAccounts: [], now: now)
    }

    private func shown(_ chip: SessionListView.QuotaWidgetData) -> [String] {
        chip.modelLimits.map { "\($0.name) \(Int($0.window.usedPercent))" }
    }

    func testAChipShowsTheLimitsOfItsOwnAccountEachOnce() {
        let all = chips([session("1", account: "acct-a", [limit("Opus", 90)]), session("2", account: "acct-a", [limit("Fable", 0)]),
                         session("3", account: "acct-a", nil), session("4", account: "acct-a", [limit("Fable", 0)]),
                         session("5", account: "acct-b", [limit("Fable", 55)])])
        XCTAssertEqual(all.map(shown), [["Fable 0", "Opus 90"], ["Fable 55"]])
    }

    func testTheNewerAnswerCountsAndAResetLimitIsGone() {
        let all = chips([session("1", account: "acct-a", [limit("Fable", 40, sampledAgo: 300)]),
                         session("2", account: "acct-a", [limit("Fable", 41, sampledAgo: 5)]),
                         session("3", account: "acct-a", [limit("Fable", 42, sampledAgo: 90), limit("Opus", 99, resetsIn: 0)])])
        XCTAssertEqual(all.map(shown), [["Fable 41"]])
    }

    func testTheTooltipNamesTheModel() {
        let chip = chips([session("1", account: "acct-a", [limit("Fable", 42)])])[0]
        let lines = SessionListView.quotaTooltipLines(chip, providerSpend: 0, frame: .day, now: now, clock: { _ in "" })
        XCTAssertTrue(lines.contains { $0.hasPrefix("Fable (7d): 42% used · ") && $0.contains(" · resets in ") }, "\(lines)")
        XCTAssertTrue(lines.contains { $0.hasPrefix("7d: 20% used · ") }, "the plan's own line changed: \(lines)")
    }

    private func size(_ limits: [ModelLimitInfo], _ density: QuotaChipDensity) -> CGSize {
        PinnedSnapshotHost(QuotaWindowRows(windows: windows, modelLimits: limits, density: density), width: 400, height: 100).view.fittingSize
    }

    /// The row is a third one, and takes its label's width from the bars: the header has
    /// no width to spare (QuotaChipLayoutTests).
    func testTheRowIsAddedWithoutAWiderChip() {
        for density in [QuotaChipDensity.compact, .tight] {
            let before = size([], density)
            for name in ["Fable", "Opus 5.6", "A model with a long name"] {
                let after = size([limit(name, 42)], density)
                XCTAssertGreaterThan(after.height, before.height, "\(density), \(name): no row was added")
                XCTAssertEqual(after.width, before.width, accuracy: 0.5, "\(density), \(name)")
            }
        }
    }

    /// The dense tier has no labels, and a bar that says no model would be taken for the
    /// plan's own. The tooltip has it.
    func testTheDenseTierLeavesTheRowOut() {
        XCTAssertEqual(size([limit("Fable", 42)], .dense), size([], .dense))
    }

    /// What the daemon sends, and that a limit this version cannot read costs no more than
    /// the limit.
    func testDecoding() throws {
        func metrics(_ limits: String) throws -> SessionMetrics {
            try JSONDecoder().decode(SessionMetrics.self, from: Data(#"{"model_name":"claude-fable-5-2","total_tokens":7,"model_limits":\#(limits)}"#.utf8))
        }
        let good = try metrics(#"[{"name":"Fable","used_percent":0,"window_minutes":10080,"resets_at":1800000000,"sampled_at":1799000000}]"#)
        XCTAssertEqual(good.modelLimits, [ModelLimitInfo(
            name: "Fable",
            window: RateLimitWindowInfo(usedPercent: 0, windowMinutes: 10080, resetsAt: Date(timeIntervalSince1970: 1_800_000_000)),
            sampledAt: Date(timeIntervalSince1970: 1_799_000_000))])
        XCTAssertEqual(try JSONDecoder().decode(SessionMetrics.self, from: JSONEncoder().encode(good)).modelLimits, good.modelLimits)
        let bad = try metrics(#"[{"name":"Fable"}]"#)
        XCTAssertNil(bad.modelLimits)
        XCTAssertEqual(bad.totalTokens, 7)
    }
}
