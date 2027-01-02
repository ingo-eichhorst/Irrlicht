import SwiftUI

/// The chart "Plans" (#2378) in the Usage tab: how well each subscription was used
/// in the past, one block per subscription. It draws what `PlanHistory` says and
/// does no networking. Mirrors platforms/web/planHistory.js.
struct HistoryPlansContentView: View {
    let data: PlanHistoryResponse
    let range: HistoryRange
    let onExportCSV: () -> Void
    let onExportJSON: () -> Void

    @Environment(\.formatTimeZone) private var formatTimeZone

    var body: some View {
        let blocks = data.subscriptions.map { PlanHistory.block($0, timeZone: formatTimeZone) }
        return VStack(alignment: .leading, spacing: IrrSpacing.sp3) {
            if data.subscriptions.isEmpty {
                Text(PlanHistory.emptyText(data, timeZone: formatTimeZone))
                    .font(.callout)
                    .foregroundColor(.secondary)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: .infinity, minHeight: 200)
            }
            ForEach(Array(zip(data.subscriptions, blocks).enumerated()), id: \.offset) { i, pair in
                if i > 0 { Divider() }
                PlanBlockView(subscription: pair.0, block: pair.1, data: data, timeZone: formatTimeZone)
            }
            Divider()
            summary(blocks)
        }
        .padding(.horizontal, IrrSpacing.sp4)
        .padding(.vertical, IrrSpacing.sp3)
    }

    private func summary(_ blocks: [PlanHistory.Block]) -> some View {
        VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
            Text("\(HistoryChart.plans.label) · \(range.label)")
                .font(.caption)
                .foregroundColor(.secondary)
            Text(PlanHistory.countText(data))
                .font(.title2)
                .fontWeight(.semibold)
            if data.recordingSince > 0 {
                Text(PlanHistory.recordingText(data, timeZone: formatTimeZone))
                    .font(.caption)
                    .foregroundColor(.secondary)
            }
            ForEach(Array(blocks.enumerated()), id: \.offset) { _, block in
                HStack(alignment: .firstTextBaseline, spacing: IrrSpacing.sp2) {
                    Text(block.label)
                    Spacer(minLength: IrrSpacing.sp2)
                    Text(block.average).monospacedDigit()
                }
                .font(.caption)
            }
            legend
            HStack(spacing: IrrSpacing.sp2) {
                Button("Export CSV", action: onExportCSV)
                Button("Export JSON", action: onExportJSON)
                Spacer()
            }
            .font(.caption)
            .padding(.top, IrrSpacing.sp2)
        }
    }

    /// Explains only the marks that are on screen.
    @ViewBuilder private var legend: some View {
        let windows = data.subscriptions.flatMap(\.windows)
        VStack(alignment: .leading, spacing: IrrSpacing.sp1) {
            if windows.contains(where: { $0.running == true }) {
                HStack(spacing: IrrSpacing.sp2) {
                    Rectangle().fill(PlanMarks.running).frame(width: 9, height: 9)
                    Text(PlanHistory.Text.running)
                }
            }
            if data.subscriptions.contains(where: { !$0.gaps.isEmpty }) {
                HStack(spacing: IrrSpacing.sp2) {
                    PlanGapHatch().frame(width: 9, height: 9)
                    Text(PlanHistory.Text.gap)
                }
            }
            if windows.contains(where: { $0.atLeast == true }) {
                Text(PlanHistory.Text.atLeast).fixedSize(horizontal: false, vertical: true)
            }
        }
        .font(.caption2)
        .foregroundColor(.secondary)
    }
}

private enum PlanMarks {
    static let used = IrrColors.working
    static let full = IrrColors.pressureHigh
    static let running = IrrColors.working.opacity(0.45)
    static let hatch = Color.primary.opacity(0.18)
}

/// Diagonal lines: a time without a reading, never a bar of 0%.
private struct PlanGapHatch: View {
    var body: some View {
        Canvas { context, size in
            var lines = Path()
            for x in stride(from: -size.height, to: size.width, by: 5) {
                lines.move(to: CGPoint(x: x, y: size.height))
                lines.addLine(to: CGPoint(x: x + size.height, y: 0))
            }
            context.stroke(lines, with: .color(PlanMarks.hatch), lineWidth: 1)
        }
        .clipped()
    }
}

/// One subscription: name, bars on the time axis, the axis' ends, summary.
private struct PlanBlockView: View {
    let subscription: PlanSubscription
    let block: PlanHistory.Block
    let data: PlanHistoryResponse
    let timeZone: TimeZone

    private static let labelHeight: CGFloat = 14
    private static let trackHeight: CGFloat = 76

    var body: some View {
        VStack(alignment: .leading, spacing: IrrSpacing.sp1) {
            HStack(alignment: .firstTextBaseline, spacing: IrrSpacing.sp2) {
                Text(block.label).font(.caption).fontWeight(.semibold)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
                Text(block.length).font(.caption2).foregroundColor(.secondary).fixedSize()
            }
            GeometryReader { geo in
                ZStack(alignment: .topLeading) {
                    ForEach(Array(subscription.windows.enumerated()), id: \.offset) { i, w in
                        placed(start: w.start, end: w.end, in: geo.size.width, tooltip: block.windows[i].text) { width in
                            bar(w, label: block.windows[i].label, width: width)
                        }
                    }
                    ForEach(Array(subscription.gaps.enumerated()), id: \.offset) { i, g in
                        placed(start: g.start, end: g.end, in: geo.size.width, tooltip: block.gaps[i]) { width in
                            gap(width: width)
                        }
                    }
                }
            }
            .frame(height: Self.labelHeight + Self.trackHeight)
            .clipped()
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("\(block.label): \(block.summary)")
            HStack {
                Text(PlanHistory.day(data.start, timeZone))
                Spacer(minLength: 0)
                Text(PlanHistory.day(data.end, timeZone))
            }
            .font(.caption2).foregroundColor(.secondary)
            Text(block.summary).font(.caption).fixedSize(horizontal: false, vertical: true)
            if !block.note.isEmpty {
                Text(block.note).font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func placed(start: Int64, end: Int64, in width: CGFloat, tooltip: String,
                        @ViewBuilder content: (CGFloat) -> some View) -> some View {
        let place = data.place(start: start, end: end)
        let wide = max(CGFloat(place.width) * width, 3)
        return content(wide)
            .frame(width: wide, height: Self.labelHeight + Self.trackHeight)
            .contentShape(Rectangle())
            .tooltip(tooltip)
            .offset(x: CGFloat(place.start) * width)
    }

    /// A pale track with the use in it, so 0% still shows a track.
    private func bar(_ w: PlanSubscription.Window, label: String, width: CGFloat) -> some View {
        VStack(spacing: 0) {
            // A label that the bar has no room for is left to the tooltip.
            Text(width >= 34 ? label : "").font(.caption2).monospacedDigit().fixedSize()
                .frame(height: Self.labelHeight)
            ZStack(alignment: .bottom) {
                Rectangle().fill(IrrColors.trackFill)
                UnevenRoundedRectangle(topLeadingRadius: 3, topTrailingRadius: 3)
                    .fill(w.running == true ? PlanMarks.running : w.usedPercent >= 100 ? PlanMarks.full : PlanMarks.used)
                    .frame(height: max(Self.trackHeight * CGFloat(w.usedPercent / 100), 2))
            }
            .frame(height: Self.trackHeight)
        }
        .padding(.trailing, 1)
    }

    private func gap(width: CGFloat) -> some View {
        ZStack {
            PlanGapHatch()
            if width >= 64 {
                Text(PlanHistory.Text.gap).font(.caption2).foregroundColor(.secondary)
                    .padding(.horizontal, 3)
                    .background(Color(NSColor.windowBackgroundColor))
            }
        }
        .padding(.top, Self.labelHeight)
    }
}
