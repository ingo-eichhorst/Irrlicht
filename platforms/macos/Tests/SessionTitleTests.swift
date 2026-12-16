import XCTest
@testable import Irrlicht

/// #2210 — the macOS half of labelling a session row with the agent's own
/// session title. The daemon sends `metrics.session_title`; this client
/// decodes it and names the row with it, falling back to the git branch.
/// `SessionState.rowLabel` / `rowLabelTooltip` mirror `sessionLabel` /
/// `sessionLabelTooltip` in platforms/web/formatters.js.
final class SessionTitleTests: XCTestCase {

    private func decodeSession(metrics: String, branch: String? = "develop") throws -> SessionState {
        let branchField = branch.map { #","git_branch":"\#($0)""# } ?? ""
        let json = #"{"session_id":"sess-title-1","state":"ready""# + branchField
            + #","metrics":{"elapsed_seconds":1,"total_tokens":10"# + metrics + "}}"
        return try JSONDecoder().decode(SessionState.self, from: Data(json.utf8))
    }

    // MARK: - Decode

    func testDecodesSessionTitle() throws {
        let s = try decodeSession(metrics: #","session_title":"Fix the flaky replay test""#)
        XCTAssertEqual(s.metrics?.sessionTitle, "Fix the flaky replay test")
    }

    func testAbsentSessionTitleDecodesToNil() throws {
        let s = try decodeSession(metrics: "")
        XCTAssertNil(s.metrics?.sessionTitle)
        XCTAssertEqual(s.metrics?.totalTokens, 10, "the rest of the metrics must still decode")
    }

    func testSessionTitleRoundTripsThroughEncode() throws {
        let s = try decodeSession(metrics: #","session_title":"t""#)
        let metrics = try XCTUnwrap(s.metrics)
        let again = try JSONDecoder().decode(SessionMetrics.self, from: JSONEncoder().encode(metrics))
        XCTAssertEqual(again.sessionTitle, "t")
    }

    /// The key is right only if it is the daemon's key: read the Go struct tag
    /// rather than trusting a copy, as ExecutionConfidenceTests does.
    func testSessionTitleKeyIsTheDaemonsJSONTag() throws {
        let metricsGo = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent()                 // …/platforms/macos/Tests
            .deletingLastPathComponent()                 // …/platforms/macos
            .deletingLastPathComponent()                 // …/platforms
            .deletingLastPathComponent()                 // repo root
            .appendingPathComponent("core/domain/session/metrics.go")
        let source = try String(contentsOf: metricsGo, encoding: .utf8)
        let tag = #"json:"\#(SessionMetrics.CodingKeys.sessionTitle.rawValue),omitempty""#
        XCTAssertTrue(source.contains(tag), "metrics.go has no \(tag)")
    }

    // MARK: - Row label

    func testTitledRowIsLabelledWithItsTitle() throws {
        let s = try decodeSession(metrics: #","session_title":"Fix the flaky replay test""#)
        XCTAssertEqual(s.rowLabel, "Fix the flaky replay test")
    }

    func testUntitledRowKeepsTheBranch() throws {
        XCTAssertEqual(try decodeSession(metrics: "").rowLabel, "develop")
    }

    func testEmptyTitleFallsBackToTheBranch() throws {
        XCTAssertEqual(try decodeSession(metrics: #","session_title":"""#).rowLabel, "develop")
    }

    func testNoTitleAndNoBranchHasNoLabel() throws {
        XCTAssertNil(try decodeSession(metrics: "", branch: nil).rowLabel)
    }

    func testTooltipNamesTitleBranchAndSessionID() throws {
        let s = try decodeSession(metrics: #","session_title":"Fix the flaky replay test""#)
        XCTAssertEqual(s.rowLabelTooltip, "Fix the flaky replay test · develop · sess-title-1")
    }

    func testUntitledTooltipNamesBranchAndSessionID() throws {
        XCTAssertEqual(try decodeSession(metrics: "").rowLabelTooltip, "develop · sess-title-1")
    }
}
