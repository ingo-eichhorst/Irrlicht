import Foundation

/// What the History view has to know of the relay in the settings (#2385). A value,
/// not the `SessionManager`: that one publishes on every session tick, and the view
/// would rebuild its open menus each time.
struct HistoryRelay: Equatable {
    /// As the user entered it.
    let address: String
    let connected: Bool
    /// The machines of the live list, id to name.
    let machines: [String: String]
}

/// What stays known from one request to the next.
struct HistoryMachineMemory {
    fileprivate var own: HistoryByMachineResponse.Machine?
    fileprivate var known: [HistoryByMachineResponse.Machine] = []
    fileprivate var address = ""
}

/// Gets what a Usage chart shows from this machine's daemon and from the relay.
/// `loadUsage` in platforms/web/historyMachines.js is the same for the dashboard.
enum HistoryMachinesClient {
    struct Usage {
        /// nil when it could not be loaded.
        var response: HistoryResponse?
        var list: [HistoryMachines.Entry] = []
        /// Why the relay gave no answer, a key of `HistoryMachines.reasons`.
        var problem = ""
        /// True while a machine that counts has only a part of its history at the relay.
        var isLoading = false
    }

    /// One request. nil without any answer.
    typealias Send = (URLRequest) async -> (data: Data, status: Int)?

    private static let relayTimeout: TimeInterval = 15

    static func send(_ request: URLRequest) async -> (data: Data, status: Int)? {
        guard let (data, resp) = try? await URLSession.shared.data(for: request),
              let http = resp as? HTTPURLResponse else { return nil }
        return (data, http.statusCode)
    }

    /// The daemon's answer for this machine alone, at the cost setting of the user.
    static func plain(_ items: [URLQueryItem], send: Send = send) async -> HistoryResponse? {
        guard let url = url("\(DaemonEndpoint.httpBase)\(path)", items),
              let answer = await send(URLRequest(url: url)), answer.status == 200 else { return nil }
        return try? JSONDecoder().decode(HistoryResponse.self, from: answer.data)
    }

    /// With only this machine selected, the chart is the daemon's plain answer. As
    /// soon as another machine is selected, every machine counts at the API token
    /// price, because the share of a plan does not reach the relay.
    static func usage(plainItems: [URLQueryItem], machineItems: [URLQueryItem], range: HistoryRange, relay: HistoryRelay,
                      token: String, deselected: Set<String>, memory: inout HistoryMachineMemory, send: Send = send) async -> Usage {
        guard let ownURL = url("\(DaemonEndpoint.httpBase)\(path)", machineItems) else { return Usage() }
        async let asked = askRelay(relay, token: token, machineItems, send: send)
        let own = await ask(URLRequest(url: ownURL), send: send)
        let remote = await asked

        var usage = merge(own, remote, relay, &memory)
        let selected = usage.list.filter { !deselected.contains($0.id) }
        usage.isLoading = selected.contains { $0.state == "loading" }
        if let first = selected.first, first.values != nil, selected.allSatisfy(\.own) {
            usage.response = await plain(plainItems, send: send)
        } else if let head = [own, remote].compactMap({ try? $0.get() }).first(where: { $0.machines != nil }) {
            usage.response = HistoryMachines.combine(head, selected, range: range.rawValue)
        }
        return usage
    }

    // MARK: Requests

    private static let path = "/api/v1/history"

    /// Why a request has no answer: a key of `HistoryMachines.reasons`.
    private struct Problem: Error { let key: String }
    private typealias Answer = Result<HistoryByMachineResponse, Problem>

    private static func url(_ address: String, _ items: [URLQueryItem]) -> URL? {
        var comps = URLComponents(string: address)
        comps?.queryItems = items
        return comps?.url
    }

    /// A relay without a connection is not asked: the request would only run into its
    /// time limit.
    private static func askRelay(_ relay: HistoryRelay, token: String, _ items: [URLQueryItem], send: Send) async -> Answer {
        guard relay.connected else { return .failure(Problem(key: "not_connected")) }
        guard let endpoint = ElfdansPairingClient.endpointURL(relay.address, path: path),
              let url = url(endpoint.absoluteString, items) else { return .failure(Problem(key: "no_answer")) }
        var request = URLRequest(url: url, timeoutInterval: relayTimeout)
        if !token.isEmpty { request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
        let answer = await ask(request, send: send)
        if case .success(let r) = answer, r.machines == nil { return .failure(Problem(key: "no_history")) }
        return answer
    }

    private static func ask(_ request: URLRequest, send: Send) async -> Answer {
        guard let answer = await send(request) else { return .failure(Problem(key: "no_answer")) }
        switch answer.status {
        case 200: break
        case 401, 403: return .failure(Problem(key: "refused"))
        // 404 from a relay before this route, 503 from one without a dashboard.
        case 404, 503: return .failure(Problem(key: "no_history"))
        default: return .failure(Problem(key: "no_answer"))
        }
        guard let r = try? JSONDecoder().decode(HistoryByMachineResponse.self, from: answer.data) else {
            return .failure(Problem(key: "no_answer"))
        }
        return .success(r)
    }

    private static func merge(_ own: Answer, _ remote: Answer, _ relay: HistoryRelay, _ memory: inout HistoryMachineMemory) -> Usage {
        typealias Machine = HistoryByMachineResponse.Machine
        if relay.address != memory.address { memory.known = []; memory.address = relay.address }
        var mine: Machine
        switch own {
        case .success(let answer):
            guard let machine = answer.machines?.first else {
                // A daemon from before by_machine answers in its plain form. It gives no
                // id, so a machine of the relay could be this one, and count twice.
                let list = HistoryMachines.list(own: Machine(daemonID: "", state: HistoryMachines.included), others: [])
                return Usage(list: list, problem: "own_too_old")
            }
            mine = machine
            memory.own = machine
        case .failure:
            mine = Machine(daemonID: memory.own?.daemonID ?? "", daemonLabel: memory.own?.daemonLabel, state: "own_no_answer")
        }
        for (id, name) in relay.machines where !memory.known.contains(where: { $0.daemonID == id }) {
            memory.known.append(Machine(daemonID: id, daemonLabel: name, state: ""))
        }
        switch remote {
        case .success(let answer):
            let others = answer.machines ?? []
            memory.known = others.map { Machine(daemonID: $0.daemonID, daemonLabel: $0.daemonLabel, state: "") }
            return Usage(list: HistoryMachines.list(own: mine, others: others))
        case .failure(let problem):
            let others = memory.known.map { Machine(daemonID: $0.daemonID, daemonLabel: $0.daemonLabel, state: problem.key) }
            return Usage(list: HistoryMachines.list(own: mine, others: others), problem: problem.key)
        }
    }
}
