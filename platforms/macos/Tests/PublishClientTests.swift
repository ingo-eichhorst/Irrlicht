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

    /// An app whose switch nobody used must not send a choice: it would turn on
    /// what somebody turned off at the daemon.
    func testHistoryChoiceIsSentOnlyOnceTheUserMadeOne() throws {
        let defaults = InMemoryDefaults()
        XCTAssertNil(RelayHistorySharing.choice(in: defaults))
        let untouched = PublishClient.Config(enabled: true, url: "ws://relay.example", token: "", history: nil)
        let body = try XCTUnwrap(PublishClient.makeRequest(untouched)?.httpBody)
        let sent = try XCTUnwrap(JSONSerialization.jsonObject(with: body) as? [String: Any])
        XCTAssertEqual(Set(sent.keys), ["enabled", "url", "token"])

        for choice in [false, true] {
            defaults.set(choice, forKey: RelayHistorySharing.key)
            XCTAssertEqual(RelayHistorySharing.choice(in: defaults), choice)
        }
        defaults.set("perhaps", forKey: RelayHistorySharing.key)
        XCTAssertEqual(RelayHistorySharing.choice(in: defaults), false, "a value that cannot be read means off")
    }

    func testHistorySwitchShowsTheChoiceThenTheDaemonThenOn() {
        XCTAssertTrue(RelayHistorySharing.shown(choice: nil, daemon: nil), "on by default")
        XCTAssertFalse(RelayHistorySharing.shown(choice: nil, daemon: false), "turned off at the daemon")
        XCTAssertFalse(RelayHistorySharing.shown(choice: false, daemon: true))
        XCTAssertTrue(RelayHistorySharing.shown(choice: true, daemon: false))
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
