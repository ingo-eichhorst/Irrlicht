import SwiftUI

/// "Cost of subscription sessions" in Settings (#2369): the choice between the
/// two figures, and one price field per account the daemon knows.
struct PlanCostSettings: View {
    /// Called after a price was saved, so the costs on screen follow at once.
    let onSaved: () -> Void

    @AppStorage(PlanCost.Basis.storageKey) private var basis: String = PlanCost.Basis.plan.rawValue
    /// nil while the daemon has not given a list.
    @State private var accounts: [PlanPriceClient.Account]?
    @State private var asked = false

    var body: some View {
        VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
            HStack(spacing: 6) {
                Text(PlanCost.Text.title)
                    .font(.caption)
                    .fontWeight(.medium)
                    .foregroundColor(.secondary)
                InfoIcon(text: PlanCost.Text.hint)
                Spacer()
            }
            EqualWidthSegmentedControl(
                labels: PlanCost.Basis.allCases.map(\.label),
                values: PlanCost.Basis.allCases.map(\.rawValue),
                selection: $basis,
                tint: IrrColors.working
            )
            .frame(maxWidth: .infinity, minHeight: 22)

            if let accounts {
                if accounts.isEmpty { line(PlanCost.Text.noAccounts) }
                ForEach(accounts) { PlanPriceRow(account: $0, onSaved: onSaved) }
            } else if asked {
                line(PlanCost.Text.unavailable)
            }
        }
        .task {
            accounts = await PlanPriceClient.list()
            asked = true
        }
    }

    private func line(_ text: String) -> some View {
        Text(text)
            .font(.caption2)
            .foregroundColor(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }
}

/// One account's monthly price. Saved on Return and when the field loses the
/// focus; an empty field removes the price.
private struct PlanPriceRow: View {
    let account: PlanPriceClient.Account
    let onSaved: () -> Void

    @State private var draft: String
    @State private var saved: String
    @State private var problem: String?
    @FocusState private var focused: Bool

    init(account: PlanPriceClient.Account, onSaved: @escaping () -> Void) {
        self.account = account
        self.onSaved = onSaved
        let text = account.monthlyUSD.map { $0 == $0.rounded() ? String(format: "%.0f", $0) : String(format: "%.2f", $0) } ?? ""
        _draft = State(initialValue: text)
        _saved = State(initialValue: text)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            HStack(spacing: 6) {
                Text(PlanCost.accountLabel(provider: account.provider, accountRef: account.accountRef, product: account.product))
                    .font(.caption)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: IrrSpacing.sp2)
                TextField(PlanCost.Text.placeholder, text: $draft)
                    .textFieldStyle(.roundedBorder)
                    .font(.system(.caption, design: .monospaced))
                    .frame(width: 100)
                    .focused($focused)
                    .onSubmit(save)
                    .onChange(of: focused) { if !$0 { save() } }
            }
            if let problem {
                Text(problem)
                    .font(.caption2)
                    .foregroundColor(.orange)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func save() {
        let text = draft
        guard text != saved else { return }
        Task {
            problem = await PlanPriceClient.save(text, for: account)
            guard problem == nil else { return }
            saved = text
            onSaved()
        }
    }
}
