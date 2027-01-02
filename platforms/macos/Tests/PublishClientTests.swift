import XCTest
@testable import Irrlicht
import Foundation

final class PublishClientTests: XCTestCase {

    func testMakeRequestEncodesConfigAsPutJSON() throws {
        let config = PublishClient.Config(enabled: true, url: "ws://localhost:7839", token: "tok", history: false)  // NOSONAR (swift:S1075) — test fixture value, not a real endpoint
        let req = try XCTUnwrap(PublishClient.makeRequest(config))

        XCTAssertEqual(req.httpMethod, "PUT")
        XCTAssertEqual(req.url?.path, PublishClient.path)
        XCTAssertEqual(req.value(forHTTPHeaderField: "Content-Type"), "application/json")

        let body = try XCTUnwrap(req.httpBody)
        let sent = try XCTUnwrap(JSONSerialization.jsonObject(with: body) as? [String: AnyHashable])
        XCTAssertEqual(sent, ["enabled": true, "url": "ws://localhost:7839", "token": "tok", "history": false])  // NOSONAR (swift:S1075) — test fixture value, not a real endpoint
    }

    func testMakeRequestCarriesDisableAndEmptyToken() throws {
        // Turning publish off must still send a well-formed body the daemon can
        // act on (enabled=false), not omit fields.
        let off = PublishClient.Config(enabled: false, url: "", token: "", history: true)
        let req = try XCTUnwrap(PublishClient.makeRequest(off))
        let body = try XCTUnwrap(req.httpBody)
        let decoded = try JSONDecoder().decode(PublishClient.Config.self, from: body)
        XCTAssertEqual(decoded, off)
    }

    // MARK: - Share history (#2385)

    func testSharingHistoryIsOnUntilTheUserTurnsItOff() {
        let defaults = InMemoryDefaults()
        XCTAssertTrue(RelayHistorySharing.isOn(in: defaults), "a missing value means on")
        defaults.set(false, forKey: RelayHistorySharing.key)
        XCTAssertFalse(RelayHistorySharing.isOn(in: defaults))
        defaults.set(true, forKey: RelayHistorySharing.key)
        XCTAssertTrue(RelayHistorySharing.isOn(in: defaults))
        defaults.set("perhaps", forKey: RelayHistorySharing.key)
        XCTAssertFalse(RelayHistorySharing.isOn(in: defaults), "a value that cannot be read means off")
    }

    /// The daemon sends the history from this release on, so Settings must not
    /// go on to say that only sessions are forwarded.
    @MainActor
    func testSettingsSayThatHistoryIsSent() {
        for text in [SettingsView.publishToRelayInfo, SettingsView.shareHistoryInfo] {
            XCTAssertTrue(text.contains("400 days"), text)
            XCTAssertTrue(text.contains("same account"), text)
        }
        XCTAssertTrue(SettingsView.publishToRelayInfo.contains("\"Share history\" is off"),
                      "the text at the first switch must name the second")
    }
}
