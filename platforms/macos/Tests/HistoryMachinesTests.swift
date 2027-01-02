import XCTest
@testable import Irrlicht

/// History over several machines (#2385).
///
/// The cases are `platforms/web/snapshots/historyMachinesCases.json`, which the
/// dashboard's `historyMachines.test.js` reads too, so neither client can be changed
/// alone. `core/cmd/irrlichd/history_machines_cases_test.go` holds the figures in it
/// to the daemon's rules.
@MainActor
final class HistoryMachinesTests: XCTestCase {

    // MARK: - The shared cases

    private struct Table: Decodable {
        struct Case: Decodable {
            struct Relay: Decodable {
                let machines: [HistoryByMachineResponse.Machine]?
                let problem: String?
            }
            struct Known: Decodable {
                let id: String, label: String
                enum CodingKeys: String, CodingKey { case id = "daemon_id", label = "daemon_label" }
            }
            /// This machine, or only its state when there is no answer to name it.
            struct Own: Decodable {
                let machine: HistoryByMachineResponse.Machine
                private enum CodingKeys: String, CodingKey { case id = "daemon_id", state }
                init(from decoder: Decoder) throws {
                    let c = try decoder.container(keyedBy: CodingKeys.self)
                    machine = c.contains(.id) ? try HistoryByMachineResponse.Machine(from: decoder)
                        : .init(daemonID: "", state: try c.decode(String.self, forKey: .state))
                }
            }
            struct Want: Decodable {
                struct Machine: Decodable, Equatable { let id: String, name: String, own: Bool, reason: String }
                struct Sum: Decodable {
                    let range: String, chart: String, group: String, total: Double
                    let series: [HistoryPoint]
                    let topContributors: [HistoryContributor]
                    let tokenSplit: HistoryTokenSplit?
                    let scope: String?
                    let machines: [HistoryMachinePart]
                    enum CodingKeys: String, CodingKey {
                        case range, chart, group, total, series, scope, machines
                        case topContributors = "top_contributors", tokenSplit = "token_split"
                    }
                }
                let machines: [Machine]
                let note: HistoryMachines.Note
                let total: String
                let data: Sum
            }
            let name: String
            let head: HistoryByMachineResponse
            let own: Own?
            let relay: Relay
            let problem: String?
            let known: [Known]
            let deselected: Set<String>
            let want: Want
        }
        let trailingDays: [String: Int64]
        let texts: [String: String]
        let cases: [Case]
        enum CodingKeys: String, CodingKey { case texts, cases, trailingDays = "trailing_days" }
    }

    private func table() throws -> Table {
        let url = URL(fileURLWithPath: #filePath)  // …/platforms/macos/Tests/<this file>
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .appendingPathComponent("web/snapshots/historyMachinesCases.json")
        let table = try JSONDecoder().decode(Table.self, from: Data(contentsOf: url))
        XCTAssertGreaterThanOrEqual(table.cases.count, 25, "historyMachinesCases.json lost its cases")
        return table
    }

    func testTheSharedCases() throws {
        let utc = TimeZone(identifier: "UTC")!
        for c in try table().cases {
            let others = c.relay.machines ?? c.known.map {
                .init(daemonID: $0.id, daemonLabel: $0.label, state: c.relay.problem ?? "")
            }
            let list = HistoryMachines.list(own: c.own?.machine, others: others)
            XCTAssertEqual(list.map { .init(id: $0.id, name: $0.name, own: $0.own, reason: $0.reason(timeZone: utc)) },
                           c.want.machines, c.name)
            let chart = try XCTUnwrap(HistoryChart(rawValue: c.head.chart))
            let note = HistoryMachines.note(list, deselected: c.deselected, chart: chart,
                                            problem: c.problem ?? c.relay.problem ?? "", timeZone: utc)
            XCTAssertEqual(note, c.want.note, c.name)
            XCTAssertEqual(note.total("$1.00"), c.want.total, c.name)

            let selected = list.filter { !c.deselected.contains($0.id) }
            let got = HistoryMachines.combine(c.head, selected, range: "week")
            let want = HistoryResponse(
                range: c.want.data.range, chart: c.want.data.chart, group: c.want.data.group, start: c.head.start, end: c.head.end,
                bucketSeconds: c.head.bucketSeconds, bucketStarts: c.head.bucketStarts, total: c.want.data.total,
                series: c.want.data.series, topContributors: c.want.data.topContributors, tokenSplit: c.want.data.tokenSplit,
                scope: c.want.data.scope, machines: c.want.data.machines)
            XCTAssertEqual(HistoryExport.json(got), HistoryExport.json(want), c.name)
        }
    }

    func testTheSharedWordsAndRanges() throws {
        let table = try table()
        typealias T = HistoryMachines.Text
        var texts = HistoryMachines.reasons
        texts.merge(["unknown": T.unknown, "own": T.own, "ownOnly": T.ownOnly, "none": T.none, "noFigures": T.noFigures,
                     "price": T.price, "missing": T.missing, "othersMissing": T.othersMissing]) { a, _ in a }
        XCTAssertEqual(texts, table.texts)
        XCTAssertEqual(HistoryMachines.trailingDays, table.trailingDays)
    }

    // MARK: - The requests

    private let relay = HistoryRelay(address: "ws://relay:9/", connected: true, machines: [:])
    private let own = machine("me", "studio", 2, isSelf: true)
    private let box = machine("box", "build-box", 3)

    private nonisolated static func machine(_ id: String, _ label: String, _ value: Double, isSelf: Bool = false) -> String {
        """
        {"daemon_id": "\(id)", "daemon_label": "\(label)", \(isSelf ? #""self": true,"# : "") "state": "included",
         "series": [{"ts": 0, "project": "app", "value": \(value)}], "totals": {"app": \(value)}}
        """
    }

    private nonisolated static func answer(_ machines: [String]?, total: Double? = nil) -> String {
        """
        {"range": "custom", "chart": "cost", "group": "project", "start": 0, "end": 7200, "bucket_seconds": 3600, "bucket_starts": [0, 3600]
         \(machines.map { ", \"machines\": [\($0.joined(separator: ","))]" } ?? "")
         \(total.map { ", \"total\": \($0), \"series\": [], \"top_contributors\": []" } ?? "")}
        """
    }

    /// A daemon and a relay that answer with a fixed text, or a status.
    private final class World: @unchecked Sendable {
        var daemon: String?, remote: String?, remoteStatus = 200
        private(set) var asked: [URLRequest] = []
        private let lock = NSLock()

        func send(_ request: URLRequest) async -> (data: Data, status: Int)? {
            lock.withLock { asked.append(request) }
            let url = request.url!
            if url.host == "relay" { return remote.map { (Data($0.utf8), remoteStatus) } }
            if url.query!.contains("by_machine=1") { return daemon.map { (Data($0.utf8), 200) } }
            return daemon == nil ? nil : (Data(HistoryMachinesTests.answer(nil, total: 1).utf8), 200)
        }

        /// Which of the three requests were made, "own", "plain" or "relay".
        var kinds: [String] {
            asked.map { $0.url!.host == "relay" ? "relay" : $0.url!.query!.contains("by_machine=1") ? "own" : "plain" }.sorted()
        }
    }

    private func world() -> World {
        let w = World()
        w.daemon = Self.answer([own])
        w.remote = Self.answer([Self.machine("me", "studio", 2), box])
        return w
    }

    private func usage(_ w: World, _ relay: HistoryRelay? = nil, deselected: Set<String> = [],
                       memory: inout HistoryMachineMemory) async throws -> HistoryMachinesClient.Usage {
        let machineItems = try XCTUnwrap(HistoryRange.day.machineItems(chart: .cost, group: .project, scope: nil, customStart: nil, customEnd: nil))
        let plainItems = HistoryRange.day.queryItems(chart: .cost, group: .project, scope: nil, forecast: false, customStart: nil, customEnd: nil)
            + HistoryChart.cost.costBasisItems(.plan)
        return await HistoryMachinesClient.usage(
            plainItems: plainItems, machineItems: machineItems, range: .day, relay: relay ?? self.relay, token: "secret",
            deselected: deselected, memory: &memory, send: w.send)
    }

    func testBothAreAskedForTheSameWindowAndOnlyTheRelayGetsTheToken() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        let u = try await usage(w, memory: &memory)
        XCTAssertEqual(u.response?.total, 5, "this machine counts once")
        XCTAssertEqual(w.kinds, ["own", "relay"])
        let mine = try XCTUnwrap(w.asked.first { $0.url!.host != "relay" })
        let theirs = try XCTUnwrap(w.asked.first { $0.url!.host == "relay" })
        XCTAssertEqual(theirs.url?.query, mine.url?.query)
        XCTAssertEqual(theirs.url?.absoluteString.hasPrefix("http://relay:9/api/v1/history?"), true, "\(theirs)")
        XCTAssertEqual(theirs.value(forHTTPHeaderField: "Authorization"), "Bearer secret")
        XCTAssertNil(mine.value(forHTTPHeaderField: "Authorization"))
        XCTAssertFalse(w.asked.contains { $0.url!.absoluteString.contains("secret") || $0.url!.absoluteString.contains("cost_basis") })
    }

    func testWithOnlyThisMachineItIsThePlainAnswerAtTheCostSetting() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        let u = try await usage(w, deselected: ["box"], memory: &memory)
        XCTAssertEqual(u.response?.total, 1)
        XCTAssertNil(u.response?.machines)
        XCTAssertEqual(u.list.map(\.id), ["me", "box"])
        XCTAssertTrue(try XCTUnwrap(w.asked.last?.url?.query).contains("cost_basis=plan"))
    }

    func testARelayWithoutAConnectionIsNotAskedAndItsMachinesAreNamed() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        let u = try await usage(w, HistoryRelay(address: "relay:9", connected: false, machines: ["me": "studio", "box": "build-box"]), memory: &memory)
        XCTAssertEqual(w.kinds, ["own"])
        XCTAssertEqual(u.list.map(\.state), ["included", "not_connected"])
        XCTAssertEqual(u.response?.total, 2)
    }

    func testWhyTheRelayHasNoAnswer() async throws {
        for (status, body, problem) in [(401, "", "refused"), (404, "", "no_history"), (503, "", "no_history"), (500, "", "no_answer"),
                                        (200, "no JSON", "no_answer"), (200, Self.answer(nil, total: 1), "no_history"), (0, nil, "no_answer")] as [(Int, String?, String)] {
            let w = world()
            w.remoteStatus = status
            w.remote = body
            var memory = HistoryMachineMemory()
            let u = try await usage(w, memory: &memory)
            XCTAssertEqual(u.problem, problem, "status \(status)")
            XCTAssertEqual(u.response?.total, 1, "status \(status): the figures of this machine")
        }
    }

    func testMachinesStayKnownUntilTheRelayIsAnother() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        _ = try await usage(w, memory: &memory)
        w.remote = nil
        var u = try await usage(w, memory: &memory)
        XCTAssertEqual(u.list.map { [$0.id, $0.state] }, [["me", "included"], ["box", "no_answer"]])
        XCTAssertEqual(u.response?.total, 2)
        u = try await usage(w, HistoryRelay(address: "other:9", connected: false, machines: [:]), memory: &memory)
        XCTAssertEqual(u.list.map(\.id), ["me"])
    }

    func testADaemonFromBeforeByMachineShowsItsOwnFiguresOnly() async throws {
        let w = world()
        w.daemon = Self.answer(nil, total: 9)
        var memory = HistoryMachineMemory()
        let u = try await usage(w, memory: &memory)
        XCTAssertEqual(u.problem, "own_too_old")
        XCTAssertEqual(u.response?.total, 1)
        XCTAssertEqual(u.list.count, 1)
    }

    func testADaemonWithoutAnAnswerIsMissingAndTheOthersCount() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        _ = try await usage(w, memory: &memory)
        w.daemon = nil
        var u = try await usage(w, memory: &memory)
        XCTAssertEqual(u.list.map { [$0.name, $0.state] }, [["studio (this machine)", "own_no_answer"], ["build-box", "included"]])
        XCTAssertEqual(u.response?.total, 3)
        w.remote = nil
        u = try await usage(w, memory: &memory)
        XCTAssertNil(u.response, "nothing answers: not an empty chart")
    }

    func testOnlyASelectedMachineThatIsLoadingIsWaitedFor() async throws {
        let w = world()
        w.remote = Self.answer([#"{"daemon_id": "box", "daemon_label": "build-box", "state": "loading", "series": null, "totals": null}"#])
        var memory = HistoryMachineMemory()
        var u = try await usage(w, memory: &memory)
        XCTAssertTrue(u.isLoading)
        u = try await usage(w, deselected: ["box"], memory: &memory)
        XCTAssertFalse(u.isLoading)
    }

    // MARK: - The view's parts

    func testTheWindowOfTheRequest() throws {
        let now = Date(timeIntervalSince1970: 1_000_000)
        func window(_ range: HistoryRange, _ start: Int64? = nil, _ end: Int64? = nil) -> [String]? {
            range.machineItems(chart: .tokens, group: .branch, scope: HistoryScope(field: .project, value: "a:b"),
                               customStart: start, customEnd: end, now: now)?.map { "\($0.name)=\($0.value ?? "")" }
        }
        XCTAssertEqual(window(.week), ["by_machine=1", "chart=tokens", "group=branch", "start=395200", "end=1000000", "scope=project:a:b"])
        XCTAssertEqual(window(.custom, 5, 9), ["by_machine=1", "chart=tokens", "group=branch", "start=5", "end=9", "scope=project:a:b"])
        XCTAssertNil(window(.custom))
    }

    func testTheMenu() throws {
        let list = HistoryMachines.list(own: .init(daemonID: "me", daemonLabel: "studio", state: "included"),
                                        others: [.init(daemonID: "box", daemonLabel: "build-box", state: "not_shared")])
        XCTAssertEqual(list.map(HistoryMachinesMenu.label), ["studio (this machine)", "build-box: it does not share its history"])
        XCTAssertEqual(HistoryMachinesMenu.title(list, []), "All 2 machines")
        XCTAssertEqual(HistoryMachinesMenu.title(list, ["me"]), "1 of 2 machines")
    }

    func testTheAddressOfTheRelay() {
        XCTAssertEqual(ElfdansPairingClient.endpointURL("wss://relay.example/api/v1/sessions/stream", path: "/api/v1/history")?.absoluteString,
                       "https://relay.example/api/v1/history")
    }

    /// The setting is nil-relay unless it is on and has an address, and the live list
    /// gives the names of the machines, connected or not.
    func testTheRelayOfTheSettings() throws {
        let suite = "HistoryMachinesTests"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let sut = SessionManager(defaults: defaults)
        defaults.set("relay:9", forKey: "relayServerURL")
        XCTAssertNil(sut.historyRelay)
        defaults.set(true, forKey: "useRelayServer")
        sut.relayDaemons = ["box": "build-box"]
        sut.offlineDaemons = ["lap": "laptop"]
        XCTAssertEqual(sut.historyRelay, HistoryRelay(address: "relay:9", connected: false, machines: ["box": "build-box", "lap": "laptop"]))
        sut.relayConnectionState = .connected
        XCTAssertEqual(sut.historyRelay?.connected, true)
        defaults.set("", forKey: "relayServerURL")
        XCTAssertNil(sut.historyRelay)
    }

    func testTheChartsOverMachines() {
        XCTAssertEqual(HistoryChart.allCases.filter(\.addsUpOverMachines), [.cost, .tokens, .co2, .models, .providers])
    }
}
