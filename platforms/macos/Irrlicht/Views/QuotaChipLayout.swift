import CoreGraphics

/// How tightly the header packs its quota chips. One per provider-count band,
/// decided by `QuotaChipLayout.forChipCount(_:)` and mirrored by
/// `quotaChipLayout` in `platforms/web/quotaChips.js` (#2063).
///
/// `regular` and `compact` are the two layouts the header had before #2063 and
/// keep its exact numbers (locked by `QuotaChipLayoutTests`). `tight` and
/// `dense` trade fixed bar widths for flexible ones so three to five chips
/// share the 380pt header instead of overflowing.
enum QuotaChipDensity: String, Equatable {
    /// One chip: fixed 70pt bars and the inline reset label.
    case regular
    /// Two chips: fixed 60pt bars, reset label dropped (lives in the tooltip).
    case compact
    /// Three chips: bars flex between `minBarWidth` and 60pt; labels and
    /// percent stay.
    case tight
    /// Four or five chips: flexible bars, and the `5h`/`7d` window labels
    /// drop too — the chip tooltip still names each window.
    case dense

    /// Fixed bar width, or nil when the bar flexes between `minBarWidth` and
    /// `maxBarWidth`.
    var fixedBarWidth: CGFloat? {
        switch self {
        case .regular: return 70
        case .compact: return 60
        case .tight, .dense: return nil
        }
    }

    /// True for the tiers whose bars flex; every width below that differs
    /// between the fixed and flexible tiers keys off this one distinction.
    var isFlexible: Bool { fixedBarWidth == nil }

    /// The narrowest a flexible bar gets before the header runs out of room.
    /// Read only for flexible tiers; the fixed ones use `fixedBarWidth`.
    var minBarWidth: CGFloat {
        switch self {
        case .regular, .compact: return 0
        case .tight: return 24
        case .dense: return 6
        }
    }

    /// A flexible bar never grows past the compact tier's fixed width, so a
    /// roomy header renders the same bars it always did.
    static let maxBarWidth: CGFloat = 60

    var showsWindowLabel: Bool { self != .dense }

    /// Width of a window's label, "5h".
    static let windowLabelWidth: CGFloat = 14

    /// Width of every label in a chip that has a limit for each model in `names` (#2410):
    /// the longest name's, in the row's 9pt monospaced type, where a character takes a
    /// quarter of the 22.25pt measured for "100%" (see `percentWidth`). The bars give the
    /// width, so the chip stays as wide as it was, and a name that would leave them less
    /// than 25pt, or in a flexible tier less than the dense tier's least, is cut off.
    func labelWidth(forNames names: [String]) -> CGFloat {
        guard let longest = names.map(\.count).max() else { return Self.windowLabelWidth }
        let least = isFlexible ? QuotaChipDensity.dense.minBarWidth : 25
        let spare = max(0, (fixedBarWidth ?? minBarWidth) - least)
        let needed = (CGFloat(longest) * 22.25 / 4).rounded(.up)
        return min(Self.windowLabelWidth + spare, max(Self.windowLabelWidth, needed))
    }
    var showsResetLabel: Bool { self == .regular }

    /// Width of the percent label. 28 before #2063; 23 in the flexible tiers,
    /// which holds "100%" — measured at 22.25pt for 9pt medium monospaced with
    /// `NSFont.monospacedSystemFont(ofSize: 9, weight: .medium)` and
    /// `NSString.size(withAttributes:)` on the development Mac.
    var percentWidth: CGFloat { isFlexible ? 23 : 28 }

    /// Spacing between a row's label, bar and percent.
    var rowSpacing: CGFloat { isFlexible ? 3 : 6 }

    /// Spacing between the provider icon and the chip body.
    var iconSpacing: CGFloat { isFlexible ? 4 : 6 }

    /// Spacing between adjacent chips in the header.
    var chipSpacing: CGFloat {
        switch self {
        case .regular, .compact: return 8
        case .tight: return 6
        case .dense: return 4
        }
    }

    /// The usage-mode body's minimum width. It matches a subscription row's
    /// width in the fixed tiers; the flexible tiers drop it so the headline
    /// shares the header like the bars do.
    var usageMinWidth: CGFloat? { isFlexible ? nil : 88 }

    /// The dense tier shows the usage headline only, without the "spend" line.
    var usageShowsSublabel: Bool { self != .dense }

    /// How many characters one line of a balance may hold (#2009), so that a
    /// row whose every chip shows a balance fits the header.
    /// `QuotaBalanceTests.testARowOfBalancesFitsTheHeaderBudget` measures each
    /// row at these limits. Two, three and five chips come close to the budget
    /// there; a single chip has room to spare and shares two chips' limit. The
    /// web's `BALANCE_CHARS` carries the same numbers.
    var balanceCharacters: Int {
        switch self {
        case .regular, .compact: return 18
        case .tight: return 11
        case .dense: return 5
        }
    }
}

/// The header's visible/overflow split plus the density every visible chip
/// renders at — a pure function of the provider count, so a test can assert it
/// for each count rather than inferring it from pixels.
struct QuotaChipLayout: Equatable {
    let visibleCount: Int
    let overflowCount: Int
    let density: QuotaChipDensity

    /// Up to this many providers render inline with no overflow pill.
    static let maxInline = 5

    /// Chips shown beside the "+N more" pill once there are more than
    /// `maxInline` providers. One fewer than `maxInline`, because five dense
    /// chips plus the ~56pt pill do not fit the header's chip budget (see
    /// `QuotaChipLayoutTests.testTheWorstCaseRowFitsTheHeaderBudget`).
    static let maxBesideOverflow = 4

    static func forChipCount(_ count: Int) -> QuotaChipLayout {
        let n = max(0, count)
        let visible = n > maxInline ? maxBesideOverflow : n
        return QuotaChipLayout(visibleCount: visible,
                               overflowCount: n - visible,
                               density: density(forChipCount: n))
    }

    private static func density(forChipCount n: Int) -> QuotaChipDensity {
        switch n {
        case ...1: return .regular
        case 2: return .compact
        case 3: return .tight
        default: return .dense
        }
    }
}
