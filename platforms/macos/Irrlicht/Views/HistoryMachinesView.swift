import SwiftUI

/// The choice of machines for the Usage charts (#2385): one, several or all.
struct HistoryMachinesMenu: View {
    let list: [HistoryMachines.Entry]
    @Binding var deselected: Set<String>

    var body: some View {
        Menu {
            ForEach(list) { machine in
                Toggle(isOn: Binding(
                    get: { !deselected.contains(machine.id) },
                    set: { on in if on { deselected.remove(machine.id) } else { deselected.insert(machine.id) } }
                )) {
                    Text(Self.label(machine))
                }
            }
        } label: {
            Text(Self.title(list, deselected))
        }
        .fixedSize()
    }

    static func label(_ machine: HistoryMachines.Entry) -> String {
        let reason = machine.reason()
        return reason.isEmpty ? machine.name : "\(machine.name): \(reason)"
    }

    static func title(_ list: [HistoryMachines.Entry], _ deselected: Set<String>) -> String {
        let selected = list.filter { !deselected.contains($0.id) }.count
        return selected == list.count ? "All \(list.count) machines" : "\(selected) of \(list.count) machines"
    }
}

/// The lines under a chart that say which machines it is for.
struct HistoryMachinesNoteView: View {
    let note: HistoryMachines.Note

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(note.included).foregroundColor(.secondary)
            if !note.missing.isEmpty {
                Text(note.missing).foregroundColor(IrrColors.waiting)
            }
        }
        .font(.caption)
        .fixedSize(horizontal: false, vertical: true)
    }
}
