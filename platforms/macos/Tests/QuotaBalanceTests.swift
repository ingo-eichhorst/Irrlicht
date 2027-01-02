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

    private func loadTable() throws -> [String: Any] {
        let url = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent()           // …/platforms/macos/Tests
            .deletingLastPathComponent()           // …/platforms/macos
            .deletingLastPathComponent()           // …/platforms
            .deletingLastPathComponent()           // repo root
            .appendingPathComponent("platforms/web/snapshots/quotaBalanceCases.json")
        return try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
    }

    private func loadCases() throws -> [Case] {
        try XCTUnwrap(loadTable()["cases"] as? [[String: Any]]).map { raw in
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
        return session(try JSONDecoder().decode(RateLimitInfo.self, from: wire),
                       cost: try XCTUnwrap(reading["cost"] as? Double), id: try XCTUnwrap(reading["session"] as? String),
                       adapter: reading["adapter"] as? String ?? "claude-code")
    }

    private func session(_ rateLimit: RateLimitInfo, cost: Double, id: String = "s1",
                         adapter: String = "claude-code") -> SessionState {
        SessionState(
            id: id, state: .ready, model: "claude-sonnet",
            cwd: "/tmp",  // NOSONAR (swift:S1075) — test fixture value, not a real endpoint
            firstSeen: now, updatedAt: now,
            metrics: SessionMetrics(
                elapsedSeconds: 0, totalTokens: 0, modelName: "claude-sonnet", contextWindow: nil,
                contextUtilization: 0, pressureLevel: "safe", contextWindowUnknown: nil,
                estimatedCostUSD: cost, lastAssistantText: nil, tasks: nil, rateLimit: rateLimit),
            adapter: adapter)
    }

    private func chips(_ c: Case) -> [SessionListView.QuotaWidgetData] {
        SessionListView.quotaChipData(sessions: c.sessions, hiddenAccounts: [], now: now)
    }

    /// Vacuity guard: a truncated table would make every loop below pass.
    func testTheTableHoldsTheCasesTheClientsOweAnAnswerFor() throws {
        let names = Set(try loadCases().map(\.name))
        for wanted in ["CNY with components", "USD", "a credit unit that is not a currency", "zero", "unknown",
                       "unlimited", "missing", "two keys of one provider", "OpenRouter key limit", "OpenRouter budget",
                       "OpenRouter credits", "OpenRouter credits below zero", "a failed refresh keeps the last amount"] {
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

    private func tooltip(_ chip: SessionListView.QuotaWidgetData, providerSpend: Double = 0) -> [String] {
        SessionListView.quotaTooltipLines(chip, providerSpend: providerSpend, frame: .day, now: now, clock: { _ in "*" }, day: { _ in "*" })
    }

    func testTheTooltip() throws {
        for c in try loadCases() {
            for (chip, want) in zip(chips(c), c.chips) {
                XCTAssertEqual(tooltip(chip), want.tooltip.map { $0.replacingOccurrences(of: "{frame}", with: " / day") }, c.name)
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
                let overflow = SessionListView.quotaOverflowSummary(live[i], now: now)
                XCTAssertTrue(overflow.hasPrefix(label + ": "), "\(c.name): \(overflow)")
                // The line has room for the whole amount, so it carries the
                // unit also where the chip puts it on a second line.
                if want.body != nil {
                    let left = try XCTUnwrap(want.tooltip.first { $0.hasPrefix("Left to spend: ") })
                    XCTAssertEqual(overflow, "\(label): " + left.dropFirst("Left to spend: ".count), c.name)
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

    // MARK: - red-first: a failed retrieval says so

    /// The popover decoded `retrieval_failure` and showed it nowhere. Every kind
    /// of reading carries the note, a window quota included, and nothing else in
    /// its tooltip changes. An API key's note is worded for a reading that may be
    /// old or only half refreshed; the others keep the dashboard's older words.
    func testAFailedRetrievalAddsItsNoteToEveryKindOfReading() throws {
        let failures = try XCTUnwrap(loadTable()["failures"] as? [[String: String]])
        XCTAssertGreaterThanOrEqual(failures.count, 6, "quotaBalanceCases.json lost its failures")
        let balance = try XCTUnwrap(loadCases().first { $0.name == "CNY with components" }).sessions[0]
        let reading = try XCTUnwrap(balance.metrics?.rateLimit)
        let window = RateLimitWindowInfo(usedPercent: 40, windowMinutes: 300, resetsAt: now.addingTimeInterval(3_600))
        // Its window has reset while the refresh kept failing, so it is stale too.
        let expired = RateLimitWindowInfo(usedPercent: 40, windowMinutes: 300, resetsAt: now.addingTimeInterval(-60))
        func lines(windows: [RateLimitWindowInfo], scope: String?, failure: String?) throws -> [String] {
            let snapshot = RateLimitInfo(windows: windows, credits: reading.credits, sampledAt: now, provider: "openai",
                                         attributionQuality: "confirmed", retrievalFailure: failure,
                                         quotaScope: scope, quotaID: scope.map { _ in "9c41e07a52d3b8f6" })
            return tooltip(try XCTUnwrap(SessionListView.quotaChipData(
                sessions: [session(snapshot, cost: 3)], hiddenAccounts: [], now: now).first))
        }
        for (windows, scope) in [([window], nil), ([expired], nil), ([], nil), ([], "account"), ([], "api_key")] as [([RateLimitWindowInfo], String?)] {
            let without = try lines(windows: windows, scope: scope, failure: nil)
            XCTAssertEqual(try lines(windows: windows, scope: scope, failure: ""), without)
            for failure in failures {
                let word = try XCTUnwrap(failure["retrieval_failure"])
                let got = try lines(windows: windows, scope: scope, failure: word)
                XCTAssertEqual(got.filter { !without.contains($0) }, [try XCTUnwrap(failure[scope == "api_key" ? "key_line" : "line"])],
                               "\(word), \(windows.count) windows, \(scope ?? "no") scope")
                XCTAssertEqual(got.filter { without.contains($0) }, without, word)
            }
        }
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
    private func header(_ credits: CreditsInfo, failure: String? = nil) throws -> Data {
        try header(RateLimitInfo(windows: [], credits: credits, sampledAt: now, provider: "deepseek",
                                 attributionQuality: "confirmed", retrievalFailure: failure,
                                 quotaScope: "api_key", quotaID: "9c41e07a52d3b8f6"))
    }

    private func header(_ snapshot: RateLimitInfo) throws -> Data {
        let manager = SessionManager(defaults: InMemoryDefaults())
        manager.sessions = [session(snapshot, cost: 1)]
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

    /// Red-first: the popover drew a reading whose refresh keeps failing at full
    /// strength, for as long as it failed. It holds for a window quota too.
    func testAFailedReadingIsDrawnDimmer() throws {
        let credits = CreditsInfo(hasCredits: true, unlimited: nil, balance: 110, balanceObserved: true, currency: "CNY")
        XCTAssertNotEqual(try header(credits, failure: "http_status"), try header(credits), "a failed balance is not dimmed")
        func windows(_ failure: String?, resetsIn: TimeInterval = 3_600) -> RateLimitInfo {
            RateLimitInfo(windows: [RateLimitWindowInfo(usedPercent: 40, windowMinutes: 300, resetsAt: now.addingTimeInterval(resetsIn))],
                          sampledAt: now, provider: "anthropic", attributionQuality: "confirmed", retrievalFailure: failure)
        }
        XCTAssertNotEqual(try header(windows("http_status")), try header(windows(nil)), "failed windows are not dimmed")
        // A window that has reset is stale. When its refresh failed too, the
        // failure decides the strength, as on the dashboard.
        XCTAssertNotEqual(try header(windows("http_status", resetsIn: -60)), try header(windows(nil, resetsIn: -60)),
                          "a stale failed chip is drawn as merely stale")
        // Lock: an empty failure word draws as none.
        XCTAssertEqual(try header(windows("")), try header(windows(nil)))
        XCTAssertEqual(QuotaStaleDimmed<EmptyView>.failedOpacity, try XCTUnwrap(loadTable()["failed_opacity"] as? Double))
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
        XCTAssertEqual(["deepseek", "kimi", "minimax", "openrouter", "anthropic"].map(RateLimitInfo.providerDisplayName),
                       ["DeepSeek", "Kimi Code", "MiniMax", "OpenRouter", "Anthropic"])
        XCTAssertEqual(["deepseek", "kimi", "minimax", "openrouter", "zai"].map(SettingsView.quotaProviderLabel),
                       ["DeepSeek", "Kimi Code", "MiniMax", "OpenRouter", "zai"], "a provider with no entry keeps its raw key, as before")
        XCTAssertEqual(SettingsView.quotaProviderLabel("google"), "Antigravity", "named by its product, like Claude and Muse")
        XCTAssertNotNil(ProviderIconRegistry.image(forKey: "deepseek"))
        XCTAssertNotNil(ProviderIconRegistry.image(forKey: "openrouter"))
    }

    /// A product that is already a name keeps its own capitals; an identifier is
    /// still title-cased, as it was before OpenRouter's products (#2009).
    func testAProductSpelledAsANameIsShownUnchanged() {
        func label(_ product: String) -> String? {
            RateLimitInfo(windows: [], sampledAt: now, product: product).productLabel
        }
        XCTAssertEqual(["OpenRouter key limit", "OpenRouter budget", "OpenRouter credits", "GLM Coding Plan"].map(label),
                       ["OpenRouter key limit", "OpenRouter budget", "OpenRouter credits", "GLM Coding Plan"])
        XCTAssertEqual(["mistral-vibe", "claude_free", "Muse Code Everyday Usage"].map(label),
                       ["Mistral-Vibe", "Claude Free", "Muse Code Everyday Usage"])
    }

    // MARK: - The plan a chip names (#2011)

    private struct TierCase {
        let name: String
        let info: RateLimitInfo
        let label: String?
        let was: String?
    }

    private func loadTierCases() throws -> [TierCase] {
        try XCTUnwrap(loadTable()["tier_labels"] as? [[String: Any]]).map { raw in
            var reading = try XCTUnwrap(raw["rate_limit"] as? [String: Any])
            reading["windows"] = [[String: Any]]()
            reading["sampled_at"] = 1_900_000_000
            let wire = try JSONSerialization.data(withJSONObject: reading)
            return TierCase(name: try XCTUnwrap(raw["name"] as? String),
                            info: try JSONDecoder().decode(RateLimitInfo.self, from: wire),
                            label: raw["label"] as? String, was: raw["was"] as? String)
        }
    }

    /// Red-first (#2011): "pro" and "max" named Claude's plans, and "plus"
    /// ChatGPT's, on every provider's chip.
    func testAPlanIsNamedByTheProviderThatSellsIt() throws {
        let cases = try loadTierCases()
        XCTAssertGreaterThanOrEqual(cases.filter { $0.was != nil }.count, 8, "the table lost its red-first rows")
        for c in cases {
            XCTAssertEqual(c.info.tierLabel, c.label, c.name)
        }
    }

    /// The History view labels a plan by `planTypeLabel` alone, so that one may
    /// not name another provider's plan either.
    func testTheHistoryViewsPlanLabelNeverNamesAnotherProvidersPlan() throws {
        for c in try loadTierCases() {
            guard let was = c.was else { continue }
            XCTAssertNotNil(c.info.planTypeLabel, c.name)
            XCTAssertNotEqual(c.info.planTypeLabel, was, c.name)
        }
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
            return try XCTUnwrap(SessionListView.quotaChipData(
                sessions: [session(snapshot, cost: 3, adapter: "codex")], hiddenAccounts: [], now: now).first)
        }
        let windows = try chip([window], planType: "plus", ref: "acct-1234abcd")
        XCTAssertEqual(windows.mode, .subscription)
        XCTAssertEqual(tooltip(windows), ["ChatGPT Plus", "Account …abcd", "5h: 40% used · 40pt under pace · resets in 1h 0m",
                                          "Forecast: won't hit cap this window"])
        XCTAssertEqual(SessionListView.quotaOverflowSummary(windows, now: now), "ChatGPT Plus: 40%")

        let codex = try chip([], planType: nil, ref: nil)
        XCTAssertEqual(codex.mode, .usage)
        XCTAssertNil(QuotaBalance.bodyLines(codex.snapshot, density: .regular), "the spend body stays")
        XCTAssertEqual(tooltip(codex, providerSpend: 9),
                       ["Account unconfirmed", "$3.00 · cumulative spend across active sessions", "Credits balance: $42.50"])
        XCTAssertEqual(SessionListView.quotaOverflowSummary(codex, now: now), "Openai: $3.00")
    }

    // MARK: - Lock: the menu bar draws windows only

    /// Passes with and without #2009: a balance has no window for the icon.
    func testAKeyIsNotOfferedToTheMenuBar() throws {
        for c in try loadCases() {
            XCTAssertEqual(SettingsView.quotaProviderKeys(in: c.sessions), [], c.name)
        }
    }
}
