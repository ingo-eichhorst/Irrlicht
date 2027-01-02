import Foundation

/// The answer to `GET /api/v1/history?by_machine=1` (#2385), from
/// core/adapters/inbound/history/by_machine.go. The daemon and the relay give it
/// machine by machine and add nothing up.
struct HistoryByMachineResponse: Decodable {
    struct Machine: Decodable {
        let daemonID: String
        var daemonLabel: String? = nil
        let state: String
        var lastContact: Int64? = nil
        var series: [HistoryPoint]? = nil
        var totals: [String: Double]? = nil
        var tokenSplit: HistoryTokenSplit? = nil

        enum CodingKeys: String, CodingKey {
            case state, series, totals
            case daemonID = "daemon_id", daemonLabel = "daemon_label"
            case lastContact = "last_contact", tokenSplit = "token_split"
        }
    }

    let chart: String
    let group: String
    let start: Int64
    let end: Int64
    let bucketSeconds: Int64
    let bucketStarts: [Int64]
    var scope: String? = nil
    /// Absent in an answer from before by_machine.
    var machines: [Machine]? = nil

    enum CodingKeys: String, CodingKey {
        case chart, group, start, end, scope, machines
        case bucketSeconds = "bucket_seconds", bucketStarts = "bucket_starts"
    }

    /// False for an answer with a figure or a time that no history has. A relay that
    /// sends one is broken, and the app would stop at the conversion of such a number.
    var isUsable: Bool {
        guard let machines else { return true }  // the plain form is not read any further
        func isValue(_ v: Double) -> Bool { (0...1e15).contains(v) }
        func isTime(_ t: Int64) -> Bool { (0...253_402_300_799).contains(t) }  // until the year 9999
        return isTime(start) && isTime(end) && isTime(bucketSeconds) && bucketSeconds > 0 && bucketStarts.allSatisfy(isTime)
            && machines.allSatisfy { m in
                isTime(m.lastContact ?? 0) && (m.totals ?? [:]).values.allSatisfy(isValue)
                    && (m.series ?? []).allSatisfy { isTime($0.ts) && isValue($0.value) }
                    && (m.tokenSplit.map { [$0.input, $0.output, $0.cache].allSatisfy(isValue) } ?? true)
            }
    }
}

/// What a sum over machines consists of, for the JSON export.
struct HistoryMachinePart: Codable, Equatable {
    let daemonID: String
    let name: String
    let state: String

    enum CodingKeys: String, CodingKey {
        case name, state
        case daemonID = "daemon_id"
    }
}

/// History over several machines (#2385): which machines there are, what the
/// selected ones add up to, and which of them are missing.
///
/// `combine` returns the daemon's own answer form, finished by the daemon's rules
/// (core/cmd/irrlichd/history_response.go), so the view draws it like any other
/// answer. platforms/web/historyMachines.js does the same on the dashboard. Both are
/// held to platforms/web/snapshots/historyMachinesCases.json, by
/// `HistoryMachinesTests` here and by historyMachines.test.js there.
enum HistoryMachines {
    /// The states of a machine that come without figures. The first five are the
    /// relay's. With the others there is no answer.
    static let reasons: [String: String] = [
        "loading": "its history is still loading",
        "offline": "offline",
        "not_shared": "it does not share its history",
        "too_old": "its Irrlicht is too old to share history",
        "too_much": "too much history for the relay",
        "not_connected": "the relay is not connected",
        "no_answer": "the relay does not answer",
        "no_history": "the relay sends no history",
        "refused": "the relay refused the token",
        "own_no_answer": "no answer",
        "own_too_old": "the Irrlicht daemon of this machine is too old",
    ]

    enum Text {
        static let unknown = "no figures" // a state from a newer relay
        static let own = "this machine"
        static let ownOnly = "This machine only"
        static let none = "No machine is selected"
        static let noFigures = "No figures from the selected machines"
        static let price = "at the API token price"
        static let missing = "Not included: "
        static let othersMissing = "Other machines are not included: "
    }

    /// The trailing ranges in days. They are the daemon's (`TrailingSeconds` in
    /// core/adapters/inbound/history/request.go): the daemon and the relay have to
    /// answer for the same window, so the request names it.
    static let trailingDays: [String: Int64] = ["day": 1, "week": 7, "month": 30, "year": 365]

    static let included = "included"
    private static let namesInALine = 3
    private static let topContributors = 5
    private static let unknownMinShare = 0.1

    struct Entry: Identifiable {
        let id: String
        var name: String
        let own: Bool
        let state: String
        let lastContact: Int64
        /// The machine's figures, nil when it is missing.
        let values: HistoryByMachineResponse.Machine?

        init(_ m: HistoryByMachineResponse.Machine, own: Bool) {
            let label = m.daemonLabel.flatMap { $0.isEmpty ? nil : $0 } ?? m.daemonID
            id = m.daemonID
            self.own = own
            state = m.state
            lastContact = m.lastContact ?? 0
            values = m.state == included ? m : nil
            guard own else { name = label; return }
            name = label.isEmpty ? "This machine" : "\(label) (\(Text.own))"
        }

        /// Why the machine is missing, "" for one with figures.
        func reason(timeZone: TimeZone = .current) -> String {
            guard values == nil else { return "" }
            let reason = reasons[state] ?? Text.unknown
            if lastContact == 0 { return reason }
            let at = Date(timeIntervalSince1970: TimeInterval(lastContact))
            return "\(reason), last contact \(HistoryFormat.dayAndTime(at, timeZone: timeZone))"
        }
    }

    /// This machine first, then the others by name. Each machine is there once, also
    /// when it comes from its own daemon and from the relay: its own answer counts.
    static func list(own: HistoryByMachineResponse.Machine?, others: [HistoryByMachineResponse.Machine]) -> [Entry] {
        var list = others.filter { $0.daemonID != own?.daemonID }.map { Entry($0, own: false) }
            .sorted { $0.name == $1.name ? precedes($0.id, $1.id) : precedes($0.name, $1.name) }
        if let own { list.insert(Entry(own, own: true), at: 0) }
        let count = Dictionary(list.map { ($0.name, 1) }, uniquingKeysWith: +)
        for i in list.indices where count[list[i].name, default: 0] > 1 { list[i].name += " \(list[i].id.prefix(8))" }
        return list
    }

    /// The order of Go's strings, which are bytes of UTF-8.
    private static func precedes(_ a: String, _ b: String) -> Bool { a.utf8.lexicographicallyPrecedes(b.utf8) }

    // MARK: What stands at the chart

    struct Note: Equatable, Decodable {
        let included: String
        var missing = ""
        /// The total is not the whole: more machines belong to it.
        var incomplete = false
        /// Why there is nothing to add up, "" otherwise.
        var empty = ""

        /// For a chart that cannot be added up over machines.
        static let ownOnly = Note(included: Text.ownOnly)

        /// The text of a total, which has to show that it is not the whole.
        func total(_ text: String) -> String {
            guard empty.isEmpty else { return "—" }
            return (incomplete ? "≥ " : "") + text
        }
    }

    /// problem says why the relay gave no answer. It counts only while no other
    /// machine is known: a known one is named.
    static func note(_ list: [Entry], deselected: Set<String>, chart: HistoryChart, problem: String,
                     timeZone: TimeZone = .current) -> Note {
        let selected = list.filter { !deselected.contains($0.id) }
        let withFigures = selected.filter { $0.values != nil }
        let missing = selected.filter { $0.values == nil }
        var included = "Machines: " + names(withFigures.map(\.name))
        if selected.isEmpty {
            included = Text.none
        } else if selected.allSatisfy(\.own) {
            included = Text.ownOnly
        } else if withFigures.isEmpty {
            included = Text.noFigures
        } else if chart.followsCostBasis {
            included += " · \(Text.price)"
        }
        var left = ""
        if !missing.isEmpty {
            left = Text.missing + names(missing.map { "\($0.name) (\($0.reason(timeZone: timeZone)))" })
        } else if !problem.isEmpty, !selected.isEmpty, !list.contains(where: { !$0.own }) {
            left = Text.othersMissing + (reasons[problem] ?? Text.unknown)
        }
        return Note(included: included, missing: left, incomplete: !left.isEmpty, empty: withFigures.isEmpty ? included : "")
    }

    private static func names(_ list: [String]) -> String {
        let more = list.count - namesInALine
        return list.prefix(namesInALine).joined(separator: ", ") + (more > 0 ? " and \(more) more" : "")
    }

    // MARK: The sum

    /// Adds the selected machines up to one answer in the daemon's form. head is an
    /// answer by machine: its window, chart and group are the same for all.
    static func combine(_ head: HistoryByMachineResponse, _ selected: [Entry], range: String) -> HistoryResponse {
        let withFigures = selected.filter { $0.values != nil }
        var keys = addUp(head, withFigures)
        resolveUnknown(&keys)
        let order = keys.sorted { a, b in
            a.value.total == b.value.total ? precedes(a.key, b.key) : a.value.total > b.value.total
        }
        let splits = withFigures.compactMap { $0.values?.tokenSplit }
        return HistoryResponse(
            range: range, chart: head.chart, group: head.group, start: head.start, end: head.end,
            bucketSeconds: head.bucketSeconds, bucketStarts: head.bucketStarts,
            total: order.reduce(0) { $0 + $1.value.total },
            series: order.flatMap { key, sum in
                zip(head.bucketStarts, sum.buckets).filter { $0.1 != 0 }.map { HistoryPoint(ts: $0.0, project: key, value: $0.1) }
            },
            topContributors: order.prefix(topContributors).map { HistoryContributor(label: $0.key, value: $0.value.total) },
            tokenSplit: splits.isEmpty ? nil : HistoryTokenSplit(
                input: splits.reduce(0) { $0 + $1.input }, output: splits.reduce(0) { $0 + $1.output },
                cache: splits.reduce(0) { $0 + $1.cache }),
            scope: head.scope,
            machines: selected.map { HistoryMachinePart(daemonID: $0.id, name: $0.name, state: $0.state) })
    }

    private struct Sum {
        var total = 0.0
        var buckets: [Double]
    }

    /// A project has one name on every machine, a session does not: two machines can
    /// have a process with the same number. So a session that more than one machine
    /// has is named with its machine.
    private static func addUp(_ head: HistoryByMachineResponse, _ machines: [Entry]) -> [String: Sum] {
        let zero = Sum(buckets: Array(repeating: 0, count: head.bucketStarts.count))
        var owners: [String: Int] = [:]
        if head.group == HistoryGroup.session.rawValue {
            for m in machines { for key in (m.values?.totals ?? [:]).keys { owners[key, default: 0] += 1 } }
        }
        var keys: [String: Sum] = [:]
        for m in machines {
            func name(_ key: String) -> String { owners[key, default: 0] > 1 ? "\(key) · \(m.name)" : key }
            for (key, value) in m.values?.totals ?? [:] { keys[name(key), default: zero].total += value }
            for p in m.values?.series ?? [] where p.ts >= head.start && head.bucketSeconds > 0 {
                // By its time, so a machine whose buckets have another width still counts.
                let i = Int((p.ts - head.start) / head.bucketSeconds)
                if i < head.bucketStarts.count { keys[name(p.project), default: zero].buckets[i] += p.value }
            }
        }
        return keys
    }

    /// The rows without a value on the group axis become "unknown" when they are a
    /// tenth of all or more, and else they are left out.
    private static func resolveUnknown(_ keys: inout [String: Sum]) {
        let all = keys.values.reduce(0) { $0 + $1.total }
        guard let unknown = keys.removeValue(forKey: "") else { return }
        if all > 0, unknown.total / all >= unknownMinShare { keys["unknown"] = unknown }
    }
}
