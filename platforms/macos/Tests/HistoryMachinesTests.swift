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
            struct Want: Decodable {
                struct Machine: Decodable, Equatable { let id: String, name: String, own: Bool, reason: String }
                let machines: [Machine]
                let note: HistoryMachines.Note
                let total: String
                let data: HistoryResponse
            }
            let name: String
            let head: HistoryByMachineResponse
            let own: HistoryByMachineResponse.Machine?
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
            let list = HistoryMachines.list(own: c.own, others: others)
            XCTAssertEqual(list.map { .init(id: $0.id, name: $0.name, own: $0.own, reason: $0.reason(timeZone: utc)) },
                           c.want.machines, c.name)
            let chart = try XCTUnwrap(HistoryChart(rawValue: c.head.chart))
            let note = HistoryMachines.note(list, deselected: c.deselected, chart: chart,
                                            problem: c.problem ?? c.relay.problem ?? "", timeZone: utc)
            XCTAssertEqual(note, c.want.note, c.name)
            XCTAssertEqual(note.total("$1.00"), c.want.total, c.name)

            let selected = list.filter { !c.deselected.contains($0.id) }
            let got = HistoryMachines.combine(c.head, selected, range: "week")
            XCTAssertEqual(HistoryExport.json(got), HistoryExport.json(c.want.data), c.name)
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

    private nonisolated static let live = HistoryRelay(address: "ws://relay:9/", connected: true, machines: [:])
    private let own = machine("me", "studio", 2)
    private let box = machine("box", "build-box", 3)

    private nonisolated static func machine(_ id: String, _ label: String, _ value: Double) -> String {
        """
        {"daemon_id": "\(id)", "daemon_label": "\(label)", "state": "included",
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
        private(set) var relaySession: URLSession?
        private let lock = NSLock()

        func send(_ request: URLRequest, _ session: URLSession) async -> (data: Data, status: Int)? {
            lock.withLock {
                asked.append(request)
                if request.url!.host == "relay" { relaySession = session }
            }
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

    private func usage(_ w: World, _ relay: HistoryRelay? = live, deselected: Set<String> = [],
                       memory: inout HistoryMachineMemory) async throws -> HistoryMachinesClient.Usage {
        let items = HistoryRange.day.queryItems(chart: .cost, group: .project, scope: nil, forecast: false, customStart: nil, customEnd: nil)
            + HistoryChart.cost.costBasisItems(.plan)
        return await HistoryMachinesClient.usage(
            items, range: .day, relay: relay, token: "secret",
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

    /// The shared session keeps requests and answers on disk in plain text, the token
    /// with them. And `timeoutInterval` is only the pause between two parts of an answer.
    func testTheRelayIsAskedWithoutACacheAndWithALimitForTheWholeAnswer() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        _ = try await usage(w, memory: &memory)
        let configuration = try XCTUnwrap(w.relaySession).configuration
        XCTAssertNil(configuration.urlCache)
        XCTAssertNil(configuration.urlCredentialStorage)
        XCTAssertEqual(configuration.timeoutIntervalForResource, 15)
    }

    /// Values that a conversion to a whole number, or a difference of two times, would
    /// stop the app with.
    func testABrokenRelayDoesNotStopTheApp() async throws {
        let big = #"{"daemon_id": "box", "state": "included", "series": [{"ts": 0, "project": "app", "value": 1}], "totals": {"app": -1e300}}"#
        let far = #"{"daemon_id": "box", "state": "included", "series": [{"ts": 9000000000000000000, "project": "app", "value": 1}], "totals": {"app": 1}}"#
        let split = #"{"daemon_id": "box", "state": "included", "series": [], "totals": {}, "token_split": {"input": 1e300, "output": 0, "cache": 0}}"#
        let start = Self.answer([box]).replacingOccurrences(of: #""start": 0"#, with: #""start": -9000000000000000000"#)
        let width = Self.answer([box]).replacingOccurrences(of: #""bucket_seconds": 3600"#, with: #""bucket_seconds": 0"#)
        for remote in [Self.answer([big]), Self.answer([far]), Self.answer([split]), start, width] {
            let w = world()
            w.remote = remote
            var memory = HistoryMachineMemory()
            var u = try await usage(w, memory: &memory)
            XCTAssertEqual(u.problem, "no_answer", remote)
            XCTAssertEqual(u.response?.total, 1, remote)
            w.daemon = nil
            u = try await usage(w, memory: &memory)
            XCTAssertNil(u.response, remote)
        }
    }

    func testANameFromAnotherMachineIsNoFormulaInTheExportedFile() {
        func csv(_ machines: [HistoryMachinePart]?) -> String {
            HistoryExport.csv(HistoryResponse(
                range: "day", chart: "cost", group: "project", start: 0, end: 1, bucketSeconds: 1, bucketStarts: [0], total: 1,
                series: [HistoryPoint(ts: 0, project: "=1+1", value: 1), HistoryPoint(ts: 0, project: "@a,b", value: 1), HistoryPoint(ts: 0, project: "y\r=1", value: 1), HistoryPoint(ts: 0, project: "z\r\n=1", value: 1)],
                topContributors: [], tokenSplit: nil, scope: nil, machines: machines))
        }
        let text = csv([])
        for row in [",'=1+1,1.000000\n", ",\"'@a,b\",1.000000\n", ",\"y\r=1\",1.000000\n", ",\"z\r\n=1\",1.000000\n"] {
            XCTAssertNotNil(text.range(of: row, options: .literal), row)
        }
        XCTAssertTrue(csv(nil).contains(",=1+1,"), "the names of this machine stay as they were")
    }

    func testWithoutARelayItIsTheOneRequestOfBefore() async throws {
        let w = world()
        var memory = HistoryMachineMemory()
        let u = try await usage(w, nil, memory: &memory)
        XCTAssertEqual(w.kinds, ["plain"])
        XCTAssertEqual(w.asked.first?.url?.query, "chart=cost&group=project&forecast=false&range=day&cost_basis=plan")
        XCTAssertEqual(u.response?.total, 1)
        XCTAssertTrue(u.list.isEmpty)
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
            let items = range.queryItems(chart: .cost, group: .branch, scope: HistoryScope(field: .project, value: "a:b"), forecast: false,
                                         customStart: start, customEnd: end) + HistoryChart.cost.costBasisItems(.plan)
            return HistoryMachinesClient.machineItems(items, now: now)?.map { "\($0.name)=\($0.value ?? "")" }
        }
        XCTAssertEqual(window(.week), ["chart=cost", "group=branch", "scope=project:a:b", "start=395200", "end=1000000", "by_machine=1"])
        XCTAssertEqual(window(.custom, 5, 9), ["chart=cost", "group=branch", "scope=project:a:b", "start=5", "end=9", "by_machine=1"])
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
    func testTheRelayOfTheSettings() {
        let defaults = InMemoryDefaults()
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

    func testAnotherRelayDoesNotGetTheMachinesOfTheLastOne() {
        let defaults = InMemoryDefaults()
        let sut = SessionManager(defaults: defaults)
        defaults.set(false, forKey: "useLocalDaemon")
        defaults.set(true, forKey: "useRelayServer")
        defaults.set("one.invalid", forKey: "relayServerURL")
        sut.reconcileSources()
        sut.offlineDaemons = ["lap": "laptop"]
        sut.reconcileSources()
        XCTAssertEqual(sut.historyRelay?.machines, ["lap": "laptop"])
        defaults.set("two.invalid", forKey: "relayServerURL")
        sut.reconcileSources()
        XCTAssertEqual(sut.historyRelay?.machines, [:])
        sut.offlineDaemons = ["lap": "laptop"]
        sut.relayTokenDidChange() // it can be for another workspace
        XCTAssertEqual(sut.historyRelay?.machines, [:])
        sut.stopRelay()
    }

    func testTheChartsOverMachines() {
        XCTAssertEqual(HistoryChart.allCases.filter(\.addsUpOverMachines), [.cost, .tokens, .co2, .models, .providers])
    }
}
