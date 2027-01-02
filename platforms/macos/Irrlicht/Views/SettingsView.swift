import ServiceManagement
import SwiftUI
import UniformTypeIdentifiers
import UserNotifications

struct SettingsView: View {
    /// Placeholder/default relay address shown until the user sets their own
    /// (SonarQube swift:S1075 flags the literal; this is intentionally fixed
    /// — it's an example value, not something worth threading through as a
    /// parameter for its three call sites here).
    private static let defaultRelayURLPlaceholder = "ws://localhost:7839"  // NOSONAR (swift:S1075) — see doc comment above

    @Binding var isPresented: Bool
    /// Swaps the panel body to the permission wizard in review mode (issue #570).
    /// A binding (not a closure) so SettingsView's inputs stay diff-stable — the
    /// parent re-renders every WebSocket tick, and a fresh closure each time would
    /// defeat SwiftUI's render-skip and re-evaluate this whole view (issue #729).
    @Binding var showPermissionsReview: Bool
    @EnvironmentObject var updateManager: UpdateManager
    /// Plain, non-observing reference: SettingsView only calls
    /// `relayTokenDidChange()` and feeds the relay status dot subview. Observing
    /// SessionManager here (it was an @EnvironmentObject) made this static form
    /// re-render on every session/history push — the ~2fps storm in issue #729.
    let sessionManager: SessionManager
    /// Where the relay token field reads and writes. `KeychainStore.shared` in
    /// the app; a test passes a store over a counting backend to assert how
    /// many writes opening Settings performs.
    var keychain: KeychainSecrets = KeychainStore.shared
    @EnvironmentObject var daemonManager: DaemonManager
    @AppStorage("debugMode") private var debugMode: Bool = false
    /// Gates the History Activity tab (#1075); also read by HistoryView.
    @AppStorage("enableActivityChart") private var enableActivityChart: Bool = false
    @AppStorage("showCostDisplay") private var showCostDisplay: Bool = false
    @AppStorage("showQuotaForecast") private var showQuotaForecast: Bool = true
    @AppStorage("launchAtLogin") private var launchAtLogin: Bool = true
    @AppStorage("taskEtaActivation") private var taskEtaActivation: Bool = false
    // Advanced Settings disclosure state (#694) — collapsed by default; the
    // power-user / still-maturing controls (debug, task-eta, sources, CLI tool)
    // live under it.
    @AppStorage("advancedSettingsExpanded") private var advancedSettingsExpanded: Bool = false
    @AppStorage("providerMode_anthropic") private var providerModeAnthropic: String = ProviderModePreference.auto.rawValue
    @AppStorage("providerMode_openai") private var providerModeOpenAI: String = ProviderModePreference.auto.rawValue
    // Menu bar icon content (issue #909): dots / quota bars / both. Default
    // .lights keeps today's icon unchanged for existing users.
    @AppStorage(MenuBarStyle.storageKey) private var menuBarStyle: String = MenuBarStyle.lights.rawValue
    // How densely that content is drawn (issue #1852, reshaped by #1955) —
    // orthogonal to the style above, so every combination is reachable. The
    // defaults are byte-identical to what each style rendered before these
    // keys existed: per-project buckets, five slots.
    @AppStorage(MenuBarGrouping.storageKey)
    private var menuBarGrouping: String = MenuBarGrouping.project.rawValue
    @AppStorage(MenuBarMaxProjects.storageKey)
    private var menuBarMaxProjects: Int = MenuBarMaxProjects.defaultValue
    // The ordered subscription slots (#1955), delimited in one String because
    // [String] is not an @AppStorage type — see MenuBarQuotaProviders.
    @AppStorage(MenuBarQuotaProviders.storageKey) private var menuBarQuotaProviders: String = ""
    @AppStorage(QuotaVisualStyle.storageKey) private var menuBarQuotaVisual: String = QuotaVisualStyle.bars.rawValue
    // The quota accounts the user hid (#2163), as a JSON object in one String
    // for the same reason — see HiddenQuotaAccounts.
    @AppStorage(HiddenQuotaAccounts.storageKey) private var hiddenQuotaAccountsRaw: String = ""
    // The clock the account rows' bucketing judges staleness against, so this
    // view reads no wall clock of its own (#1675's seam).
    @Environment(\.formatNow) private var formatNow
    // Master gate (issue #940): collapses the whole Notifications section
    // when off, instead of showing three always-visible event rows to users
    // who don't want any of it. A brand-new key defaults to false, but
    // `reconcileNotificationsMasterDefault()` flips it true once on first
    // appearance for anyone upgrading with an event already enabled, so
    // existing notification setups don't silently vanish. Since #1183 this
    // also gates the firing path itself (`NotificationSettings.masterEnabled`).
    @AppStorage(NotificationSettings.masterEnabledKey) private var notificationsEnabled: Bool = false
    /// The same key read as an OPTIONAL, so this view can tell an ABSENT master
    /// key from a `false` one — the distinction
    /// `reconcileNotificationsMasterDefault()` exists for (#1689).
    ///
    /// SwiftUI declares `AppStorage.init(_:store:)` for `Bool?` (and `Int?`,
    /// `Double?`, `String?`, `URL?`, `Data?`), and an optional wrapper answers
    /// `nil` for a key that is not in the store. So "absent" IS expressible
    /// through `@AppStorage`, and expressing it that way is what makes the
    /// reconcile's DECISION and its WRITE resolve one store: both are
    /// `@AppStorage` over this key in this view, so `.defaultAppStorage(_:)`
    /// moves them together and nothing can move one without the other. The read
    /// this replaced was `UserDefaults.standard.object(forKey:)`, which under a
    /// pinned render consulted the machine while the write landed in the pinned
    /// store.
    ///
    /// Not a second COPY of the state, which is what #1672 was: neither wrapper
    /// caches, both read the same store on every access, so they cannot disagree
    /// and there is no write-back loop to guard. Nothing writes through this
    /// one.
    @AppStorage(NotificationSettings.masterEnabledKey) private var storedNotificationsMaster: Bool?
    @AppStorage(NotificationEvent.ready.enabledKey) private var notifyOnReady: Bool = false
    @AppStorage(NotificationEvent.waiting.enabledKey) private var notifyOnWaiting: Bool = false
    @AppStorage(NotificationEvent.contextPressure.enabledKey) private var notifyOnContextPressure: Bool = false
    // Sources (multi-source): mirror the web dashboard's keys.
    @AppStorage("useLocalDaemon") private var useLocalDaemon: Bool = true
    @AppStorage("useRelayServer") private var useRelayServer: Bool = false
    // Publish direction (issue #718): forward this Mac's sessions to the relay.
    // Independent of useRelayServer (subscribe); both share relayServerURL + the
    // Keychain token.
    @AppStorage("publishToRelay") private var publishToRelay: Bool = false
    @AppStorage(RelayHistorySharing.key) private var shareRelayHistory: Bool?
    @AppStorage("relayServerURL") private var relayServerURL: String = ""
    /// What the two switches say is sent. A release must never send more than
    /// this, so it changes together with the daemon (#2385).
    static let publishToRelayInfo = "Forward this Mac's sessions to the relay so machines signed in with a token from the same account can see them. This Mac's history of up to 400 days goes along, unless \"Share history\" is off. Keeps serving locally too."
    static let shareHistoryInfo = "Also send this Mac's history to the relay: up to 400 days of costs, tokens and CO2, with the names of projects, branches and models and the session IDs. It has no folder paths and no text from a conversation. Everyone with a token from the same account can see it. The relay keeps it only in memory and drops it when this Mac disconnects. When this is off, only live sessions are sent."
    @State private var relayURLDraft: String = ""
    @State private var relayURLDebounceTask: Task<Void, Never>? = nil
    // Live publish-link state, polled from the daemon's /api/v1/relay/publish.
    @StateObject private var publishStatus = PublishStatusMonitor()
    // Set just before a programmatic reconcile of taskEtaActivation so the
    // .onChange it triggers is swallowed instead of re-POSTing to the daemon.
    @State private var taskEtaReconciling = false
    // Relay bearer token lives in the Keychain (not @AppStorage); this draft
    // mirrors it for the field, loaded on appear and written on change.
    @State private var relayTokenDraft: String = ""
    @State private var notificationsDenied = false
    @State private var loginItemStatus: SMAppService.Status = .notRegistered
    @State private var customImportError: String?

    var body: some View {
        // Header and footer are pinned; only the settings sections scroll.
        // This keeps the footer visible no matter how many sections expand —
        // the old fixed `height: 860` frame overflowed the menu-bar popover
        // and clipped it. The scroll area is capped the same way
        // SessionListView caps its list (see `groupListMaxHeight`).
        // Horizontal insets live on the scroll *content* only — NOT on the
        // outer container or the dividers (issue #940: dividers run full-bleed
        // everywhere, matching History) — so the ScrollView spans the full
        // panel width and its scroll track sits flush against the right edge,
        // while the text stays inset.
        VStack(alignment: .leading, spacing: 0) {
            PanelHeader(title: "Settings", onBack: { isPresented = false })

            Divider()

            ScrollView {
                VStack(alignment: .leading, spacing: IrrSpacing.sp4) {
                    LeadingToggle(
                        isOn: $showCostDisplay,
                        label: "Show Estimated Cost",
                        info: "Display estimated USD cost per session and per project group. Cost estimates are approximate."
                    )

                    PlanCostSettings(onSaved: { sessionManager.scheduleRehydration() })

                    VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                        LeadingToggle(
                            isOn: $showQuotaForecast,
                            label: "Show Quota Forecast",
                            info: "Replace the app version in the header with a live burn-rate forecast against your Pro/Max or ChatGPT subscription cap. Only appears when a subscription session is active."
                        )

                        if showQuotaForecast {
                            HStack(spacing: 6) {
                                Text("Provider")
                                    .font(.caption)
                                    .fontWeight(.medium)
                                    .foregroundColor(.secondary)
                                InfoIcon(text: "Auto picks the chip variant from the snapshot; override when you have multiple paths into one provider.")
                                Spacer()
                            }
                            providerModeRow(label: "Anthropic", selection: $providerModeAnthropic)
                            providerModeRow(label: "OpenAI", selection: $providerModeOpenAI)
                        }
                    }

                    VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                        HStack(spacing: 6) {
                            Text("Menu Bar Icon")
                                .font(.caption)
                                .fontWeight(.medium)
                                .foregroundColor(.secondary)
                            InfoIcon(text: "Lights shows session-state dots (today's default). Usage replaces them with reported subscription quota bars. Combined shows both side by side.")
                            Spacer()
                        }
                        // A real Picker(pickerStyle: .segmented) only centers
                        // within extra width instead of stretching into it —
                        // EqualWidthSegmentedControl bridges to NSSegmentedControl
                        // so the segments split the full row edge to edge
                        // (issue #940), tinted with the app's accent instead of
                        // the system default blue.
                        EqualWidthSegmentedControl(
                            labels: MenuBarStyle.allCases.map(\.label),
                            values: MenuBarStyle.allCases.map(\.rawValue),
                            selection: $menuBarStyle,
                            tint: IrrColors.working
                        )
                        .frame(maxWidth: .infinity, minHeight: 22)

                        // Grouping is a modifier on whichever style is
                        // selected, not a style of its own (#1852) — that is
                        // what makes "quota bars AND a narrow icon" reachable,
                        // which #1845's fourth enum case could not express.
                        // #1955 turned the Compact Bool into this pair: the
                        // old toggle IS `Combined` grouping with a one-slot
                        // budget, so it is a point in this space rather than a
                        // control beside it.
                        //
                        // Derived from `selectableCases`, not `allCases`, and
                        // still derived now that phase 2 has implemented every
                        // case: a segment for a grouping this build cannot
                        // render would silently draw as `By project`, and a
                        // control that lies is worse than a missing one. That
                        // derivation is why `By location` appeared here with no
                        // edit to this file.
                        HStack(spacing: 6) {
                            Text("Grouping")
                                .font(.caption)
                                .foregroundColor(.secondary)
                            InfoIcon(text: "By project draws one dot-group per project. By location draws one per machine — this Mac plus each relay daemon, named in VoiceOver. Both are capped by the slot budget below. Combined collapses everything into one dot with a session count, so the icon's width stops growing at all — on Usage it also switches to the narrower, label-less quota bars.")
                            Spacer()
                        }
                        EqualWidthSegmentedControl(
                            labels: MenuBarGrouping.selectableCases.map(\.label),
                            values: MenuBarGrouping.selectableCases.map(\.rawValue),
                            selection: groupingSelection,
                            tint: IrrColors.working
                        )
                        .frame(maxWidth: .infinity, minHeight: 22)

                        // Only the bucketing groupings have more than one
                        // bucket to budget, so the stepper is gated the way
                        // the quota sub-pickers below are — on the appearance's
                        // own predicate rather than on `== .combined`.
                        if !menuBarAppearance.aggregatesSessionDots {
                            HStack(spacing: 6) {
                                // The noun follows the grouping: under `By
                                // location` the budget caps MACHINES, and a row
                                // still reading "Max projects" would be naming
                                // the wrong thing. Derived rather than
                                // conditional here, so a fourth grouping has to
                                // answer for itself (#1955 phase 2).
                                Text(menuBarAppearance.grouping.resolved.slotBudgetLabel)
                                    .font(.caption)
                                    .foregroundColor(.secondary)
                                InfoIcon(text: "How many dot-groups the icon draws in total before the rest collapse into a single \u{2026} — one budget across the whole icon, not one per group. Capped at \(MenuBarMaxProjects.maximum) so the setting cannot produce an icon the menu bar truncates.")
                                Spacer()
                                // Extracted, so the one thing here that can
                                // silently render nothing is reachable from a
                                // test — see MenuBarSlotBudgetStepper's doc
                                // for the defect it had and the measurement.
                                MenuBarSlotBudgetStepper(value: maxProjectsSelection)
                            }
                        }

                        // Ask the appearance whether it renders quota bars at
                        // all, rather than testing "is not Lights" — a `!=`
                        // here would offer two settings to a style that
                        // ignores them (#1845). Parsed from the @AppStorage
                        // values, never from MenuBarAppearance.current, so
                        // this stays readable under a pinned store.
                        if menuBarAppearance.showsQuotaBars {
                            // One quota slot per selected provider, in the
                            // order they were selected (#1955). A multi-select
                            // rather than #909's single Picker, so a user on
                            // two subscriptions can see both; an empty
                            // selection keeps #909's "Auto", where the
                            // most recently reporting provider wins, then
                            // its most constrained account (#2095 D1).
                            HStack(spacing: 6) {
                                Text("Quota providers")
                                    .font(.caption)
                                    .foregroundColor(.secondary)
                                InfoIcon(text: "One quota slot per provider you pick, drawn left to right in the order you picked them. Pick none for Auto — a single slot showing whichever provider reported most recently (its most constrained account if it has several).")
                                Spacer()
                            }
                            if quotaProviderRows.isEmpty {
                                Text("No subscription has reported a quota yet.")
                                    .font(.caption2)
                                    .foregroundColor(.secondary)
                            } else {
                                ForEach(quotaProviderRows, id: \.self) { key in
                                    LeadingToggle(
                                        isOn: quotaProviderSelection(key),
                                        label: quotaProviderRowLabel(key)
                                    )
                                }
                            }
                            HStack(spacing: 6) {
                                Text("Quota shape")
                                    .font(.caption)
                                    .foregroundColor(.secondary)
                                Spacer()
                                Picker("", selection: $menuBarQuotaVisual) {
                                    ForEach(QuotaVisualStyle.allCases) { visual in
                                        Text(visual.label).tag(visual.rawValue)
                                    }
                                }
                                .pickerStyle(.segmented)
                                .labelsHidden()
                                .frame(maxWidth: 140)
                                .tint(IrrColors.working)
                            }
                        }
                    }

                    // Which accounts' quota is shown (#2163). Its own block
                    // rather than inside the `showsQuotaBars` branch above:
                    // it filters the popover chips too, which a Lights-style
                    // user still sees whenever Show Quota Forecast is on.
                    if showQuotaForecast || menuBarAppearance.showsQuotaBars {
                        let accountRows = quotaAccountRows
                        if !accountRows.isEmpty {
                            VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                                HStack(spacing: 6) {
                                    Text("Quota accounts")
                                        .font(.caption)
                                        .fontWeight(.medium)
                                        .foregroundColor(.secondary)
                                    InfoIcon(text: Self.quotaAccountsInfo(accountRows))
                                    Spacer()
                                }
                                ForEach(accountRows, id: \.key) { row in
                                    LeadingToggle(
                                        isOn: quotaAccountVisibility(row),
                                        label: row.label
                                    )
                                }
                            }
                        }
                    }

                    VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                        LeadingToggle(
                            isOn: $launchAtLogin,
                            label: "Open at Login",
                            info: "Start Irrlicht automatically when you log in to your Mac."
                        )
                        .onChange(of: launchAtLogin) { newValue in
                            LoginItemManager.setEnabled(newValue)
                            // setEnabled runs detached; give launchd a beat,
                            // then re-read the system's real status.
                            refreshLoginItemStatus(after: 0.4)
                        }

                        if loginItemStatus == .requiresApproval {
                            HStack(spacing: 4) {
                                Image(systemName: "exclamationmark.triangle.fill")
                                    .foregroundColor(.orange)
                                    .font(.caption)
                                    .tooltip("Login item needs approval in System Settings")
                                Text("Approve Irrlicht in Login Items.")
                                    .font(.caption)
                                    .foregroundColor(.orange)
                                Button("Open Login Items") {
                                    LoginItemManager.openLoginItemsSettings()
                                }
                                .font(.caption)
                                .buttonStyle(.link)
                                .tooltip("Open System Settings → General → Login Items")
                            }
                        }
                    }
                    .onAppear { refreshLoginItemStatus() }

                    Divider()

                    VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                        HStack(spacing: 6) {
                            Text("Permissions")
                                .font(.subheadline)
                                .fontWeight(.medium)
                            InfoIcon(text: "Everything irrlicht may read or modify, per agent. Toggling a grant off undoes the modification and stops all reading.")
                            Spacer()
                        }
                        Button("Review agent permissions…") {
                            isPresented = false
                            showPermissionsReview = true
                        }
                        .controlSize(.small)
                        .tooltip("Open the per-agent permission toggles")
                    }

                    Divider()

                    VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                        HStack(spacing: 6) {
                            Text("Notifications")
                                .font(.subheadline)
                                .fontWeight(.medium)
                            InfoIcon(text: "Pick a sound per event, choose your own audio file, or have the message read aloud.")
                            Spacer()
                        }

                        LeadingToggle(isOn: $notificationsEnabled, label: "Enable notifications")

                        if notificationsEnabled {
                            VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                                NotificationEventRow(
                                    event: .ready,
                                    enabled: $notifyOnReady,
                                    sampleText: "Agent ready",
                                    onImportError: { customImportError = $0 }
                                )
                                NotificationEventRow(
                                    event: .waiting,
                                    enabled: $notifyOnWaiting,
                                    sampleText: "Agent waiting for input",
                                    onImportError: { customImportError = $0 }
                                )
                                NotificationEventRow(
                                    event: .contextPressure,
                                    enabled: $notifyOnContextPressure,
                                    sampleText: "Context pressure: 80% threshold reached",
                                    onImportError: { customImportError = $0 }
                                )
                                ContextThresholdRow(enabled: notifyOnContextPressure)
                                    .padding(.leading, IrrSpacing.sp4)
                            }

                            if let error = customImportError {
                                Text(error)
                                    .font(.caption)
                                    .foregroundColor(.orange)
                                    .fixedSize(horizontal: false, vertical: true)
                            }

                            if notificationsDenied && (notifyOnReady || notifyOnWaiting || notifyOnContextPressure) {
                                HStack(spacing: 4) {
                                    Image(systemName: "exclamationmark.triangle.fill")
                                        .foregroundColor(.orange)
                                        .font(.caption)
                                        .tooltip("Notifications blocked in System Settings")
                                    Text("Notifications are blocked.")
                                        .font(.caption)
                                        .foregroundColor(.orange)
                                    Button("Open Settings") {
                                        if let url = URL(string: "x-apple.systempreferences:com.apple.Notifications-Settings") {
                                            NSWorkspace.shared.open(url)
                                        }
                                    }
                                    .font(.caption)
                                    .buttonStyle(.link)
                                    .tooltip("Open System Settings → Notifications")
                                }
                            }
                        }
                    }
                    .onAppear {
                        reconcileNotificationsMasterDefault()
                        checkNotificationAuth()
                    }
                    .onChange(of: notificationsEnabled) { _ in checkNotificationAuth() }
                    .onChange(of: notifyOnReady) { _ in checkNotificationAuth() }
                    .onChange(of: notifyOnWaiting) { _ in checkNotificationAuth() }
                    .onChange(of: notifyOnContextPressure) { _ in checkNotificationAuth() }

                    Divider()

                    VStack(alignment: .leading, spacing: IrrSpacing.sp3) {
                        Text("Updates")
                            .font(.subheadline)
                            .fontWeight(.medium)

                        LeadingToggle(
                            isOn: $updateManager.automaticallyChecksForUpdates,
                            label: "Automatically check for updates"
                        )

                        HStack {
                            Text("Current version")
                                .font(.caption)
                                .foregroundColor(.secondary)
                            Spacer()
                            Text(appVersion)
                                .font(.caption)
                                .foregroundColor(.secondary)
                                .monospacedDigit()
                        }

                        HStack {
                            Text("Last checked")
                                .font(.caption)
                                .foregroundColor(.secondary)
                            Spacer()
                            Text(lastCheckedDescription)
                                .font(.caption)
                                .foregroundColor(.secondary)
                        }

                        HStack {
                            Button("Check for Updates…") {
                                updateManager.checkForUpdates()
                            }
                            .controlSize(.small)
                            if let notices = Acknowledgements.fileURL() {
                                Spacer()
                                Button("Acknowledgements") {
                                    Acknowledgements.open(notices)
                                }
                                .font(.caption)
                                .buttonStyle(.link)
                                .tooltip("Open the licences of the third-party code in Irrlicht")
                            }
                        }
                    }
                    .onAppear { updateManager.refresh() }

                    Divider()

                    // Advanced Settings (#694): power-user and still-maturing
                    // controls, collapsed by default. Disclosure state persists
                    // via @AppStorage("advancedSettingsExpanded").
                    VStack(alignment: .leading, spacing: IrrSpacing.sp3) {
                        Button {
                            withAnimation(IrrMotion.easeOut(duration: IrrMotion.fast)) {
                                advancedSettingsExpanded.toggle()
                            }
                        } label: {
                            HStack(spacing: 6) {
                                Image(systemName: "chevron.right")
                                    .font(.caption2.weight(.semibold))
                                    .foregroundColor(.secondary)
                                    .rotationEffect(.degrees(advancedSettingsExpanded ? 90 : 0))
                                Text("Advanced Settings")
                                    .font(.subheadline)
                                    .fontWeight(.medium)
                                Spacer()
                            }
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                        .tooltip("Show debug, activity chart, task-estimate markers, sources, and the command-line tool")
                        .accessibilityElement(children: .combine)
                        .accessibilityValue(advancedSettingsExpanded ? "expanded" : "collapsed")

                        if advancedSettingsExpanded {
                            LeadingToggle(
                                isOn: $debugMode,
                                label: "Debug Mode",
                                info: "Show session IDs, creation time, and time since last update."
                            )

                            // Activity Matrix tab (issue #1075). Purely local UI
                            // state — unlike the two activations below it, nothing
                            // is installed, so there's no daemon to reconcile with.
                            LeadingToggle(
                                isOn: $enableActivityChart,
                                label: "Activity Chart",
                                info: "Adds a projects × time grid of session states to History. Reconstructed from opt-in recordings — a blank cell may mean \"not recorded\" rather than \"idle\".",
                                beta: true
                            )

                            // Task-eta global activation (issue #558). The daemon is
                            // the source of truth: the toggle posts the flip and then
                            // mirrors the daemon's answer, so a failed install never
                            // shows as "on".
                            LeadingToggle(
                                isOn: $taskEtaActivation,
                                label: "Task-Estimate Markers",
                                info: "Add a managed emission rule to ~/.claude/CLAUDE.md so agents report task progress and sessions show a completion ETA. Only the Irrlicht-managed block is written; the rest of the file is untouched. Turning this off removes the block.",
                                beta: true
                            )
                            .onChange(of: taskEtaActivation) { newValue in
                                // Swallow the change we made ourselves while reconciling
                                // from the daemon — only a real user toggle should write.
                                if taskEtaReconciling { taskEtaReconciling = false; return }
                                Task {
                                    // nil = daemon unreachable: leave the toggle where the
                                    // user put it; the next open reconciles. Only correct
                                    // the toggle on a definite, differing answer.
                                    if let actual = await ActivationClient.set(enabled: newValue), actual != newValue {
                                        taskEtaReconciling = true
                                        taskEtaActivation = actual
                                    }
                                }
                            }
                            .onAppear {
                                Task {
                                    // Only reconcile on a definite answer — an unreachable
                                    // daemon (nil) must NOT flip the toggle off and trigger
                                    // a spurious uninstall of the managed CLAUDE.md block.
                                    if let actual = await ActivationClient.status(), actual != taskEtaActivation {
                                        taskEtaReconciling = true
                                        taskEtaActivation = actual
                                    }
                                }
                            }

                            VStack(alignment: .leading, spacing: IrrSpacing.sp2) {
                                HStack(spacing: 6) {
                                    Text("Sources")
                                        .font(.subheadline)
                                        .fontWeight(.medium)
                                    BetaBadge()
                                    Spacer()
                                }

                                // Always visible, unlike the URL + token fields
                                // below: it is how a fresh install gets there (#1965).
                                RelayEnrollmentField(configuredRelayURL: relayServerURL, onEnrolled: applyRelayEnrollment)

                                LeadingToggle(
                                    isOn: $useLocalDaemon,
                                    label: "Local",
                                    info: "Watch the daemon this app connects to directly."
                                )

                                LeadingToggle(
                                    isOn: $useRelayServer,
                                    label: "Relay server",
                                    info: "Also connect to a relay to see sessions from other machines, and their usage in History."
                                )

                                LeadingToggle(
                                    isOn: $publishToRelay,
                                    label: "Publish to relay",
                                    info: Self.publishToRelayInfo
                                )

                                LeadingToggle(
                                    isOn: Binding(
                                        get: { RelayHistorySharing.shown(choice: shareRelayHistory, daemon: publishStatus.history) },
                                        set: { shareRelayHistory = $0 }
                                    ),
                                    label: "Share history",
                                    info: Self.shareHistoryInfo
                                )

                                // URL + token are shared by both directions: show
                                // them whenever either subscribe or publish is on.
                                if useRelayServer || publishToRelay {
                                    HStack(spacing: 6) {
                                        TextField(Self.defaultRelayURLPlaceholder, text: $relayURLDraft)
                                            .textFieldStyle(.roundedBorder)
                                            .font(.system(.caption, design: .monospaced))
                                            .autocorrectionDisabled(true)
                                            .onChange(of: relayURLDraft) { newValue in
                                                relayURLDebounceTask?.cancel()
                                                relayURLDebounceTask = Task {
                                                    try? await Task.sleep(nanoseconds: 600_000_000)
                                                    guard !Task.isCancelled else { return }
                                                    relayServerURL = newValue.trimmingCharacters(in: .whitespacesAndNewlines)
                                                    // POST the new URL to the running daemon so it
                                                    // reconfigures its forwarder live (issue #722).
                                                    daemonManager.publishSettingsDidChange()
                                                }
                                            }
                                        if useRelayServer {
                                            RelaySubscribeStatusDot(sessionManager: sessionManager)
                                        }
                                    }
                                    SecureField("Relay token (leave empty if the relay has no auth)", text: $relayTokenDraft)
                                        .textFieldStyle(.roundedBorder)
                                        .font(.system(.caption, design: .monospaced))
                                        .autocorrectionDisabled(true)
                                        .onChange(of: relayTokenDraft) { newValue in
                                            guard Self.commitRelayToken(newValue, to: keychain) else { return }
                                            // Keychain writes don't fire UserDefaults.didChangeNotification,
                                            // so nudge both directions to pick up the new token: the
                                            // subscribe link reconnects, and we POST the new token to the
                                            // daemon so it republishes with it (issue #722).
                                            sessionManager.relayTokenDidChange()
                                            daemonManager.publishSettingsDidChange()
                                        }

                                    if publishToRelay {
                                        HStack(spacing: 6) {
                                            Circle()
                                                .fill(publishStatus.state.dotColor)
                                                .frame(width: 8, height: 8)
                                            Text("Publishing — \(publishStatus.state.label)")
                                                .font(.caption)
                                                .foregroundColor(.secondary)
                                            Spacer()
                                        }
                                    }

                                    Text("Publish and subscribe must use tokens from the same account to see each other's sessions.")
                                        .font(.caption)
                                        .foregroundColor(.secondary)

                                    Divider()

                                    ElfdansPairingView(
                                        relayURL: relayURLDraft.trimmingCharacters(in: .whitespacesAndNewlines),
                                        relayToken: relayTokenDraft.trimmingCharacters(in: .whitespacesAndNewlines)
                                    )
                                }
                            }
                            .onAppear {
                                relayURLDraft = relayServerURL
                                relayTokenDraft = keychain.get(account: "relayToken")
                                if publishToRelay { publishStatus.start() }
                            }
                            .onDisappear {
                                publishStatus.stop()
                            }
                            .onChange(of: useRelayServer) { on in
                                if on { seedEmptyRelayURLDraft() }
                                commitRelayURL()
                            }
                            .onChange(of: publishToRelay) { on in
                                if on { seedEmptyRelayURLDraft() }
                                commitRelayURL()
                                daemonManager.publishSettingsDidChange()
                                if on { publishStatus.start() } else { publishStatus.stop() }
                            }
                            .onChange(of: shareRelayHistory) { _ in
                                daemonManager.publishSettingsDidChange()
                            }

                            CLIToolSection()
                        }
                    }
                }
                .padding(.horizontal, IrrSpacing.sp4)
                .padding(.vertical, IrrSpacing.sp4)
            }
            .frame(maxHeight: 520)
            .fixedSize(horizontal: false, vertical: true)

            Divider()

            // "Back" in the header above is the only way to close this panel
            // now (issue #940 — no separate footer "Done" button), so the
            // footer is just the version string, matching History's footer-less
            // pattern as closely as Settings' still-useful version display allows.
            HStack {
                Text("Irrlicht v\(appVersion)")
                    .font(.caption)
                    .foregroundColor(.secondary)
                Spacer()
            }
            .padding(.horizontal, IrrSpacing.sp4)
            .padding(.top, IrrSpacing.sp3)
            .padding(.bottom, IrrSpacing.sp4)
        }
        .frame(width: SessionListView.panelWidth)
        .background(Color(NSColor.windowBackgroundColor))
        .toggleStyle(IrrlichtSwitchToggleStyle())
        .background(
            WindowAccessor { window in
                // The panel is .borderless + .nonactivatingPanel + orderFrontRegardless(),
                // so canBecomeKey is false by default and the app is never active.
                // Activate + makeKey here so Settings text fields are editable.
                NSApp.activate(ignoringOtherApps: true)
                window.makeKey()
            }
        )
    }

    private var lastCheckedDescription: String {
        guard let date = updateManager.lastUpdateCheckDate else { return "Never" }
        let formatter = RelativeDateTimeFormatter()
        formatter.unitsStyle = .short
        return formatter.localizedString(for: date, relativeTo: Date())
    }

    @ViewBuilder
    private func providerModeRow(label: String, selection: Binding<String>) -> some View {
        HStack {
            Text(label)
                .font(.callout)
                .frame(width: 80, alignment: .leading)
            // A .menu (not .segmented) picker: the "Subscription" option makes a
            // segmented control ~315pt wide, which overflows the panel and
            // clips the whole settings stack. The dropdown stays compact.
            Picker("", selection: selection) {
                ForEach(ProviderModePreference.allCases) { mode in
                    Text(mode.label).tag(mode.rawValue)
                }
            }
            .pickerStyle(.menu)
            .labelsHidden()
            .fixedSize()
            Spacer()
        }
    }

    /// The menu bar appearance this view is currently editing, assembled from
    /// the two `@AppStorage` values rather than read through
    /// `MenuBarAppearance.current` (#1852).
    ///
    /// That distinction is load-bearing, not stylistic: `current` reads
    /// `UserDefaults.standard`, which a pinned-store test cannot reach, and
    /// `PersistentDefaultsLintTests` forbids a `UserDefaults.standard`
    /// receiver anywhere under `Irrlicht/Views/` for exactly that reason.
    /// Going through the property wrappers keeps the Settings UI readable
    /// under `.defaultAppStorage`.
    private var menuBarAppearance: MenuBarAppearance {
        MenuBarAppearance(
            style: MenuBarStyle(rawValue: menuBarStyle) ?? .lights,
            grouping: MenuBarGrouping(rawValue: menuBarGrouping) ?? .project,
            maxProjects: menuBarMaxProjects
        )
    }

    /// The grouping segmented control's binding.
    ///
    /// It READS through `resolved` and WRITES the raw value, which is not an
    /// oversight: a store carrying a grouping this build cannot render — one
    /// written by a LATER build, or by hand — is not among `selectableCases`,
    /// so `EqualWidthSegmentedControl` would find no index and leave every
    /// segment unselected. Showing `By project` instead is honest, because the
    /// renderer resolves that value to exactly `By project` too — the control
    /// then reports what the icon actually draws. `location` was that case at
    /// phase 1 and is no longer; the read stays, because the next grouping
    /// added will be.
    private var groupingSelection: Binding<String> {
        Binding(
            get: { (MenuBarGrouping(rawValue: menuBarGrouping) ?? .project).resolved.rawValue },
            set: { menuBarGrouping = $0 }
        )
    }

    /// The slot-budget stepper's binding, clamped on both sides so a stored
    /// value outside `MenuBarMaxProjects`' bounds is displayed and rewritten
    /// as the bound rather than shown raw.
    private var maxProjectsSelection: Binding<Int> {
        Binding(
            get: { MenuBarMaxProjects.clamp(menuBarMaxProjects) },
            set: { menuBarMaxProjects = MenuBarMaxProjects.clamp($0) }
        )
    }

    /// The ordered slots the user picked, parsed once per render rather than
    /// re-split by each of the three members below that needs it.
    private var selectedQuotaProviders: [String] {
        MenuBarQuotaProviders.decode(menuBarQuotaProviders)
    }

    /// The provider keys the multi-select offers: everything already selected,
    /// in the user's own order, then every remaining live candidate.
    ///
    /// A selected key whose sessions have gone away stays listed — otherwise
    /// the row that would let the user remove it disappears with it, and the
    /// icon keeps a slot the user can no longer see or reach.
    ///
    /// The ids are unique, which `ForEach(id: \.self)` below requires:
    /// `decode` collapses repeats (see its doc) and the second term filters
    /// out anything already in the first.
    private var quotaProviderRows: [String] {
        let selected = selectedQuotaProviders
        return selected + knownQuotaProviderKeys.filter { !selected.contains($0) }
    }

    /// Turning a row on APPENDS it, so the list's order is the order the user
    /// picked in — which is the order the slots render in. Removing first
    /// makes re-selecting an already-selected key a move-to-end rather than a
    /// duplicate.
    private func quotaProviderSelection(_ key: String) -> Binding<Bool> {
        Binding(
            get: { selectedQuotaProviders.contains(key) },
            set: { isOn in
                var keys = selectedQuotaProviders
                keys.removeAll { $0 == key }
                if isOn { keys.append(key) }
                menuBarQuotaProviders = MenuBarQuotaProviders.encode(keys)
            }
        )
    }

    /// A selected provider carries its slot position, so the order the user
    /// built is visible in the list rather than only in the icon.
    private func quotaProviderRowLabel(_ key: String) -> String {
        Self.quotaProviderRowLabel(
            key,
            slot: selectedQuotaProviders.firstIndex(of: key),
            hasLiveData: knownQuotaProviderKeys.contains(key)
        )
    }

    /// `slot` is the key's zero-based position among the selected providers,
    /// or nil when it is not selected. A selected key with no live snapshot is
    /// marked, because `MenuBarImageBuilder.quotaImage` skips its slot without
    /// a trace — the row is the only place the user can see why a slot is
    /// missing (#2030).
    /// What a row with no live snapshot carries after its label: a selected
    /// provider slot here, a hidden quota account in `QuotaAccountRow.label`.
    static let noDataMarker = " — no data"

    static func quotaProviderRowLabel(_ key: String, slot: Int?, hasLiveData: Bool) -> String {
        guard let slot else { return quotaProviderLabel(key) }
        let noData = hasLiveData ? "" : noDataMarker
        return "\(slot + 1). \(quotaProviderLabel(key))\(noData)"
    }

    /// One row of the "Quota accounts" list (#2163).
    struct QuotaAccountRow {
        /// The account bucket key (`RateLimitInfo.accountBucketKey`).
        let key: String
        /// What hiding the account stores, so its row keeps a label after
        /// the account stops reporting. "" when the account has no tier.
        let tierLabel: String
        let hasLiveData: Bool
        let isHidden: Bool

        /// "<tier> · Account …abcd", the tier label the chip's tooltip leads
        /// with, followed by the account line under it. The account line stays
        /// because two seats on one plan share a tier label. A row with no tier
        /// falls back to the provider's name, and a row with no live snapshot
        /// is marked the way `quotaProviderRowLabel` marks a slot with no data.
        var label: String {
            let parts = RateLimitInfo.bucketKeyParts(key)
            let name = tierLabel.isEmpty ? SettingsView.quotaProviderLabel(parts.providerKey) : tierLabel
            let noData = hasLiveData ? "" : SettingsView.noDataMarker
            return "\(name) · \(RateLimitInfo.accountLine(ref: parts.accountRef))\(noData)"
        }
    }

    /// The account rows: every account the popover would draw a chip for
    /// right now, plus every hidden account, sorted by bucket key so one
    /// provider's accounts sit together.
    ///
    /// A hidden account stays listed after it stops reporting, labelled from
    /// what was stored when it was hidden. Without that, the row that shows
    /// it again would disappear with its sessions, the same reason
    /// `quotaProviderRows` keeps a selected provider listed. The chips are
    /// derived with nothing hidden, so a hidden account that still reports is
    /// labelled from its live snapshot.
    ///
    /// An API key gets no such row (#2009): after a daemon restart it could
    /// never match a chip again and would say "no data" forever.
    private var quotaAccountRows: [QuotaAccountRow] {
        Self.quotaAccountRows(
            live: SessionListView.quotaChipData(sessions: sessionManager.sessions,
                                                hiddenAccounts: [], now: formatNow()),
            hidden: HiddenQuotaAccounts.decode(hiddenQuotaAccountsRaw)
        )
    }

    static func quotaAccountRows(live: [SessionListView.QuotaWidgetData],
                                 hidden: [String: String]) -> [QuotaAccountRow] {
        var rows: [String: QuotaAccountRow] = [:]
        for chip in live {
            rows[chip.id] = QuotaAccountRow(key: chip.id, tierLabel: chip.snapshot.tierLabel ?? "",
                                            hasLiveData: true, isHidden: hidden[chip.id] != nil)
        }
        for (key, storedTier) in hidden where rows[key] == nil && !HiddenQuotaAccounts.isKeyQuotaBucket(key) {
            rows[key] = QuotaAccountRow(key: key, tierLabel: storedTier, hasLiveData: false, isHidden: true)
        }
        return rows.values.sorted { $0.key < $1.key }
    }

    /// A row's toggle is ON while the account is shown. Turning it off stores
    /// the row's tier label with the key. The write happens only here, in the
    /// binding's `set`, so rendering Settings persists nothing.
    private func quotaAccountVisibility(_ row: QuotaAccountRow) -> Binding<Bool> {
        Binding(
            get: { !row.isHidden },
            set: { shown in
                hiddenQuotaAccountsRaw = Self.settingQuotaAccount(row, shown: shown, listed: Set(quotaAccountRows.map(\.key)),
                                                                  in: hiddenQuotaAccountsRaw)
            }
        )
    }

    /// The stored value after one toggle, as a pure function of the old one.
    /// `listed` holds the keys Settings lists at the moment of the toggle, for
    /// `HiddenQuotaAccounts.hiddenBucketsToStore`; the toggled row always
    /// counts as listed.
    static func settingQuotaAccount(_ row: QuotaAccountRow, shown: Bool, listed: Set<String>, in raw: String) -> String {
        var hidden = HiddenQuotaAccounts.decode(raw)
        if shown {
            hidden.removeValue(forKey: row.key)
        } else {
            hidden[row.key] = row.tierLabel
        }
        return HiddenQuotaAccounts.encode(HiddenQuotaAccounts.hiddenBucketsToStore(hidden, listed: listed.union([row.key])))
    }

    /// The "Quota accounts" help text. The last sentence shows only when a row
    /// it is about does.
    static func quotaAccountsInfo(_ rows: [QuotaAccountRow]) -> String {
        let text = "Turn an account off to hide its quota chip and keep it out of the menu bar. Irrlicht still monitors its sessions. A hidden account stays listed after it stops reporting, so you can turn it back on."
        guard rows.contains(where: { HiddenQuotaAccounts.isKeyQuotaBucket($0.key) }) else { return text }
        return text + " A hidden API key shows again after the Irrlicht daemon restarts."
    }

    /// Provider keys with a rate_limit-carrying session right now, for the
    /// Usage/Combined quota-provider picker. Not persisted anywhere else —
    /// recomputed from whatever sessions happen to be visible when Settings
    /// is open. Excludes Gas Town-owned sessions to match exactly what
    /// MenuBarImageBuilder.combinedImage feeds into QuotaMenuBarRenderer —
    /// offering a provider here that the icon can never actually render
    /// (because its only carrying sessions are Gas Town's) would leave the
    /// picker selection pointing at a permanently-empty quota display.
    private var knownQuotaProviderKeys: [String] {
        let gasTownProvider = sessionManager.gasTownProvider
        let eligibleSessions = gasTownProvider?.isDaemonRunning == true
            ? sessionManager.sessions.filter { !(gasTownProvider?.ownsSession($0) ?? false) }
            : sessionManager.sessions
        return Self.quotaProviderKeys(in: eligibleSessions)
    }

    /// The provider keys the menu-bar icon can draw for `sessions`: a provider
    /// is offered only when one of its snapshots has a window the icon draws
    /// (`QuotaMenuBarRenderer.hasDrawableWindow`, the same predicate its
    /// `selectedSnapshot` applies). A monthly-only snapshot (Mistral Vibe,
    /// #2012) would otherwise be offered as live while its slot stays empty.
    static func quotaProviderKeys(in sessions: [SessionState]) -> [String] {
        var keys = Set<String>()
        for session in sessions {
            guard let snap = session.metrics?.rateLimit, QuotaMenuBarRenderer.hasDrawableWindow(snap) else { continue }
            keys.insert(snap.bucketProviderKey(adapter: session.adapter))
        }
        return keys.sorted()
    }

    /// `providerKey` returns nil for plan types/adapters it
    /// doesn't recognize (e.g. Team/Enterprise plans, or a wrapper adapter
    /// like Pi/OpenCode whose inherited snapshot carries no plan type) —
    /// `knownQuotaProviderKeys` then falls back to a raw `"unknown:<adapter>"`
    /// bucket key. Surface the adapter name instead of that internal-looking
    /// string so the picker still reads as a plausible option rather than
    /// leaking implementation detail.
    static func quotaProviderLabel(_ key: String) -> String {
        switch key {
        case "anthropic": return "Claude"
        case "openai": return "Codex"
        case "meta": return "Muse"
        case "google": return "Antigravity"
        default:
            guard key.hasPrefix("unknown:") else { return RateLimitInfo.providerNames[key] ?? key }
            let adapter = key.dropFirst("unknown:".count)
            return adapter.isEmpty ? "Other" : adapter.capitalized
        }
    }

    /// Stores an edited relay-token draft. Returns whether the stored token
    /// changed, i.e. whether the relay links need the nudge.
    ///
    /// A draft that trims to the token already stored is not written and
    /// reports no change. That is what keeps OPENING Settings from writing:
    /// `.onAppear` loads the stored token into the draft, and `.onChange(of:)`
    /// fires for that assignment exactly as for a keystroke — so before this
    /// check every open re-saved the token it had just read and reconnected
    /// the relay and re-PUT the daemon config as if the user had edited it
    /// (`SettingsRelayTokenWriteTests`). The comparison reads the store's
    /// per-process cache, which `.onAppear` has already filled.
    static func commitRelayToken(_ draft: String, to store: KeychainSecrets) -> Bool {
        let token = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard token != store.get(account: "relayToken") else { return false }
        store.set(token, account: "relayToken")
        return true
    }

    private func commitRelayURL() {
        relayServerURL = relayURLDraft.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// Gives an empty URL draft a value before a relay toggle commits it: the
    /// stored `relayServerURL` when there is one (an enrollment writes it
    /// before flipping `publishToRelay`, #1965), else the localhost placeholder.
    private func seedEmptyRelayURLDraft() {
        guard relayURLDraft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        relayURLDraft = relayServerURL.isEmpty ? Self.defaultRelayURLPlaceholder : relayServerURL
    }

    /// Stores a redeemed enrollment (#1965) and reconfigures both relay
    /// directions live, the same hop the token field takes (#722). `apply`
    /// runs first so a refused Keychain write changes nothing; the drafts are
    /// then updated so the manual fields show what was stored.
    private func applyRelayEnrollment(origin: URL, token: String) throws {
        try RelayEnrollmentClient.apply(token: token, origin: origin) { keychain.set($0, account: KeychainAccount($1)) }
        relayURLDraft = origin.absoluteString
        relayTokenDraft = token
        sessionManager.relayTokenDidChange()
        daemonManager.publishSettingsDidChange()
    }

    /// Reflect the login item's real system status (not just the stored
    /// preference) so the `.requiresApproval` hint can appear. An optional
    /// delay lets a detached register/unregister land first.
    private func refreshLoginItemStatus(after delay: TimeInterval = 0) {
        DispatchQueue.main.asyncAfter(deadline: .now() + delay) {
            loginItemStatus = LoginItemManager.status
        }
    }

    /// One-time migration for the new master "Enable notifications" toggle
    /// (issue #940): a brand-new `@AppStorage` key defaults to `false`, which
    /// would hide an existing user's already-configured per-event toggles
    /// behind a collapsed, seemingly-off section. Runs only while the key is
    /// still absent from `UserDefaults` — once set (by this reconcile or by
    /// the user), it's never overridden again.
    ///
    /// Materializes exactly what `NotificationSettings.masterEnabled` already
    /// computes for the absent-key case, so the firing path (#1183) and this
    /// toggle share one definition of the fallback instead of two copies.
    ///
    /// Every value here comes from this view's own `@AppStorage` — the store the
    /// write goes to — rather than from `UserDefaults.standard` (#1689):
    ///
    /// - **absent-ness** from `storedNotificationsMaster`, whose doc comment
    ///   carries why an optional `@AppStorage` is the seam.
    /// - **`anyEventEnabled`** from the three per-event toggles, which is the
    ///   spelling this view already uses for its blocked-notifications hint
    ///   above. The reconcile therefore agrees with what the user is looking at,
    ///   where `allCases.contains { UserDefaults.standard.bool(forKey:) }` was a
    ///   second reading of a second store.
    /// - **the rule** still from `NotificationSettings`, whose pure form takes
    ///   both inputs, so the fallback keeps one definition. `master:` is passed
    ///   rather than assumed `nil`: the guard above already established that,
    ///   and passing it means the guard and the decision read one value.
    private func reconcileNotificationsMasterDefault() {
        guard storedNotificationsMaster == nil else { return }
        notificationsEnabled = NotificationSettings.masterEnabled(
            master: storedNotificationsMaster,
            anyEventEnabled: notifyOnReady || notifyOnWaiting || notifyOnContextPressure)
    }

    private func checkNotificationAuth() {
        guard Bundle.main.bundleIdentifier != nil,
              Bundle.main.bundleURL.pathExtension == "app" else { return }
        let center = UNUserNotificationCenter.current()
        center.getNotificationSettings { settings in
            DispatchQueue.main.async {
                notificationsDenied = settings.authorizationStatus == .denied
            }
            // The view's own toggles, not a second read of
            // `UserDefaults.standard` (#1689). Same values in the app — these
            // `@AppStorage` wrappers resolve `.standard` there — and the same
            // expression the hint above uses, so this view now holds no
            // reference to the process domain at all, which is what
            // `PersistentDefaultsLintTests`' fourth rule enforces over
            // `Irrlicht/Views/`.
            let anyEnabled = notifyOnReady || notifyOnWaiting || notifyOnContextPressure
            if settings.authorizationStatus == .notDetermined, anyEnabled {
                DispatchQueue.main.async {
                    center.requestAuthorization(options: [.alert, .sound]) { granted, _ in
                        DispatchQueue.main.async {
                            notificationsDenied = !granted
                        }
                    }
                }
            }
        }
    }
}

/// Live relay-subscribe connection dot. Isolated into its own @ObservedObject
/// view so it stays reactive while the parent SettingsView holds SessionManager
/// only as a non-observing reference — only this 8pt dot repaints per push, not
/// the whole settings form (issue #729). Rendered only when Advanced → Sources
/// is expanded and "Relay server" is on.
private struct RelaySubscribeStatusDot: View {
    @ObservedObject var sessionManager: SessionManager

    var body: some View {
        Circle()
            .fill(sessionManager.relayConnectionState.dotColor)
            .frame(width: 8, height: 8)
            .tooltip("Subscribe: \(sessionManager.relayConnectionState.shortLabel)")
    }
}

/// Settings subsection for putting the bundle-embedded irrlicht-ls CLI on
/// PATH (#608). Consent-first: the link is only created when the user clicks
/// the button — installers handle the automatic path; this covers DMG
/// drag-installs. Hidden in dev builds (binary not embedded).
private struct CLIToolSection: View {
    @State private var status: CLIToolInstaller.Status = .unavailable
    @State private var errorMessage: String?

    var body: some View {
        VStack(alignment: .leading, spacing: IrrSpacing.sp3) {
            Text("Command-Line Tool")
                .font(.subheadline)
                .fontWeight(.medium)

            switch status {
            case .unavailable:
                Text("irrlicht-ls is not embedded in this build.")
                    .font(.caption)
                    .foregroundColor(.secondary)
            case .installed(let path):
                HStack(spacing: 4) {
                    Image(systemName: "checkmark.circle.fill")
                        .foregroundColor(.green)
                        .font(.caption)
                    // Middle-truncate so a long install path stays on one line
                    // instead of forcing the whole Settings panel wider than its
                    // 360pt frame (which centers + clips every row).
                    Text("irrlicht-ls installed at \(path)")
                        .font(.caption)
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            case .notInstalled:
                Text("Make the irrlicht-ls session list available in your terminal.")
                    .font(.caption)
                    .foregroundColor(.secondary)
                Button("Install Command-Line Tool") {
                    switch CLIToolInstaller.install() {
                    case .installed:
                        errorMessage = nil
                    case .failed(let message):
                        errorMessage = message
                    }
                    status = CLIToolInstaller.status()
                }
                .controlSize(.small)
                if let errorMessage {
                    Text(errorMessage)
                        .font(.caption)
                        .foregroundColor(.orange)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .onAppear { status = CLIToolInstaller.status() }
    }
}

private struct WindowAccessor: NSViewRepresentable {
    let onWindow: (NSWindow) -> Void
    func makeNSView(context _: Context) -> NSView {
        let v = NSView()
        // Defer one runloop so NSView.window is populated (nil during makeNSView).
        DispatchQueue.main.async { [weak v] in
            if let w = v?.window { onWindow(w) }
        }
        return v
    }
    func updateNSView(_: NSView, context _: Context) {
        // NSViewRepresentable requires this method; there's nothing to
        // update — onWindow already fired from makeNSView once the view
        // had a window.
    }
}

/// The "Alert at [value] [% / tokens]" control under the context-pressure
/// notification row. One threshold, entered as a percentage of the context
/// window or as an absolute token count (issue #689).
private struct ContextThresholdRow: View {
    @AppStorage(ContextPressureThreshold.valueKey) private var value: Double = ContextPressureThreshold.defaultValue
    @AppStorage(ContextPressureThreshold.unitKey) private var unitRaw: String = ContextPressureThreshold.defaultUnit.rawValue
    let enabled: Bool

    @State private var draft: String = ""
    @FocusState private var fieldFocused: Bool

    private var unit: ContextPressureThreshold.Unit {
        ContextPressureThreshold.Unit(rawValue: unitRaw) ?? ContextPressureThreshold.defaultUnit
    }

    var body: some View {
        HStack(spacing: IrrSpacing.sp2) {
            Text("Alert at")
                .font(.caption)
                .foregroundColor(.secondary)

            TextField("", text: $draft)
                .textFieldStyle(.roundedBorder)
                .multilineTextAlignment(.trailing)
                .font(.system(.caption, design: .monospaced))
                .frame(width: 72)
                .focused($fieldFocused)
                .onSubmit { commit() }
                .onChange(of: fieldFocused) { focused in
                    if !focused { commit() }
                }
                .tooltip(unit == .percent
                    ? "Alert when context reaches this % of the window"
                    : "Alert when the session reaches this many tokens")

            Picker("", selection: $unitRaw) {
                Text("%").tag(ContextPressureThreshold.Unit.percent.rawValue)
                Text("tokens").tag(ContextPressureThreshold.Unit.tokens.rawValue)
            }
            .labelsHidden()
            .frame(width: 92)
            .onChange(of: unitRaw) { newRaw in
                let newUnit = ContextPressureThreshold.Unit(rawValue: newRaw) ?? ContextPressureThreshold.defaultUnit
                value = ContextPressureThreshold.defaultValue(for: newUnit)
                draft = formatted(value)
            }

            Spacer()
        }
        .disabled(!enabled)
        .onAppear { draft = formatted(value) }
    }

    private func formatted(_ v: Double) -> String { "\(Int(v))" }

    /// Parse, clamp, and persist the draft, then reformat the field from the
    /// stored value so it never displays a number that wasn't saved (an empty
    /// or unparseable entry reverts to the current value).
    private func commit() {
        let trimmed = draft.trimmingCharacters(in: .whitespaces)
        if let parsed = Double(trimmed) {
            switch unit {
            case .percent: value = min(max(parsed, 1), 99)
            case .tokens: value = max(parsed, 1)
            }
        }
        draft = formatted(value)
    }
}

/// One row in the Settings notifications section: enable toggle, sound
/// picker, and a ▶ preview button.
///
/// Internal (not private): `SettingsViewTests` hosts this row directly to
/// measure its minimum width (#1854) — see the `body` comment for why hosting
/// the whole panel cannot show it.
struct NotificationEventRow: View {
    let event: NotificationEvent
    @Binding var enabled: Bool
    let sampleText: String
    let onImportError: (String) -> Void

    /// The row's ONE copy of the sound choice, and the reason there is no
    /// `@State` mirror of it (#1672).
    ///
    /// This used to be `@State private var selection: SoundChoice = .default`,
    /// loaded from `UserDefaults.standard` in `.onAppear` and persisted back
    /// from `.onChange(of: selection)`. Those three pieces form a loop: the
    /// load is itself a change, so merely RENDERING the row wrote the value it
    /// had just read straight back into the process's preference domain — a
    /// preference the user never picked, persisted into their real
    /// `io.irrlicht.app` domain in the app, and into
    /// `com.apple.dt.xctest.tool` under `swift test`, which is where #1672
    /// found it.
    ///
    /// Two properties of that write are worth keeping written down, because
    /// they are what made it survive #1662's audit:
    ///
    /// - **It wrote the value it had just read**, so nothing observable
    ///   changed. The plist's mtime does not move, and a merged
    ///   `dictionaryRepresentation()` reads the same whether a value came from
    ///   the registration domain or from the application domain. On a machine
    ///   that has already run the suite once, the write is undetectable by any
    ///   value comparison — only the first run on a fresh domain shows up, and
    ///   only in the KEY SET.
    /// - **It fired for exactly the events whose `defaultSound` differs from
    ///   `SoundChoice.default`** (`.ping`): `.ready` (funk) and
    ///   `.contextPressure` (sosumi). For `.waiting` the loaded value equalled
    ///   the `@State` initial one, so `.onChange` never fired and
    ///   `soundOnWaiting` was never written. Two of three keys appearing is
    ///   what made "every rendered row writes its default back" look
    ///   falsified, when the real rule was one step narrower.
    ///
    /// `@AppStorage` answers it by removing the second copy rather than by
    /// guarding the loop: there is nothing to load, so a render has nothing to
    /// write back, and a write happens only when the `Picker` hands
    /// `soundBinding` a value the user chose. It also inherits #1662's seam for
    /// free — `@AppStorage` honours `.defaultAppStorage(_:)`, so
    /// `PinnedSnapshotHost` already resolves this through an
    /// `InMemoryDefaults`.
    @AppStorage private var storedSound: String

    /// The key is per-event, so the wrapper is built here rather than declared
    /// with a literal. `wrappedValue:` is what an UNSET key reads as; it is not
    /// written, which is the whole point. It matches `SessionManager`'s
    /// `register(defaults:)` seed, so an unset key and a seeded one agree.
    init(event: NotificationEvent,
         enabled: Binding<Bool>,
         sampleText: String,
         onImportError: @escaping (String) -> Void) {
        self.event = event
        self._enabled = enabled
        self.sampleText = sampleText
        self.onImportError = onImportError
        self._storedSound = AppStorage(wrappedValue: event.defaultSound.rawValue,
                                       event.soundKey)
    }

    /// Derived on every render, never stored.
    private var selection: SoundChoice {
        SoundChoice(rawValue: storedSound) ?? event.defaultSound
    }

    /// The picker's binding. `get` derives from the store; `set` runs only for
    /// a pick that came from the control.
    ///
    /// The sentinel is deliberately NOT persisted, and `get` still answers the
    /// previous choice while the open panel runs — so the control reverts on
    /// its own, which is what the old code needed an explicit
    /// `selection = previous` assignment for.
    private var soundBinding: Binding<SoundChoice> {
        let stored = $storedSound
        let fallback = event.defaultSound
        return Binding(
            get: { SoundChoice(rawValue: stored.wrappedValue) ?? fallback },
            set: { newValue in
                guard newValue != .customPickerSentinel else {
                    self.pickCustomFile(into: stored)
                    return
                }
                stored.wrappedValue = newValue.rawValue
            })
    }

    var body: some View {
        // One row (issue #940): toggle + label + sound picker + preview all
        // share a line — LeadingToggle absorbs the gap between the label and
        // the fixed-width picker/button, so this stays a single line
        // regardless of how long `event.displayName` is.
        //
        // `compressibleLabel` is what keeps that promise without a second one
        // it cannot keep (#1854). The picker's 112pt and the preview button
        // are fixed, so with a fixed-size label too this row's minimum width
        // was a constant, and that constant saturated the panel's padded
        // content box exactly — see `LeadingToggle.compressibleLabel` for what
        // an overflowing row then does to the margin, and
        // `testTheWidestRowFitsTheContentBoxUntruncated` for the measurement.
        //
        // It is also why the test hosts this row rather than the whole panel:
        // `SettingsView` pins itself to `panelWidth`, where the row still
        // fits, so the overflow only appears once something takes width away.
        VStack(alignment: .leading, spacing: IrrSpacing.sp1) {
            HStack(spacing: IrrSpacing.sp2) {
                LeadingToggle(isOn: $enabled, label: event.displayName, compressibleLabel: true)

                Picker("", selection: soundBinding) {
                    ForEach(SoundChoice.builtIns, id: \.self) { choice in
                        Text(choice.displayName).tag(choice)
                    }
                    Divider()
                    Text("None").tag(SoundChoice.none)
                    ForEach(SoundChoice.speakChoices, id: \.self) { choice in
                        Text(choice.displayName).tag(choice)
                    }
                    if case .custom = selection {
                        Text(selection.displayName).tag(selection)
                    }
                    Divider()
                    Text("Custom audio file…").tag(SoundChoice.customPickerSentinel)
                }
                .labelsHidden()
                .disabled(!enabled)
                .frame(width: 112)
                .tooltip(selection.displayName)

                Button {
                    SoundPlayer.preview(selection, sampleText: sampleText)
                } label: {
                    Image(systemName: "play.fill")
                        .frame(width: 10, height: 10)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(!enabled || selection == .none)
                .tooltip("Preview")
            }

            // A premium voice (Jamie/Zoe) may not be installed; offer a path to
            // System Settings. We deliberately do NOT probe install state via
            // AVSpeechSynthesisVoice.speechVoices() — that boots the TextToSpeech
            // + accessibility subsystem and crashes (SIGBUS) on macOS 26.x when
            // run off the main thread (#780). The link is unconditional instead.
            if case .speak(let voice) = selection, voice != .default {
                Button {
                    Self.openSpokenContentSettings()
                } label: {
                    HStack(spacing: 4) {
                        Image(systemName: "arrow.down.circle")
                        Text("Manage \(voice.displayName) in System Settings")
                    }
                    .font(.caption2)
                }
                .buttonStyle(.link)
                .tooltip("Open System Settings → Accessibility → Spoken Content")
            }
        }
    }

    private static func openSpokenContentSettings() {
        let candidates = [
            "x-apple.systempreferences:com.apple.Accessibility-Settings.extension?SpokenContent",
            "x-apple.systempreferences:com.apple.preference.universalaccess",
        ]
        for raw in candidates {
            if let url = URL(string: raw), NSWorkspace.shared.open(url) { return }
        }
    }

    private func pickCustomFile(into stored: Binding<String>) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = false
        panel.canChooseDirectories = false
        panel.canChooseFiles = true
        panel.allowedContentTypes = [UTType.audio]
        panel.message = "Choose an audio file (aiff, wav, mp3, m4a, caf)"
        let response = panel.runModal()
        guard response == .OK, let url = panel.url else { return }

        SoundPlayer.installCustom(srcURL: url, event: event) { result in
            switch result {
            case .success(let installed):
                let choice = SoundChoice.custom(installedFilename: installed, displayPath: url.path)
                stored.wrappedValue = choice.rawValue
                onImportError("")
            case .failure(let error):
                onImportError("Could not import audio file: \(error.localizedDescription)")
            }
        }
    }
}

/// Left-aligned switch + label, rendered by `IrrlichtSwitchToggleStyle`.
/// An optional `info` string adds a hover-reveal ⓘ next to the label so the
/// explanation doesn't cost a permanent block of caption text below the row.
/// Internal (not private): PermissionWizardView reuses it.
/// The slot-budget stepper and the number it is setting (#1955).
///
/// **Extracted from `SettingsView.body` because the defect it carries is not
/// visible from anywhere else** — the same reason `MenuBarImageBuilder`'s
/// `dotsImage` / `quotaImage` / `showsDots` seams exist. `SettingsViewTests`
/// renders the panel but samples only corner-pixel opacity, and there is no
/// Settings snapshot suite, so a control that renders but shows nothing has no
/// surface that could fail.
///
/// It had exactly that defect during #1955's own review. The value was written
/// as the `Stepper`'s LABEL and the call site carried `.labelsHidden()`, which
/// is precisely the modifier that removes a label — so the row shipped as
/// `[− +]` with no number. Measured through `PinnedSnapshotHost`:
/// `Stepper(value:in:){Text("7")}.labelsHidden().fixedSize()` reports a
/// **20.0pt** fitting width against **35.0pt** without the modifier, and the
/// missing 15pt is the number. The arrangement below — value in its own
/// `Text`, empty label on the `Stepper` — is the `Picker("", …)` +
/// `.labelsHidden()` idiom this file already uses for the two quota controls.
///
/// `MenuBarSlotBudgetStepperTests` pins it, and pins it without a magic
/// constant or a pixel: a two-digit value must render WIDER than a one-digit
/// one. A hidden number reports the same width for both.
struct MenuBarSlotBudgetStepper: View {
    @Binding var value: Int

    var body: some View {
        HStack(spacing: 6) {
            Text("\(value)")
                .font(.caption)
                .monospacedDigit()
            Stepper(
                "",
                value: $value,
                in: MenuBarMaxProjects.minimum...MenuBarMaxProjects.maximum
            )
            .labelsHidden()
            .fixedSize()
        }
    }
}

struct LeadingToggle: View {
    @Binding var isOn: Bool
    let label: String
    var info: String? = nil
    /// Flags a still-maturing feature with a "BETA" pill after the label (#694).
    var beta: Bool = false
    /// Lets the label give width back — truncating — instead of forcing the
    /// row wider than the box it was handed (#1854).
    ///
    /// Off by default, and that default is the behaviour every other caller
    /// already had. `.fixedSize()` means "never narrower than ideal", so a
    /// toggle carrying it cannot participate in compression at all; in a row
    /// whose other parts are fixed too, the row's minimum is a constant, and a
    /// container narrower than that constant does not clip it — SwiftUI centres
    /// the overflow, which slides the content sideways and eats the panel's
    /// horizontal margin. Only `NotificationEventRow` sits that close to the
    /// edge, so only it opts in.
    var compressibleLabel: Bool = false

    var body: some View {
        HStack(spacing: 6) {
            Toggle(isOn: $isOn) {
                // Scoped to the compressible path rather than applied
                // unconditionally, so a caller keeping the default gets a
                // byte-identical render by CONSTRUCTION and not by audit.
                // "`.fixedSize()` makes a Text one line anyway" is not true:
                // `.fixedSize()` proposes nil, and a label carrying a newline
                // answers with two lines, which an unconditional
                // `.lineLimit(1)` would silently collapse — measured at
                // (106, 32) -> (87, 18) for "Two\nline label". Every literal
                // label here is single-line, so nothing observable changed;
                // `PermissionWizardView` passes a daemon-supplied title, which
                // is exactly the caller that should not depend on that staying
                // true.
                //
                // No `.truncationMode`: `.tail` is already SwiftUI's default,
                // so spelling it would be a line that does nothing on either
                // path.
                Text(label)
                    .lineLimit(compressibleLabel ? 1 : nil)
            }
            .fixedSize(horizontal: !compressibleLabel, vertical: true)
            if let info {
                InfoIcon(text: info)
            }
            if beta {
                BetaBadge()
            }
            Spacer()
        }
    }
}

/// Small "BETA" pill flagging a feature that's still maturing (#694). Mirrors
/// the web dashboard's `.beta-badge`.
struct BetaBadge: View {
    var body: some View {
        Text("BETA")
            .font(.system(size: 9, weight: .bold))
            .tracking(0.5)
            .foregroundColor(IrrColors.working)
            .padding(.horizontal, 5)
            .padding(.vertical, 1)
            .background(Capsule().fill(IrrColors.workingDim))
            .accessibilityLabel("Beta feature")
    }
}

/// Small ⓘ affordance: reveals a one-line explainer on hover instead of
/// spending vertical space on a caption paragraph under every control.
/// Internal (not private): PermissionWizardView reuses it.
struct InfoIcon: View {
    let text: String

    var body: some View {
        Image(systemName: "info.circle")
            .font(.caption)
            .foregroundColor(.secondary)
            .tooltip(text)
            .accessibilityLabel(text)
    }
}

/// Custom switch style: a green-on / neutral-off capsule with a sliding
/// white knob. Replaces `ToggleStyle.switch` because macOS's NSSwitch-backed
/// switch ignores `.tint(_:)` — its on color is locked to the system accent.
/// Drawing the pill ourselves makes the color independent of System Settings.
/// Internal (not private): PermissionWizardView applies it too.
struct IrrlichtSwitchToggleStyle: ToggleStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: IrrSpacing.sp2) {
            ZStack(alignment: configuration.isOn ? .trailing : .leading) {
                Capsule()
                    // Off state needs its own visible fill + stroke, not just a
                    // dim tint of the on-color — at 0.4 opacity the old fill
                    // read as almost invisible against the dark background,
                    // leaving off switches looking like a bare floating knob
                    // rather than a switch (issue #940).
                    .fill(configuration.isOn ? IrrColors.ready : Color.primary.opacity(0.14))
                    .overlay(
                        Capsule().strokeBorder(Color.primary.opacity(configuration.isOn ? 0 : 0.20), lineWidth: 1)
                    )
                Circle()
                    .fill(Color.white)
                    .shadow(color: Color.black.opacity(0.18), radius: 1, x: 0, y: 0.5)
                    .padding(2)
            }
            .frame(width: 30, height: 18)
            .animation(IrrMotion.easeOut(duration: IrrMotion.fast), value: configuration.isOn)

            configuration.label
        }
        .contentShape(Rectangle())
        .onTapGesture { configuration.isOn.toggle() }
        .accessibilityAddTraits(.isButton)
        .accessibilityValue(configuration.isOn ? "on" : "off")
    }
}

private extension SoundChoice {
    static let customPickerSentinel: SoundChoice = .custom(installedFilename: "__picker_sentinel__", displayPath: "")
}
