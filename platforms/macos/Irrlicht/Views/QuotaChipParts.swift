import SwiftUI

/// The first two views below are the pieces of the quota chip whose rendering
/// depends on the wall clock (#1675), each extracted into a view of its own for
/// the reason #1663 extracted `QuotaResetLabel`: it is the only way the site
/// can be rendered by a test.
///
/// ## Why an extraction was unavoidable
///
/// Both reads live inside `SessionListView`. `quotaWindowRow` and
/// `quotaChipView` are methods on it, so reaching either means hosting the
/// whole 380pt panel with its three environment objects — and an
/// `@Environment` read off a `SessionListView` value a test constructed
/// itself, outside a view update, answers the DEFAULT. That is a pin reaching
/// nothing wearing the shape of a passing test, which is exactly what #1663
/// recorded when it hit the same wall one read earlier.
///
/// So the clock read moves to the smallest view that owns the pixels it
/// changes. `QuotaWindowRow` owns the pace marker's x position;
/// `QuotaStaleDimmed` owns the chip's opacity. Neither adds or removes a
/// modifier, and no committed reference renders either site. Re-measured on
/// #1874, by what the reference set actually contains rather than by a grep:
/// the directories under `Tests/__Snapshots__`
/// (`find Tests/__Snapshots__ -mindepth 1 -type d | wc -l` → 6, holding
/// `find Tests/__Snapshots__ -name '*.png' | wc -l` → 60 references) are
/// `DaemonErrorBannerRenderTests`, `GroupViewSnapshotTests`,
/// `HistoryViewSnapshotTests`, `PermissionWizardEffectErrorRenderTests`,
/// `SessionRowSnapshotTests` and `UnappliedGrantsBannerRenderTests` — rows,
/// groups, history, the wizard and the two banners, none the panel header. So
/// that reference set is untouched by construction rather than by inspection.
///
/// An earlier revision of this comment cited
/// `git grep -n "rateLimit" -- platforms/macos/Tests` as "matches only a doc
/// comment". That is false and was false when written — it matches 18 times
/// across four files (`MenuBarFixtures`, `PinnedNowSnapshot`,
/// `QuotaChipClockTests`, `QuotaMenuBarRendererTests`). The conclusion above
/// never rested on it; the enumeration does, and it is checkable.
///
/// ## What each one is graded by
///
/// `QuotaChipClockTests` drives two pinned clocks through each of these views
/// via `PinnedSnapshotHost` and refuses an identical rasterisation. That
/// comparison is the only thing that catches the mutation this change exists
/// to make catchable — putting `Date()` back at the call site — because every
/// string- and value-level assertion stays green under it (#1676 measured
/// exactly that for the reset label, one read earlier).

/// The rows of a subscription chip: the plan's windows, and under them the weekly
/// limits that it has for single models (#2410).
struct QuotaWindowRows: View {
    let windows: [RateLimitWindowInfo]
    let modelLimits: [ModelLimitInfo]
    let density: QuotaChipDensity

    /// The dense tier has no labels, and a bar that says no model would be taken for the
    /// plan's own, so there only the tooltip has the limits.
    private var shown: [ModelLimitInfo] { density.showsWindowLabel ? modelLimits : [] }

    var body: some View {
        let labelWidth = density.labelWidth(forNames: shown.map(\.name))
        VStack(alignment: .leading, spacing: 1) {
            ForEach(windows, id: \.windowMinutes) { window in
                QuotaWindowRow(window: window, density: density, labelWidth: labelWidth)
            }
            ForEach(shown, id: \.name) { limit in
                QuotaWindowRow(window: limit.window, density: density, modelName: limit.name, labelWidth: labelWidth)
            }
        }
    }
}

/// One row inside a subscription chip: window label, the bar with its pace
/// marker, the used percent, and — in the regular density only — the reset
/// label.
///
/// `density` (#2063) decides every width: with more chips in the header the
/// inline reset time drops (it lives in the tooltip), then the bar turns
/// flexible, then the window label drops. `QuotaChipDensity` holds the numbers.
///
/// Was `SessionListView.quotaWindowRow`. The `Date()` it used to read for the
/// pace marker is now this view's `\.formatNow`, read once for the row: the old
/// in-place comment worried that calling `quotaPacePercent` twice would let two
/// `Date()` captures disagree by microseconds, and a stopped clock removes that
/// hazard rather than routing around it.
struct QuotaWindowRow: View {
    let window: RateLimitWindowInfo
    let density: QuotaChipDensity
    /// The model that the limit is for, in the place of the window's length (#2410).
    var modelName: String?
    /// Wider than usual in a chip that has a limit for a model. The bar gives the width.
    var labelWidth = QuotaChipDensity.windowLabelWidth

    @Environment(\.formatNow) private var formatNow

    var body: some View {
        let given = labelWidth - QuotaChipDensity.windowLabelWidth
        // Computed once per row, from one read of the clock — SwiftUI
        // re-invokes view bodies on every SessionManager publish.
        let pace = SessionListView.quotaPacePercent(window, now: formatNow())
        HStack(spacing: density.rowSpacing) {
            if density.showsWindowLabel {
                Text(modelName ?? SessionListView.quotaWindowLabel(window.windowMinutes))
                    .font(.system(size: 9, weight: .medium, design: .monospaced))
                    .foregroundColor(.secondary)
                    .lineLimit(modelName == nil ? nil : 1)
                    .frame(width: labelWidth, alignment: .leading)
            }

            let bar = QuotaWindowRow.bar(percent: window.usedPercent,
                                         color: SessionListView.barColor(used: window.usedPercent, pace: pace),
                                         pacePercent: pace)
            if let fixed = density.fixedBarWidth {
                bar.frame(width: fixed - given, height: 5)
            } else {
                // The only flexible part of the row: the label and percent
                // keep their fixed frames, so a crowded header takes width
                // from the bar and never truncates the percent.
                bar.frame(minWidth: density.minBarWidth - given,
                          idealWidth: QuotaChipDensity.maxBarWidth - given,
                          maxWidth: QuotaChipDensity.maxBarWidth - given,
                          minHeight: 5, maxHeight: 5)
            }

            Text("\(Int(window.usedPercent.rounded()))%")
                .font(.system(size: 9, weight: .medium, design: .monospaced))
                .foregroundColor(.primary)
                .frame(width: density.percentWidth, alignment: .trailing)

            if density.showsResetLabel {
                // A view of its own since #1663 — see `QuotaResetLabel`, which
                // reads the four values this rendering used to take off the
                // machine (now, calendar, zone, locale) from the environment.
                QuotaResetLabel(resetsAt: window.resetsAt)
            }
        }
    }

    /// A rounded-rect progress bar with an optional vertical pace marker (thin
    /// red line at `pacePercent`). The marker reads "where you should be if
    /// you've been pacing evenly" — fill past the marker means burning quota
    /// faster than the window's linear rate; fill behind it means headroom.
    /// ZStack so the fill, track, and marker render with the same corner radius
    /// without clipping artifacts at small sizes.
    ///
    /// Takes `pacePercent` as an argument and reads no clock: it is the pixels,
    /// not the decision. Was `SessionListView.quotaBar`, unchanged.
    @ViewBuilder
    static func bar(percent: Double, color: Color, pacePercent: Double?) -> some View {
        GeometryReader { geo in
            ZStack(alignment: .leading) {
                RoundedRectangle(cornerRadius: 2.5)
                    .fill(Color.secondary.opacity(0.2))
                RoundedRectangle(cornerRadius: 2.5)
                    .fill(color)
                    .frame(width: geo.size.width * min(1.0, max(0.0, percent / 100.0)))
                if let pace = pacePercent, (0...100).contains(pace) {
                    Rectangle()
                        .fill(Color.red)
                        .frame(width: 1)
                        .offset(x: geo.size.width * (pace / 100.0) - 0.5)
                }
            }
        }
    }
}

/// Dims a quota chip whose snapshot pre-dates the current window, or whose last
/// retrieval failed (#2009). The second needs no clock: a balance has no window
/// that could expire, so without it an old amount would stand at full strength
/// for as long as the retrieval keeps failing. It also dims a fresh amount that
/// may not be the tightest bound (see `SessionListView.retrievalFailureLine`).
/// As on the dashboard, where `.quota-chip--attention` follows `.quota-stale`,
/// it decides the strength when both hold.
///
/// The chip's staleness test is a **discrete** function of the clock, which is
/// what makes it the worse of #1675's two pixel-visible reads: a reference
/// recorded a minute before a fixture's `resetsAt` is correct, and permanently
/// wrong a minute later. #1663 met the same shape in `formatResetTime`'s
/// same-day branch.
///
/// The verdict is decided HERE, from this subtree's `\.formatNow`, rather than
/// carried in from `mergeIntoBuckets` as it was before #1675. Two reasons, and
/// the second is the load-bearing one:
///
/// - It is not a second source of truth. `SessionListView.snapshotIsStale` is
///   the one implementation, and the merge's own verdict equals what this
///   re-derives for every path through `mergeIntoBuckets` — the bucket only
///   ever keeps `isStale` alongside the snapshot it was computed from. That is
///   locked by
///   `QuotaChipClockTests.testTheMergeNeverKeepsASnapshotWhoseStalenessDisagreesWithIt`
///   rather than left as an argument.
/// - A verdict computed in `SessionListView.quotaChipData` is one no test can
///   drive, for the `@Environment`-answers-the-default reason at the top of
///   this file. Computed here, it is a function of a pinnable environment
///   value, so two clocks through one view produce two rasterisations — the
///   only assertion shape that catches a `Date()` put back at the call site.
///
/// One consequence, stated rather than buried: under the *running* default
/// clock this read and the merge's read are microseconds apart, so at a
/// `resetsAt` boundary a chip can dim one frame before its tooltip says
/// "stale". Both self-correct on the next `SessionManager` publish, and under
/// any pinned clock they are the same instant. That is the same
/// microsecond-disagreement class `quotaWindowRow` already documented for two
/// `quotaPacePercent` calls, traded for a decision a test can reach.
struct QuotaStaleDimmed<Content: View>: View {
    let snapshot: RateLimitInfo
    @ViewBuilder let content: Content

    @Environment(\.formatNow) private var formatNow

    /// The opacity a stale chip renders at. Named so a test asserts against the
    /// production constant rather than a copy of it.
    static var staleOpacity: Double { 0.5 }

    /// The opacity a chip whose last retrieval failed renders at: the web's
    /// `.quota-chip--attention`.
    static var failedOpacity: Double { 0.6 }

    private var opacity: Double {
        if SessionListView.retrievalFailureLine(snapshot) != nil { return Self.failedOpacity }
        return SessionListView.snapshotIsStale(snapshot, now: formatNow()) ? Self.staleOpacity : 1.0
    }

    var body: some View {
        content.opacity(opacity)
    }
}

/// The header's "+N more" pill: a small grey pill showing how many provider
/// chips did not fit inline — more than `QuotaChipLayout.maxInline` providers.
/// Extracted from `SessionListView` for #2063 so a test can host it next to a
/// row that already fills the header.
struct QuotaOverflowPill: View {
    let hiddenCount: Int

    var body: some View {
        Text("+\(hiddenCount) more")
            .font(.system(size: 10, weight: .medium, design: .monospaced))
            .foregroundColor(.secondary)
            // Before #2063 the label was the only child in a crowded header
            // that could give width back, and it truncated to nothing — an
            // empty grey box. `fixedSize` holds it at its full width;
            // `QuotaOverflowPillTests` measured 12pt without it and 56pt with.
            .fixedSize()
            .padding(.horizontal, 6)
            .padding(.vertical, 2)
            .background(IrrColors.chipFill)
            .cornerRadius(IrrRadius.sm)
    }
}

/// A prepaid API key's chip body (#2009): what is left on the key, in its own
/// unit, where every other usage chip shows its spend. Not a button like the
/// spend body, because the time frame has nothing to do with what is left.
///
/// A cut-off amount is a wrong amount, so the headline never gives width back:
/// `QuotaBalance.bodyLines` shortens it to fit the tier instead. A unit of up
/// to seven characters ("credits") holds its width too, in smaller type where
/// a dense chip is narrower than it; only a longer one can be cut.
struct QuotaBalanceBody: View {
    let lines: QuotaBalance.BodyLines
    let density: QuotaChipDensity

    var body: some View {
        VStack(alignment: .leading, spacing: 1) {
            Text(lines.headline)
                .font(.system(size: 10, weight: .semibold, design: .monospaced))
                .foregroundColor(.primary)
                .lineLimit(1)
                .fixedSize()
            Text(lines.sublabel)
                .font(.system(size: density == .dense && lines.sublabel.count > 5 ? 7 : 9, design: .monospaced))
                .foregroundColor(.secondary)
                .lineLimit(1)
                .fixedSize(horizontal: lines.sublabel.count <= 7, vertical: true)
        }
        .frame(minWidth: density.usageMinWidth, alignment: .leading)
    }
}
