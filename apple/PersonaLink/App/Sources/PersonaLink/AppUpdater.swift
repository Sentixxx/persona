import AppKit
import CryptoKit
import Darwin
import Foundation
import Observation
import Sparkle

/// Sends `bundle_update.*` and `ping` single-line JSON requests over `node.sock`.
nonisolated struct NodeSockBundleClient: Sendable {
    struct PingReply: Decodable, Equatable, Sendable {
        var ok: Bool?
        var standby: Bool?
        var program: String?
        var version: String?
        var pid: Int32?
    }

    struct PrepareReply: Decodable, Equatable, Sendable {
        var ok: Bool
        var parked: Bool?
        var token: String?
        var error: String?
    }

    struct CommitExitReply: Decodable, Equatable, Sendable {
        var ok: Bool
        var exiting: Bool?
        var error: String?
    }

    struct CancelReply: Decodable, Equatable, Sendable {
        var ok: Bool
        var canceled: Bool?
        var error: String?
    }

    let socketURL: URL

    init(socketURL: URL) {
        self.socketURL = socketURL
    }

    func ping(timeout: TimeInterval = 2) -> PingReply? {
        try? exchange(request: ["kind": "ping"], timeout: timeout, as: PingReply.self)
    }

    func prepareBundleUpdate(handoffGraceSeconds: Int = 15, parkTTLSeconds: Int = 20) throws -> PrepareReply {
        let payload: [String: Any] = [
            "kind": "bundle_update.prepare",
            "input": [
                "handoff_grace_seconds": handoffGraceSeconds,
                "park_ttl_seconds": parkTTLSeconds,
            ],
        ]
        return try exchange(
            request: payload,
            timeout: TimeInterval(max(handoffGraceSeconds, 0) + 10),
            as: PrepareReply.self
        )
    }

    func commitBundleExit(token: String?) throws -> CommitExitReply {
        var input: [String: Any] = [:]
        if let token, !token.isEmpty {
            input["token"] = token
        }
        return try exchange(
            request: ["kind": "bundle_update.commit_exit", "input": input],
            timeout: 5,
            as: CommitExitReply.self
        )
    }

    @discardableResult
    func cancelBundlePark(token: String?) throws -> CancelReply {
        var input: [String: Any] = [:]
        if let token, !token.isEmpty {
            input["token"] = token
        }
        return try exchange(
            request: ["kind": "bundle_update.cancel", "input": input],
            timeout: 5,
            as: CancelReply.self
        )
    }

    private func exchange<Reply: Decodable>(request: [String: Any], timeout: TimeInterval, as type: Reply.Type) throws -> Reply {
        let rawLine = try JSONSerialization.data(withJSONObject: request)
        var line = rawLine
        line.append(0x0A) // '\n'

        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
        }
        defer { Darwin.close(fd) }

        var nosigpipe: Int32 = 1
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &nosigpipe, socklen_t(MemoryLayout<Int32>.size))

        var tv = Self.makeTimeval(timeout)
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))

        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let maxLen = MemoryLayout.size(ofValue: addr.sun_path)
        let pathBytes = Array(socketURL.path.utf8)
        guard pathBytes.count < maxLen else {
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(ENAMETOOLONG))
        }
        withUnsafeMutableBytes(of: &addr.sun_path) { rawPath in
            for idx in 0..<pathBytes.count {
                rawPath[idx] = pathBytes[idx]
            }
            rawPath[pathBytes.count] = 0
        }

        let connectRC = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                Darwin.connect(fd, sockPtr, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard connectRC == 0 else {
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
        }

        try Self.writeAll(fd: fd, data: line)

        var responseData = Data()
        var buf = [UInt8](repeating: 0, count: 4096)
        while responseData.count < 1 << 20 {
            let n = Darwin.read(fd, &buf, buf.count)
            if n < 0 {
                if errno == EINTR { continue }
                throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
            }
            if n == 0 { break }
            if let nl = buf[0..<n].firstIndex(of: 0x0A) {
                responseData.append(contentsOf: buf[0..<nl])
                break
            }
            responseData.append(contentsOf: buf[0..<n])
        }
        return try JSONDecoder().decode(Reply.self, from: responseData)
    }

    private static func makeTimeval(_ seconds: TimeInterval) -> timeval {
        let clamped = max(0.1, seconds)
        let secs = Int(clamped)
        let usecs = Int32((clamped - TimeInterval(secs)) * 1_000_000)
        return timeval(tv_sec: secs, tv_usec: usecs)
    }

    private static func writeAll(fd: Int32, data: Data) throws {
        try data.withUnsafeBytes { raw in
            guard let base = raw.baseAddress else { return }
            var sent = 0
            while sent < raw.count {
                let written = Darwin.write(fd, base.advanced(by: sent), raw.count - sent)
                if written < 0 {
                    if errno == EINTR { continue }
                    throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
                }
                sent += written
            }
        }
    }
}

/// Persistent handoff marker across an atomic `Persona Link.app` swap.
nonisolated struct BundleUpdateHandoff: Codable, Equatable, Sendable {
    var token: String
    var oldVersion: String?
    var oldPID: Int32?
    var oldLinkPID: Int32?
    var createdAt: Date
}

/// Coordinates idle-window parking before Sparkle installs and service reconciliation after launch.
nonisolated struct BundleUpdateCoordinator: Sendable {
    enum PrepareOutcome: Equatable, Sendable {
        case ready(BundleUpdateHandoff?)
        case postponed(String)
    }

    enum PostLaunchOutcome: Equatable, Sendable {
        case noAction
        case reconciled(registeredAgents: Bool, verifiedNodeVersion: String?, snapshot: ServiceManager.Snapshot)
        case requiresApproval(snapshot: ServiceManager.Snapshot)
        case verificationTimedOut(snapshot: ServiceManager.Snapshot)
    }

    static let handoffDefaultsKey = "PersonaLink.BundleUpdateHandoff"
    static let agentDigestDefaultsKey = "PersonaLink.RegisteredAgentDigest"
    static let defaultHandoffTTL: TimeInterval = 120

    private let customStateURL: URL?
    let defaultsSuiteName: String?
    let serviceManager: ServiceManager
    let sendSignal: @Sendable (Int32, Int32) -> Int32
    let pollInterval: TimeInterval

    init(
        stateURL: URL? = nil,
        defaultsSuiteName: String? = nil,
        serviceManager: ServiceManager = ServiceManager(),
        sendSignal: @escaping @Sendable (Int32, Int32) -> Int32 = { Darwin.kill($0, $1) },
        pollInterval: TimeInterval = 0.25
    ) {
        self.customStateURL = stateURL
        self.defaultsSuiteName = defaultsSuiteName
        self.serviceManager = serviceManager
        self.sendSignal = sendSignal
        self.pollInterval = pollInterval
    }

    var resolvedStateURL: URL { customStateURL ?? LinkModel.stateURL }
    var socketURL: URL { resolvedStateURL.appendingPathComponent("node.sock") }
    var statusURL: URL { resolvedStateURL.appendingPathComponent("link.status.json") }

    private static func makeDefaults(suiteName: String?) -> UserDefaults {
        if let suiteName, let suite = UserDefaults(suiteName: suiteName) {
            return suite
        }
        return .standard
    }

    private var defaults: UserDefaults {
        Self.makeDefaults(suiteName: defaultsSuiteName)
    }

    static func hasFreshHandoff(defaultsSuiteName: String? = nil, now: Date = Date()) -> Bool {
        let store = makeDefaults(suiteName: defaultsSuiteName)
        guard let data = store.data(forKey: handoffDefaultsKey),
              let handoff = try? JSONDecoder().decode(BundleUpdateHandoff.self, from: data) else {
            return false
        }
        return now.timeIntervalSince(handoff.createdAt) <= defaultHandoffTTL
    }

    func hasFreshHandoff(now: Date = Date()) -> Bool {
        Self.hasFreshHandoff(defaultsSuiteName: defaultsSuiteName, now: now)
    }

    func loadHandoff() -> BundleUpdateHandoff? {
        guard let data = defaults.data(forKey: Self.handoffDefaultsKey) else { return nil }
        return try? JSONDecoder().decode(BundleUpdateHandoff.self, from: data)
    }

    func saveHandoff(_ handoff: BundleUpdateHandoff?) {
        if let handoff, let data = try? JSONEncoder().encode(handoff) {
            defaults.set(data, forKey: Self.handoffDefaultsKey)
        } else {
            defaults.removeObject(forKey: Self.handoffDefaultsKey)
        }
    }

    /// Parks an active resident node across the brief `.app` bundle replacement without blind `SIGKILL`.
    func prepareForInstall(
        handoffGraceSeconds: Int = 15,
        parkTTLSeconds: Int = 20,
        now: Date = Date()
    ) -> PrepareOutcome {
        let linkPID = readLiveLinkPID()
        guard FileManager.default.fileExists(atPath: socketURL.path) else {
            let handoff = BundleUpdateHandoff(
                token: "",
                oldVersion: nil,
                oldPID: nil,
                oldLinkPID: linkPID,
                createdAt: now
            )
            saveHandoff(handoff)
            return .ready(handoff)
        }

        let client = NodeSockBundleClient(socketURL: socketURL)
        let priorPing = client.ping()
        do {
            let prep = try client.prepareBundleUpdate(
                handoffGraceSeconds: handoffGraceSeconds,
                parkTTLSeconds: parkTTLSeconds
            )
            guard prep.ok, let token = prep.token, !token.isEmpty else {
                return .postponed(prep.error ?? linkText("The local node could not prepare for update."))
            }
            let handoff = BundleUpdateHandoff(
                token: token,
                oldVersion: priorPing?.version,
                oldPID: priorPing?.pid,
                oldLinkPID: linkPID,
                createdAt: now
            )
            saveHandoff(handoff)
            return .ready(handoff)
        } catch {
            return .postponed(error.localizedDescription)
        }
    }

    func cancelParkIfAny() {
        guard let handoff = loadHandoff() else { return }
        saveHandoff(nil)
        guard !handoff.token.isEmpty, FileManager.default.fileExists(atPath: socketURL.path) else { return }
        _ = try? NodeSockBundleClient(socketURL: socketURL).cancelBundlePark(token: handoff.token)
    }

    /// Reconciles `SMAppService.agent` plists on launch, exits any parked old helper processes gracefully,
    /// and verifies `node.sock` responds with the new bundle version.
    func reconcileAfterLaunch(
        bundledNodeVersion: String? = nil,
        pollTimeout: TimeInterval = 30,
        now: Date = Date()
    ) -> PostLaunchOutcome {
        let handoff = loadHandoff()
        let freshHandoff = handoff.flatMap { now.timeIntervalSince($0.createdAt) <= Self.defaultHandoffTTL ? $0 : nil }
        if handoff != nil {
            saveHandoff(nil)
        }

        var didRegisterAgents = false
        var snapshot = serviceManager.snapshot()

        if !snapshot.anyRegistered && freshHandoff == nil {
            return .noAction
        }

        let digest = currentAgentDigest()
        let savedDigest = defaults.string(forKey: Self.agentDigestDefaultsKey)
        let digestChanged = (digest != nil && digest != savedDigest)

        if serviceManager.supportsBundledAgents {
            let hostsExternal = LegacyMigration(serviceManager: serviceManager).hostsHubOrManager(personaHome: resolvedStateURL)

            if let freshHandoff {
                if !snapshot.connectorInstalled && freshHandoff.oldLinkPID != nil {
                    _ = try? serviceManager.registerIfNeeded(.connector)
                    didRegisterAgents = true
                } else if snapshot.connectorInstalled && digestChanged {
                    _ = try? serviceManager.reregister(.connector)
                    didRegisterAgents = true
                }

                snapshot = serviceManager.snapshot()
                if !snapshot.nodeInstalled && (freshHandoff.oldPID != nil || !freshHandoff.token.isEmpty) && !hostsExternal {
                    _ = try? serviceManager.registerIfNeeded(.node)
                    didRegisterAgents = true
                } else if snapshot.nodeInstalled && digestChanged {
                    _ = try? serviceManager.reregister(.node)
                    didRegisterAgents = true
                }
            } else if snapshot.anyRegistered && digestChanged && savedDigest != nil {
                if snapshot.connectorInstalled {
                    _ = try? serviceManager.reregister(.connector)
                    didRegisterAgents = true
                }
                if snapshot.nodeInstalled {
                    _ = try? serviceManager.reregister(.node)
                    didRegisterAgents = true
                }
            }

            snapshot = serviceManager.snapshot()
            if let digest, snapshot.anyRegistered || didRegisterAgents {
                defaults.set(digest, forKey: Self.agentDigestDefaultsKey)
            }
            if snapshot.requiresApproval {
                return .requiresApproval(snapshot: snapshot)
            }
        }

        guard let freshHandoff else {
            return .noAction
        }

        // Ask parked old `persona-node` to exit gracefully (never SIGKILL) and send SIGTERM to old `persona-link`.
        let client = NodeSockBundleClient(socketURL: socketURL)
        if !freshHandoff.token.isEmpty, FileManager.default.fileExists(atPath: socketURL.path) {
            _ = try? client.commitBundleExit(token: freshHandoff.token)
        }
        if let oldLinkPID = freshHandoff.oldLinkPID, oldLinkPID > 0, oldLinkPID != Darwin.getpid() {
            _ = sendSignal(oldLinkPID, SIGTERM)
        }

        guard freshHandoff.oldPID != nil || !(freshHandoff.token.isEmpty) else {
            return .reconciled(registeredAgents: didRegisterAgents, verifiedNodeVersion: nil, snapshot: snapshot)
        }

        let deadline = Date().addingTimeInterval(max(0.1, pollTimeout))
        while Date() < deadline {
            if let reply = client.ping(), reply.ok == true {
                let pidChanged = freshHandoff.oldPID.map { old in
                    guard let current = reply.pid else { return false }
                    return current != old
                } ?? true
                let versionMatches = bundledNodeVersion.map { expected in
                    expected.isEmpty || reply.version == expected
                } ?? true
                if pidChanged && versionMatches {
                    return .reconciled(
                        registeredAgents: didRegisterAgents,
                        verifiedNodeVersion: reply.version,
                        snapshot: serviceManager.snapshot()
                    )
                }
            }
            Thread.sleep(forTimeInterval: max(0.02, pollInterval))
        }

        return .verificationTimedOut(snapshot: serviceManager.snapshot())
    }

    func currentAgentDigest() -> String? {
        guard serviceManager.supportsBundledAgents else { return nil }
        var hasher = SHA256()
        let dir = serviceManager.bundleURL.appendingPathComponent("Contents/Library/LaunchAgents", isDirectory: true)
        for plist in BundledAgent.allCases.map(\.plistName).sorted() {
            let url = dir.appendingPathComponent(plist)
            if let data = try? Data(contentsOf: url) {
                hasher.update(data: Data(plist.utf8))
                hasher.update(data: data)
            }
        }
        let digest = hasher.finalize()
        return digest.map { String(format: "%02x", $0) }.joined()
    }

    private func readLiveLinkPID() -> Int32? {
        guard let data = try? Data(contentsOf: statusURL),
              let status = try? LinkModel.decoder.decode(LinkStatus.self, from: data),
              LinkModel.alive(status),
              let pid = status.pid,
              pid > 0 else {
            return nil
        }
        return Int32(pid)
    }
}

/// Manages Sparkle 2 out-of-process `.app` updates with idle-window handover for `persona-node`.
@MainActor @Observable final class AppUpdater: NSObject, SPUUpdaterDelegate {
    private(set) var isConfigured: Bool
    private(set) var canCheckForUpdates = false
    private(set) var note: String?

    @ObservationIgnored private var controller: SPUStandardUpdaterController?
    @ObservationIgnored private var allowedChannelsOverride: Set<String>?
    @ObservationIgnored private let bundle: Bundle
    @ObservationIgnored private let customCoordinator: BundleUpdateCoordinator?
    @ObservationIgnored private let retryAttempts: Int
    @ObservationIgnored private let retryDelay: Duration
    @ObservationIgnored private var canCheckObservation: NSKeyValueObservation?
    @ObservationIgnored private var postponeRetryTask: Task<Void, Never>?

    init(
        bundle: Bundle = .main,
        coordinator: BundleUpdateCoordinator? = nil,
        startSparkle: Bool? = nil,
        retryAttempts: Int = 6,
        retryDelay: Duration = .seconds(5)
    ) {
        self.bundle = bundle
        self.customCoordinator = coordinator
        self.retryAttempts = max(1, retryAttempts)
        self.retryDelay = retryDelay
        let validConfig = Self.isConfigurationValid(infoDictionary: bundle.infoDictionary)
        self.isConfigured = validConfig
        super.init()

        let runningTests = ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
        let isSnapshot = CommandLine.arguments.contains("--snapshot")
        let shouldStart = startSparkle ?? (validConfig && !runningTests && !isSnapshot)
        guard shouldStart else { return }

        let updaterController = SPUStandardUpdaterController(
            startingUpdater: true,
            updaterDelegate: self,
            userDriverDelegate: nil
        )
        self.controller = updaterController
        self.canCheckForUpdates = updaterController.updater.canCheckForUpdates
        self.canCheckObservation = updaterController.updater.observe(\.canCheckForUpdates, options: [.initial, .new]) { [weak self] updater, _ in
            let canCheck = updater.canCheckForUpdates
            Task { @MainActor [weak self] in
                self?.canCheckForUpdates = canCheck
            }
        }
    }

    nonisolated static func isConfigurationValid(infoDictionary: [String: Any]?) -> Bool {
        guard let info = infoDictionary,
              let rawFeed = info["SUFeedURL"] as? String,
              let rawKey = info["SUPublicEDKey"] as? String else {
            return false
        }
        let feed = rawFeed.trimmingCharacters(in: .whitespacesAndNewlines)
        let key = rawKey.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !feed.isEmpty,
              !key.isEmpty,
              !feed.contains("__SPARKLE_"),
              !key.contains("__SPARKLE_"),
              let url = URL(string: feed),
              url.scheme?.lowercased() == "https",
              !(url.host ?? "").isEmpty else {
            return false
        }
        return true
    }

    var currentAllowedChannels: Set<String> {
        if let override = allowedChannelsOverride {
            return override
        }
        return Self.runningPrereleaseVersion(bundle: bundle) ? ["beta"] : []
    }

    func checkForUpdates(channel: String? = nil, userInitiated: Bool = true) {
        note = nil
        if let channel = Self.normalizedChannel(channel) {
            allowedChannelsOverride = channel == "beta" ? ["beta"] : []
        } else if Self.runningPrereleaseVersion(bundle: bundle) {
            allowedChannelsOverride = ["beta"]
        }
        guard let controller else {
            if userInitiated {
                note = linkText("Automatic updates are not configured in this local build.")
            }
            return
        }
        canCheckForUpdates = controller.updater.canCheckForUpdates
        if userInitiated {
            NSApp.activate(ignoringOtherApps: true)
            controller.checkForUpdates(nil)
        } else {
            controller.updater.checkForUpdatesInBackground()
        }
    }

    nonisolated static func normalizedChannel(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
              !trimmed.isEmpty else {
            return nil
        }
        switch trimmed {
        case "stable", "beta":
            return trimmed
        default:
            return nil
        }
    }

    nonisolated static func runningPrereleaseVersion(bundle: Bundle = .main) -> Bool {
        let shortVersion = bundle.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? ""
        return shortVersion.contains("-beta.")
    }

    // MARK: SPUUpdaterDelegate

    func allowedChannels(for updater: SPUUpdater) -> Set<String> {
        currentAllowedChannels
    }

    func updater(_ updater: SPUUpdater, willInstallUpdateOnQuit item: SUAppcastItem, immediateInstallationBlock immediateInstallHandler: @escaping () -> Void) -> Bool {
        scheduleInstallWhenIdle(proceed: immediateInstallHandler)
        return true
    }

    func updater(_ updater: SPUUpdater, shouldPostponeRelaunchForUpdate item: SUAppcastItem, untilInvokingBlock installHandler: @escaping () -> Void) -> Bool {
        if BundleUpdateCoordinator.hasFreshHandoff(defaultsSuiteName: customCoordinator?.defaultsSuiteName) {
            return false
        }
        scheduleInstallWhenIdle(proceed: installHandler)
        return true
    }

    func updater(_ updater: SPUUpdater, didAbortWithError error: Error) {
        postponeRetryTask?.cancel()
        postponeRetryTask = nil
        let coordOverride = customCoordinator
        Task.detached(priority: .utility) {
            (coordOverride ?? BundleUpdateCoordinator()).cancelParkIfAny()
        }
        canCheckForUpdates = controller?.updater.canCheckForUpdates ?? false
    }

    func updater(_ updater: SPUUpdater, didFinishUpdateCycleFor updateCheck: SPUUpdateCheck, error: Error?) {
        canCheckForUpdates = controller?.updater.canCheckForUpdates ?? false
    }

    func scheduleInstallWhenIdle(proceed: @escaping () -> Void) {
        postponeRetryTask?.cancel()
        let coordOverride = customCoordinator
        let attempts = retryAttempts
        let delay = retryDelay
        postponeRetryTask = Task { @MainActor [weak self] in
            for attempt in 0..<attempts {
                if Task.isCancelled { return }
                let outcome = await Task.detached(priority: .userInitiated) {
                    (coordOverride ?? BundleUpdateCoordinator()).prepareForInstall()
                }.value
                if Task.isCancelled { return }
                switch outcome {
                case .ready:
                    self?.note = nil
                    proceed()
                    return
                case .postponed(let reason):
                    self?.note = linkText("Waiting for active assistant work to finish before installing update: \(reason)")
                    if attempt < attempts - 1 {
                        try? await Task.sleep(for: delay)
                    }
                }
            }
            self?.note = linkText("Update paused while assistant work stays active. Try again when idle.")
        }
    }
}
