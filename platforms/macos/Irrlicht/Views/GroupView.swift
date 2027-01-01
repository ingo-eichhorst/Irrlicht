import AppKit
import SwiftUI

// MARK: - Recursive Group View (renders one API group with optional sub-groups)

struct GroupView: View {
    let group: SessionManager.AgentGroup
    var depth: Int = 0
    @EnvironmentObject var sessionManager: SessionManager
    @AppStorage("projectCostTimeframe") private var costTimeframeRaw: String = CostTimeframe.day.rawValue
    @AppStorage("showCostDisplay") private var showCostDisplay: Bool = false
    @AppStorage(PlanCost.Basis.storageKey) private var costBasisRaw: String = PlanCost.Basis.plan.rawValue

    // Source-of-truth for expansion lives on SessionManager so
    // SessionListView's height estimator can see it too.
    private var isExpanded: Bool {
        !sessionManager.collapsedGroupNames.contains(group.name)
    }

    private func toggleExpansion() {
        if sessionManager.collapsedGroupNames.contains(group.name) {
            sessionManager.collapsedGroupNames.remove(group.name)
        } else {
            sessionManager.collapsedGroupNames.insert(group.name)
        }
    }

    private var costTimeframe: CostTimeframe { CostTimeframe.from(costTimeframeRaw) }

    private var agentCount: Int {
        let direct = group.agents?.count ?? 0
        let nested = (group.groups ?? []).reduce(0) { $0 + ($1.agents?.count ?? 0) }
        return direct + nested
    }

    private var isTopLevel: Bool { depth == 0 }

    private var groupExpandTooltip: String {
        let action = isExpanded ? "Collapse" : "Expand"
        if isTopLevel && group.isGasTown {
            return "\(action) Gas Town group (external API calls)"
        }
        return "\(action) group"
    }

    /// This group's cost in the currently-selected time frame, on the basis the
    /// setting asks for (#2369).
    private var cost: PlanCost.Figure {
        PlanCost.total(apiUSD: group.costs?[costTimeframe.rawValue], planUSD: group.planCosts?[costTimeframe.rawValue],
                       basis: .from(costBasisRaw))
    }

    /// Formatted cost for this group in the currently-selected time frame.
    /// Returns nil only when there is no cost data at all (hides the toggle).
    /// Returns "$0 / <frame>" when data exists for other frames but not this one,
    /// so the toggle remains visible and clickable.
    private var formattedCost: String? {
        guard showCostDisplay, isTopLevel, !group.isOrchestrator else { return nil }
        guard let costs = group.costs, !costs.isEmpty else { return nil }
        return (cost.usd > 0 ? PlanCost.cellText(cost.usd) : "$0") + costTimeframe.suffix
    }

    private func cycleCostTimeframe() {
        costTimeframeRaw = costTimeframe.next().rawValue
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                Button(action: {
                    // Instant toggle — any withAnimation here fights the
                    // popover's own resize timing and produces visible
                    // flicker on both expand and collapse.
                    toggleExpansion()
                }) {
                    HStack(spacing: 6) {
                        Image(systemName: isExpanded ? "chevron.down" : "chevron.right")
                            .font(.system(size: 8))
                            .foregroundColor(.secondary)
                            .frame(width: 10)

                        if isTopLevel && group.isGasTown {
                            Text("\u{26FD}")
                                .font(.system(size: 10))
                        }

                        Text(group.name)
                            .font(.system(isTopLevel ? .caption : .caption2, design: .monospaced))
                            .fontWeight(isTopLevel ? .semibold : .medium)
                            .foregroundColor(isTopLevel ? .primary : .secondary)
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .tooltip(groupExpandTooltip)

                if let text = formattedCost {
                    Button(action: cycleCostTimeframe) {
                        Text(text)
                            .font(.system(size: 9, weight: .medium, design: .monospaced))
                            .foregroundColor(.secondary)
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .tooltip(cost.note + " Click to cycle time frame (day → week → month → year).")
                }

                // Rig/codebase status (Codebase.Status) on nested rig headers.
                if !isTopLevel, let status = group.status, !status.isEmpty {
                    Text(status.uppercased())
                        .font(.system(size: 9, weight: .semibold, design: .monospaced))
                        .foregroundColor(IrrColors.forState(status))
                        .tooltip("Rig status: \(status)")
                }

                Spacer()

                let count = isTopLevel ? agentCount : (group.agents?.count ?? 0)
                Text(isTopLevel ? "\(count) \(count == 1 ? "session" : "sessions")" : "\(count)")
                    .font(.caption2)
                    .foregroundColor(.secondary.opacity(isTopLevel ? 0.7 : 0.5))

                // `reorderMoves` answers from the list the handlers mutate, and
                // answers in the same booleans they guard on — the view does no
                // index arithmetic of its own, which is what #1948 got wrong
                // (it measured against `apiGroups`, whose relay rows were not
                // in the order the handlers act on). Every rendered top-level
                // group is now in that order, relay ones included, so the
                // chevrons appear on all of them.
                if isTopLevel, let moves = sessionManager.reorderMoves(for: group.name),
                   moves.up || moves.down {
                    HStack(spacing: 0) {
                        reorderButton(icon: "chevron.up", tooltip: "Move group up", disabled: !moves.up) {
                            sessionManager.moveProjectGroupUp(name: group.name)
                        }
                        reorderButton(icon: "chevron.down", tooltip: "Move group down", disabled: !moves.down) {
                            sessionManager.moveProjectGroupDown(name: group.name)
                        }
                    }
                }
            }
            .padding(.horizontal, isTopLevel ? 12 : 20)
            .padding(.vertical, isTopLevel ? 4 : 3)

            if isExpanded {
                ForEach(Array((group.agents ?? []).enumerated()), id: \.element.rowID) { index, session in
                    SessionRowView(
                        session: session,
                        agentNumber: index + 1,
                        activeSubagentCount: session.activeSubagentCount
                    )
                    .padding(.leading, isTopLevel ? 8 : 16)
                }

                // Free orchestrator workers (#2140), after the session rows.
                ForEach(group.unattachedWorkers ?? []) { worker in
                    UnattachedWorkerRowView(worker: worker)
                        .padding(.leading, isTopLevel ? 8 : 16)
                }

                ForEach(group.groups ?? [], id: \.name) { subGroup in
                    GroupView(group: subGroup, depth: depth + 1)
                }
            }
        }
    }

    private func reorderButton(icon: String, tooltip: String, disabled: Bool, action: @escaping () -> Void) -> some View {
        Button {
            withAnimation(IrrMotion.easeOut(duration: IrrMotion.fast)) { action() }
        } label: {
            Image(systemName: icon)
                .font(.system(size: 10))
                .foregroundColor(.secondary)
                .frame(width: 14, height: 20)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .opacity(disabled ? 0.3 : 1.0)
        .tooltip(tooltip)
    }
}

// MARK: - Free orchestrator worker row (#2140)

/// One orchestrator worker with no session: a free polecat, an idle pool slot.
/// Deliberately not a `SessionRowView` — there is no session behind it, so it
/// has no session state icon, no click-to-focus, and it never reaches
/// `sessionMap` or the menu bar. The one exception to "no session state" is a
/// worker whose agent waits for a person (`isWaiting`, #2145): its dot fills in
/// the waiting colour, and `installLocalGroups` notifies on its edge. The
/// leading columns are meant
/// to line up with `SessionRowView`'s (state slot, role icon, worker name
/// capped at 60pt, work item shortened to 8 characters); the two are kept in
/// step by hand, so a change to that block there belongs here too.
struct UnattachedWorkerRowView: View {
    let worker: SessionManager.UnattachedWorker

    var body: some View {
        HStack(spacing: 6) {
            // A placeholder in the state-icon column, not a session state —
            // filled in the waiting colour while the slot waits (#2145).
            Image(systemName: worker.isWaiting ? "circle.fill" : "circle")
                .font(.system(size: 9))
                .foregroundColor(worker.isWaiting ? IrrColors.waiting : .secondary.opacity(0.6))
                .frame(width: 12, height: 12)
                .tooltip(worker.isWaiting ? "Waiting for input" : "No session")

            if let icon = worker.icon, !icon.isEmpty {
                Text(icon)
                    .font(.system(size: 10))
                    .frame(width: 14, alignment: .center)
                    .tooltip(worker.description ?? worker.role?.capitalized ?? "")
            }

            Text(worker.workerName)
                .font(.system(size: 9, design: .monospaced))
                .foregroundColor(.primary)
                .lineLimit(1)
                .truncationMode(.tail)
                .frame(maxWidth: 60, alignment: .leading)

            if let wid = worker.workerID, !wid.isEmpty {
                Text(String(wid.prefix(8)))
                    .font(.system(size: 9, design: .monospaced))
                    .foregroundColor(.secondary)
                    .lineLimit(1)
                    .tooltip(wid)
            }

            // The orchestrator's own state string, as plain text — in the
            // waiting colour while the slot waits.
            if let state = worker.workerState, !state.isEmpty {
                Text(state)
                    .font(.system(size: 9, design: .monospaced))
                    .foregroundColor(worker.isWaiting ? IrrColors.waiting : .secondary)
                    .lineLimit(1)
            }

            // Row-only indications (#2148) — never a session state, a count
            // or a notification. The washes and text colours are the
            // question pill's and the error line's (Tokens.swift).
            if worker.isStale {
                WorkerTag(text: "stale", tint: IrrColors.waiting, textColor: IrrColors.waitingPillText,
                          tooltip: "No heartbeat or team update for three heartbeat intervals \u{2014} the worker or its scheduler may have stopped")
            }
            if let code = worker.failedExitCode {
                WorkerTag(text: "failed \u{00B7} exit \(code)", tint: IrrColors.error, textColor: IrrColors.errorPillText,
                          tooltip: "Last run ended with exit code \(code)")
            }

            Spacer(minLength: 0)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 4)
        .accessibilityIdentifier("unattached-worker-\(worker.workerName)")
    }
}

/// A small tag on an unattached worker row (#2148): text on a notice wash.
private struct WorkerTag: View {
    let text: String
    let tint: Color
    let textColor: Color
    let tooltip: String

    var body: some View {
        Text(text)
            .font(.system(size: 9, weight: .semibold))
            .foregroundColor(textColor)
            .lineLimit(1)
            .padding(.horizontal, 4)
            .padding(.vertical, 1)
            .background(IrrColors.noticeWash(tint))
            .cornerRadius(IrrRadius.xs)
            .tooltip(tooltip)
    }
}
