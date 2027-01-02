import AppKit
import SwiftUI

// MARK: - Tooltip
//
// SwiftUI overlays are children of the host window's content layer, which the
// MenuBarController clips to a rounded rectangle (`masksToBounds = true`). Any
// SwiftUI-rendered tooltip that's wider than the hovered element gets cropped
// at the panel edge. NSView.toolTip likewise doesn't fire here because
// NSToolTipManager hit-tests the cursor's view, and the bridge's
// click-through hitTest=nil makes it invisible to that lookup.
//
// The fix is what AppKit itself does: render the tooltip in its own borderless
// nonactivating panel, positioned in screen coordinates above the cursor.

@MainActor
private final class TooltipWindowController {
    static let shared = TooltipWindowController()

    private let panel: NSPanel
    private let label: NSTextField

    private init() {
        panel = NSPanel(
            contentRect: NSRect(x: 0, y: 0, width: 100, height: 30),
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: true
        )
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        // Z-order vs the host panel is enforced via addChildWindow(_:ordered:.above)
        // in show(...) — that guarantees the tooltip renders above the host
        // regardless of level. Level only matters when there is no host.
        panel.level = NSWindow.Level(rawValue: 200)
        panel.ignoresMouseEvents = true
        panel.becomesKeyOnlyIfNeeded = true
        panel.hidesOnDeactivate = false
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .transient]
        panel.animationBehavior = .none

        label = NSTextField(labelWithString: "")
        label.font = .systemFont(ofSize: 11)
        label.textColor = .labelColor
        label.backgroundColor = .clear
        label.isBezeled = false
        label.isEditable = false
        label.isSelectable = false
        label.lineBreakMode = .byWordWrapping
        label.maximumNumberOfLines = 0
        label.translatesAutoresizingMaskIntoConstraints = false

        let bg = NSVisualEffectView()
        bg.material = .toolTip
        bg.blendingMode = .behindWindow
        bg.state = .active
        bg.wantsLayer = true
        bg.layer?.cornerRadius = 4
        bg.layer?.borderWidth = 0.5
        bg.layer?.borderColor = NSColor.separatorColor.cgColor
        bg.layer?.masksToBounds = true

        bg.addSubview(label)
        NSLayoutConstraint.activate([
            label.leadingAnchor.constraint(equalTo: bg.leadingAnchor, constant: 6),
            label.trailingAnchor.constraint(equalTo: bg.trailingAnchor, constant: -6),
            label.topAnchor.constraint(equalTo: bg.topAnchor, constant: 3),
            label.bottomAnchor.constraint(equalTo: bg.bottomAnchor, constant: -3),
        ])

        panel.contentView = bg
    }

    func show(text: String, near cursor: NSPoint) {
        label.stringValue = text
        let maxWidth: CGFloat = 280
        label.preferredMaxLayoutWidth = maxWidth
        let labelSize = label.sizeThatFits(NSSize(width: maxWidth, height: .greatestFiniteMagnitude))
        let size = NSSize(width: ceil(labelSize.width) + 12, height: ceil(labelSize.height) + 6)

        // Native macOS tooltips appear diagonally below-right of the cursor.
        // Screen Y grows upward, so "below cursor" = lower Y.
        var origin = NSPoint(x: cursor.x + 14, y: cursor.y - size.height - 18)
        // Clamp to the screen the cursor is actually on, not NSScreen.main —
        // otherwise the tooltip jumps to the focused display on multi-monitor.
        let cursorScreen = NSScreen.screens.first { $0.frame.contains(cursor) } ?? NSScreen.main
        if let visible = cursorScreen?.visibleFrame {
            origin.x = max(visible.minX + 4, min(origin.x, visible.maxX - size.width - 4))
            if origin.y < visible.minY + 4 {
                origin.y = cursor.y + 18  // flip above when no room below
            }
            origin.y = min(origin.y, visible.maxY - size.height - 4)
        }
        panel.setFrame(NSRect(origin: origin, size: size), display: true)
        // Parent the tooltip to whichever window is on top (main panel, or a
        // sheet presented on top of it). AppKit guarantees children render
        // above their parent in z-order — this is the only mechanism that
        // works reliably for two nonactivating panels in the same process.
        if let host = findHostWindow(), panel.parent !== host {
            panel.parent?.removeChildWindow(panel)
            host.addChildWindow(panel, ordered: .above)
        }
        panel.orderFrontRegardless()
    }

    func hide() {
        panel.orderOut(nil)
    }

    private func findHostWindow() -> NSWindow? {
        // orderedWindows is front-to-back; first non-tooltip visible window
        // is whichever the user is currently interacting with.
        NSApp.orderedWindows.first { $0 !== panel && $0.isVisible }
    }
}

private struct TooltipModifier: ViewModifier {
    let text: String
    @State private var hoverTask: Task<Void, Never>?

    func body(content: Content) -> some View {
        content.onHover { hovering in
            hoverTask?.cancel()
            if hovering, !text.isEmpty {
                hoverTask = Task { @MainActor in
                    try? await Task.sleep(nanoseconds: 700_000_000)
                    if !Task.isCancelled {
                        TooltipWindowController.shared.show(
                            text: text,
                            near: NSEvent.mouseLocation
                        )
                    }
                }
            } else {
                TooltipWindowController.shared.hide()
            }
        }
    }
}

extension View {
    func tooltip(_ text: String) -> some View {
        modifier(TooltipModifier(text: text))
    }
}

/// Header collapse mode for every session's question pill (issue #985):
/// strictly 2 states — `collapsed` hides every row's pill;
/// `waiting` shows it only for sessions currently `state == .waiting`, so
/// ones blocked on the user don't get buried among working/ready rows.
/// Replaces a former "expand all" state — every summary shown at once was
/// mostly noise nobody reliably reads.
enum SummaryDisplayMode: String {
    case collapsed
    case waiting
}

enum DisplayMode: String, CaseIterable {
    case context   = "Context"
    case history1s  = "1 Min"
    case history10s = "10 Min"
    case history60s = "60 Min"

    var isHistory: Bool { self != .context }

    var granularitySec: Int {
        switch self {
        case .context, .history1s:  return 1
        case .history10s:           return 10
        case .history60s:           return 60
        }
    }

    func next() -> DisplayMode {
        let all = Self.allCases
        return all[((all.firstIndex(of: self) ?? 0) + 1) % all.count]
    }

    /// SF Symbol for the compact header toggle: a gauge for context
    /// utilization, a clock for the time-windowed activity views.
    var icon: String { self == .context ? "gauge.medium" : "clock" }

    /// Window length shown beside the clock icon ("" for context).
    var compactMinutes: String {
        switch self {
        case .context:    return ""
        case .history1s:  return "1"
        case .history10s: return "10"
        case .history60s: return "60"
        }
    }

    var tooltip: String {
        switch self {
        case .context:    return "Context utilization (click to cycle to history view)"
        case .history1s:  return "Activity over the last 1 minute (60 buckets × 1s)"
        case .history10s: return "Activity over the last 10 minutes (60 buckets × 10s)"
        case .history60s: return "Activity over the last 60 minutes (60 buckets × 1min)"
        }
    }
}

struct SessionListView: View {
    /// Canonical panel width. Referenced by `MenuBarController` for the
    /// initial NSPanel contentRect so SwiftUI's `.frame(width:)` and the
    /// panel placeholder size can't drift apart.
    static let panelWidth: CGFloat = 380

    @EnvironmentObject var sessionManager: SessionManager
    // Only reaches the adapter-icon fallback in the quota chip, which
    // re-tints it as a template — but the variant is the view's to pick,
    // never the process's (#1509).
    @Environment(\.colorScheme) private var colorScheme
    /// The zone and locale the quota tooltip's clock renders in (#1663).
    /// Defaults are `NSTimeZone.default` / `Locale.autoupdatingCurrent`, which
    /// is exactly what the unset `DateFormatter` this replaced resolved
    /// through — see `QuotaResetFormat`.
    @Environment(\.formatTimeZone) private var formatTimeZone
    @Environment(\.formatLocale) private var formatLocale
    /// The clock every quota rendering in this panel resolves "now" from
    /// (#1675). Read ONCE per body evaluation and passed down as an argument,
    /// so the chip's three time-dependent answers — which snapshot counts as
    /// stale, where the pace marker sits, and "resets in 4h 12m" — cannot be
    /// computed against three different instants. Its default is
    /// `FormatNow.wallClock`, which is by construction the `Date()` each of
    /// those sites read for itself before.
    @Environment(\.formatNow) private var formatNow
    @EnvironmentObject var gasTownProvider: GasTownProvider
    @EnvironmentObject var updateManager: UpdateManager
    @State private var isQuitButtonHovered = false
    @State private var isSettingsButtonHovered = false
    @State private var isUpdatesButtonHovered = false
    @State private var isHistoryButtonHovered = false
    @State private var showSettings = false
    /// Footer "History" swaps the panel body to the cost-analytics view (#755).
    @State private var showHistory = false
    /// Settings → "Review agent permissions…" swaps the panel body to the
    /// wizard in review mode (issue #570).
    @State private var showPermissionsReview = false
    /// Non-nil while the auto consent wizard is presented: the agent set
    /// LOCKED at presentation time. Locking means a mid-decision detection
    /// flip (agent process exits) can't tear the wizard down, and a newly
    /// detected agent can't inject default-on rows into an open wizard —
    /// it gets its own prompt once this one resolves. reconcileAutoWizard
    /// owns the lifecycle.
    @State private var autoWizardAgents: [String]?
    /// "Decide Later" remembers which agent set was dismissed so the auto
    /// wizard doesn't bounce right back; a different agent appearing (new
    /// signature) re-triggers it.
    @State private var dismissedWizardSignature: String?
    @AppStorage("displayMode") private var displayModeRaw: String = DisplayMode.context.rawValue
    @AppStorage("showQuotaForecast") private var showQuotaForecast: Bool = true
    // Shared timeframe for all provider usage chips; clicking any chip cycles
    // it. Independent of the project-cost timeframe (`projectCostTimeframe`).
    @AppStorage("usageCostTimeframe") private var usageCostTimeframeRaw: String = CostTimeframe.day.rawValue
    // The quota accounts hidden in Settings (#2163). An `@AppStorage`, so
    // toggling a row there re-renders the chip strip with no other signal.
    @AppStorage(HiddenQuotaAccounts.storageKey) private var hiddenQuotaAccountsRaw: String = ""

    private var displayMode: DisplayMode { DisplayMode(rawValue: displayModeRaw) ?? .context }
    private var hiddenQuotaAccounts: Set<String> { Set(HiddenQuotaAccounts.decode(hiddenQuotaAccountsRaw).keys) }
    private var usageCostTimeframe: CostTimeframe { .from(usageCostTimeframeRaw) }
    private func cycleUsageTimeframe() { usageCostTimeframeRaw = usageCostTimeframe.next().rawValue }

    /// Stable identity of a wizard's agent set, for the "Decide Later"
    /// suppression below. One formatter, because the signature is written
    /// at dismissal and compared at presentation — two spellings drift.
    private func wizardSignature(_ names: [String]) -> String {
        names.sorted().joined(separator: ",")
    }

    /// Reconciles auto-wizard visibility with the consent snapshot (#570).
    /// Presentation: a detected agent has pending permissions and the set
    /// wasn't just dismissed. Dismissal: every LOCKED agent has no pending
    /// permissions left — i.e. answered, here or on the web dashboard
    /// (first answer wins) — AND none of their consent effects failed
    /// (#1362), so a grant whose Apply blew up keeps the wizard up to
    /// report it instead of closing on a success that installed nothing.
    /// "Decide Later" remains the escape hatch for a failure the user
    /// can't fix right now. A detection flip alone (agent exited while the
    /// user is deciding) never dismisses an open wizard.
    private func reconcileAutoWizard() {
        let snapAgents = sessionManager.permissionsSnapshot?.agents ?? []
        if let locked = autoWizardAgents {
            let stillPending = locked.contains { name in
                snapAgents.first(where: { $0.name == name })?
                    .hasUnresolvedPermissions ?? false
            }
            if !stillPending {
                autoWizardAgents = nil
            }
        }
        if autoWizardAgents == nil {
            let names = sessionManager.pendingWizardAgents.map(\.name).sorted()
            if !names.isEmpty && dismissedWizardSignature != wizardSignature(names) {
                autoWizardAgents = names
            }
        }
    }

    var body: some View {
        Group {
            if showSettings {
                SettingsView(
                    isPresented: $showSettings,
                    showPermissionsReview: $showPermissionsReview,
                    sessionManager: sessionManager
                )
            } else if showHistory {
                HistoryView(onClose: { showHistory = false })
            } else if showPermissionsReview {
                PermissionWizardView(mode: .review, onClose: { showPermissionsReview = false })
            } else if let locked = autoWizardAgents {
                PermissionWizardView(
                    mode: .auto,
                    lockedAgents: locked,
                    onClose: {
                        // "Decide Later": suppress until the pending set
                        // changes (or next app launch — consent stays
                        // pending daemon-side).
                        //
                        // Keyed on the agents THIS wizard presented, not
                        // on the live pending set: a failed effect now
                        // pins the wizard open (#1362), making "Decide
                        // Later" the only exit, and by then the live set
                        // can name a DIFFERENT agent detected meanwhile —
                        // suppressing a prompt the user never saw.
                        dismissedWizardSignature = wizardSignature(locked)
                        autoWizardAgents = nil
                    }
                )
            } else {
                mainPanel
            }
        }
        .onAppear { reconcileAutoWizard() }
        .onChange(of: sessionManager.permissionsSnapshot) { _ in reconcileAutoWizard() }
    }

    private var mainPanel: some View {
        Group {
            VStack(alignment: .leading, spacing: 0) {
                // #1802: a daemon-wide fault sits ABOVE the session list, not
                // below it with the other banners. It is the one condition that
                // changes how everything under it should be read — while the
                // daemon is not answering, every row below is stale — so a
                // reader has to meet it before the rows, not after them.
                if let daemonError = sessionManager.daemonErrorSummary {
                    DaemonErrorBanner(summary: daemonError)
                    Divider()
                }

                if sessionManager.apiGroups.isEmpty && sessionManager.sessions.isEmpty {
                    emptyStateView
                } else {
                    sessionHeaderView
                    Divider()
                    groupListContent
                }

                if let error = sessionManager.lastError {
                    Divider()
                    errorView(error)
                }

                // #1385: a granted permission whose effect is not in force
                // is reported here, in the main panel, rather than only in
                // the wizard — a startup re-apply failure otherwise reaches
                // nobody who does not open Settings. Review is a button,
                // never automatic (see UnappliedGrantsBanner).
                if let summary = sessionManager.permissionsSnapshot?.unappliedGrantSummary {
                    Divider()
                    UnappliedGrantsBanner(summary: summary) {
                        showPermissionsReview = true
                    }
                }

                Divider()
                HStack(spacing: 0) {
                    Button(action: { showHistory = true }) {
                        Text("History")
                            .foregroundColor(.secondary)
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 8)
                            .background(isHistoryButtonHovered ? IrrColors.surfaceHover : Color.clear)
                            .contentShape(Rectangle())
                            .onHover { hovering in
                                isHistoryButtonHovered = hovering
                            }
                    }
                    .buttonStyle(.plain)
                    .tooltip("View historical cost analytics")

                    Divider().frame(height: 20)

                    Button(action: { showSettings = true }) {
                        Text("Settings\u{2026}")
                            .foregroundColor(.secondary)
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 8)
                            .background(isSettingsButtonHovered ? IrrColors.surfaceHover : Color.clear)
                            .contentShape(Rectangle())
                            .onHover { hovering in
                                isSettingsButtonHovered = hovering
                            }
                    }
                    .buttonStyle(.plain)
                    .tooltip("Open settings panel")

                    Divider().frame(height: 20)

                    Button(action: { updateManager.checkForUpdates() }) {
                        Text("Updates\u{2026}")
                            .foregroundColor(.secondary)
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 8)
                            .background(isUpdatesButtonHovered ? IrrColors.surfaceHover : Color.clear)
                            .contentShape(Rectangle())
                            .onHover { hovering in
                                isUpdatesButtonHovered = hovering
                            }
                    }
                    .buttonStyle(.plain)
                    .tooltip("Check for app updates")

                    Divider().frame(height: 20)

                    Button(action: { NSApplication.shared.terminate(nil) }) {
                        Text("Quit")
                            .foregroundColor(.secondary)
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 8)
                            .background(isQuitButtonHovered ? IrrColors.surfaceHover : Color.clear)
                            .contentShape(Rectangle())
                            .onHover { hovering in
                                isQuitButtonHovered = hovering
                            }
                    }
                    .buttonStyle(.plain)
                    .tooltip("Quit Irrlicht")
                }
            }
            .frame(width: Self.panelWidth)
            .background(Color(NSColor.windowBackgroundColor))
        }
    }

    // MARK: - Group List (renders apiGroups directly)

    // Cap for the session-list area. Below this, the panel grows with content.
    // Above this, the panel locks at 560pt and the list scrolls internally.
    private static let groupListMaxHeight: CGFloat = 560

    private var groupListContent: some View {
        // Single ScrollView with .fixedSize(vertical:) — reports its
        // content's ideal height up to the parent, so the MenuBarExtra
        // popover sizes itself to exactly that (capped at 560pt).
        // Collapsing a group shrinks the ideal height, which propagates
        // dynamically with no branch-switching (the source of flicker
        // the user saw).
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(sessionManager.apiGroups) { group in
                    GroupView(group: group)
                }
            }
        }
        .frame(maxHeight: Self.groupListMaxHeight)
        .fixedSize(horizontal: false, vertical: true)
        // Kill any inherited animation on this subtree — any fade/slide
        // transition on collapse races the popover's own resize and
        // produces a flash.
        .transaction { $0.disablesAnimations = true }
    }
    
    // MARK: - Empty State

    private var emptyStateView: some View {
        VStack(spacing: 8) {
            Image(nsImage: OffFlameImage.overlaySlashed)

            Text("No coding agent sessions detected")
                .font(.headline)
                .foregroundColor(.secondary)

            Text("Start a coding agent session to see it here.")
                .font(.caption)
                .foregroundColor(.secondary)
                .multilineTextAlignment(.center)
        }
        .frame(maxWidth: .infinity)
        .padding(20)
    }

    // MARK: - Session Header

    private var sessionHeaderView: some View {
        HStack {
            HStack(spacing: 6) {
                headerTitleView

                // Em-dash + glyphs are visually redundant once any quota
                // chip is filling the slot — the chip already implies
                // session activity. Hide them while a chip is present.
                // The clock is an argument here only because the derivation
                // takes one; emptiness is decided by whether any session
                // carries a snapshot at all, which no instant can change.
                // Hidden accounts (#2163) count as absent, so hiding every
                // account brings the glyphs back.
                if Self.quotaChipData(sessions: sessionManager.sessions,
                                      hiddenAccounts: hiddenQuotaAccounts,
                                      now: formatNow()).isEmpty
                    || !showQuotaForecast {
                    Text("—")
                        .foregroundColor(.secondary)

                    sessionIconsView
                }
            }

            Spacer()

            Button {
                let next = displayMode.next()
                displayModeRaw = next.rawValue
                if next.isHistory {
                    sessionManager.setHistoryGranularity(next.granularitySec)
                }
            } label: {
                HStack(spacing: 1) {
                    Image(systemName: displayMode.icon)
                    if displayMode.isHistory {
                        Text(displayMode.compactMinutes)
                            .font(.system(size: 9, weight: .semibold, design: .monospaced))
                    }
                }
                .font(.system(size: 11))
                .foregroundColor(displayMode.isHistory ? IrrColors.working : .secondary)
                .frame(minWidth: 16)
                // A guard, not a fix: keeps the history-minutes digits from
                // ever being the width a crowded quota strip takes (#2063).
                // A rendered replica of this header with 1-6 providers showed
                // the digits intact with or without it (the strip's flexible
                // bars shrink instead); a replica that gave the strip layout
                // priority truncated them, which is the case this protects.
                .fixedSize()
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .tooltip(displayMode.tooltip)
            .id("mode-cycle-btn")

            summaryCollapseAllButton

            statusIndicator
        }
        .padding(.horizontal, IrrSpacing.sp3)
        .padding(.vertical, IrrSpacing.sp2)
        .onAppear {
            if displayMode.isHistory {
                sessionManager.setHistoryGranularity(displayMode.granularitySec)
            }
        }
    }

    /// Header control that flips the global display mode for every
    /// session's question pill at once (issue #985): collapsed, or
    /// waiting-only (show it only for sessions currently blocked on the
    /// user). No third "expand all" state.
    private var summaryCollapseAllButton: some View {
        let waiting = sessionManager.summaryDisplayMode == .waiting
        return Button {
            sessionManager.summaryDisplayMode = waiting ? .collapsed : .waiting
        } label: {
            Image(systemName: waiting ? "rectangle.compress.vertical" : "hourglass")
                .font(.system(size: 11))
                .foregroundColor(.secondary)
                .frame(width: 16)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .tooltip(waiting ? "Collapse all pending questions" : "Show questions for sessions waiting on you")
        .accessibilityIdentifier("summary-collapse-all")
    }

    /// Header slot shown to the left of the session glyphs. Renders one
    /// chip per subscription provider whose sessions have surfaced quota
    /// data (Anthropic, OpenAI, …) — matching mockups 2 and 3 in
    /// issue #309. Up to `QuotaChipLayout.maxInline` chips share the header
    /// width, packing tighter as the count grows (#2063); past that, the
    /// first `maxBesideOverflow` render and the rest collapse into a single
    /// "+N more" chip whose tooltip lists what's hidden (mockup 3). Empty
    /// when no provider has a snapshot; the app version lives in Settings
    /// rather than competing for this slot.
    @ViewBuilder
    private var headerTitleView: some View {
        if showQuotaForecast {
            let chips = Self.quotaChipData(sessions: sessionManager.sessions,
                                           hiddenAccounts: hiddenQuotaAccounts,
                                           now: formatNow())
            if !chips.isEmpty {
                let layout = QuotaChipLayout.forChipCount(chips.count)
                let visible = Array(chips.prefix(layout.visibleCount))
                let hidden = Array(chips.dropFirst(layout.visibleCount))
                HStack(alignment: .top, spacing: layout.density.chipSpacing) {
                    ForEach(visible) { chip in
                        quotaChipView(chip, density: layout.density)
                    }
                    if !hidden.isEmpty {
                        quotaOverflowChip(hidden: hidden)
                    }
                }
            } else {
                EmptyView()
            }
        } else {
            // User opted out of the quota chip in Settings — show the
            // app name so the header isn't a bare em-dash. Version is
            // still tucked into the Settings footer per the maintainer's
            // request from #309.
            Text("Irrlicht")
                .font(.headline)
                .foregroundColor(.primary)
        }
    }

    /// The "+N more" chip; see `QuotaOverflowPill`. Its tooltip lists each
    /// hidden provider with its headline metric (mockup 3 in issue #309).
    private func quotaOverflowChip(hidden: [QuotaWidgetData]) -> some View {
        QuotaOverflowPill(hiddenCount: hidden.count)
            .tooltip(hidden.map { Self.quotaOverflowSummary($0, now: formatNow()) }.joined(separator: "\n"))
    }

    /// One line in the overflow tooltip: "<plan or provider>: <headline>".
    /// Subscription chips show the imminent window's percent; usage chips
    /// show the cumulative spend headline, or an API key's balance (#2009). A
    /// key's line also names the key, because two keys share a provider.
    /// The open limit resets follow, when there are any (#2380).
    static func quotaOverflowSummary(_ d: QuotaWidgetData, now: Date) -> String {
        let resets = QuotaResets(d.snapshot, now: now)?.chipText(.regular)
        return quotaOverflowHeadline(d) + (resets.map { " · " + $0 } ?? "")
    }

    private static func quotaOverflowHeadline(_ d: QuotaWidgetData) -> String {
        var label = d.snapshot.tierLabel ?? RateLimitInfo.providerDisplayName(d.providerKey)
        if !d.snapshot.keyQuotaID.isEmpty {
            label += " · " + RateLimitInfo.accountLine(ref: d.snapshot.bucketRef)
        }
        switch d.mode {
        case .subscription:
            if let imm = d.imminent {
                return "\(label): \(Int(imm.usedPercent.rounded()))%"
            }
            return label
        case .usage:
            if let balance = QuotaBalance.fullText(d.snapshot) { return "\(label): \(balance)" }
            let cost = d.totalCostUSD > 0 ? Self.formatUsageCost(d.totalCostUSD) : "—"
            return "\(label): \(cost)"
        }
    }

    /// Render mode for a provider chip. Subscription chips show the
    /// provider-emitted quota bars; usage chips show cumulative spend across all
    /// sessions on that provider.
    enum QuotaMode {
        case subscription
        case usage
    }

    /// One chip's worth of data: render mode, a representative snapshot
    /// for icon + tooltip lookup, the session that carries it, the
    /// most-imminent window (subscription only), and the summed spend
    /// (usage only). `id` is the account bucket key
    /// (`RateLimitInfo.accountBucketKey`) so SwiftUI ForEach has a stable identity.
    ///
    /// Deliberately carries **no** `isStale` since #1675. It used to, and that
    /// made staleness a second spelling of a fact already implied by
    /// `snapshot` — `snapshotIsStale(snapshot, now:)` returns the merge's own
    /// verdict for every path through `mergeIntoBuckets` (locked by
    /// `QuotaChipClockTests.testTheMergeNeverKeepsASnapshotWhoseStalenessDisagreesWithIt`),
    /// so the two could only ever differ by drifting. Dropping it is also what
    /// lets the flip be graded where it is *visible*: the chip re-derives it
    /// inside `QuotaStaleDimmed`, from that subtree's `\.formatNow`, which a
    /// snapshot host can pin and a test can rasterise twice.
    struct QuotaWidgetData: Identifiable {
        /// The account bucket key (`RateLimitInfo.accountBucketKey`), NOT a
        /// provider key — use `providerKey` for mode preference, cost and icon
        /// lookups (#2095).
        let id: String
        let providerKey: String
        let accountRef: String
        let mode: QuotaMode
        let snapshot: RateLimitInfo
        let session: SessionState
        let imminent: RateLimitWindowInfo?
        let totalCostUSD: Double
    }

    /// All chips to render, one per confirmed account plus one per provider
    /// for its unconfirmed sessions (#2136). See `mergeIntoBuckets` for the
    /// bucketing rules.
    ///
    /// `static` and pure since #1675: `now` is a required argument, so the
    /// staleness branch below is decided by an input rather than by the
    /// machine, and `headerTitleView` passes the one `\.formatNow()` read it
    /// makes per body evaluation. A call site with nothing to pass is
    /// `error: missing argument for parameter 'now' in call` — #1659's shape,
    /// which is what #1663 adopted for `QuotaResetFormat` and what this
    /// extends.
    ///
    /// `hiddenAccounts` holds the account bucket keys the user hid in Settings
    /// (#2163). Their chips are dropped after bucketing, so a hidden account
    /// never changes which snapshot represents another bucket. It is required,
    /// like `now`: the Settings account rows pass `[]` because they must list
    /// hidden accounts too, and the popover passes the stored set.
    static func quotaChipData(sessions: [SessionState],
                              hiddenAccounts: Set<String>,
                              now: Date) -> [QuotaWidgetData] {
        var byProvider: [String: ChipBucket] = [:]
        for session in sessions {
            mergeIntoBuckets(session: session, into: &byProvider, now: now)
        }
        let chips = byProvider
            .map { id, b in b.toWidgetData(id: id) }
            .sorted { $0.id < $1.id }
        return HiddenQuotaAccounts.visible(chips, hidden: hiddenAccounts) { $0.id }
    }

    /// True when any of `snap`'s windows has already reset at `now` — the
    /// snapshot describes a window the provider has rolled over without us
    /// seeing a fresh tick.
    ///
    /// The one implementation of the chip's staleness test (#1675). It is a
    /// **discrete** function of the clock, which is what makes it a sharper
    /// snapshot hazard than the pace marker: a reference recorded a minute
    /// before a fixture's `resetsAt` is correct, and permanently wrong a minute
    /// later. Callers pass the clock they render against; nothing here reads
    /// one.
    static func snapshotIsStale(_ snap: RateLimitInfo, now: Date) -> Bool {
        snap.windows.contains(where: { $0.resetsAt <= now })
    }

    /// Mutable accumulator for one account bucket while folding
    /// sessions into chips.
    struct ChipBucket {
        let providerKey: String
        let accountRef: String
        var snapshot: RateLimitInfo
        var session: SessionState
        var imminent: RateLimitWindowInfo?
        var totalCostUSD: Double
        var mode: QuotaMode
        /// True when any window's resetsAt is at or before now — the
        /// snapshot describes a window the provider has rolled over
        /// without us seeing a fresh tick. Surfaced via dimmer chip
        /// rendering + tooltip note rather than dropped entirely, so
        /// users see the last-known state instead of an empty header.
        var isStale: Bool

        func toWidgetData(id: String) -> QuotaWidgetData {
            QuotaWidgetData(
                id: id,
                providerKey: providerKey,
                accountRef: accountRef,
                mode: mode,
                snapshot: snapshot,
                session: session,
                imminent: imminent,
                totalCostUSD: totalCostUSD
            )
        }
    }

    /// Fold one session's snapshot into the account buckets.
    ///
    /// Skips sessions without a snapshot and snapshots with any window
    /// past `resetsAt` — same rule as the daemon-side stale check, but
    /// applied here too because persisted ready sessions retain their
    /// last-known data on disk and bypass the daemon recompute.
    ///
    /// Within a bucket the representative snapshot is the **freshest**
    /// sample (largest `sampledAt`). An earlier rule — "highest
    /// `usedPercent`" — locked the chip onto stale ready sessions: a
    /// finished Anthropic session whose 5h window had rolled over at
    /// 16% would beat every fresh active session reading 2% post-
    /// rollover, leaving the chip stuck on the bad data forever. The
    /// bucket is account-scoped so all live sessions on a single
    /// account report identical numbers anyway; freshness only matters
    /// when one session has gone stale. The exception is a provider's
    /// "Account unconfirmed" bucket (`<provider>|unconfirmed`, #2136): it
    /// holds every session whose account is unconfirmed, so with two
    /// accounts and no confirmed ref its reading can alternate between
    /// them, as every chip did before #2095. Confirming the account (the
    /// agent's account consent) gives each its own bucket again.
    ///
    /// `totalCostUSD` sums cumulative `estimatedCostUSD` across every
    /// matching session; it now feeds only the tooltip / accessibility
    /// label ("cumulative spend across active sessions"). The usage chip
    /// itself renders the daemon's windowed per-provider rollup
    /// (`SessionManager.providerCosts`), not this cumulative figure.
    ///
    /// `now` is a required argument since #1675 — it used to be a `Date()` read
    /// two lines down, which decided `isStale` and therefore the chip's
    /// opacity. It is also read ONCE for the whole fold now rather than once
    /// per session, so two sessions in the same evaluation cannot be judged
    /// stale against two different instants.
    static func mergeIntoBuckets(session: SessionState,
                                 into buckets: inout [String: ChipBucket],
                                 now: Date) {
        guard let snap = session.metrics?.rateLimit else { return }
        let snapIsStale = snapshotIsStale(snap, now: now)
        let providerKey = snap.bucketProviderKey(adapter: session.adapter)
        let key = snap.accountBucketKey(adapter: session.adapter)
        let mode = resolveChipMode(snap: snap, providerKey: providerKey)
        let imminent = snap.imminentWindow
        let sessionCost = session.metrics?.estimatedCostUSD ?? 0
        if var existing = buckets[key] {
            // Subscription wins over usage when both paths are seen
            // (rare — one OAuth account on both subscription and API
            // key): the bars are the richer signal. Trade-off: this
            // can replace a fresh usage entry with a stale subscription
            // one, losing recency in service of richer rendering. The
            // mixed-mode case is uncommon enough that we accept it
            // rather than introduce a "prefer fresh except when…"
            // tiebreaker.
            if existing.mode == .usage && mode == .subscription {
                existing.mode = .subscription
                existing.snapshot = snap
                existing.session = session
                existing.imminent = imminent
                existing.isStale = snapIsStale
            } else if existing.isStale && !snapIsStale {
                // Always prefer a fresh snapshot over a stale one,
                // regardless of which has the higher sampledAt — a
                // pre-rollover snapshot can be "newer" by timestamp
                // but still describe a window that already reset.
                existing.snapshot = snap
                existing.session = session
                existing.imminent = imminent
                existing.isStale = false
            } else if existing.isStale == snapIsStale && snap.sampledAt > existing.snapshot.sampledAt {
                existing.snapshot = snap
                existing.session = session
                existing.imminent = imminent
            }
            existing.totalCostUSD += sessionCost
            buckets[key] = existing
        } else {
            buckets[key] = ChipBucket(
                providerKey: providerKey,
                accountRef: snap.accountRef,
                snapshot: snap,
                session: session,
                imminent: imminent,
                totalCostUSD: sessionCost,
                mode: mode,
                isStale: snapIsStale
            )
        }
    }

    /// Resolve which chip variant to render for a snapshot, honouring
    /// the user's per-provider preference (Settings → Providers) and
    /// falling back to auto-detection from snapshot shape.
    ///
    /// Auto rule (issue #1995): windowed quota data means subscription; a
    /// credits balance with no windows means the API-key / usage path.
    /// Previously keyed off `planType` being empty — a generic tier-name
    /// field with no bearing on which shape a snapshot actually carries,
    /// same reasoning `RateLimitInfo.providerKey` no longer reads
    /// it — which also brings this back in step with `quotaChips.js`'s
    /// `chipModeFor` (see that file's header comment: the two clients are
    /// meant to agree on this verdict for the same snapshot, and briefly
    /// didn't). An API key is billed by use whether or not its balance is
    /// known (#2009).
    static func resolveChipMode(snap: RateLimitInfo, providerKey: String) -> QuotaMode {
        let preference = ProviderModePreference.current(for: providerKey)
        switch preference {
        case .subscription: return .subscription
        case .usage: return .usage
        case .auto:
            if !snap.windows.isEmpty { return .subscription }
            if snap.credits != nil { return .usage }
            if snap.quotaScope == RateLimitInfo.quotaScopeAPIKey { return .usage }
            return .subscription
        }
    }

    /// The credits sub-line for a usage-mode chip's tooltip, or nil when
    /// there's nothing worth reporting. Extracted from `quotaTooltip`
    /// (#1995) so it's independently testable — mirrors `usageCreditsLine`
    /// in `quotaChips.js` exactly, including the currency and zero-balance
    /// handling.
    ///
    /// What one API key has left is not always a balance: an OpenRouter reading
    /// is the tightest of a key limit, a budget and the credits. So under that
    /// `scope` the line says only that it is left to spend, and the chip's
    /// product names which of them it is (#2009).
    static func usageCreditsLine(_ credits: CreditsInfo?, scope: String? = nil) -> String? {
        guard let credits else { return nil }
        if credits.unlimited == true { return "Credits: unlimited" }
        if let balance = credits.observedBalance {
            return (scope == RateLimitInfo.quotaScopeAPIKey ? "Left to spend: " : "Credits balance: ")
                + QuotaBalance.withUnit(QuotaBalance.cents(balance), currency: credits.currency)
        }
        if credits.hasCredits { return "Credits: available" }
        // A credits object with no figure in it: whoever filled it in named no
        // balance. Only an absent object (nil above) has nothing to report
        // (#2009).
        return "Credits balance: not reported"
    }

    /// The tooltip's note for a reading whose last retrieval failed, or nil.
    /// Mirrors the web's `retrievalFailureLine`: `retrievalFailure` is a word the
    /// provider's adapter chose, not an enum, so it is matched by pattern and an
    /// unknown one still reads as "failed".
    ///
    /// An API key's "failed" line does not call the reading old (#2009).
    /// OpenRouter answers for a key in two requests, so the amount can be fresh
    /// while the request that might have shown a tighter bound failed.
    static func retrievalFailureLine(_ snapshot: RateLimitInfo) -> String? {
        guard let failure = snapshot.retrievalFailure, !failure.isEmpty else { return nil }
        func matches(_ pattern: String) -> Bool {
            failure.range(of: pattern, options: [.regularExpression, .caseInsensitive]) != nil
        }
        if matches("unsupported|not_supported|no_quota") {
            return "⚠️ this provider doesn't expose a quota irrlicht can read"
        }
        if matches("auth|denied|permission|expired") {
            return "⚠️ permission denied (\(failure)) — reconnect this provider account"
        }
        if snapshot.quotaScope == RateLimitInfo.quotaScopeAPIKey {
            return "⚠️ last refresh failed (\(failure)) — this may be out of date or incomplete"
        }
        return "⚠️ retrieval failed (\(failure)) — showing the last known reading"
    }

    /// The tooltip lines of a usage-mode chip: the spend and the credits line.
    /// A chip whose body is a balance (#2009) leads with the balance, and
    /// carries the windowed spend its body no longer shows. `providerSpend` is
    /// the daemon's per-provider rollup, so it covers every key of the
    /// provider.
    static func usageTooltipLines(_ d: QuotaWidgetData, providerSpend: Double, frame: CostTimeframe) -> [String] {
        let spend = "\(formatUsageCost(d.totalCostUSD)) · cumulative spend across active sessions"
        let credits = usageCreditsLine(d.snapshot.credits, scope: d.snapshot.quotaScope)
        guard QuotaBalance.amountLeft(d.snapshot) != nil else { return [spend, credits].compactMap { $0 } }
        return [
            credits,
            QuotaBalance.componentsLine(d.snapshot.credits),
            spend,
            formatUsageCost(providerSpend) + frame.suffix
                + " · estimated spend on \(RateLimitInfo.providerDisplayName(d.providerKey)), all keys",
        ].compactMap { $0 }
    }

    /// The tooltip's opening lines: the tier, then whose quota it is. An API
    /// key has no plan to lead with, so its chip leads with the provider.
    static func quotaTooltipHeading(_ d: QuotaWidgetData) -> [String] {
        let who = RateLimitInfo.accountLine(ref: d.snapshot.bucketRef)
        guard d.snapshot.keyQuotaID.isEmpty else {
            return [d.snapshot.tierLabel ?? RateLimitInfo.providerDisplayName(d.providerKey),
                    who + " (Irrlicht's own label, not part of the key)"]
        }
        return [d.snapshot.tierLabel, who].compactMap { $0 }
    }

    /// The chip-style header widget. Dispatches on mode:
    ///   - subscription → provider icon + its reported quota bars (mockup 1/2)
    ///   - usage        → provider icon + windowed spend, click-to-cycle (mockup 2),
    ///     or an API key's prepaid balance (#2009)
    @ViewBuilder
    private func quotaChipView(_ d: QuotaWidgetData, density: QuotaChipDensity) -> some View {
        // Stale snapshots render at half opacity so the user can tell the data
        // pre-dates the current window — the values are still visible (better
        // than an empty header) but visibly muted, and the tooltip names the
        // staleness explicitly. Since #1675 the dimming lives in
        // `QuotaStaleDimmed`, which decides it from ITS OWN subtree's
        // `\.formatNow`: this is the one pixel-visible consequence of the
        // chip's clock, and a wrapper is what lets a test rasterise it under
        // two pinned clocks. The modifier order is unchanged — the tooltip
        // still applies outside the opacity. A reading whose last retrieval
        // failed is dimmed there too (#2009).
        QuotaStaleDimmed(snapshot: d.snapshot) {
            HStack(spacing: density.iconSpacing) {
                // Provider icon (Anthropic / OpenAI) when we can infer one;
                // otherwise fall back to the adapter icon so the chip never
                // appears iconless. The quota bucket is provider-scoped, so
                // the provider mark is the more meaningful brand.
                //
                // `.resizable().frame(...)` is load-bearing: `NSImage(data:)`
                // on an SVG decodes inconsistently depending on the path's
                // complexity — the Anthropic single-path mark lands at the
                // SVG's declared 14×14 size, but the OpenAI multi-path knot
                // decoded at viewBox-native 24×24, dominating the chip and
                // pushing the body out of view. Forcing the SwiftUI frame
                // normalises both regardless of underlying decode quirks.
                if let icon = ProviderIconRegistry.image(forKey: d.snapshot.providerKey)
                    ?? d.session.adapterIcon(isDark: colorScheme == .dark) {
                    Image(nsImage: icon)
                        .resizable()
                        .renderingMode(.template)
                        .frame(width: 14, height: 14)
                        .foregroundColor(.primary)
                }
                VStack(alignment: .leading, spacing: 1) {
                    switch d.mode {
                    case .subscription:
                        if d.snapshot.windows.isEmpty {
                            // Subscription forced (or auto-detected) but the snapshot
                            // carries no rate-limit windows. Symmetric with the usage
                            // zero-state: a short phrase rather than an empty chip.
                            Text(density.isFlexible ? "no data" : "no subscription data")
                                .font(.system(size: 9, design: .monospaced))
                                .foregroundColor(.secondary)
                                .lineLimit(1)
                                .frame(minWidth: density.usageMinWidth, alignment: .leading)
                        } else {
                            VStack(alignment: .leading, spacing: 1) {
                                ForEach(d.snapshot.windows, id: \.windowMinutes) { window in
                                    QuotaWindowRow(window: window, density: density)
                                }
                            }
                        }
                    case .usage:
                        if let balance = QuotaBalance.bodyLines(d.snapshot, density: density) {
                            QuotaBalanceBody(lines: balance, density: density)
                        } else {
                            quotaUsageBody(d, density: density)
                        }
                    }
                    QuotaResetsLine(snapshot: d.snapshot, density: density)
                }
            }
        }
        .tooltip(quotaTooltip(d, now: formatNow()))
    }

    /// Usage-mode chip body — windowed spend on this provider for the
    /// currently selected timeframe, with a "spend" subtitle. Click to
    /// cycle the timeframe (day → week → month → year), mirroring the
    /// project-group cost text; the choice is shared across all usage
    /// chips via `usageCostTimeframe`. Always 2 lines so the chip has the
    /// same height as the usual two-row subscription variant and the two
    /// render cleanly side-by-side in the header.
    ///
    /// Sourced from the daemon's per-provider cost rollup (`provider_costs`),
    /// keyed by the chip's bare providerKey (`d.providerKey`, not the account
    /// bucket id). A project can mix providers, so this can't be re-derived
    /// from group costs client-side. When a provider has no spend in the window we render `$0 / <frame>` — a
    /// windowed zero is honest (matches the project cost display), so there's
    /// no separate em-dash zero-state.
    ///
    /// `provider_costs` can now carry a reserved `"unattributed"` key (issue
    /// #1996) for cost rows with no confirmed billing attribution. This
    /// lookup is a plain dictionary read
    /// (`sessionManager.providerCosts[d.providerKey]`) with no filtering, so
    /// it would resolve that key fine — but `d.providerKey` only ever takes
    /// values `quotaChipData` derives (a confirmed provider, or its own
    /// `unknown:<adapter>` no-evidence fallback), never
    /// `"unattributed"` (that bucket has no session-level identity to key a
    /// chip on). So no code changed here: this function was already generic
    /// over the key, and nothing today builds a chip that would ask it for
    /// the unattributed bucket. Read (not edited) `quotaChipData` above and
    /// #1995's own triage decision before concluding a chip should exist for
    /// it — that is #1995's territory (chip identity/bucketing), not this
    /// ticket's; see #1996's report for the full audit.
    ///
    /// In the fixed densities a `minWidth: 88` matches the subscription
    /// chip's row width (label + bar + percent) so a usage chip with a short
    /// headline doesn't collapse to an icon-only sliver next to a bars chip.
    /// The flexible densities (#2063) drop it and let the headline truncate —
    /// the chip tooltip carries the full value — and the dense one drops the
    /// "spend" line too.
    @ViewBuilder
    private func quotaUsageBody(_ d: QuotaWidgetData, density: QuotaChipDensity) -> some View {
        Button(action: cycleUsageTimeframe) {
            VStack(alignment: .leading, spacing: 1) {
                Text(Self.formatUsageCost(providerSpend(d)) + usageCostTimeframe.suffix)
                    .font(.system(size: 10, weight: .semibold, design: .monospaced))
                    .foregroundColor(.primary)
                    .lineLimit(1)
                if density.usageShowsSublabel {
                    Text("spend")
                        .font(.system(size: 9, design: .monospaced))
                        .foregroundColor(.secondary)
                }
            }
            .frame(minWidth: density.usageMinWidth, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .tooltip("Click to cycle time frame (day → week → month → year)")
    }

    /// The daemon's spend rollup for the chip's provider in the selected time
    /// frame.
    private func providerSpend(_ d: QuotaWidgetData) -> Double {
        sessionManager.providerCosts[d.providerKey]?[usageCostTimeframe.rawValue] ?? 0
    }

    /// Format the cost headline: zero renders `$0`, tiny costs render
    /// `<$0.01`, normal costs render with two decimals, ≥ $100 drops to
    /// integer dollars to keep the chip from growing. Matches GroupView's
    /// project-cost formatting so the suffix (` / day`, …) reads the same.
    static func formatUsageCost(_ cost: Double) -> String {
        if cost <= 0 { return "$0" }
        if cost < 0.01 { return "<$0.01" }
        if cost >= 100 { return String(format: "$%.0f", cost) }
        return String(format: "$%.2f", cost)
    }

    /// "Expected percent used if you've been pacing evenly through the
    /// window so far." Anchored to `now` — the caller's clock, not the
    /// snapshot's `sampledAt` — so the marker reflects where the user
    /// *should be* at that instant, independent of when the snapshot was
    /// last refreshed.
    ///
    /// `now` is a required argument since #1675; it was a `Date()` read in the
    /// body, which made the marker's x position a continuous function of the
    /// wall clock and therefore unrenderable twice with the same result. The
    /// two callers that can read an environment (`QuotaWindowRow`, and
    /// `SessionListView`'s tooltip) pass `\.formatNow()`; `QuotaMenuBarRenderer`
    /// is rasterised outside SwiftUI and threads the instant
    /// `MenuBarImageBuilder` read down to here.
    ///
    /// Returns nil when the window can't be paced: zero-duration or
    /// missing `resetsAt`. A `resetsAt` already in the past produces a
    /// clamped 100% (marker pinned to the right edge) which combined
    /// with the chip's stale-opacity tint reads naturally as "this
    /// snapshot pre-dates the current window."
    ///
    /// Codex's v1 minute-window quirk (`299` instead of `300`,
    /// `10079` instead of `10080`) is left as-is here — the
    /// ≤60-second drift in the implied window-start time is well
    /// below the resolution the marker conveys visually.
    /// `static` + non-private (like `barColor`) so `QuotaMenuBarRenderer`'s
    /// menu-bar icon can share this exact implementation instead of
    /// re-deriving the same math in a second place.
    static func quotaPacePercent(_ w: RateLimitWindowInfo, now: Date) -> Double? {
        guard w.windowMinutes > 0 else { return nil }
        guard w.resetsAt.timeIntervalSince1970 > 0 else { return nil }
        let windowSeconds = Double(w.windowMinutes) * 60
        let windowStart = w.resetsAt.addingTimeInterval(-windowSeconds)
        let elapsed = now.timeIntervalSince(windowStart)
        let pct = (elapsed / windowSeconds) * 100.0
        return min(100, max(0, pct))
    }

    /// `now` is a required argument here too — every time-dependent line in one
    /// tooltip is built from the single `\.formatNow()` read `quotaChipView`
    /// makes, so "resets in 4h 12m", "26pt over pace" and the staleness note
    /// cannot describe three different instants.
    private func quotaTooltip(_ d: QuotaWidgetData, now: Date) -> String {
        // One formatter for all dates of this tooltip, and none when it has no date.
        lazy var day = QuotaResetFormat.dayFormatter(timeZone: formatTimeZone, locale: formatLocale)
        return Self.quotaTooltipLines(d, providerSpend: providerSpend(d), frame: usageCostTimeframe,
                                      now: now, clock: formatClockTime, day: { day.string(from: $0) })
            .joined(separator: "\n")
    }

    /// The whole tooltip, as a function of its inputs so that a test can read
    /// it. `clock` formats the projected cap, and `day` the expiry of a limit reset, in
    /// the view's own time zone.
    static func quotaTooltipLines(_ d: QuotaWidgetData, providerSpend: Double, frame: CostTimeframe,
                                  now: Date, clock: (Date) -> String, day: (Date) -> String) -> [String] {
        var lines = Self.quotaTooltipHeading(d)
        if Self.snapshotIsStale(d.snapshot, now: now) {
            lines.append("⚠️ snapshot pre-dates current window — waiting for next statusline tick")
        }
        if let failure = Self.retrievalFailureLine(d.snapshot) { lines.append(failure) }
        switch d.mode {
        case .subscription:
            for w in d.snapshot.windows {
                // Provider data is integer-precision (any decimals are
                // floating-point noise from a JSON marshal/unmarshal
                // round-trip on the daemon side, e.g. 7.000000000000001
                // for a value the provider reported as 7). Render as
                // whole percent so the tooltip matches the chip body.
                //
                // Line template:
                //   <window>: <used>% used · <pace verdict> · resets in <when>
                //
                // The earlier shape included an explicit "pace 42%
                // (behind by 26pt)" suffix that grew long enough to
                // wrap mid-parenthesis at the macOS tooltip width.
                // The pace percent is redundant — the delta is the
                // load-bearing signal — so we drop it and put the
                // verdict inline, no parentheses.
                let used = Int(w.usedPercent.rounded())
                let label = Self.quotaWindowLabel(w.windowMinutes)
                let resets = QuotaResetFormat.timeUntil(w.resetsAt, now: now)
                var line = "\(label): \(used)% used · resets in \(resets)"
                if let pace = Self.quotaPacePercent(w, now: now) {
                    let delta = used - Int(pace.rounded())
                    let verdict: String
                    if delta > 0 { verdict = "\(delta)pt over pace" }
                    else if delta < 0 { verdict = "\(-delta)pt under pace" }
                    else { verdict = "on pace" }
                    line = "\(label): \(used)% used · \(verdict) · resets in \(resets)"
                }
                lines.append(line)
            }
            if let eta = d.session.metrics?.rateLimitForecastEta {
                lines.append("Projected cap: \(clock(eta))")
            } else if d.snapshot.windows.contains(where: { $0.usedPercent > 0 }) {
                lines.append("Forecast: won't hit cap this window")
            }
        case .usage:
            lines += Self.usageTooltipLines(d, providerSpend: providerSpend, frame: frame)
        }
        if let reached = d.snapshot.reachedType, !reached.isEmpty {
            lines.append("⚠️ rate limit reached: \(reached)")
        }
        lines += QuotaResets(d.snapshot, now: now)?.tooltipLines(date: day) ?? []
        return lines
    }

    /// `static` + non-private since #1675 so the extracted `QuotaWindowRow`
    /// can label its row with the same implementation rather than a second
    /// copy.
    ///
    /// (`HistoryFormat.quotaWindowLabel` is a THIRD spelling of the same idea
    /// and deliberately not reused, because the two are NOT interchangeable in
    /// general: it does not tolerate Codex v1's 299/10079 off-by-one and rounds
    /// with `%` rather than `>=`, so on a raw `windowMinutes` of 299 it answers
    /// `"299m"` where this answers `"5h"`. Measured before saying so: no
    /// rendering diverges today, because its one caller
    /// (`HistoryView.swift:638`) passes `canonicalWindowMinutes`, which maps
    /// 299 → 300, and filters to exactly 300/10080 first. So this is a note
    /// about why they are not merged here, not a defect — merging them is a
    /// behaviour decision, not a clock fix.)
    static func quotaWindowLabel(_ minutes: Int) -> String {
        // Tolerate Codex v1's 299 / 10079 off-by-one quirk. Codex may report
        // a single weekly window, so label every supplied duration directly.
        switch minutes {
        case 299, 300: return "5h"
        case 10079, 10080: return "7d"
        default:
            if minutes >= 1440 { return "\(minutes / 1440)d" }
            if minutes >= 60 { return "\(minutes / 60)h" }
            return "\(minutes)m"
        }
    }

    /// Pace-aware bar tint. The ramp is driven by how far the fill is
    /// *ahead of* the steady-state pace marker rather than by raw
    /// `used_percent` alone — burning 60% in the first hour of a 5h
    /// window is more alarming than burning 60% in the fourth hour.
    ///
    /// Red is intentionally absent from the fill palette so it doesn't
    /// blur into the red pace marker: high-severity states use orange.
    /// Note: the `IrrColors.pressure*` tokens are misnamed —
    /// `pressureMedium` is system orange and `pressureHigh` is system
    /// red — so we bypass them and use SwiftUI's `.yellow` / `.orange`
    /// directly for unambiguous intent.
    ///
    /// Rules:
    ///   - `used - pace` ≥ 15pt, or `used` ≥ 85% → orange: you're
    ///     burning fast enough to blow the window before reset, or
    ///     the cap is imminent regardless of pace.
    ///   - `used - pace` ≥ 5pt                   → yellow: noticeable
    ///     overshoot but recoverable.
    ///   - otherwise                              → green: on pace or
    ///     behind, plenty of headroom.
    ///
    /// When `pace` is nil (no expiry data on the window) we fall back
    /// to a purely absolute ramp so the chip still has a sensible
    /// color in that edge case.
    ///
    /// Named thresholds for the bar-color ramp. Centralised so tuning
    /// the boundaries doesn't require hunting through the function
    /// body — and so the XCTest reads them by name when it asserts
    /// the boundary behaviour.
    enum QuotaBarThreshold {
        /// Absolute used-percent at which the bar flips to orange
        /// regardless of pace — the cap itself is imminent.
        static let absoluteOrange: Double = 85
        /// `used - pace` overshoot at which the bar flips to orange.
        static let paceDeltaOrange: Double = 15
        /// `used - pace` overshoot at which the bar flips to yellow.
        static let paceDeltaYellow: Double = 5
        /// Absolute used-percent thresholds used as a fallback when
        /// the window has no `resetsAt` and we can't compute a pace.
        static let fallbackOrange: Double = 70
        static let fallbackYellow: Double = 50
    }

    /// Three-way verdict the pace-aware ramp above resolves to, decoupled
    /// from any particular color representation so both the SwiftUI chip
    /// (`barColor`, a `Color`) and the menu-bar icon (`QuotaMenuBarRenderer`,
    /// a bare hex string for SVG) can share the one branching implementation
    /// instead of keeping two hand-synced copies of the same thresholds.
    enum QuotaColorTier {
        case green, yellow, orange
    }

    /// `static` + non-private so XCTests can table-drive the threshold
    /// boundaries without instantiating the view, and so QuotaMenuBarRenderer
    /// can call it directly.
    static func quotaColorTier(used: Double, pace: Double?) -> QuotaColorTier {
        if used >= QuotaBarThreshold.absoluteOrange { return .orange }
        guard let pace = pace else {
            switch used {
            case QuotaBarThreshold.fallbackOrange...: return .orange
            case QuotaBarThreshold.fallbackYellow...: return .yellow
            default: return .green
            }
        }
        let delta = used - pace
        if delta >= QuotaBarThreshold.paceDeltaOrange { return .orange }
        if delta >= QuotaBarThreshold.paceDeltaYellow { return .yellow }
        return .green
    }

    static func barColor(used: Double, pace: Double?) -> Color {
        switch quotaColorTier(used: used, pace: pace) {
        case .green: return IrrColors.pressureLow
        case .yellow: return .yellow
        case .orange: return .orange
        }
    }

    /// Short clock time for the quota tooltip's "Projected cap" line.
    ///
    /// #1663 moved the formatting itself into `QuotaResetFormat`, where the
    /// zone and locale it renders in are required arguments rather than two
    /// more reads of the machine. This wrapper is what supplies them, from the
    /// environment; it stays a method on the view because reading
    /// `@Environment` is only meaningful on a value SwiftUI is updating, and
    /// `quotaTooltip` is called from `body`.
    ///
    /// The tooltip is graded at the formatter and not in pixels, for the reason
    /// #1659 recorded for `HistoryActivityContentView.tooltipText`: `.tooltip(…)`
    /// is an `onHover`-only AppKit bridge that draws into a separate `NSPanel`
    /// and adds nothing to the view tree, so there is nothing for a render test
    /// to read back.
    private func formatClockTime(_ date: Date) -> String {
        QuotaResetFormat.clock(date, timeZone: formatTimeZone, locale: formatLocale)
    }

    private var sessionIconsView: some View {
        HStack(spacing: 2) {
            if sessionManager.sessions.isEmpty {
                Text("○")
                    .font(.system(.body, design: .monospaced))
                    .foregroundColor(.primary)
            } else if sessionManager.sessions.count <= 3 {
                ForEach(sessionManager.sessions.prefix(3), id: \.rowID) { session in
                    SessionStateIcon(state: session.state, size: 12)
                }
            } else {
                Text("\(sessionManager.sessions.count) sessions")
                    .font(.system(.body, design: .monospaced))
                    .foregroundColor(.primary)
            }
        }
    }
    
    private var statusIndicator: some View {
        Circle()
            .fill(statusColor)
            .frame(width: 6, height: 6)
            .shadow(color: statusColor.opacity(0.5), radius: 3)
            // Multi-source: one line per source — "Local — connected" and, for
            // a relay, one line per connected daemon by label.
            .tooltip(sessionManager.connectionTooltip)
            // The dot is the only visible affordance now; VoiceOver
            // needs an explicit label since "Circle" alone tells the
            // user nothing about connection state.
            .accessibilityLabel("Connection: \(sessionManager.connectionTooltip)")
    }

    private var statusColor: Color {
        let aggregate = sessionManager.aggregateConnectionState
        // A stalled reconnect — local (#843) or relay (#846) — is a more
        // severe signal than an ordinary transient "reconnecting" blip —
        // flag it red rather than yellow even though the auto-retry loop is
        // still quietly running. Only when it isn't masked by another
        // healthy source, though — the other connection can be carrying the
        // session list just fine while this one is stuck, and the aggregate
        // already reports that (`.connected` wins in `aggregateConnectionState`).
        //
        // That whole rule — the aggregate mask and both per-source
        // conditions — now lives once, in `DaemonHealth.faults`, and this dot
        // and the daemon-error banner (#1802) read the SAME answer. They used
        // to derive it separately, which is how a red banner could end up
        // beside a green dot.
        if !sessionManager.daemonFaults.isEmpty {
            return IrrColors.wsDisconnected
        }
        switch aggregate {
        case .connected: return IrrColors.wsConnected
        case .connecting, .reconnecting: return IrrColors.wsConnecting
        case .disconnected: return IrrColors.wsDisconnected
        }
    }
    
    // MARK: - Error View
    
    /// The connection/API error band, in the same panel slot as the two
    /// banners and on the same `noticeGround` (#1814) — it had grown that
    /// geometry independently, down to the padding, at its own third alpha.
    ///
    /// It is NOT a `BannerStrip`, and that is deliberate rather than
    /// unfinished. The part the two genuinely shared — the ground — is now
    /// shared. What is left is a different surface: no rows, no lead/reason
    /// pairs, and native warning chrome rather than brand notice chrome. Its
    /// copy is `.secondary` on purpose, because system orange on an orange
    /// wash measures ~2:1 in light mode (#984, the finding behind
    /// `waitingPillText`), and a banner paints its headline in the tint.
    /// Absorbing a rows-less degenerate case would cost `BannerStrip` a second
    /// generic parameter and an explicit accessibility label at both existing
    /// banners, to save six lines here.
    private func errorView(_ error: String) -> some View {
        // System .orange (not IrrColors.waiting) — this is generic warning
        // chrome, not the agent-waiting surface.
        HStack {
            Image(systemName: "exclamationmark.triangle")
                .foregroundColor(.orange)

            Text(error)
                .font(.caption)
                .foregroundColor(.secondary)
                .lineLimit(2)

            Spacer()
        }
        .noticeGround(hue: .orange)
    }
}

// MARK: - Preview

struct SessionListView_Previews: PreviewProvider {
    static var previews: some View {
        SessionListView()
            .environmentObject(GasTownProvider())
            .environmentObject({
                let manager = SessionManager()
                manager.sessions = [
                    SessionState(
                        id: "sess_abc123def456",
                        state: .working,
                        model: "claude-sonnet-4-6",
                        cwd: "/Users/user/projects/multi-cc-bar",  // NOSONAR (swift:S1075) — SwiftUI preview fixture, never runs in production
                        gitBranch: "main",
                        projectName: "multi-cc-bar",
                        firstSeen: Date().addingTimeInterval(-180),
                        updatedAt: Date().addingTimeInterval(-60),
                        eventCount: 5,
                        lastEvent: "UserPromptSubmit",
                        metrics: SessionMetrics(
                            elapsedSeconds: 180,
                            totalTokens: 15000,
                            modelName: "claude-sonnet-4-6",
                            contextWindow: 200000,
                            contextUtilization: 7.5,
                            pressureLevel: "safe",
                            contextWindowUnknown: nil,
                            estimatedCostUSD: nil,
                            lastAssistantText: nil,
                            tasks: nil
                        )
                    )
                ]
                return manager
            }())
    }
}
