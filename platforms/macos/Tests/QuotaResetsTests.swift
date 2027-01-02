import SwiftUI
import XCTest
@testable import Irrlicht

/// The open limit resets of a Codex account in the popover (#2380): a line under the
/// chip's bars, and the tooltip.
///
/// The cases are the `resets` of `platforms/web/snapshots/quotaBalanceCases.json`,
/// which the dashboard's `quotaResets.test.js` and the Claude Code panel's
/// `quota.parity.test.js` read too, so no client can be changed alone.
@MainActor
final class QuotaResetsTests: XCTestCase {
    private static let densities: [QuotaChipDensity] = [.regular, .compact, .tight, .dense]

    private struct Case {
        let name: String
        let resets: Any?
        let left: String?
        let chip: [String: String]?
        let lines: [String]
    }

    private func loadTable() throws -> (now: Date, cases: [Case]) {
        let url = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent()           // …/platforms/macos/Tests
            .deletingLastPathComponent()           // …/platforms/macos
            .deletingLastPathComponent()           // …/platforms
            .deletingLastPathComponent()           // repo root
            .appendingPathComponent("platforms/web/snapshots/quotaBalanceCases.json")
        let file = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        let table = try XCTUnwrap(file["resets"] as? [String: Any])
        let cases = try XCTUnwrap(table["cases"] as? [[String: Any]]).map { raw in
            Case(name: try XCTUnwrap(raw["name"] as? String), resets: raw["resets"], left: raw["left"] as? String,
                 chip: raw["chip"] as? [String: String], lines: try XCTUnwrap(raw["lines"] as? [String]))
        }
        XCTAssertGreaterThanOrEqual(cases.count, 10, "a shortened table would make every loop below pass")
        return (Date(timeIntervalSince1970: try XCTUnwrap(table["now"] as? Double)), cases)
    }

    /// A Codex reading with one window, through the app's own decoder, from the bytes the
    /// daemon would send.
    private func reading(_ resets: Any?) throws -> RateLimitInfo {
        var wire: [String: Any] = [
            "provider": "openai", "attribution_quality": "confirmed", "confirmed_account_ref": "acct-1234abcd",
            "sampled_at": 1_900_000_000, "windows": [["used_percent": 40, "window_minutes": 300, "resets_at": 1_900_003_600]],
        ]
        wire["resets"] = resets
        return try JSONDecoder().decode(RateLimitInfo.self, from: JSONSerialization.data(withJSONObject: wire))
    }

    /// `line` with "<seconds>" for its dates, as `tooltipLines` gets them here.
    private func written(_ line: String, left: String?) -> String {
        line.replacingOccurrences(of: #"\{at:(\d+)\}"#, with: "<$1>", options: .regularExpression)
            .replacingOccurrences(of: #"\{first:(\d+)\}"#, with: left.map { "<$1> (\($0) left)" } ?? "<$1>",
                                  options: .regularExpression)
    }

    // MARK: - The shared cases

    func testTheSharedCases() throws {
        let (now, cases) = try loadTable()
        for c in cases {
            let resets = QuotaResets(try reading(c.resets), now: now)
            XCTAssertEqual(resets == nil, c.resets == nil, "\(c.name): unknown and none are not the same")
            for density in Self.densities {
                XCTAssertEqual(resets?.chipText(density), c.chip?[density.rawValue], "\(c.name), \(density.rawValue)")
            }
            XCTAssertEqual(resets?.left, c.left, "\(c.name): the mark")
            XCTAssertEqual(resets?.tooltipLines { "<\(Int($0.timeIntervalSince1970))>" } ?? [],
                           c.lines.map { written($0, left: c.left) }, c.name)
        }
    }

    /// The chip's whole tooltip has them, as its last lines.
    func testTheChipsTooltipEndsWithThem() throws {
        let (now, _) = try loadTable()
        func tooltip(_ resets: Any?) throws -> [String] {
            let sessions = [session("s1", try reading(resets), now: now)]
            let chip = try XCTUnwrap(SessionListView.quotaChipData(sessions: sessions, hiddenAccounts: [], now: now).first)
            return SessionListView.quotaTooltipLines(chip, providerSpend: 0, frame: .day, now: now, clock: { _ in "*" }, day: { _ in "then" })
        }
        let without = try tooltip(nil)
        XCTAssertEqual(try tooltip(["available": 1, "list": [["expires_at": 1_900_500_000]]]),
                       without + ["1 reset open · expires then", "Reset · expires then"])
        XCTAssertEqual(try tooltip(["available": 0]), without + ["No resets open"])
    }

    func testAnExpiryNamesItsDayInTheViewsOwnZoneAndLanguage() {
        let at = Date(timeIntervalSince1970: 1_900_000_000)  // 2030-03-17 17:46:40 UTC
        let text = { (zone: String, locale: String) in
            QuotaResetFormat.dayFormatter(timeZone: TimeZone(identifier: zone)!, locale: Locale(identifier: locale)).string(from: at)
        }
        XCTAssertTrue(text("UTC", "en_GB").contains("17 Mar"), text("UTC", "en_GB"))
        XCTAssertTrue(text("UTC", "en_GB").contains("17:46"), text("UTC", "en_GB"))
        XCTAssertTrue(text("Asia/Tokyo", "en_US").contains("Mar 18"), text("Asia/Tokyo", "en_US"))
    }

    // MARK: - The reading

    /// The app keeps readings it received; a field it drops on the way back out is gone.
    func testAReadingKeepsItsResets() throws {
        let given = try reading(["available": 2, "list": [["title": "Full reset", "expires_at": 1_900_100_000]], "sampled_at": 1_899_999_940])
        let back = try JSONDecoder().decode(RateLimitInfo.self, from: JSONEncoder().encode(given))
        XCTAssertEqual(back.resets, LimitResetsInfo(available: 2, list: [LimitResetInfo(title: "Full reset", expiresAt: 1_900_100_000)]))
    }

    /// A count that cannot be read is unknown, and the bars stay.
    func testResetsThatCannotBeReadCostNothingElse() throws {
        for nonsense: Any in [["available": "two"], ["list": []], [1, 2], "soon", NSNull()] {
            let got = try reading(nonsense)
            XCTAssertNil(got.resets, "\(nonsense)")
            XCTAssertEqual(got.windows.count, 1, "\(nonsense)")
        }
    }

    // MARK: - The line in the chip

    private func width(_ view: some View, offered: CGFloat) -> CGFloat {
        NSHostingController(rootView: view).sizeThatFits(in: CGSize(width: offered, height: 100)).width
    }

    /// The header has no width to spare with two chips and more (`QuotaChipLayoutTests`),
    /// so a usual line must fit under the narrowest row of bars. And it must not give way
    /// when the header offers less: with two chips it read "2…".
    func testTheLineFitsACrowdedHeaderUncut() throws {
        let (now, cases) = try loadTable()
        let window = RateLimitWindowInfo(usedPercent: 100, windowMinutes: 300, resetsAt: now.addingTimeInterval(3_600))
        let marked = try XCTUnwrap(cases.first { $0.left == "48h" })
        for density in [QuotaChipDensity.compact, .tight, .dense] {
            let row = width(QuotaWindowRow(window: window, density: density), offered: 1)
            let line = QuotaResetsLine(snapshot: try reading(marked.resets), density: density)
                .environment(\.formatNow, FormatNow(fixed: now))
            let whole = width(line, offered: 400)
            XCTAssertGreaterThan(whole, 10, "\(density): the line was not laid out")
            XCTAssertLessThanOrEqual(whole, row, "\(density): the line is wider than the narrowest row of bars")
            XCTAssertEqual(width(line, offered: 1), whole, "\(density): the line is cut when the header offers less")
        }
    }

    private func session(_ id: String, _ snapshot: RateLimitInfo, now: Date) -> SessionState {
        SessionState(
            id: id, state: .ready, model: "gpt", cwd: "/tmp",  // NOSONAR (swift:S1075) — test fixture value
            firstSeen: now, updatedAt: now,
            metrics: SessionMetrics(
                elapsedSeconds: 0, totalTokens: 0, modelName: "gpt", contextWindow: nil,
                contextUtilization: 0, pressureLevel: "safe", contextWindowUnknown: nil,
                estimatedCostUSD: 0, lastAssistantText: nil, tasks: nil, rateLimit: snapshot),
            adapter: "codex")
    }

    /// The popover's real header, as pixels.
    private func pixels(_ resets: Any?, now: Date) throws -> Data {
        let manager = SessionManager(defaults: InMemoryDefaults())
        manager.sessions = [session("s1", try reading(resets), now: now)]
        let panel = SessionListView()
            .environmentObject(manager)
            .environmentObject(GasTownProvider())
            // Sparkle's updater would arm a modal alert that hangs the run (#1530).
            .environmentObject(UpdateManager(startingUpdater: false))
        let host = PinnedSnapshotHost(panel, width: SessionListView.panelWidth, height: 120, now: now)
        return try XCTUnwrap(PinnedScaleSnapshot.rasterize(host.view, scale: 2).tiffRepresentation)
    }

    /// Without an answer, and with none open, the chip is the one it was. A reset draws
    /// its line, and the view's own clock decides the mark.
    func testWhatTheLineDraws() throws {
        let now = Date(timeIntervalSince1970: 1_900_000_000)
        let one: [String: Any] = ["available": 1, "list": [["expires_at": 1_900_000_000 + 49 * 3600]]]
        let plain = try pixels(nil, now: now)
        XCTAssertEqual(try pixels(["available": 0], now: now), plain, "none open draws something")
        let unmarked = try pixels(one, now: now)
        XCTAssertNotEqual(unmarked, plain, "the header does not draw an open reset")
        // Two hours later the 5-hour window has reset, which also changes the picture, so
        // the header without a mark is the one of the same moment.
        let later = now.addingTimeInterval(2 * 3600)
        let far: [String: Any] = ["available": 1, "list": [["expires_at": 1_900_000_000 + 99 * 3600]]]
        XCTAssertNotEqual(try pixels(one, now: later), try pixels(far, now: later), "the header does not draw the mark")
    }

    // MARK: - The "+N more" pill

    func testAHiddenChipIsNamedWithItsResets() throws {
        let (now, _) = try loadTable()
        let summary = { (resets: Any?) throws -> String in
            let chip = try XCTUnwrap(SessionListView.quotaChipData(sessions: [self.session("s1", try self.reading(resets), now: now)], hiddenAccounts: [], now: now).first)
            return SessionListView.quotaOverflowSummary(chip, now: now)
        }
        let without = try summary(nil)
        XCTAssertEqual(try summary(["available": 1, "list": [["expires_at": 1_900_007_200]]]), without + " · 1 reset · 2h left")
        XCTAssertEqual(try summary(["available": 0]), without)
    }
}
