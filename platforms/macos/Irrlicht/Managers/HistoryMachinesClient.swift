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
    fileprivate var own: (id: String, label: String?) = ("", nil)
    /// Id to name.
    fileprivate var known: [String: String] = [:]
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
    typealias Send = (URLRequest, URLSession) async -> (data: Data, status: Int)?

    /// For the relay only. The shared session writes requests and answers to its cache
    /// on disk, and with them the token and the names of every machine. The limit is for
    /// the whole answer: that of a request is only the pause between two parts.
    private static let relaySession: URLSession = {
        let c = URLSessionConfiguration.ephemeral
        c.urlCache = nil
        c.urlCredentialStorage = nil
        c.timeoutIntervalForResource = 15
        return URLSession(configuration: c)
    }()

    static func send(_ request: URLRequest, _ session: URLSession) async -> (data: Data, status: Int)? {
        guard let (data, resp) = try? await session.data(for: request),
              let http = resp as? HTTPURLResponse else { return nil }
        return (data, http.statusCode)
    }

    /// The daemon's answer for this machine alone, at the cost setting of the user.
    private static func plain(_ items: [URLQueryItem], send: Send) async -> HistoryResponse? {
        guard let url = url("\(DaemonEndpoint.httpBase)\(path)", items),
              let answer = await send(URLRequest(url: url), .shared), answer.status == 200 else { return nil }
        return try? JSONDecoder().decode(HistoryResponse.self, from: answer.data)
    }

    /// The request that the daemon and the relay both get: `items`, which is that of
    /// the chart, with the window in seconds and without what only the daemon can
    /// answer. nil for a custom range that is not set yet.
    static func machineItems(_ items: [URLQueryItem], now: Date = Date()) -> [URLQueryItem]? {
        var out = items.filter { !["range", "forecast", "cost_basis"].contains($0.name) }
        if let range = items.first(where: { $0.name == "range" })?.value {
            guard let days = HistoryMachines.trailingDays[range] else { return nil }
            let end = Int64(now.timeIntervalSince1970)
            out += [URLQueryItem(name: "start", value: String(end - days * 86_400)), URLQueryItem(name: "end", value: String(end))]
        }
        return out + [URLQueryItem(name: "by_machine", value: "1")]
    }

    /// Without a relay, and with only this machine selected, the chart is the
    /// daemon's plain answer to `items`. As soon as another machine is selected, every
    /// machine counts at the API token price, because the share of a plan does not
    /// reach the relay.
    static func usage(_ items: [URLQueryItem], range: HistoryRange, relay: HistoryRelay?, token: String,
                      deselected: Set<String>, memory: inout HistoryMachineMemory, send: Send = send) async -> Usage {
        guard let relay, let machineItems = machineItems(items),
              let ownURL = url("\(DaemonEndpoint.httpBase)\(path)", machineItems) else {
            return Usage(response: await plain(items, send: send))
        }
        async let asked = askRelay(relay, token: token, machineItems, send: send)
        let own = await ask(URLRequest(url: ownURL), .shared, send: send)
        let remote = await asked

        var usage = merge(own, remote, relay, &memory)
        let selected = usage.list.filter { !deselected.contains($0.id) }
        usage.isLoading = selected.contains { $0.state == "loading" }
        if let first = selected.first, first.values != nil, selected.allSatisfy(\.own) {
            usage.response = await plain(items, send: send)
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
        var request = URLRequest(url: url)
        if !token.isEmpty { request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
        let answer = await ask(request, relaySession, send: send)
        if case .success(let r) = answer, r.machines == nil { return .failure(Problem(key: "no_history")) }
        return answer
    }

    private static func ask(_ request: URLRequest, _ session: URLSession, send: Send) async -> Answer {
        guard let answer = await send(request, session) else { return .failure(Problem(key: "no_answer")) }
        switch answer.status {
        case 200: break
        case 401, 403: return .failure(Problem(key: "refused"))
        // 404 from a relay before this route, 503 from one without a dashboard.
        case 404, 503: return .failure(Problem(key: "no_history"))
        default: return .failure(Problem(key: "no_answer"))
        }
        guard let r = try? JSONDecoder().decode(HistoryByMachineResponse.self, from: answer.data), r.isUsable else {
            return .failure(Problem(key: "no_answer"))
        }
        return .success(r)
    }

    private static func merge(_ own: Answer, _ remote: Answer, _ relay: HistoryRelay, _ memory: inout HistoryMachineMemory) -> Usage {
        typealias Machine = HistoryByMachineResponse.Machine
        if relay.address != memory.address { memory.known = [:]; memory.address = relay.address }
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
            memory.own = (machine.daemonID, machine.daemonLabel)
        case .failure:
            mine = Machine(daemonID: memory.own.id, daemonLabel: memory.own.label, state: "own_no_answer")
        }
        memory.known.merge(relay.machines) { known, _ in known }
        switch remote {
        case .success(let answer):
            let others = answer.machines ?? []
            memory.known = Dictionary(others.map { ($0.daemonID, $0.daemonLabel ?? "") }) { a, _ in a }
            return Usage(list: HistoryMachines.list(own: mine, others: others))
        case .failure(let problem):
            let others = memory.known.map { Machine(daemonID: $0.key, daemonLabel: $0.value, state: problem.key) }
            return Usage(list: HistoryMachines.list(own: mine, others: others), problem: problem.key)
        }
    }
}
