import XCTest
@testable import Irrlicht

/// When a row shows how full the context window is, and what the bar says.
final class ContextDataTests: XCTestCase {

    private func metrics(tokens: Int64, utilization: Double, pressure: String = "safe",
                         model: String = "claude-haiku-4.5") -> SessionMetrics {
        SessionMetrics(
            elapsedSeconds: 0,
            totalTokens: tokens,
            modelName: model,
            contextWindow: 256_000,
            contextUtilization: utilization,
            pressureLevel: pressure,
            contextWindowUnknown: nil,
            estimatedCostUSD: nil,
            lastAssistantText: nil,
            tasks: nil
        )
    }

    /// Kiro reports a percentage and no tokens, and its rows showed no context
    /// at all (#2192). The window and the percentage are those of a real turn.
    func testAPercentageWithoutTokensIsContextData() throws {
        let json = """
        {"elapsed_seconds": 9, "total_tokens": 0, "model_name": "qwen3-coder-next",
         "context_window": 256000, "context_utilization_percentage": 3.0164063, "pressure_level": "safe"}
        """
        let m = try JSONDecoder().decode(SessionMetrics.self, from: Data(json.utf8))
        XCTAssertTrue(m.hasContextData)
        XCTAssertEqual(m.formattedContextUtilization, "3.0%")
    }

    func testTokensAreStillEnough() {
        XCTAssertTrue(metrics(tokens: 1_200, utilization: 0).hasContextData)
    }

    func testNothingReportedIsNoContextData() {
        XCTAssertFalse(metrics(tokens: 0, utilization: 0).hasContextData)
        XCTAssertFalse(metrics(tokens: 0, utilization: 3, pressure: "unknown").hasContextData)
        XCTAssertFalse(metrics(tokens: 0, utilization: 3, model: "").hasContextData)
    }

    func testTheBarNamesTheTokensOrElseThePercentage() {
        XCTAssertEqual(metrics(tokens: 1_200, utilization: 3).contextBarLabel(percentBesideBar: false), "1.2K")
        XCTAssertEqual(metrics(tokens: 1_200, utilization: 3).contextBarLabel(percentBesideBar: true), "1.2K")
        XCTAssertEqual(metrics(tokens: 0, utilization: 3).contextBarLabel(percentBesideBar: false), "3.0%")
        // The column beside the bar says it already.
        XCTAssertNil(metrics(tokens: 0, utilization: 3).contextBarLabel(percentBesideBar: true))
    }
}
