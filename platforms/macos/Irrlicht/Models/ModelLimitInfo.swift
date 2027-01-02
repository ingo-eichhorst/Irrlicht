import Foundation

/// The weekly limit that a plan has for one model, next to its general limits (#2410).
/// Mirrors session.ModelLimit (core/domain/session/model_limits.go). The daemon puts it
/// on the sessions that run on that model.
struct ModelLimitInfo: Codable, Hashable {
    /// The provider's own name for the model, "Fable".
    let name: String
    let window: RateLimitWindowInfo
    let sampledAt: Date

    private enum CodingKeys: String, CodingKey {
        case name
        case sampledAt = "sampled_at"
    }

    init(name: String, window: RateLimitWindowInfo, sampledAt: Date) {
        self.name = name
        self.window = window
        self.sampledAt = sampledAt
    }

    /// The share, the length and the reset are beside the name on the wire.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        name = try c.decode(String.self, forKey: .name)
        sampledAt = Date(timeIntervalSince1970: try c.decode(Double.self, forKey: .sampledAt))
        window = try RateLimitWindowInfo(from: decoder)
    }

    func encode(to encoder: Encoder) throws {
        try window.encode(to: encoder)
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(name, forKey: .name)
        try c.encode(sampledAt.timeIntervalSince1970, forKey: .sampledAt)
    }
}
