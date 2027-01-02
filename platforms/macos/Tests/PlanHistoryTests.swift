import SwiftUI
import XCTest
@testable import Irrlicht

/// The chart "Plans" (#2378): what it says for an answer of the daemon.
///
/// The cases are `platforms/web/snapshots/planHistoryCases.json`, which the
/// dashboard's `planHistory.test.js` reads too, so neither client can be changed
/// alone.
@MainActor
final class PlanHistoryTests: XCTestCase {
    private struct Table: Decodable {
        struct Case: Decodable {
            let name: String
            let response: PlanHistoryResponse
            let empty: String
            let blocks: [PlanHistory.Block]
            let csv: [String]
        }
        let texts: [String: String]
        let cases: [Case]
    }

    private let utc = TimeZone(identifier: "UTC")!

    private func table() throws -> Table {
        let url = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent()           // …/platforms/macos/Tests
            .deletingLastPathComponent()           // …/platforms/macos
            .deletingLastPathComponent()           // …/platforms
            .appendingPathComponent("web/snapshots/planHistoryCases.json")
        let table = try JSONDecoder().decode(Table.self, from: Data(contentsOf: url))
        XCTAssertGreaterThan(table.cases.count, 2, "planHistoryCases.json lost its cases")
        return table
    }

    func testTheSharedCases() throws {
        for c in try table().cases {
            XCTAssertEqual(PlanHistory.emptyText(c.response, timeZone: utc), c.empty, c.name)
            XCTAssertEqual(c.response.subscriptions.map { PlanHistory.block($0, timeZone: utc) }, c.blocks, c.name)
            XCTAssertEqual(HistoryExport.csvPlans(c.response), c.csv.joined(separator: "\n") + "\n", c.name)
        }
    }

    func testTheSharedWords() throws {
        XCTAssertEqual(try table().texts, [
            "running": PlanHistory.Text.running, "gap": PlanHistory.Text.gap, "atLeast": PlanHistory.Text.atLeast,
            "unconfirmed": PlanHistory.Text.unconfirmed, "noLog": PlanHistory.Text.noLog,
        ])
    }

    func testTheJSONExportKeepsEveryField() throws {
        for c in try table().cases {
            let back = try JSONDecoder().decode(PlanHistoryResponse.self, from: Data(HistoryExport.json(c.response).utf8))
            XCTAssertEqual(back, c.response, c.name)
        }
    }

    /// The same figures as in the dashboard's test of the drawn chart.
    func testPlacesOnTheTimeAxis() throws {
        let data = try XCTUnwrap(table().cases.first).response
        let places = data.subscriptions[0].windows.map { w -> [Int] in
            let p = data.place(start: w.start, end: w.end)
            return [Int((p.start * 100).rounded()), Int((p.width * 100).rounded())]
        }
        XCTAssertEqual(places, [[17, 23], [40, 23], [63, 10], [88, 12]])  // the last is cut off at the end of the range
    }

    func testTheRequestIsTheRangeAndNothingElse() {
        let preset = HistoryRange.month.queryItems(chart: .plans, group: .model, scope: HistoryScope(field: .project, value: "x"),
                                                   forecast: true, customStart: nil, customEnd: nil)
        XCTAssertEqual(preset, [URLQueryItem(name: "chart", value: "plans"), URLQueryItem(name: "range", value: "month")])
        let custom = HistoryRange.custom.queryItems(chart: .plans, group: .project, scope: nil,
                                                    forecast: false, customStart: 5, customEnd: 9)
        XCTAssertEqual(custom, [URLQueryItem(name: "chart", value: "plans"), URLQueryItem(name: "start", value: "5"),
                                URLQueryItem(name: "end", value: "9")])
        XCTAssertEqual(HistoryChart.plans.costBasisItems(.plan), [])
        XCTAssertFalse(HistoryChart.plans.isCost)
    }
}
