import Foundation

/// Reads and writes the daemon's plan prices (#2369), `/api/v1/plan-prices`.
/// The daemon owns the prices, so the app and the dashboard show one value.
enum PlanPriceClient {
    struct Account: Codable, Equatable, Identifiable {
        let provider: String
        let accountRef: String
        let product: String?
        let monthlyUSD: Double?

        var id: String { "\(provider)/\(accountRef)" }

        enum CodingKeys: String, CodingKey {
            case provider, product
            case accountRef = "account_ref"
            case monthlyUSD = "monthly_usd"
        }
    }

    private struct Listing: Decodable { let accounts: [Account] }

    /// The body of a PUT. `monthly_usd` is always there: null removes the
    /// price, and the daemon refuses a body without the key.
    private struct Change: Encodable {
        let account: Account
        let monthlyUSD: Double?

        func encode(to encoder: Encoder) throws {
            var c = encoder.container(keyedBy: Account.CodingKeys.self)
            try c.encode(account.provider, forKey: .provider)
            try c.encode(account.accountRef, forKey: .accountRef)
            try c.encode(monthlyUSD, forKey: .monthlyUSD)
        }
    }

    /// nil in a test process, like `ActivationClient.endpoint`: rendering
    /// Settings reads the list, and a test doing so must not ask the
    /// developer's live daemon.
    static var endpoint: URL? { endpoint(underXCTest: AppHome.isRunningTests) }

    static func endpoint(underXCTest: Bool) -> URL? {
        guard !underXCTest else { return nil }
        return URL(string: "\(DaemonEndpoint.httpBase)/api/v1/plan-prices")
    }

    /// The accounts the daemon knows, nil when it gives no list.
    static func list() async -> [Account]? {
        guard let endpoint else { return nil }
        return await send(URLRequest(url: endpoint, timeoutInterval: 2)).accounts
    }

    /// Saves what was typed for `account`. Returns nil when it was saved, else
    /// what to tell the user.
    static func save(_ text: String, for account: Account) async -> String? {
        let usd: Double?
        switch PlanCost.parsePrice(text) {
        case .invalid: return PlanCost.Text.invalid
        case .remove: usd = nil
        case .amount(let amount): usd = amount
        }
        guard let endpoint else { return PlanCost.Text.failed }
        let answer = await send(changeRequest(endpoint, account: account, monthlyUSD: usd))
        if answer.accounts != nil { return nil }
        return answer.status == 403 ? PlanCost.Text.refused : PlanCost.Text.failed
    }

    /// Internal (not private) so a test can read the bytes without a daemon.
    static func changeRequest(_ endpoint: URL, account: Account, monthlyUSD: Double?) -> URLRequest {
        var req = URLRequest(url: endpoint, timeoutInterval: 2)
        req.httpMethod = "PUT"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try? JSONEncoder().encode(Change(account: account, monthlyUSD: monthlyUSD))
        return req
    }

    private static func send(_ req: URLRequest) async -> (accounts: [Account]?, status: Int) {
        guard let (data, resp) = try? await URLSession.shared.data(for: req) else { return (nil, 0) }
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard status == 200 else { return (nil, status) }
        return ((try? JSONDecoder().decode(Listing.self, from: data))?.accounts, status)
    }
}
