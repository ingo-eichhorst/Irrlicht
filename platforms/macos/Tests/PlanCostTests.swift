import SwiftUI
import XCTest
@testable import Irrlicht

/// The cost of a session on a subscription (#2369): which of the daemon's two
/// figures is shown, and what its tooltip says.
///
/// The cases are `platforms/web/snapshots/planCostCases.json`, which the
/// dashboard's `planCost.test.js` reads too, so neither client can be changed
/// alone.
@MainActor
final class PlanCostTests: XCTestCase {

    // MARK: - The shared cases

    private struct Table: Decodable {
        struct SessionCase: Decodable {
            let name: String, basis: String, note: String
            let apiUSD: Double, usd: Double
            let planUsage: PlanUsageInfo?
            let isShare: Bool
            let text: String?

            enum CodingKeys: String, CodingKey {
                case name, basis, note, usd, text
                case apiUSD = "api_usd", planUsage = "plan_usage", isShare = "is_share"
            }
        }
        struct TotalCase: Decodable {
            let name: String, basis: String, note: String
            let apiUSD: Double, usd: Double
            let planUSD: Double?
            let isShare: Bool
            let text: String?

            enum CodingKeys: String, CodingKey {
                case name, basis, note, usd, text
                case apiUSD = "api_usd", planUSD = "plan_usd", isShare = "is_share"
            }
        }
        struct PriceCase: Decodable {
            let text: String
            let entry: PlanCost.PriceEntry

            enum CodingKeys: String, CodingKey { case text, usd }

            init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                text = try c.decode(String.self, forKey: .text)
                if try c.decodeNil(forKey: .usd) {
                    entry = .remove
                } else if let usd = try? c.decode(Double.self, forKey: .usd) {
                    entry = .amount(usd)
                } else {
                    XCTAssertEqual(try c.decode(String.self, forKey: .usd), "invalid")
                    entry = .invalid
                }
            }
        }
        struct AccountCase: Decodable {
            let provider: String, accountRef: String, product: String, label: String

            enum CodingKeys: String, CodingKey {
                case provider, product, label
                case accountRef = "account_ref"
            }
        }

        let texts: [String: String]
        let sessions: [SessionCase]
        let totals: [TotalCase]
        let prices: [PriceCase]
        let accounts: [AccountCase]
    }

    private func table() throws -> Table {
        let url = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent()           // …/platforms/macos/Tests
            .deletingLastPathComponent()           // …/platforms/macos
            .deletingLastPathComponent()           // …/platforms
            .appendingPathComponent("web/snapshots/planCostCases.json")
        let table = try JSONDecoder().decode(Table.self, from: Data(contentsOf: url))
        for count in [table.sessions.count, table.totals.count, table.prices.count, table.accounts.count] {
            XCTAssertGreaterThan(count, 2, "planCostCases.json lost its cases")
        }
        return table
    }

    func testSessionsShowTheSharedFigures() throws {
        for c in try table().sessions {
            XCTAssertEqual(PlanCost.session(apiUSD: c.apiUSD, usage: c.planUsage, basis: try XCTUnwrap(.init(rawValue: c.basis))),
                           PlanCost.Figure(usd: c.usd, isShare: c.isShare, note: c.note), c.name)
            if c.isShare { XCTAssertEqual(PlanCost.cellText(c.usd), c.text, c.name) }
        }
    }

    func testTotalsShowTheSharedFigures() throws {
        for c in try table().totals {
            let figure = PlanCost.total(apiUSD: c.apiUSD, planUSD: c.planUSD, basis: try XCTUnwrap(.init(rawValue: c.basis)))
            XCTAssertEqual(figure, PlanCost.Figure(usd: c.usd, isShare: c.isShare, note: c.note), c.name)
            if c.isShare { XCTAssertEqual(PlanCost.groupText(figure), c.text, c.name) }
        }
    }

    func testPricesAreReadAlike() throws {
        for c in try table().prices {
            XCTAssertEqual(PlanCost.parsePrice(c.text), c.entry, "\"\(c.text)\"")
        }
    }

    func testTypingTheSavedPriceBackClearsTheErrorLine() {
        var field = PlanCost.PriceField(draft: "a hundred", saved: "100")
        XCTAssertEqual(field.textToSave(), "a hundred")
        field.problem = PlanCost.Text.invalid
        field.draft = "100"
        XCTAssertNil(field.textToSave())
        XCTAssertNil(field.problem)
    }

    func testAccountsAreNamedAlike() throws {
        for c in try table().accounts {
            XCTAssertEqual(PlanCost.accountLabel(provider: c.provider, accountRef: c.accountRef, product: c.product), c.label)
        }
    }

    func testSettingsUsesTheSharedWords() throws {
        XCTAssertEqual(try table().texts, [
            "title": PlanCost.Text.title, "hint": PlanCost.Text.hint,
            "plan": PlanCost.Basis.plan.label, "api": PlanCost.Basis.api.label,
            "placeholder": PlanCost.Text.placeholder, "noAccounts": PlanCost.Text.noAccounts,
            "unavailable": PlanCost.Text.unavailable, "invalid": PlanCost.Text.invalid,
            "refused": PlanCost.Text.refused, "failed": PlanCost.Text.failed,
        ])
    }

    // MARK: - The wire

    private let sessionJSON = """
    {"session_id":"s1","state":"ready","project_name":"alpha","first_seen":1,"updated_at":2,
     "metrics":{"total_tokens":1000,"context_window":200000,"context_utilization_percentage":10,"estimated_cost_usd":12.34},
     "plan_usage":{"provider":"anthropic","account_ref":"acct-1234abcd","month_share":0.01,"days":[{"day":"2026-12-31","share":0.01}],"uncovered_usd":0.25,"cost_usd":1}}
    """

    private func session() throws -> SessionState {
        try JSONDecoder().decode(SessionState.self, from: Data(sessionJSON.utf8))
    }

    /// The copies the live patch path makes must not lose the share.
    func testTheShareSurvivesDecodingAndEveryCopy() throws {
        let s = try session()
        XCTAssertEqual(s.planUsage, PlanUsageInfo(provider: "anthropic", accountRef: "acct-1234abcd", monthShare: 0.01, uncoveredUSD: 0.25, costUSD: 1))
        XCTAssertEqual(s.withState(.working).planUsage, s.planUsage)
        XCTAssertEqual(s.withChildren([]).planUsage, s.planUsage)
    }

    func testAPriceChangeIsSentWithAnExplicitNull() throws {
        let account = PlanPriceClient.Account(provider: "anthropic", accountRef: "acct-1234abcd", product: "claude_max", monthlyUSD: 100)
        let url = try XCTUnwrap(PlanPriceClient.endpoint(underXCTest: false))
        XCTAssertEqual(url.path, "/api/v1/plan-prices")
        func body(_ usd: Double?) throws -> NSDictionary {
            let req = PlanPriceClient.changeRequest(url, account: account, monthlyUSD: usd)
            XCTAssertEqual(req.httpMethod, "PUT")
            XCTAssertEqual(req.value(forHTTPHeaderField: "Content-Type"), "application/json")
            return try XCTUnwrap(JSONSerialization.jsonObject(with: XCTUnwrap(req.httpBody)) as? NSDictionary)
        }
        XCTAssertEqual(try body(99.5), ["provider": "anthropic", "account_ref": "acct-1234abcd", "monthly_usd": 99.5])
        XCTAssertEqual(try body(nil), ["provider": "anthropic", "account_ref": "acct-1234abcd", "monthly_usd": NSNull()])
    }

    /// Rendering Settings reads the list; from a test that must reach nothing.
    func testATestProcessHasNoPriceEndpoint() async {
        XCTAssertNil(PlanPriceClient.endpoint)
        let list = await PlanPriceClient.list()
        XCTAssertNil(list)
    }

    // MARK: - The history

    func testOnlyCostChartsAskForThePlanBasis() {
        for chart in HistoryChart.allCases {
            let follows = [HistoryChart.cost, .models, .providers, .yieldRatio].contains(chart)
            XCTAssertEqual(chart.costBasisItems(.plan), follows ? [URLQueryItem(name: "cost_basis", value: "plan")] : [], chart.rawValue)
            XCTAssertEqual(chart.costBasisItems(.api), [], chart.rawValue)
        }
    }

    func testTheHistoryTooltipNamesTheOtherFigure() {
        func note(_ chart: HistoryChart, _ api: Double?, _ basis: PlanCost.Basis) -> String {
            PlanCost.historyNote(chart: chart, total: 8, apiTotal: api, basis: basis)
        }
        XCTAssertEqual(note(.cost, 19.34, .plan), PlanCost.total(apiUSD: 19.34, planUSD: 8, basis: .plan).note)
        XCTAssertEqual(note(.yieldRatio, 19.34, .plan), note(.cost, 19.34, .plan))
        XCTAssertEqual(note(.cost, nil, .plan), "API token price. There is no share of a plan price to show.")
        XCTAssertEqual(note(.cost, nil, .api), "API token price.")
        XCTAssertEqual(note(.tokens, nil, .plan), "")
    }

    // MARK: - The views

    private func render(_ view: some View, basis: PlanCost.Basis?) throws -> Data {
        let store = InMemoryDefaults()
        store.set(true, forKey: "showCostDisplay")
        if let basis { store.set(basis.rawValue, forKey: PlanCost.Basis.storageKey) }
        let host = PinnedSnapshotHost(
            view.environmentObject(SessionManager(defaults: store))
                .frame(width: 350, height: 60)
                .background(Color(NSColor.windowBackgroundColor)),
            width: 350, height: 60, defaults: store)
        let image = PinnedScaleSnapshot.rasterize(host.view, scale: PinnedScaleSnapshot.referenceScale)
        return try XCTUnwrap(image.tiffRepresentation)
    }

    /// A row with a share of $1.00 looks like a row whose API token price is
    /// $1.00, on the default setting; on the other one like a row of $12.34.
    /// Compared with each other, so no reference image is needed.
    func testTheRowShowsTheFigureTheSettingAsksFor() throws {
        func row(_ json: String) throws -> some View {
            SessionRowView(session: try JSONDecoder().decode(SessionState.self, from: Data(json.utf8)), agentNumber: 1)
        }
        let plain = sessionJSON.replacingOccurrences(of: "plan_usage", with: "ignored")
        let oneDollar = plain.replacingOccurrences(of: "12.34", with: "1.00")
        let share = try render(row(sessionJSON), basis: nil)
        XCTAssertEqual(share, try render(row(oneDollar), basis: nil))
        XCTAssertEqual(try render(row(sessionJSON), basis: .api), try render(row(plain), basis: .api))
        XCTAssertNotEqual(share, try render(row(plain), basis: nil), "the two amounts must draw differently")
    }

    func testTheGroupShowsTheTotalTheSettingAsksFor() throws {
        func group(_ costs: String) throws -> some View {
            GroupView(group: try JSONDecoder().decode(SessionManager.AgentGroup.self, from: Data("{\"name\":\"alpha\",\(costs)}".utf8)))
        }
        let both = #""costs":{"day":12.34},"plan_costs":{"day":1}"#
        let share = try render(group(both), basis: nil)
        XCTAssertEqual(share, try render(group(#""costs":{"day":1}"#), basis: nil))
        XCTAssertEqual(try render(group(both), basis: .api), try render(group(#""costs":{"day":12.34}"#), basis: .api))
        XCTAssertNotEqual(share, try render(group(#""costs":{"day":12.34}"#), basis: nil), "the two amounts must draw differently")
        XCTAssertNotEqual(try render(group(#""costs":{"day":12.34},"plan_costs":{"day":0}"#), basis: nil),
                          try render(group(#""costs":{"day":0}"#), basis: nil), "a share of 0 is a figure, not a gap")
    }

    func testCellsHaveRoomForThreeDigits() {
        XCTAssertEqual([0, 0.004, 1, 99.99, 123.45].map(PlanCost.cellText), ["$0.00", "<$0.01", "$1.00", "$99.99", "$123"])
    }
}
