import Foundation
import os

/// Manages the lifecycle of the embedded `irrlichd` daemon binary.
///
/// On launch the manager kills any stale daemon processes from previous runs
/// or LaunchAgent, then spawns a fresh copy from the app bundle. If the
/// daemon crashes, it restarts automatically with exponential backoff.
@MainActor
final class DaemonManager: ObservableObject {
    @Published private(set) var daemonRunning = false

    private var process: Process?
    private var healthTask: Task<Void, Never>?
    /// Bounded "PUT publish config once the daemon answers" task (issue #722),
    /// tracked so it can be cancelled on stop and never overlaps itself.
    private var publishSyncTask: Task<Void, Never>?
    private var publishTask: Task<Void, Never>?
    private var restartCount = 0
    private let maxRestartDelay: TimeInterval = 30

    private let logger = Logger(subsystem: "io.irrlicht.app", category: "DaemonManager")

    /// Where `pushPublishConfig()` sends the publish config. In the app this is
    /// `LiveRelayPublisher` — the daemon's loopback `PUT /api/v1/relay/publish`.
    /// In a test process it defaults to a `RecordingRelayPublisher`, because the
    /// live one has no way to tell the production daemon on :7837 from a test
    /// fixture: before this seam, `DaemonManagerTests` sent the xctest
    /// domain's publish settings (and a token read from the real keychain) to
    /// whatever daemon was listening. `DaemonManagerPublisherGuardTests` is the
    /// guard.
    let publisher: RelayPublishing

    /// Where the publish flags are read. `.standard` in the app; a test injects
    /// a store it controls so the recorded config is deterministic.
    private let defaults: UserDefaults

    /// Where the relay token is read. `KeychainStore.shared` in the app.
    private let keychain: KeychainSecrets

    /// The reachability probe, the stale-daemon kill and the spawn. Live in the
    /// app; a `RecordingDaemonProcessControl` in a test process, because the
    /// live one's `pkill -x irrlichd` cannot tell the developer's production
    /// daemon from a stale one (see `DaemonProcessControl`).
    /// `DaemonManagerProcessControlGuardTests` is the guard.
    let processControl: DaemonProcessControl

    /// - Parameters:
    ///   - publisher: defaults to `defaultPublisher(underXCTest:)` evaluated
    ///     against `AppHome.isRunningTests`, i.e. live in the app and a
    ///     recorder in a test process.
    ///   - processControl: likewise, `defaultProcessControl(underXCTest:)`.
    init(publisher: RelayPublishing = DaemonManager.defaultPublisher(underXCTest: AppHome.isRunningTests),
         defaults: UserDefaults = .standard,
         keychain: KeychainSecrets = KeychainStore.shared,
         processControl: DaemonProcessControl = DaemonManager.defaultProcessControl(underXCTest: AppHome.isRunningTests)) {
        self.publisher = publisher
        self.defaults = defaults
        self.keychain = keychain
        self.processControl = processControl
    }

    /// The process control a default-constructed manager uses. A pure function
    /// so the rule can be asserted without constructing — let alone calling —
    /// the live one.
    nonisolated static func defaultProcessControl(underXCTest: Bool) -> DaemonProcessControl {
        underXCTest ? RecordingDaemonProcessControl() : LiveDaemonProcessControl()
    }

    /// The publisher a default-constructed manager uses. A pure function so
    /// the rule can be asserted without constructing — let alone calling — the
    /// live publisher.
    nonisolated static func defaultPublisher(underXCTest: Bool) -> RelayPublishing {
        underXCTest ? RecordingRelayPublisher() : LiveRelayPublisher()
    }

    /// Test-only view of the app-owned daemon process (nil when none), so tests
    /// can assert the POST-based publish reconfigure never spawns or relaunches
    /// a daemon (issue #722). Internal: visible only via `@testable import`.
    var currentProcessForTesting: Process? { process }

    // MARK: - Relay publish settings

    /// Relay-publish settings (issue #718). URL + enabled flag live in
    /// UserDefaults (shared with the relay *subscribe* direction); the token
    /// lives in the Keychain — same store the subscribe path uses.
    private var publishEnabled: Bool { defaults.bool(forKey: "publishToRelay") }
    private var relayURL: String {
        (defaults.string(forKey: "relayServerURL") ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// Builds the daemon's launch environment from a base (the app's own
    /// environment). `IRRLICHT_BIND_ADDR` is layered on so the daemon listens on
    /// the port the app connects to. Relay publishing is no longer passed as
    /// launch env — the app drives it live over the daemon's loopback
    /// `PUT /api/v1/relay/publish` (issue #722) — so any `IRRLICHT_RELAY_URL` /
    /// `IRRLICHT_RELAY_TOKEN` inherited from the app's own environment is
    /// stripped. The daemon self-seeds its forwarder from those vars at boot, so
    /// without this an app-spawned daemon would start publishing to a relay the
    /// user never configured in the UI until the app's corrective PUT landed.
    /// `IRRLICHT_RELAY_HISTORY` goes too: the switch in Settings decides (#2385),
    /// and a daemon started with it set to 0 does not follow that switch.
    static func buildDaemonEnv(base: [String: String], bindAddr: String) -> [String: String] {
        var env = base
        env["IRRLICHT_BIND_ADDR"] = bindAddr
        env.removeValue(forKey: "IRRLICHT_RELAY_URL")
        env.removeValue(forKey: "IRRLICHT_RELAY_TOKEN")
        env.removeValue(forKey: "IRRLICHT_RELAY_HISTORY")
        return env
    }

    /// Called by Settings when a publish-relevant setting changes (a toggle,
    /// the relay URL, or the Keychain token — the last fires no UserDefaults
    /// notification, so Settings nudges us explicitly). POSTs the new config to
    /// the running daemon so it reconfigures its forwarder live — no relaunch,
    /// and it works whether this app spawned the daemon or adopted an
    /// already-running one (issue #722).
    func publishSettingsDidChange() {
        pushPublishConfig()
    }

    /// PUT the current publish settings to the daemon now. Used when the daemon
    /// is already known to be reachable (the adopt path and settings nudges). The
    /// daemon's Apply is idempotent, so re-POSTing the config already in effect is
    /// a cheap no-op.
    ///
    /// Best-effort with a few retries: publishing now depends entirely on this
    /// PUT (the app no longer seeds the daemon via launch env, issue #722), so a
    /// single dropped request must not strand the daemon in the wrong publish
    /// state — nothing else re-pushes the config until the next settings change.
    ///
    /// Configs arrive in the order of the changes: each one waits for the one
    /// before it, which then tries no further. A late retry would otherwise turn
    /// on again what the user has just turned off (#2385).
    ///
    /// The UserDefaults flags are read on the main actor (cheap), but the
    /// Keychain token read and the network call run on a detached task: Keychain
    /// access can be slow, and blocking the main actor on it would stutter the
    /// UI (and stall anything awaiting the run loop).
    private func pushPublishConfig() {
        let enabled = publishEnabled
        let history = RelayHistorySharing.choice(in: defaults)
        let url = relayURL
        let publisher = publisher
        let keychain = keychain
        let previous = publishTask
        previous?.cancel()
        publishTask = Task.detached {
            await previous?.value
            let token = keychain.get(account: "relayToken")
                .trimmingCharacters(in: .whitespacesAndNewlines)
            let config = PublishClient.Config(enabled: enabled, url: url, token: token, history: history)
            for attempt in 0..<3 {
                if await publisher.publish(config) || Task.isCancelled {
                    return
                }
                if attempt < 2 { try? await Task.sleep(nanoseconds: 300_000_000) }
            }
        }
    }

    /// After a spawn/restart, wait (bounded) for the daemon to answer, then PUT
    /// the current publish settings. A freshly-spawned daemon starts with
    /// publishing off (the app no longer passes the relay env, issue #722), so
    /// this brings it in line with the app's settings without a manual toggle.
    private func syncPublishWhenReachable() {
        publishSyncTask?.cancel()
        publishSyncTask = Task { [weak self] in
            for _ in 0..<25 { // up to ~5s (25 × 200ms)
                guard let self, !Task.isCancelled else { return }
                if await self.isDaemonReachable() {
                    self.pushPublishConfig()
                    return
                }
                try? await Task.sleep(nanoseconds: 200_000_000)
            }
        }
    }

    // MARK: - Public

    func start() {
        guard healthTask == nil else { return }
        healthTask = Task { [weak self] in
            guard let self else { return }
            if await self.isDaemonReachable() {
                self.daemonRunning = true
                self.logger.info("External daemon already reachable — skipping spawn")
                // Adopt path: bring the already-running daemon in line with our
                // publish settings (it may have been started without them).
                self.pushPublishConfig()
                return
            }
            self.processControl.killStaleDaemons()
            self.spawnDaemon()
        }
    }

    func stop() {
        healthTask?.cancel()
        healthTask = nil
        publishSyncTask?.cancel()
        publishSyncTask = nil
        terminateProcess()
    }

    // MARK: - Health check

    /// Returns true if an irrlichd instance is already listening on the
    /// expected port — asked of `processControl`, so a test process never
    /// opens a socket to it.
    func isDaemonReachable() async -> Bool {
        await processControl.isDaemonReachable()
    }

    private func spawnDaemon() {
        guard let daemonURL = processControl.daemonExecutableURL else {
            logger.error("irrlichd binary not found in app bundle")
            return
        }

        let proc = Process()
        proc.executableURL = daemonURL
        proc.standardOutput = FileHandle.nullDevice
        proc.standardError = FileHandle.nullDevice
        // Bind the same port the app connects to. Inherits the app's
        // environment so IRRLICHT_HOME (if set for a dev instance) propagates.
        // Relay publishing is applied live over loopback after launch, not via
        // env (issue #722) — see syncPublishWhenReachable below.
        proc.environment = Self.buildDaemonEnv(
            base: ProcessInfo.processInfo.environment,
            bindAddr: "127.0.0.1:\(DaemonEndpoint.port)"
        )

        proc.terminationHandler = { [weak self] terminated in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.daemonRunning = false

                // An intentional stop or relaunch clears or replaces `process`
                // before the handler runs, so treat this as a crash worth
                // restarting only when the terminated process is still current.
                guard self.process === terminated else { return }
                // Only restart if we haven't been told to stop.
                guard self.healthTask != nil, !Task.isCancelled else { return }

                let reason = terminated.terminationReason
                let status = terminated.terminationStatus
                self.logger.warning("Daemon exited (reason=\(String(describing: reason)), status=\(status)) — scheduling restart")
                self.scheduleRestart()
            }
        }

        do {
            try processControl.run(proc)
            process = proc
            daemonRunning = true
            restartCount = 0
            logger.info("Spawned embedded daemon (pid \(proc.processIdentifier))")
            // The spawned daemon starts with publishing off; once it answers,
            // POST the app's publish settings so it matches without a relaunch.
            syncPublishWhenReachable()
        } catch {
            logger.error("Failed to launch daemon: \(error.localizedDescription)")
            scheduleRestart()
        }
    }

    private func scheduleRestart() {
        restartCount += 1
        let delay = min(pow(2.0, Double(restartCount - 1)), maxRestartDelay)

        logger.info("Restart #\(self.restartCount) in \(delay)s")

        healthTask = Task { [weak self] in
            try? await Task.sleep(nanoseconds: UInt64(delay * 1_000_000_000))
            guard let self, !Task.isCancelled else { return }
            self.spawnDaemon()
        }
    }

    private func terminateProcess() {
        guard let proc = process, proc.isRunning else {
            process = nil
            return
        }
        proc.terminate() // SIGTERM — daemon handles graceful shutdown
        process = nil
        daemonRunning = false
        logger.info("Terminated embedded daemon")
    }
}
