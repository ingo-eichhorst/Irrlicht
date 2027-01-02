import Foundation

/// The limit resets an account has open: each sets a used-up limit back to full once,
/// and is lost when it expires (#2380). Mirrors `session.LimitResets`
/// (core/domain/session/limit_resets.go). Which of them are still open is the daemon's
/// to decide.
struct LimitResetsInfo: Codable, Hashable {
    /// How many are open, as the provider counts them. 0 is its own word, never a guess.
    let available: Int
    /// The open ones it gave details of, the next to expire first. It can be shorter
    /// than `available`.
    let list: [LimitResetInfo]?
}

/// One open limit reset.
struct LimitResetInfo: Codable, Hashable {
    /// The provider's own words for what it refills.
    let title: String?
    /// When it is lost, in Unix seconds; nil when it does not expire.
    let expiresAt: Double?

    enum CodingKeys: String, CodingKey {
        case title
        case expiresAt = "expires_at"
    }
}
