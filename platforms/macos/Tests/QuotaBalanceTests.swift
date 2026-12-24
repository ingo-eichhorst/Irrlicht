import SwiftUI
import XCTest
@testable import Irrlicht

/// A prepaid balance in the popover (#2009): the chip shows it in its own
/// unit, one chip per API key, and observed / zero / unknown / unlimited /
/// missing stay apart.
///
/// The cases are `platforms/web/snapshots/quotaBalanceCases.json`, which the
/// dashboard's `quotaBalance.test.js` and the Claude Code panel's
/// `quota.parity.test.js` read too, so no client can be changed alone.
@MainActor
final class QuotaBalanceTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_900_000_100)

    // MARK: - The shared table

    private struct ExpectedChip {
        let key: String
        let label: String?
        let body: [String: [String]]?
        let tooltip: [String]
    }

    private struct Case {
        let name: String
        let sessions: [SessionState]
        let chips: [ExpectedChip]
    }

    private func loadCases() throws -> [Case] {
        let url = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent()           // …/platforms/macos/Tests
            .deletingLastPathComponent()           // …/platforms/macos
            .deletingLastPathComponent()           // …/platforms
            .deletingLastPathComponent()           // repo root
            .appendingPathComponent("platforms/web/snapshots/quotaBalanceCases.json")
        let root = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        return try XCTUnwrap(root["cases"] as? [[String: Any]]).map { raw in
            let readings = try XCTUnwrap(raw["readings"] as? [[String: Any]])
            return Case(
                name: try XCTUnwrap(raw["name"] as? String),
                sessions: try readings.map(session(from:)),
                chips: try XCTUnwrap(raw["chips"] as? [[String: Any]]).map { chip in
                    ExpectedChip(key: try XCTUnwrap(chip["key"] as? String),
                                 label: chip["label"] as? String,
                                 body: chip["body"] as? [String: [String]],
                                 tooltip: try XCTUnwrap(chip["tooltip"] as? [String]))
                })
        }
    }

    /// The reading goes through the app's own decoder, from the bytes the
    /// daemon would send.
    private func session(from reading: [String: Any]) throws -> SessionState {
        let wire = try JSONSerialization.data(withJSONObject: XCTUnwrap(reading["rate_limit"]))
        return SessionState(
            id: try XCTUnwrap(reading["session"] as? String), state: .ready, model: "claude-sonnet",
            cwd: "/tmp",  // NOSONAR (swift:S1075) — test fixture value, not a real endpoint
            firstSeen: now, updatedAt: now,
            metrics: SessionMetrics(
                elapsedSeconds: 0, totalTokens: 0, modelName: "claude-sonnet", contextWindow: nil,
                contextUtilization: 0, pressureLevel: "safe", contextWindowUnknown: nil,
                estimatedCostUSD: try XCTUnwrap(reading["cost"] as? Double), lastAssistantText: nil, tasks: nil,
                rateLimit: try JSONDecoder().decode(RateLimitInfo.self, from: wire)),
            adapter: reading["adapter"] as? String ?? "claude-code")
    }

    private func chips(_ c: Case) -> [SessionListView.QuotaWidgetData] {
        SessionListView.quotaChipData(sessions: c.sessions, hiddenAccounts: [], now: now)
    }

    /// Vacuity guard: a truncated table would make every loop below pass.
    func testTheTableHoldsTheCasesTheClientsOweAnAnswerFor() throws {
        let names = Set(try loadCases().map(\.name))
        for wanted in ["CNY with components", "USD", "a credit unit that is not a currency", "zero", "unknown",
                       "unlimited", "missing", "two keys of one provider"] {
            XCTAssertTrue(names.contains(wanted), "quotaBalanceCases.json lost the case \"\(wanted)\"")
        }
    }

    // MARK: - The table, chip by chip

    /// Red-first: every key of one provider shared the "unconfirmed" bucket.
    func testEachKeyHasItsOwnChip() throws {
        for c in try loadCases() {
            XCTAssertEqual(chips(c).map(\.id), c.chips.map(\.key), c.name)
        }
    }

    func testTheBodyAtEveryDensity() throws {
        for c in try loadCases() {
            for (chip, want) in zip(chips(c), c.chips) {
                XCTAssertEqual(chip.mode, .usage, "\(c.name): every case is a usage chip")
                for density in [QuotaChipDensity.regular, .compact, .tight, .dense] {
                    let got = QuotaBalance.bodyLines(chip.snapshot, density: density).map { [$0.headline, $0.sublabel] }
                    XCTAssertEqual(got, want.body?[density.rawValue], "\(c.name), \(density.rawValue)")
                }
            }
        }
    }

    /// The whole tooltip of a usage chip that is not stale, which none of these
    /// is: `quotaTooltip` joins these two lists and adds nothing between them.
    func testTheTooltip() throws {
        for c in try loadCases() {
            for (chip, want) in zip(chips(c), c.chips) {
                let got = SessionListView.quotaTooltipHeading(chip)
                    + SessionListView.usageTooltipLines(chip, providerSpend: 0, frame: .day)
                XCTAssertEqual(got, want.tooltip.map { $0.replacingOccurrences(of: "{frame}", with: " / day") }, c.name)
            }
        }
    }

    func testTheSettingsRowAndTheOverflowLineNameTheKey() throws {
        for c in try loadCases() {
            let live = chips(c)
            let rows = SettingsView.quotaAccountRows(live: live, hidden: [:])
            for (i, want) in c.chips.enumerated() {
                guard let label = want.label else { continue }
                XCTAssertEqual(rows[i].label, label, c.name)
                let overflow = SessionListView.quotaOverflowSummary(live[i])
                XCTAssertTrue(overflow.hasPrefix(label + ": "), "\(c.name): \(overflow)")
                // The line has room for the whole amount, so it carries the
                // unit also where the chip puts it on a second line.
                if want.body != nil {
                    let credits = try XCTUnwrap(want.tooltip.first { $0.hasPrefix("Credits balance: ") })
                    XCTAssertEqual(overflow, "\(label): " + credits.dropFirst("Credits balance: ".count), c.name)
                }
            }
        }
    }

    // MARK: - red-first: unknown is not missing

    func testABalanceTheProviderDidNotReportSaysSo() {
        let unknown = CreditsInfo(hasCredits: false, unlimited: nil, balance: nil, balanceObserved: nil, currency: nil)
        XCTAssertEqual(SessionListView.usageCreditsLine(unknown), "Credits balance: not reported")
        XCTAssertNil(SessionListView.usageCreditsLine(nil))
    }

    // MARK: - Decoding

    func testEveryFieldOfTheReadingSurvivesDecodingAndEncoding() throws {
        let c = try XCTUnwrap(loadCases().first { $0.name == "CNY with components" })
        let snapshot = try XCTUnwrap(c.sessions[0].metrics?.rateLimit)
        let credits = try XCTUnwrap(snapshot.credits)
        XCTAssertEqual([credits.balance, credits.total, credits.granted, credits.toppedUp], [110, 110, 10, 100])
        XCTAssertEqual(credits.currency, "CNY")
        XCTAssertEqual(credits.balanceObserved, true)
        XCTAssertEqual(snapshot.quotaScope, "api_key")
        XCTAssertEqual(snapshot.quotaID, "9c41e07a52d3b8f6")
        XCTAssertEqual(try JSONDecoder().decode(RateLimitInfo.self, from: JSONEncoder().encode(snapshot)), snapshot)
    }

    // MARK: - Amounts

    /// The same inputs and answers as quotaBalance.test.js "a shortened amount
    /// never shows more money than there is".
    func testAShortenedAmountNeverShowsMoreMoneyThanThereIs() {
        let got = [0.004, 9.99, 99.99, 199.99, 99999.99, 999999.99, 1999999, 2.5e9, -0.5, -12.5, -45678]
            .map { QuotaBalance.shortAmount($0, limit: QuotaChipDensity.dense.balanceCharacters) }
        XCTAssertEqual(got, ["0.00", "9.99", "99.99", "199", "99999", "999K", "1.9M", "2.5B", "-0.50", "-13", "-46K"])
        // Past Int.max, where an Int conversion would trap.
        XCTAssertEqual(QuotaBalance.shortAmount(1e20, limit: 5), "100000000000B")
    }

    // MARK: - The drawn chip

    /// The popover's real header, as pixels. A balance and its unit reach the
    /// chip only if two readings that differ in nothing else draw differently.
    private func header(_ credits: CreditsInfo) throws -> Data {
        let snapshot = RateLimitInfo(windows: [], credits: credits, sampledAt: now, provider: "deepseek",
                                     attributionQuality: "confirmed", quotaScope: "api_key", quotaID: "9c41e07a52d3b8f6")
        let manager = SessionManager(defaults: InMemoryDefaults())
        manager.sessions = [SessionState(
            id: "s1", state: .ready, model: "claude-sonnet",
            cwd: "/tmp",  // NOSONAR (swift:S1075) — test fixture value, not a real endpoint
            firstSeen: now, updatedAt: now,
            metrics: SessionMetrics(
                elapsedSeconds: 0, totalTokens: 0, modelName: "claude-sonnet", contextWindow: nil,
                contextUtilization: 0, pressureLevel: "safe", contextWindowUnknown: nil, estimatedCostUSD: 1,
                lastAssistantText: nil, tasks: nil, rateLimit: snapshot),
            adapter: "claude-code")]
        let panel = SessionListView()
            .environmentObject(manager)
            .environmentObject(GasTownProvider())
            // Sparkle's updater would arm a modal alert that hangs the run (#1530).
            .environmentObject(UpdateManager(startingUpdater: false))
        let host = PinnedSnapshotHost(panel, width: SessionListView.panelWidth, height: 120, now: now)
        return try XCTUnwrap(PinnedScaleSnapshot.rasterize(host.view, scale: 2).tiffRepresentation)
    }

    func testTheChipDrawsTheBalanceAndItsUnit() throws {
        func credits(_ balance: Double?, _ currency: String?, total: Double? = nil) -> CreditsInfo {
            CreditsInfo(hasCredits: true, unlimited: nil, balance: balance, balanceObserved: balance != nil,
                        currency: currency, total: total)
        }
        let drawn = try header(credits(110, "CNY"))
        // Control: a field no surface draws changes no pixel, so a difference
        // below comes from the field that differs.
        XCTAssertEqual(try header(credits(110, "CNY", total: 7)), drawn, "the render is not steady")
        XCTAssertNotEqual(try header(credits(120, "CNY")), drawn, "the chip does not draw the balance")
        XCTAssertNotEqual(try header(credits(110, "EUR")), drawn, "the chip does not draw the unit")
        // An unobserved balance keeps the spend body, whatever the unit says.
        XCTAssertEqual(try header(credits(nil, "CNY")), try header(credits(nil, "EUR")))
    }

    /// Offered almost no width, a balance still takes all of its own: the
    /// amount and the unit are never cut off.
    func testABalanceNeverGivesItsWidthBack() {
        for lines in [QuotaBalance.BodyLines(headline: "99999", sublabel: "CNY"), .init(headline: "7", sublabel: "credits")] {
            let body = QuotaBalanceBody(lines: lines, density: .dense)
            let narrowest = NSHostingController(rootView: body).sizeThatFits(in: CGSize(width: 1, height: 100)).width
            XCTAssertGreaterThan(narrowest, 25, "\(lines): the body was not measured")
            XCTAssertEqual(narrowest, idealWidth(body), accuracy: 1, "\(lines) gave width back")
        }
    }

    // MARK: - Fit

    private func idealWidth(_ view: some View) -> CGFloat {
        PinnedSnapshotHost(view, width: 600, height: 100).view.fittingSize.width
    }

    /// The widest text each tier can produce, in every chip of the tier at
    /// once. 276pt is the budget `QuotaChipLayoutTests` prints ("narrowest … of
    /// a 276.0pt budget"), whose estimate of the header controls is private to
    /// that suite.
    func testARowOfBalancesFitsTheHeaderBudget() {
        let budget: CGFloat = 276
        for count in 1...7 {
            let layout = QuotaChipLayout.forChipCount(count)
            let d = layout.density
            let widest = String(repeating: "8", count: d.balanceCharacters)
            // "credits" over the dense amount is the longest unit that holds
            // its width; elsewhere the second line is shorter than the first.
            let body = QuotaBalanceBody(lines: .init(headline: widest, sublabel: "credits"), density: d)
            var width = CGFloat(layout.visibleCount) * (14 + d.iconSpacing + idealWidth(body))
                + CGFloat(layout.visibleCount - 1) * d.chipSpacing
            if layout.overflowCount > 0 {
                width += d.chipSpacing + idealWidth(QuotaOverflowPill(hiddenCount: layout.overflowCount))
            }
            print("balance strip, \(count) keys: \(width)pt of a \(budget)pt budget")
            XCTAssertGreaterThan(idealWidth(body), 25, "\(count) keys: the body was not measured")
            XCTAssertLessThanOrEqual(width, budget, "\(count) keys overrun the header")
        }
    }

    // MARK: - Hiding a key

    private let deadKey = "deepseek|api_key:000000dead"
    private let idleAccount = "anthropic|acct-1234"

    /// Red-first: before #2009 every hidden key without a live chip got a
    /// "no data" row, which for an API key would never go away.
    func testAHiddenKeyThatStoppedReportingGetsNoRowButAnAccountDoes() throws {
        let c = try XCTUnwrap(loadCases().first { $0.name == "two keys of one provider" })
        let live = chips(c)
        let rows = SettingsView.quotaAccountRows(live: live, hidden: [live[0].id: "", deadKey: "", idleAccount: "Max"])
        XCTAssertEqual(rows.map(\.key), [idleAccount, live[0].id, live[1].id])
        XCTAssertEqual(rows.map(\.isHidden), [true, true, false])
    }

    /// Hiding a key that went idle while Settings was open is still remembered.
    func testTheToggledKeyIsKeptEvenWhenItJustWentIdle() {
        let row = SettingsView.QuotaAccountRow(key: deadKey, tierLabel: "", hasLiveData: true, isHidden: false)
        XCTAssertEqual(HiddenQuotaAccounts.decode(
            SettingsView.settingQuotaAccount(row, shown: false, listed: [], in: "")), [deadKey: ""])
    }

    func testAToggleDropsTheKeysNoRowListsAndNothingElse() throws {
        let c = try XCTUnwrap(loadCases().first { $0.name == "two keys of one provider" })
        let live = chips(c)
        let raw = HiddenQuotaAccounts.encode([deadKey: "", idleAccount: "Max"])
        let rows = SettingsView.quotaAccountRows(live: live, hidden: HiddenQuotaAccounts.decode(raw))
        let row = try XCTUnwrap(rows.first { $0.key == live[0].id })
        let stored = HiddenQuotaAccounts.decode(
            SettingsView.settingQuotaAccount(row, shown: false, listed: Set(rows.map(\.key)), in: raw))
        XCTAssertEqual(stored, [live[0].id: "", idleAccount: "Max"])
        let shown = SessionListView.quotaChipData(sessions: c.sessions, hiddenAccounts: Set(stored.keys), now: now)
        XCTAssertEqual(shown.map(\.id), [live[1].id], "hiding one key must leave the other's chip")
    }

    func testTheHelpTextMentionsAKeyOnlyWhenThereIsOne() throws {
        let c = try XCTUnwrap(loadCases().first { $0.name == "USD" })
        let sentence = "A hidden API key shows again after the Irrlicht daemon restarts."
        XCTAssertTrue(SettingsView.quotaAccountsInfo(SettingsView.quotaAccountRows(live: chips(c), hidden: [:]))
            .hasSuffix(sentence))
        XCTAssertFalse(SettingsView.quotaAccountsInfo(SettingsView.quotaAccountRows(live: [], hidden: [idleAccount: ""]))
            .contains(sentence))
    }

    // MARK: - Names and marks

    func testAProviderSpelledUnlikeItsKeyGetsItsOwnNameAndMark() {
        XCTAssertEqual(["deepseek", "openrouter", "anthropic"].map(RateLimitInfo.providerDisplayName),
                       ["DeepSeek", "OpenRouter", "Anthropic"])
        XCTAssertEqual(["deepseek", "openrouter", "zai"].map(SettingsView.quotaProviderLabel),
                       ["DeepSeek", "OpenRouter", "zai"], "a provider with no entry keeps its raw key, as before")
        XCTAssertNotNil(ProviderIconRegistry.image(forKey: "deepseek"))
        XCTAssertNotNil(ProviderIconRegistry.image(forKey: "openrouter"))
    }

    // MARK: - Locks: the chips that were there before

    /// The two chips #2009 must not touch keep their heading, their body and
    /// their tooltip lines. Passes by construction; the web's copy also pins
    /// the markup main renders.
    func testTheWindowChipAndTheCodexCreditsChipAreUnchanged() throws {
        let credits = CreditsInfo(hasCredits: true, unlimited: nil, balance: 42.5, balanceObserved: nil, currency: nil)
        let window = RateLimitWindowInfo(usedPercent: 40, windowMinutes: 300, resetsAt: now.addingTimeInterval(3_600))
        func chip(_ windows: [RateLimitWindowInfo], planType: String?, ref: String?) throws -> SessionListView.QuotaWidgetData {
            let snapshot = RateLimitInfo(windows: windows, planType: planType, credits: credits, sampledAt: now,
                                         provider: "openai", attributionQuality: "confirmed", confirmedAccountRef: ref)
            let base = try XCTUnwrap(loadCases().first).sessions[0]
            let session = SessionState(
                id: "s1", state: .ready, model: base.model, cwd: base.cwd, firstSeen: now, updatedAt: now,
                metrics: SessionMetrics(
                    elapsedSeconds: 0, totalTokens: 0, modelName: "gpt", contextWindow: nil, contextUtilization: 0,
                    pressureLevel: "safe", contextWindowUnknown: nil, estimatedCostUSD: 3, lastAssistantText: nil,
                    tasks: nil, rateLimit: snapshot),
                adapter: "codex")
            return try XCTUnwrap(SessionListView.quotaChipData(sessions: [session], hiddenAccounts: [], now: now).first)
        }
        let windows = try chip([window], planType: "plus", ref: "acct-1234abcd")
        XCTAssertEqual(windows.mode, .subscription)
        XCTAssertEqual(SessionListView.quotaTooltipHeading(windows), ["ChatGPT Plus", "Account …abcd"])
        XCTAssertEqual(SessionListView.quotaOverflowSummary(windows), "ChatGPT Plus: 40%")

        let codex = try chip([], planType: nil, ref: nil)
        XCTAssertEqual(codex.mode, .usage)
        XCTAssertNil(QuotaBalance.bodyLines(codex.snapshot, density: .regular), "the spend body stays")
        XCTAssertEqual(SessionListView.quotaTooltipHeading(codex), ["Account unconfirmed"])
        XCTAssertEqual(SessionListView.usageTooltipLines(codex, providerSpend: 9, frame: .day),
                       ["$3.00 · cumulative spend across active sessions", "Credits balance: $42.50"])
        XCTAssertEqual(SessionListView.quotaOverflowSummary(codex), "Openai: $3.00")
    }

    // MARK: - Lock: the menu bar draws windows only

    /// Passes with and without #2009: a balance has no window for the icon.
    func testAKeyIsNotOfferedToTheMenuBar() throws {
        for c in try loadCases() {
            XCTAssertEqual(SettingsView.quotaProviderKeys(in: c.sessions), [], c.name)
        }
    }
}
