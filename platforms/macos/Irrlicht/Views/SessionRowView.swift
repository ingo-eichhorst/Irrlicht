import AppKit
import SwiftUI

// MARK: - Session Row View

struct ContextBar: View {
    let utilization: Double
    let pressureColor: Color
    var label: String? = nil

    var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .leading) {
                RoundedRectangle(cornerRadius: IrrRadius.xs)
                    .fill(IrrColors.trackFill)
                RoundedRectangle(cornerRadius: IrrRadius.xs)
                    .fill(pressureColor)
                    .frame(width: geo.size.width * min(CGFloat(utilization) / 100, 1.0))
                if let label {
                    Text(label)
                        .font(.system(size: 8, weight: .medium, design: .monospaced))
                        .foregroundColor(.secondary.opacity(0.8))
                        .padding(.trailing, 4)
                        .frame(maxWidth: .infinity, alignment: .trailing)
                }
            }
        }
    }
}

/// What the low execution-confidence chip shows (issue #737) — the Swift twin
/// of `executionConfidenceChip` in platforms/web/formatters.js, kept to the
/// same three rules so the two rows cannot disagree:
///
/// - Shown only when the daemon says `execution_confidence_low == true`. The
///   threshold lives daemon-side next to the hedge lexicon; this client never
///   compares the score itself, so a score of 0 is shown and a missing flag
///   is hidden whatever the score.
/// - Text is "? <score>", or "? —" when the flag arrives without a score.
/// - The tooltip is the daemon-composed string, verbatim ("" when absent).
struct ExecutionConfidenceChip: Equatable {
    let text: String
    let tooltip: String

    static func from(_ metrics: SessionMetrics?) -> ExecutionConfidenceChip? {
        guard let metrics, metrics.executionConfidenceLow == true else { return nil }
        let score = metrics.executionConfidence.map(String.init) ?? "\u{2014}"
        return ExecutionConfidenceChip(text: "? " + score,
                                       tooltip: metrics.executionConfidenceTooltip ?? "")
    }
}

struct SessionRowView: View {
    let session: SessionState
    let agentNumber: Int
    var activeSubagentCount: Int = 0
    @AppStorage("debugMode") private var debugMode: Bool = false
    @AppStorage("showCostDisplay") private var showCostDisplay: Bool = false
    // costDisplayMode selects what the cost slot shows — "cost" ($) or "co2"
    // (estimated CO2e), issue #829. App-wide via @AppStorage so clicking any
    // row's figure cycles all rows together, mirroring the web dashboard's
    // localStorage-backed costDisplayMode.
    @AppStorage("costDisplayMode") private var costDisplayModeRaw: String = "cost"
    @AppStorage(PlanCost.Basis.storageKey) private var costBasisRaw: String = PlanCost.Basis.plan.rawValue
    @AppStorage("displayMode") private var displayModeRaw: String = DisplayMode.context.rawValue
    @AppStorage(ContextPressureThreshold.valueKey) private var contextThresholdValue: Double = ContextPressureThreshold.defaultValue
    @AppStorage(ContextPressureThreshold.unitKey) private var contextThresholdUnitRaw: String = ContextPressureThreshold.defaultUnit.rawValue
    @EnvironmentObject var sessionManager: SessionManager
    // The adapter brand mark has a light and a dark tonal variant; pick by
    // the appearance THIS view renders under, not the process's (#1509).
    @Environment(\.colorScheme) private var colorScheme
    @State private var isHovered = false

    private var displayMode: DisplayMode { DisplayMode(rawValue: displayModeRaw) ?? .context }

    /// The row's label, with a lock ahead of it for a numbers-only session
    /// (#2372). Inside the label's own column, so no other column moves; the
    /// tooltip says why.
    private var rowLabelText: Text {
        let label = Text(session.rowLabel ?? "—")
        guard session.numbersOnlyNote != nil else { return label }
        return Text(Image(systemName: "lock.fill")).foregroundColor(.secondary) + Text(" ") + label
    }

    /// ↩ shown next to cost when the session's work was later git-reverted (#373).
    @ViewBuilder private var yieldRevertGlyph: some View {
        if session.yieldState == "reverted" {
            Image(systemName: "arrow.uturn.left")
                .font(.system(size: 8, weight: .bold))
                .foregroundColor(IrrColors.pressureHigh)
        }
    }

    /// Cost/CO2 slot content — click to cycle between $ cost and estimated
    /// CO2e (issue #829), keeping the mode-branching out of `body` so it
    /// doesn't add to this already-large view's complexity at each call site.
    /// `isReverted` preserves the existing yield-revert tooltip nuance in
    /// cost mode; CO2 mode always shows its confidence-tier tooltip. Which cost
    /// it is, `PlanCost.session` decides (#2369).
    @ViewBuilder
    private func costOrCO2Label(_ metrics: SessionMetrics, placeholder: String, isReverted: Bool = false) -> some View {
        let showingCO2 = costDisplayModeRaw == "co2"
        let cost = PlanCost.session(apiUSD: metrics.estimatedCostUSD, usage: session.planUsage, basis: .from(costBasisRaw))
        let costText = cost.isShare ? PlanCost.cellText(cost.usd) : metrics.formattedCost
        let text = (showingCO2 ? metrics.formattedCO2 : costText) ?? placeholder
        let costTooltip = cost.note + (isReverted ? " The session's work was reverted." : "") + " Click to show CO2 estimate."
        let tooltip = showingCO2 ? metrics.co2TierTooltip : costTooltip
        Button(action: { costDisplayModeRaw = showingCO2 ? "cost" : "co2" }) {
            Text(text)
                .font(.system(size: 9, weight: .medium, design: .monospaced))
                .foregroundColor(.secondary)
                .lineLimit(1)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .tooltip(tooltip)
    }

    private var contextThreshold: ContextPressureThreshold {
        ContextPressureThreshold(
            value: contextThresholdValue > 0 ? contextThresholdValue : ContextPressureThreshold.defaultValue,
            unit: ContextPressureThreshold.Unit(rawValue: contextThresholdUnitRaw) ?? ContextPressureThreshold.defaultUnit
        )
    }

    /// Live off the header's global mode and this row's current state
    /// (issue #985) — never snapshotted, so a session that transitions into
    /// `.waiting` while the mode is `.waiting` pops open automatically, and
    /// one that gets answered and moves on collapses again.
    private var summaryCollapsed: Bool {
        switch sessionManager.summaryDisplayMode {
        case .collapsed: return true
        case .waiting: return session.state != .waiting
        }
    }

    /// Session detail block. While waiting, shows the agent's pending question
    /// (orange) — the waiting state is already clear from the row's state icon,
    /// so there's no separate label. It is the only textual pill on the row
    /// (issue #979: the separate purple "user intent" pill was removed — since
    /// it's only ever collected on the same waiting-turn edge as the question,
    /// splitting them into two pills was never a real content distinction). A
    /// `ready` session therefore shows no textual pill, by design. Collapse is
    /// driven globally by the header's collapsed/waiting-only mode; there is no
    /// per-row toggle.
    @ViewBuilder
    private var summaryBlock: some View {
        // Block text is the terse headline (issue #759); the tooltip keeps the
        // full text. Fall back to the full field when the daemon hasn't
        // supplied a headline (older daemon, or pre-headline state). The
        // daemon no longer pre-truncates this to a single-line-sized cut
        // (issue #979), so the pill itself gets more than one line to show it.
        let questionFull = session.state == .waiting ? session.metrics?.lastAssistantText : nil
        let questionLine = session.state == .waiting
            ? (session.metrics?.questionHeadline ?? questionFull)
            : nil
        let showQuestion = (questionLine?.isEmpty == false) && !summaryCollapsed
        if showQuestion, let q = questionLine {
            Text(q)
                .pill(color: IrrColors.waitingPillText, hue: IrrColors.waiting, lineLimit: 3)
                // Surface the full prompt on hover.
                .tooltip(questionFull ?? q)
                .padding(.top, 2)
        }
    }

    /// The red error line (#1802) — why this session failed, under the row
    /// that failed.
    ///
    /// Gated on the STATE, not on the presence of a detail. The daemon's
    /// verdict is `state == .error`; `session.error` is whatever it managed to
    /// say about it, and the recorded transcript shapes routinely carry a
    /// failure with no message and no numbers (copilot's `session.error` with
    /// errorType "query" is exactly that). Keying the line on the detail would
    /// therefore leave the worst-reported failures rendering as a red icon with
    /// nothing under it — the silent case this whole feature exists to end —
    /// so a missing detail falls back to `displayMessage`'s bare statement.
    ///
    /// Shape shared with the context-pressure alert below rather than
    /// invented: `exclamationmark.triangle` + text on the notice wash at
    /// `IrrRadius.sm`, via `alertStrip` (`Views/Notices.swift`). It is
    /// NOT subject to the collapse-all toggle, for the same reason
    /// `cacheBloatBlock` is not — a fault is not optional context.
    ///
    /// Text uses `IrrColors.errorPillText`, not the raw `error` hue: the hue
    /// measures under WCAG AA against this wash in both appearances (#984's
    /// finding, one colour over). The wash itself stays the plain brand hue so
    /// the dots and icons elsewhere are untouched.
    @ViewBuilder
    private var errorBlock: some View {
        if session.state == .error {
            let detail = session.error
            let message = detail?.displayMessage ?? "The session failed"
            let suffix = detail?.detailSuffix ?? ""
            // The suffix goes on its own line rather than beside the message.
            // Sharing one line is what the first recording of this view did,
            // and the 380 pt panel is not wide enough for both at 9 pt: the
            // monospaced counters won the space contest and squeezed the
            // agent's own wording down to "Overloade / d — the…", which is the
            // one part of the line that has to survive.
            VStack(alignment: .leading, spacing: 1) {
                HStack(alignment: .firstTextBaseline, spacing: 4) {
                    Image(systemName: "exclamationmark.triangle")
                        .font(.system(size: 9))
                        .foregroundColor(IrrColors.errorPillText)
                    Text(message)
                        .font(.system(size: 9))
                        .foregroundColor(IrrColors.errorPillText)
                        .lineLimit(2)
                        .truncationMode(.tail)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 0)
                }
                if !suffix.isEmpty {
                    Text(suffix)
                        .font(.system(size: 9, design: .monospaced))
                        .foregroundColor(IrrColors.errorPillText.opacity(0.85))
                        .lineLimit(1)
                        .truncationMode(.tail)
                        // Aligned under the message, not under the triangle:
                        // icon width (9) + the HStack's 4 pt gap.
                        .padding(.leading, 13)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .alertStrip(hue: IrrColors.error)
            .padding(.top, 2)
            // The row truncates at two lines; the tooltip carries the agent's
            // full wording, which for a provider error is often the only thing
            // that says what to actually do about it. `.tooltip`, never
            // `.help` — ViewTooltipsLintTests fails the build on the latter.
            .tooltip(errorTooltip(detail, message: message, suffix: suffix))
            .accessibilityIdentifier("session-error-line-\(session.id)")
        }
    }

    /// Full failure text for the hover: the agent's message, its detail
    /// numbers, and the failure class when the class is not already the
    /// message. Assembled here rather than inline so the view body stays a
    /// layout description.
    private func errorTooltip(_ detail: SessionError?, message: String, suffix: String) -> String {
        var lines = [message]
        if !suffix.isEmpty { lines.append(suffix) }
        if let cls = detail?.errorClass, !cls.isEmpty, cls != message {
            lines.append("class: \(cls)")
        }
        return lines.joined(separator: "\n")
    }

    /// Cache-creation regression badge (#813, was #374's bare icon+tooltip) —
    /// an always-visible red pill naming the regression so a user isn't
    /// required to hover to learn anything happened. Rendered below the main
    /// row (like summaryBlock) rather than inline among the icon-row badges,
    /// since the short label can be a full version-attribution sentence far
    /// wider than the fixed-width icon slots that row allots each glyph.
    /// Hover still reveals the longer plain-language explanation
    /// (cacheBloatExplanation), composed daemon-side (issue #827) and
    /// rendered verbatim so it can't silently diverge from web's copy.
    @ViewBuilder
    private var cacheBloatBlock: some View {
        if session.metrics?.cacheBloat == true {
            let tooltip = session.metrics?.cacheBloatTooltip
            let base = (tooltip?.isEmpty == false) ? tooltip! : "cache \u{2191}"
            let percent = session.metrics?.cacheBloatPercent ?? 0
            let badgeText = percent > 0 ? "\(base) +\(percent)%" : base
            Text(badgeText)
                .pill(color: IrrColors.pressureHigh, font: .system(size: 9, weight: .semibold, design: .monospaced))
                .padding(.top, 2)
                .tooltip(session.metrics?.cacheBloatExplanation ?? "")
        }
    }

    /// Width the low execution-confidence chip takes out of the bar column
    /// (#737): the chip's fixed frame plus the row's 6 pt HStack spacing, or 0
    /// when there is no chip. Taken from the bar rather than left to the
    /// Spacer because the 350 pt snapshot render showed the model label
    /// collapsing to "o…" when the chip squeezed it; shrinking the bar keeps
    /// the bar's start x, the branch and the model label unchanged and moves
    /// only this row's trailing edge — the web's chip resolves the same squeeze
    /// the same way (its branch and bar give up flex share on that row only).
    private static let confidenceChipWidth: CGFloat = 28
    private var confidenceChipSlot: CGFloat {
        ExecutionConfidenceChip.from(session.metrics) == nil ? 0 : Self.confidenceChipWidth + 6
    }

    /// Low execution-confidence chip (#737), inline after the context bar /
    /// cost column like the web's `.row-confidence`. Built by hand rather than
    /// with `.pill`, whose `maxWidth: .infinity` frame would swallow the
    /// Spacer and push the model label out. The frame is fixed so the slot
    /// the bar gives up (`confidenceChipSlot`) is exactly what the chip
    /// occupies. Wash and text colour are the question pill's
    /// (`noticeWash(waiting)` + `waitingPillText`, #984), the macOS
    /// counterparts of the web chip's --waiting-dim / --waiting.
    @ViewBuilder
    private var executionConfidenceChip: some View {
        if let chip = ExecutionConfidenceChip.from(session.metrics) {
            Text(chip.text)
                .font(.system(size: 9, weight: .semibold).monospacedDigit())
                .foregroundColor(IrrColors.waitingPillText)
                .lineLimit(1)
                .frame(width: Self.confidenceChipWidth, height: 13)
                .background(IrrColors.noticeWash(IrrColors.waiting))
                .cornerRadius(IrrRadius.xs)
                .tooltip(chip.tooltip)
                .accessibilityIdentifier("session-confidence-chip-\(session.id)")
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                // State icon
                SessionStateIcon(state: session.state, size: 12)
                    .tooltip(session.state.label)
                    .accessibilityIdentifier("session-state-icon-\(session.id)")

                // Agent number or role emoji
                if let icon = session.roleIcon, !icon.isEmpty {
                    Text(icon)
                        .font(.system(size: 10))
                        .frame(width: 14, alignment: .center)
                        .tooltip(session.role?.capitalized ?? "")
                } else {
                    Text("\(agentNumber)")
                        .font(.system(size: 9, weight: .medium, design: .monospaced))
                        .foregroundColor(.secondary)
                        .frame(width: 12, alignment: .trailing)
                }

                // Worker name / bead-ID for Gas Town rows (parity with the web
                // worker chips). Gated on `role` so non-orchestrator rows are
                // pixel-identical; bounded width so the branch column downstream
                // doesn't shift across orchestrator rows.
                if session.role != nil {
                    if let wn = session.workerName, !wn.isEmpty {
                        Text(wn)
                            .font(.system(size: 9, design: .monospaced))
                            .foregroundColor(.primary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                            .frame(maxWidth: 60, alignment: .leading)
                    }
                    if let wid = session.workerID, !wid.isEmpty {
                        Text(String(wid.prefix(8)))
                            .font(.system(size: 9, design: .monospaced))
                            .foregroundColor(.secondary)
                            .lineLimit(1)
                            .tooltip(wid)
                    }
                }

                // Origin glyph (#538) — a cloud marks a session delivered by a
                // remote relay daemon; local sessions show nothing, so a
                // local-only dashboard is visually unchanged. A session that is
                // also present locally is filtered to the local row upstream
                // (relayOnly), so any row with a daemonID is genuinely remote.
                // Tooltip = the daemon's hostname (from the relay's label map).
                if let daemonID = session.daemonID {
                    // Same map the menu bar icon's per-daemon buckets name
                    // themselves from (#1955 phase 2) — see
                    // `SessionManager.daemonLabels` for why the connected /
                    // faded precedence is stated once rather than per site.
                    let host = sessionManager.daemonLabel(for: daemonID)
                    let offline = sessionManager.isOffline(session)
                    Image(systemName: offline ? "cloud.slash" : "cloud")
                        .font(.system(size: 9))
                        .foregroundColor(.secondary)
                        .frame(width: 14, alignment: .center)
                        .tooltip(offline ? "\(host) — offline" : host)
                }

                // Active subagent count badge
                if activeSubagentCount > 0 {
                    Text("\(activeSubagentCount)")
                        .font(.system(size: 9, weight: .bold, design: .rounded))
                        .foregroundColor(.white)
                        .frame(width: 14, height: 14)
                        .background(IrrColors.working)
                        .clipShape(Circle())
                        .tooltip("\(activeSubagentCount) active subagent\(activeSubagentCount == 1 ? "" : "s")")
                }

                // Background-agent badge (#744) — a moon marks a Claude Code Agent
                // View background agent running detached in the daemon pool after
                // its window closed. Amber "zzz" moon when no window owns it
                // (detached); a muted moon when a window is still open.
                if let bg = session.background {
                    let detached = bg.detached ?? false
                    let trimmedName = (bg.name ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                    let label = trimmedName.isEmpty ? "" : " (\(trimmedName))"
                    Image(systemName: detached ? "moon.zzz.fill" : "moon.fill")
                        .font(.system(size: 9))
                        .foregroundColor(detached ? IrrColors.waiting : .secondary)
                        .frame(width: 14, height: 14)
                        .tooltip(detached
                            ? "Detached background agent\(label) — no open window; runs in the Claude Code daemon pool"
                            : "Background agent\(label)")
                }

                // Session title, else branch name (#2210) — column shrinks by one
                // badge's width (14pt + 6pt spacing = 20pt) for EACH leading badge
                // present (subagent count and/or background-agent), so the
                // context-bar column downstream starts at the same x on every row
                // regardless of how many badges a row carries.
                rowLabelText
                    .font(.system(.caption, design: .monospaced))
                    .foregroundColor(.primary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .frame(width: 64 - CGFloat(20 * ((activeSubagentCount > 0 ? 1 : 0) + (session.background != nil ? 1 : 0))), alignment: .leading)
                    .tooltip(session.rowLabelTooltip)

                if displayMode == .context {
                    // Fixed-width columns: [bar+tokens_inside 100][cost 36 or % 32]
                    if let metrics = session.metrics, metrics.hasContextData {
                        ContextBar(utilization: metrics.contextUtilization,
                                   pressureColor: metrics.contextPressureColor,
                                   label: metrics.contextBarLabel(percentBesideBar: !showCostDisplay))
                            .frame(width: 100 - confidenceChipSlot, height: 13)
                            .tooltip("Context window usage")
                        if showCostDisplay {
                            HStack(spacing: 1) {
                                yieldRevertGlyph
                                costOrCO2Label(metrics, placeholder: "", isReverted: session.yieldState == "reverted")
                            }
                            .frame(width: 36, alignment: .leading)
                        } else {
                            Text(metrics.formattedContextUtilization)
                                .font(.system(size: 9, design: .monospaced))
                                .foregroundColor(metrics.contextPressureColor)
                                .frame(width: 32, alignment: .leading)
                        }
                    } else if let metrics = session.metrics, metrics.totalTokens > 0 {
                        // Tokens flowing but no context-window data — daemon
                        // sets metrics.contextWindowUnknown when the capacity
                        // manager has no LiteLLM pricing entry for the model
                        // (common for aider via LM Studio / any local
                        // provider). Render the raw token count in the bar
                        // slot so the row carries signal, and put cost (or
                        // a placeholder) in the secondary column.
                        Text(metrics.formattedTokenUsage)
                            .font(.system(size: 10, design: .monospaced))
                            .foregroundColor(.secondary)
                            .frame(width: 100 - confidenceChipSlot, height: 13, alignment: .leading)
                            .tooltip("Token count — context window not known for \(session.shortModelName)")
                        if showCostDisplay {
                            HStack(spacing: 1) {
                                yieldRevertGlyph
                                costOrCO2Label(metrics, placeholder: "—", isReverted: session.yieldState == "reverted")
                            }
                            .frame(width: 36, alignment: .leading)
                        } else {
                            Text("—")
                                .font(.system(size: 9, design: .monospaced))
                                .foregroundColor(.secondary)
                                .frame(width: 32, alignment: .leading)
                        }
                    } else {
                        Color.clear.frame(width: 132 - confidenceChipSlot, height: 13)
                    }
                } else {
                    // Historical modes (1s/10s/60s): bar fills the same column as the
                    // Context bar+label so x-alignment stays stable across modes, and is
                    // taller because it carries no cost/% readout alongside it.
                    HistoryBarView(states: sessionManager.stateHistory[session.id] ?? [],
                                   bucketCount: sessionManager.historyBucketCount)
                        .frame(width: 132 - confidenceChipSlot, height: 16)
                        .tooltip(displayMode.tooltip)
                }

                executionConfidenceChip

                Spacer()

                if debugMode {
                    SessionActionButtons(session: session)
                }

                // Short model name + adapter icon — grouped so layoutPriority applies to both
                HStack(spacing: 6) {
                    Text(session.shortModelName)
                        .font(.system(size: 10, design: .monospaced))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                        .tooltip(session.effectiveModel)
                        .accessibilityIdentifier("session-model-label-\(session.id)")
                    if let icon = session.adapterIcon(isDark: colorScheme == .dark) {
                        Image(nsImage: icon)
                            .frame(width: 12, height: 12)
                            .tooltip(session.adapterName)
                    }
                }
                .layoutPriority(1)
            }
            // Pin row to the tallest bar (history at 16pt) so toggling between
            // Context and 1s/10s/60s doesn't shift row height.
            .frame(minHeight: 16)

            // The red error line (#1802). First among the sub-lines: it is the
            // only one that says the row above it did not do its job, so
            // anything below reads as detail about a failed session rather
            // than as the headline.
            errorBlock

            // Task summary + waiting question — a single collapsible block
            // (issue #738). The summary ("what is this session about") shows
            // in any state; the question shows only while waiting. The list
            // header's collapse-all toggle governs every row at once (global
            // state, no per-row chevron). Default expanded so the info is visible.
            summaryBlock

            // Cache-creation regression badge (#813) — always visible, unlike
            // summaryBlock, since it flags a cost regression rather than
            // optional context and isn't subject to the collapse-all toggle.
            cacheBloatBlock

            // Context pressure alert (configurable threshold, active sessions only — #689)
            if let metrics = session.metrics,
               (session.state == .working || session.state == .waiting),
               contextThreshold.isExceeded(by: metrics) {
                let alertColor = IrrColors.pressureHigh
                HStack(spacing: 4) {
                    Image(systemName: "exclamationmark.triangle")
                        .font(.system(size: 9))
                        .foregroundColor(alertColor)
                    Text("Switch to a fresh session soon")
                        .font(.system(size: 9))
                        .foregroundColor(alertColor)
                    Spacer()
                }
                .alertStrip(hue: alertColor)
                .padding(.top, 2)
                .tooltip("Context window nearing limit")
            }

            // Task progress + completion ETA share one line: dots left, ETA
            // right (issue #558).
            taskProgressRow

            // Debug info
            if debugMode {
                TimelineView(.periodic(from: .now, by: 1)) { context in
                    HStack(spacing: 8) {
                        Text(session.shortId)
                            .onTapGesture {
                                NSPasteboard.general.clearContents()
                                NSPasteboard.general.setString(session.id, forType: .string)
                            }
                            .tooltip("Click to copy full ID")
                        Text("updated: \(elapsedString(from: session.updatedAt, now: context.date))")
                        Text("created: \(elapsedString(from: session.firstSeen, now: context.date))")
                        if let metrics = session.metrics, metrics.totalTokens > 0 {
                            Text("ctx: \(metrics.formattedTokenUsage)")
                        }
                        Spacer()
                    }
                    .font(.system(size: 9, design: .monospaced))
                    .foregroundColor(.secondary.opacity(0.7))
                    .padding(.top, 2)
                }
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 4)
        // Fade, don't delete (#540): a row whose relay daemon has gone offline
        // dims in place and restores on reconnect, so a flapping link doesn't
        // yank rows. Local sessions are never offline.
        .opacity(sessionManager.isOffline(session) ? 0.4 : 1)
        .animation(IrrMotion.easeOut(duration: IrrMotion.fast), value: sessionManager.isOffline(session))
        .background(isHovered ? IrrColors.surfaceHover : Color.clear)
        .contentShape(Rectangle())
        .onHover { hovering in
            withAnimation(IrrMotion.easeOut(duration: IrrMotion.fast)) {
                isHovered = hovering
            }
        }
        .onTapGesture {
            SessionLauncher.jump(session)
        }
        .accessibilityIdentifier("session-card-\(session.id)")
        .accessibilityLabel("\(session.projectName ?? "unknown") \(session.state.rawValue) \(session.shortModelName)")
        .accessibilityAddTraits(.isButton)
        .accessibilityHint("Brings the session's terminal or editor to the foreground")
    }

    private func elapsedString(from date: Date, now: Date) -> String {
        let total = max(0, Int(now.timeIntervalSince(date)))
        let h = total / 3600
        let m = (total % 3600) / 60
        let s = total % 60
        if h > 0 {
            return String(format: "%d:%02d:%02d", h, m, s)
        }
        return String(format: "%d:%02d", m, s)
    }

    /// The session's task list when it should render — non-empty and not
    /// fully completed (same gate the standalone dots row used).
    private var activeTasks: [SessionTask]? {
        guard let tasks = session.metrics?.tasks, !tasks.isEmpty, !tasks.allSatisfy(\.isCompleted) else { return nil }
        return tasks
    }

    private struct TaskEtaPresentation {
        let text: String
        let stale: Bool
        let title: String
    }

    /// How old the last progress marker may get before the ETA chip dims
    /// rather than letting the projection drift. Mirrors the daemon's
    /// `session.TaskEstimateGraceAge` (core/domain/session/task_estimate.go)
    /// — restated rather than imported because this is the Swift side of the
    /// same product decision.
    private static let etaStaleAge: TimeInterval = 180

    /// The parts every ETA-chip branch shares (#1223): the stale flag and the
    /// tooltip title, both derived from the marker's age. Each branch then
    /// contributes only its own `text` and any title suffix.
    ///
    /// `completed` is passed in rather than read off `est` on purpose: the
    /// zero-rounds branch is also taken for a non-positive `completedRounds`
    /// and must still label the tooltip "0/N rounds". Mirrors the web's
    /// `etaChipHeader` in formatters.js.
    private func etaChipHeader(
        _ est: TaskEstimateInfo, sourceLabel: String, completed: Int, now: Date
    ) -> (stale: Bool, title: String) {
        let title = "Task ETA — \(sourceLabel) \(completed)/\(est.totalRounds) rounds"
        guard let updated = est.updatedAt else { return (false, title) }
        let age = max(0, now.timeIntervalSince(updated))
        return (age > Self.etaStaleAge, title + ", updated \(Int(age))s ago")
    }

    /// One sub-row: task dots left, completion ETA right (issue #558). It's a
    /// sub-row rather than part of the main HStack because the ETA, placed
    /// inline next to the cost, truncated to "…" at menu-bar width (the model
    /// label's layoutPriority wins the squeeze); the ETA label is fixed-size
    /// so the wrapping dots can't compress it. taskEtaPresentation() is
    /// computed exactly once here.
    @ViewBuilder
    private var taskProgressRow: some View {
        let eta = taskEtaPresentation()
        if activeTasks != nil || eta != nil {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if let tasks = activeTasks {
                    TaskListView(tasks: tasks)
                }
                Spacer(minLength: 8)
                if let eta, let est = session.metrics?.taskEstimate {
                    // Progress as a percentage — the raw rounds (5/10) read
                    // like a second task counter next to the dots; the tooltip
                    // still carries the exact rounds.
                    let percent = Int((Double(est.completedRounds) / Double(max(est.totalRounds, 1)) * 100).rounded())
                    HStack(spacing: 4) {
                        Image(systemName: "timer")
                            .font(.system(size: 9))
                            .foregroundColor(.secondary)
                        Text("\(eta.text) · \(percent)%")
                            .font(.system(size: 9, design: .monospaced))
                            .foregroundColor(.secondary)
                            .lineLimit(1)
                    }
                    .fixedSize()
                    .opacity(eta.stale ? 0.5 : 1.0)
                    .tooltip(eta.title)
                }
            }
            .padding(.top, 2)
        }
    }

    /// Decides the task-completion ETA chip (issue #558) — mirrors the web's
    /// taskEtaPresentation. Nil hides the chip: session not working or no
    /// estimate. Zero completed rounds renders a progress-only "estimating…"
    /// chip (#602); all rounds done renders "wrapping up" (#977); with
    /// progress, a range whose high bound stays pinned at the last marker —
    /// 1.5× padded below half the rounds, bare at/above half so it collapses
    /// to a point right at a marker and widens instead of counting down
    /// (#616) — and stale dimming when the last marker is older than 3 minutes.
    private func taskEtaPresentation(now: Date = Date()) -> TaskEtaPresentation? {
        guard session.state == .working,
              let metrics = session.metrics,
              let est = metrics.taskEstimate else { return nil }
        let sourceLabel: String
        switch est.source {
        case "tasks": sourceLabel = "from task list"
        case "subagents": sourceLabel = "from subagents"
        default: sourceLabel = "agent-reported"
        }
        guard est.completedRounds > 0 else {
            // No MEASURED rate yet, but the daemon projects from a corpus prior
            // (#753) so a real number shows at the first marker instead of
            // "estimating…" (#602). Widen the range (2×) to signal a population
            // prior, not a measured rate; no projection → "estimating…".
            guard est.totalRounds > 0 else { return nil }
            // Literal 0, not est.completedRounds — this branch also takes a
            // non-positive count, which must still read "0/N".
            let head = etaChipHeader(est, sourceLabel: sourceLabel, completed: 0, now: now)
            guard let eta = metrics.taskCompletionEta else {
                return TaskEtaPresentation(text: "estimating…", stale: head.stale, title: head.title)
            }
            let rem0 = max(0, eta.timeIntervalSince(now))
            let high0: TimeInterval
            if let updated = est.updatedAt {
                high0 = max(rem0, eta.timeIntervalSince(updated) * 2)
            } else {
                high0 = rem0 * 2
            }
            let text0 = etaText(remaining: rem0, highSecs: high0)
            return TaskEtaPresentation(
                text: text0, stale: head.stale, title: head.title + " · rough prior")
        }
        let allRoundsDone = est.totalRounds > 0 && est.completedRounds >= est.totalRounds
        let etaIsTheMarker = metrics.taskCompletionEta.map { eta in
            est.updatedAt.map { eta <= $0 } ?? false
        } ?? true
        if allRoundsDone && etaIsTheMarker {
            // Every round reported done, but the session is still working
            // (#977). The daemon projects the marker itself here — the measured
            // post-completion tail is bimodal, so any padded number would be
            // wrong for most sessions (see tools/eta-research's last-mile
            // section). What was wrong was rendering that as a confident
            // "<1m left" when the truth is "usually seconds, sometimes another
            // hour". Checked before the eta guard so it also covers an
            // aggregate with no projection.
            //
            // The eta test is not redundant with the round counts: a subagent
            // aggregate SUMS rounds across children and takes the LATEST child
            // eta, so one child overshooting its own plan (5/2) can push the sum
            // to "done" while a sibling still has real work and a real future
            // eta. Deferring to the daemon's projection keeps that countdown.
            // Mirrors the web's wrappingUpEtaPresentation.
            var stale = false
            var title = "Task ETA — \(sourceLabel) \(est.completedRounds)/\(est.totalRounds) rounds, all reported done"
            if let updated = est.updatedAt {
                let age = max(0, now.timeIntervalSince(updated))
                stale = age > 180
                title += ", updated \(Int(age))s ago"
            }
            return TaskEtaPresentation(
                text: "wrapping up", stale: stale,
                title: title + " · verification and wrap-up may still be running")
        }
        guard let eta = metrics.taskCompletionEta else {
            // Progress without a projection (e.g. a subagent aggregate whose
            // children carry no etas yet, #626): show a rounds-only chip
            // rather than hiding one that was visible moments ago.
            let head = etaChipHeader(
                est, sourceLabel: sourceLabel, completed: est.completedRounds, now: now)
            return TaskEtaPresentation(
                text: "\(est.completedRounds)/\(est.totalRounds)",
                stale: head.stale, title: head.title)
        }
        let remaining = max(0, eta.timeIntervalSince(now))
        let frac = est.totalRounds > 0 ? Double(est.completedRounds) / Double(est.totalRounds) : 0
        // The eta is anchored at the marker (daemon-side): the LOW bound
        // counts down between marker updates while the HIGH bound stays
        // pinned at the marker until the agent reports fresh progress —
        // 1.5× the projected remaining time while the rate is barely
        // measurable (below half the rounds), the bare projected remaining
        // once it's trusted, so the point estimate widens instead of
        // counting down naked (#616). No marker timestamp at/above half →
        // nothing to pin to, keep the point estimate.
        let factor = frac < 0.5 ? 1.5 : 1.0
        var highSecs: TimeInterval? = nil
        if let updated = est.updatedAt {
            highSecs = max(remaining, eta.timeIntervalSince(updated) * factor)
        } else if frac < 0.5 {
            highSecs = remaining * 1.5
        }
        let text = etaText(remaining: remaining, highSecs: highSecs)
        let head = etaChipHeader(
            est, sourceLabel: sourceLabel, completed: est.completedRounds, now: now)
        return TaskEtaPresentation(text: text, stale: head.stale, title: head.title)
    }

    /// Renders the remaining-time text with exactly ONE sign — "~"
    /// (approximate) or "<" (upper bound), never both, never a degenerate
    /// "2m–2m" range (mirrors the web's fmtEtaText). highSecs nil → point.
    ///   point, ≥1m → "~12m left" · point, <1m → "<1m left"
    ///   range, low <1m → "<2m left" (collapses to its upper bound)
    ///   range, low==high → point rules · range → "~8m–12m left"
    private func etaText(remaining: TimeInterval, highSecs: TimeInterval?) -> String {
        let low = etaDurationString(remaining)
        if let highSecs {
            let high = etaDurationString(highSecs)
            if low != high {
                if remaining < 60 { return "<\(high) left" }
                return "~\(low)–\(high) left"
            }
        }
        if remaining < 60 { return "<1m left" }
        return "~\(low) left"
    }

    /// Minute-resolution duration for the ETA chip — second-level detail
    /// would flicker for a number that is inherently rough.
    private func etaDurationString(_ seconds: TimeInterval) -> String {
        if seconds < 60 { return "<1m" }
        let mins = Int((seconds / 60).rounded())
        let h = mins / 60
        let m = mins % 60
        if h > 0 { return m > 0 ? "\(h)h\(m)m" : "\(h)h" }
        return "\(m)m"
    }
}

// MARK: - Task Progress

/// Wraps children left-to-right, starting a new row when the available width is exhausted.
private struct FlowLayout: Layout {
    var hSpacing: CGFloat = 4
    var vSpacing: CGFloat = 3

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let maxWidth = proposal.width ?? .infinity
        var x: CGFloat = 0
        var y: CGFloat = 0
        var rowHeight: CGFloat = 0
        for sub in subviews {
            let size = sub.sizeThatFits(.unspecified)
            if x + size.width > maxWidth && x > 0 {
                y += rowHeight + vSpacing
                x = 0
                rowHeight = 0
            }
            x += size.width + hSpacing
            rowHeight = max(rowHeight, size.height)
        }
        return CGSize(width: maxWidth, height: y + rowHeight)
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        // First pass: group subviews into rows so we know each row's
        // height before placing items. Second pass: place items with
        // their vertical center aligned to the row center, so tiny
        // circles and the taller "done/total" label line up.
        var rows: [[(sub: LayoutSubview, size: CGSize)]] = [[]]
        var currentRowWidth: CGFloat = 0
        for sub in subviews {
            let size = sub.sizeThatFits(.unspecified)
            let needsWrap = currentRowWidth + size.width > bounds.width && !rows[rows.count - 1].isEmpty
            if needsWrap {
                rows.append([])
                currentRowWidth = 0
            }
            rows[rows.count - 1].append((sub, size))
            currentRowWidth += size.width + hSpacing
        }

        var y = bounds.minY
        for row in rows {
            let rowHeight = row.map(\.size.height).max() ?? 0
            var x = bounds.minX
            for (sub, size) in row {
                let yCentered = y + (rowHeight - size.height) / 2
                sub.place(at: CGPoint(x: x, y: yCentered), proposal: .unspecified)
                x += size.width + hSpacing
            }
            y += rowHeight + vSpacing
        }
    }
}

/// Compact dot-progress row: one circle per task (filled = done, empty = pending) + "4 / 6" count.
/// Dots wrap to the next line when the row is full.
private struct TaskListView: View {
    let tasks: [SessionTask]

    var body: some View {
        let done = tasks.filter(\.isCompleted).count
        FlowLayout(hSpacing: 4, vSpacing: 3) {
            ForEach(tasks, id: \.id) { task in
                Group {
                    if task.isCompleted {
                        Circle().fill(IrrColors.ready.opacity(0.85))
                    } else {
                        Circle().strokeBorder(IrrColors.working, lineWidth: 1.5)
                    }
                }
                .frame(width: 7, height: 7)
                .tooltip(task.displayLabel)
            }
            Text("\(done) / \(tasks.count)")
                .font(.system(size: 9))
                .foregroundColor(.secondary)
                .padding(.leading, 2)
        }
    }
}

// MARK: - Session Action Buttons

/// Fixes `.popover(...)` rendering BEHIND this app's host panel (issue
/// #1743). **No view applies this today**: its only caller was the
/// per-session control button #1874 deleted, and the app now ships no native
/// SwiftUI `.popover` at all. It is kept rather than deleted because the
/// AppKit constraint it encodes is a property of the app's window structure,
/// not of that button — the next `.popover` anyone adds hits the same wall,
/// and `PopoverHostReorderTests` is where the measured behaviour is written
/// down. Everything that needs a floating surface today goes through the
/// hand-rolled `TooltipWindowController` bridge in
/// `SessionListView.swift` instead, for the exact same underlying reason:
/// this app's content is hosted inside a custom `NSPanel`
/// (`IrrlichtPanel`, `App/MenuBarController.swift`) at an elevated
/// `.popUpMenu` window level, and a SwiftUI system modifier that creates
/// its own plain-level `NSWindow` does not automatically draw above it —
/// window level is a hard AppKit z-order band that ordinary front/back
/// ordering cannot cross. That already broke `.help()` once (#218); it was
/// never fixed for `.popover()`, the one remaining system-managed window.
///
/// The fix mirrors `TooltipWindowController.show(...)`'s own comment:
/// "Z-order vs the host panel is enforced via addChildWindow(_:ordered:.above)
/// ... that guarantees rendering above the host regardless of level." A
/// child window is drawn immediately above its parent irrespective of
/// level, so reparenting the popover's window under the host panel is
/// sufficient — no need to touch `.popover`'s own presentation.
enum PopoverHostReorder {
    /// The level `MenuBarController.configurePanel()` gives the app's one
    /// host panel.
    static let hostLevel = NSWindow.Level.popUpMenu

    /// Pure lookup over an explicit window list — a caller passes
    /// `NSApp.orderedWindows` (front-to-back; see `reorderIfNeeded()`), not
    /// `NSApp.windows` (unordered registration order — using it here was a
    /// review finding on this fix's first draft: it silently broke the
    /// "front-most" claim below whenever more than one below-host-level
    /// window was visible at once). Passing the list explicitly rather than
    /// reading `NSApp` directly is what makes this testable without
    /// depending on `.popover`'s own presentation timing.
    ///
    /// Finds the host panel by its fixed level, then the most likely
    /// popover window: the front-most OTHER visible window strictly BELOW
    /// the host's level. That excludes `TooltipWindowController`'s own
    /// panel, which is deliberately pinned ABOVE `hostLevel`
    /// (`SessionListView.swift`) so the two mechanisms never fight over the
    /// same candidate.
    static func candidates(in windows: [NSWindow]) -> (host: NSWindow, popover: NSWindow)? {
        let visible = windows.filter(\.isVisible)
        guard let host = visible.first(where: { $0.level == hostLevel }) else { return nil }
        guard let popover = visible.first(where: { $0 !== host && $0.level.rawValue < hostLevel.rawValue })
        else { return nil }
        return (host, popover)
    }

    /// Reparents `popover` as a child of `host` if it isn't already, so
    /// AppKit orders it above the host regardless of level — idempotent,
    /// matching `TooltipWindowController.show`'s own guard.
    static func attach(host: NSWindow, popover: NSWindow) {
        guard popover.parent !== host else { return }
        popover.parent?.removeChildWindow(popover)
        host.addChildWindow(popover, ordered: .above)
    }

    /// Detaches `popover` from its parent, if any. Callers use this on
    /// dismiss — `addChildWindow` gives the parent a STRONG reference to
    /// the child (Apple's own documented behavior), so a popover reparented
    /// by `attach` and never detached would be kept alive by `host` even
    /// after SwiftUI itself drops it, which is a real leak/retain-cycle
    /// risk on repeated present/dismiss cycles, not merely a tidiness
    /// concern.
    static func detach(_ popover: NSWindow) {
        popover.parent?.removeChildWindow(popover)
    }

    /// Looks up `NSApp.orderedWindows` (front-to-back — see
    /// `candidates(in:)`'s doc comment) and attaches if both a host and a
    /// popover candidate are found, returning the popover window so the
    /// caller can `detach` it later. Returns `nil`, doing nothing, when
    /// either is absent — in particular, SwiftUI does not create the
    /// popover's `NSWindow` synchronously with `showPopover` flipping to
    /// `true`, so callers defer this by one run-loop turn. Driven by
    /// `PopoverHostReorderModifier` below, not called directly by a view.
    @discardableResult
    @MainActor
    static func reorderIfNeeded() -> NSWindow? {
        guard let (host, popover) = candidates(in: NSApp.orderedWindows) else { return nil }
        attach(host: host, popover: popover)
        return popover
    }
}

/// Applies `PopoverHostReorder` to a `.popover(isPresented:)` call site —
/// pass the SAME `isPresented` value the popover uses. Packaged as a
/// `ViewModifier` (mirroring `TooltipModifier`/`.tooltip(_:)` in
/// `SessionListView.swift`, the identical pattern this codebase already
/// uses for the same z-order problem) so a future `.popover` inherits the
/// fix instead of hand-copying the deferral/attach/detach sequence.
private struct PopoverHostReorderModifier: ViewModifier {
    let isPresented: Bool
    // Retained so dismiss can PopoverHostReorder.detach it (see that
    // function's doc comment for why skipping this would leak).
    @State private var attachedPopoverWindow: NSWindow?

    func body(content: Content) -> some View {
        content.onChange(of: isPresented) { presented in
            if presented {
                // Deferred one run-loop turn: SwiftUI doesn't create the
                // popover's NSWindow synchronously with this state change
                // (see PopoverHostReorder.reorderIfNeeded's doc comment).
                DispatchQueue.main.async {
                    attachedPopoverWindow = PopoverHostReorder.reorderIfNeeded()
                }
            } else if let popover = attachedPopoverWindow {
                PopoverHostReorder.detach(popover)
                attachedPopoverWindow = nil
            }
        }
    }
}

extension View {
    func reparentPopoverAboveHost(isPresented: Bool) -> some View {
        modifier(PopoverHostReorderModifier(isPresented: isPresented))
    }
}

struct SessionActionButtons: View {
    let session: SessionState
    @EnvironmentObject var sessionManager: SessionManager

    var body: some View {
        HStack(spacing: 4) {
            Button(action: {
                sessionManager.resetSessionState(sessionId: session.id)
            }) {
                Image(systemName: "arrow.counterclockwise")
                    .font(.system(size: 10))
                    .foregroundColor(.secondary)
            }
            .buttonStyle(.plain)
            .tooltip("Reset to ready state")

            Button(action: {
                sessionManager.deleteSession(sessionId: session.id)
            }) {
                Image(systemName: "trash")
                    .font(.system(size: 10))
                    .foregroundColor(.secondary)
            }
            .buttonStyle(.plain)
            .tooltip("Delete session")
        }
        .opacity(0.6)
    }
}
