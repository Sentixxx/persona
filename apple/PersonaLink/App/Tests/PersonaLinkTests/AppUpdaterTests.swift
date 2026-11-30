import Darwin
import Foundation
import XCTest
@testable import PersonaLink

private final class LockedValue<Value>: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Value

    init(_ initial: Value) {
        self.value = initial
    }

    func withLock<T>(_ body: (inout Value) -> T) -> T {
        lock.lock()
        defer { lock.unlock() }
        return body(&value)
    }
}

private final class UpdaterMockController: AgentServiceControlling, @unchecked Sendable {
    private let lock = NSLock()
    var statuses: [BundledAgent: AgentRegistrationStatus] = [
        .connector: .notRegistered,
        .node: .notRegistered,
    ]
    var postRegisterStatuses: [BundledAgent: AgentRegistrationStatus] = [:]
    var registerErrors: [BundledAgent: Error] = [:]
    private(set) var registerCalls: [BundledAgent] = []
    private(set) var unregisterCalls: [BundledAgent] = []

    func status(for agent: BundledAgent) -> AgentRegistrationStatus {
        lock.lock()
        defer { lock.unlock() }
        return statuses[agent] ?? .notRegistered
    }

    func register(_ agent: BundledAgent) throws {
        lock.lock()
        registerCalls.append(agent)
        let err = registerErrors[agent]
        if let next = postRegisterStatuses[agent] {
            statuses[agent] = next
        } else if err == nil {
            statuses[agent] = .enabled
        }
        lock.unlock()
        if let err { throw err }
    }

    func unregister(_ agent: BundledAgent) throws {
        lock.lock()
        unregisterCalls.append(agent)
        statuses[agent] = .notRegistered
        lock.unlock()
    }

    func openSystemSettingsLoginItems() {}
}

/// Minimal real `AF_UNIX` stream server for exercising `NodeSockBundleClient` and `BundleUpdateCoordinator`.
private final class TestUnixSocketServer: @unchecked Sendable {
    let socketURL: URL
    private let listenFD: Int32
    private let lock = NSLock()
    private(set) var requests: [[String: Any]] = []
    private var acceptThread: Thread?
    private var stopped = false

    init(socketURL: URL, handler: @escaping @Sendable ([String: Any]) -> [String: Any]) throws {
        self.socketURL = socketURL
        try? FileManager.default.removeItem(at: socketURL)

        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
        }

        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let maxLen = MemoryLayout.size(ofValue: addr.sun_path)
        let bytes = Array(socketURL.path.utf8)
        guard bytes.count < maxLen else {
            Darwin.close(fd)
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(ENAMETOOLONG))
        }
        withUnsafeMutableBytes(of: &addr.sun_path) { raw in
            for idx in 0..<bytes.count {
                raw[idx] = bytes[idx]
            }
            raw[bytes.count] = 0
        }

        let bindRC = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                Darwin.bind(fd, sockPtr, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bindRC == 0, Darwin.listen(fd, 8) == 0 else {
            let code = Int(errno)
            Darwin.close(fd)
            throw NSError(domain: NSPOSIXErrorDomain, code: code)
        }

        self.listenFD = fd
        let body: @Sendable () -> Void = { [weak self] in
            self?.serve(handler: handler)
        }
        let thread = Thread(block: body)
        self.acceptThread = thread
        thread.start()
    }

    private func serve(handler: @escaping @Sendable ([String: Any]) -> [String: Any]) {
        while true {
            lock.lock()
            let done = stopped
            lock.unlock()
            if done { break }

            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                if errno == EINTR { continue }
                break
            }

            var lineData = Data()
            var buf = [UInt8](repeating: 0, count: 4096)
            while lineData.count < 1 << 20 {
                let n = Darwin.read(clientFD, &buf, buf.count)
                if n <= 0 { break }
                if let nl = buf[0..<n].firstIndex(of: 0x0A) {
                    lineData.append(contentsOf: buf[0..<nl])
                    break
                }
                lineData.append(contentsOf: buf[0..<n])
            }

            let parsed = (try? JSONSerialization.jsonObject(with: lineData)) as? [String: Any] ?? [:]
            lock.lock()
            requests.append(parsed)
            lock.unlock()

            let reply = handler(parsed)
            if var out = try? JSONSerialization.data(withJSONObject: reply) {
                out.append(0x0A)
                out.withUnsafeBytes { raw in
                    guard let base = raw.baseAddress else { return }
                    var sent = 0
                    while sent < raw.count {
                        let written = Darwin.write(clientFD, base.advanced(by: sent), raw.count - sent)
                        if written <= 0 { break }
                        sent += written
                    }
                }
            }
            Darwin.close(clientFD)
        }
    }

    func stop() {
        lock.lock()
        let already = stopped
        stopped = true
        lock.unlock()
        if !already {
            Darwin.close(listenFD)
            try? FileManager.default.removeItem(at: socketURL)
        }
    }
}

@MainActor
final class AppUpdaterTests: XCTestCase {
    private func makeShortTempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("au-\(UUID().uuidString.prefix(8))", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    private func makeMockBundle(connectorPlist: String = "<plist>connector-v1</plist>", nodePlist: String = "<plist>node-v1</plist>", info: [String: Any]? = nil) throws -> URL {
        let dir = try makeShortTempDir().appendingPathComponent("App.app", isDirectory: true)
        for (agent, body) in [(BundledAgent.connector, connectorPlist), (BundledAgent.node, nodePlist)] {
            let url = dir.appendingPathComponent(agent.relativePlistPath)
            try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try Data(body.utf8).write(to: url)
        }
        if let info {
            let plistURL = dir.appendingPathComponent("Contents/Info.plist")
            try FileManager.default.createDirectory(at: plistURL.deletingLastPathComponent(), withIntermediateDirectories: true)
            let data = try PropertyListSerialization.data(fromPropertyList: info, format: .xml, options: 0)
            try data.write(to: plistURL)
        }
        return dir
    }

    private func makeSuiteName() -> String {
        let name = "PersonaLinkTests.\(UUID().uuidString)"
        addTeardownBlock {
            UserDefaults.standard.removePersistentDomain(forName: name)
        }
        return name
    }

    func testNodeSockBundleClientRoundTripsAndHandlesMissingSocket() throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let missingClient = NodeSockBundleClient(socketURL: sockURL)
        XCTAssertNil(missingClient.ping(timeout: 0.2))
        XCTAssertThrowsError(try missingClient.prepareBundleUpdate())

        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "standby": false, "program": "persona-node", "version": "1.2.3", "pid": 4321]
            case "bundle_update.prepare":
                return ["ok": true, "parked": true, "token": "park_tok_1"]
            case "bundle_update.commit_exit":
                return ["ok": true, "exiting": true]
            case "bundle_update.cancel":
                return ["ok": true, "canceled": true]
            default:
                return ["ok": false, "error": "unexpected kind"]
            }
        }
        defer { server.stop() }

        let client = NodeSockBundleClient(socketURL: sockURL)
        XCTAssertEqual(client.ping(), NodeSockBundleClient.PingReply(ok: true, standby: false, program: "persona-node", version: "1.2.3", pid: 4321))
        XCTAssertEqual(try client.prepareBundleUpdate(), NodeSockBundleClient.PrepareReply(ok: true, parked: true, token: "park_tok_1"))
        XCTAssertEqual(try client.commitBundleExit(token: "park_tok_1"), NodeSockBundleClient.CommitExitReply(ok: true, exiting: true))
        XCTAssertEqual(try client.cancelBundlePark(token: "park_tok_1"), NodeSockBundleClient.CancelReply(ok: true, canceled: true))
        XCTAssertEqual(server.requests.compactMap { $0["kind"] as? String }, [
            "ping",
            "bundle_update.prepare",
            "bundle_update.commit_exit",
            "bundle_update.cancel",
        ])
    }

    func testPrepareForInstallParksOverSocketCancelsAndHandlesBusyRejection() throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()

        let busyState = LockedValue(false)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            let kind = req["kind"] as? String ?? ""
            if kind == "ping" {
                return ["ok": true, "version": "0.9.0", "pid": 1111]
            }
            if kind == "bundle_update.prepare" {
                let isBusy = busyState.withLock { $0 }
                if isBusy {
                    return ["ok": false, "error": "active turn in progress"]
                }
                return ["ok": true, "parked": true, "token": "tok_parked"]
            }
            if kind == "bundle_update.cancel" {
                return ["ok": true, "canceled": true]
            }
            return ["ok": false]
        }
        defer { server.stop() }

        let coordinator = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite)
        let outcome = coordinator.prepareForInstall()
        guard case .ready(let handoff?) = outcome else {
            return XCTFail("expected ready handoff, got \(outcome)")
        }
        XCTAssertEqual(handoff.token, "tok_parked")
        XCTAssertEqual(handoff.oldVersion, "0.9.0")
        XCTAssertEqual(handoff.oldPID, 1111)
        XCTAssertTrue(coordinator.hasFreshHandoff())

        coordinator.cancelParkIfAny()
        XCTAssertFalse(coordinator.hasFreshHandoff())
        XCTAssertTrue(server.requests.contains { ($0["kind"] as? String) == "bundle_update.cancel" })

        busyState.withLock { $0 = true }
        XCTAssertEqual(coordinator.prepareForInstall(), .postponed("active turn in progress"))
    }

    func testReconcileAfterLaunchSkipsUnpairedFreshInstall() throws {
        let stateDir = try makeShortTempDir()
        let suite = makeSuiteName()
        let bundleURL = try makeMockBundle()
        let controller = UpdaterMockController()
        let manager = ServiceManager(controller: controller, bundleURL: bundleURL)
        let coordinator = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite, serviceManager: manager)

        let outcome = coordinator.reconcileAfterLaunch()
        XCTAssertEqual(outcome, .noAction)
        XCTAssertEqual(controller.registerCalls, [])
    }

    func testReconcileAfterLaunchCommitsExitAndTerminatesOldLinkOnUnchangedPlists() throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()
        let bundleURL = try makeMockBundle()
        let controller = UpdaterMockController()
        controller.statuses = [.connector: .enabled, .node: .enabled]
        let manager = ServiceManager(controller: controller, bundleURL: bundleURL)

        let recordedSignals = LockedValue<[(Int32, Int32)]>([])
        let coordinator = BundleUpdateCoordinator(
            stateURL: stateDir,
            defaultsSuiteName: suite,
            serviceManager: manager,
            sendSignal: { pid, sig in
                recordedSignals.withLock { $0.append((pid, sig)) }
                return 0
            },
            pollInterval: 0.02
        )

        // Seed existing digest as unchanged before update.
        XCTAssertEqual(coordinator.reconcileAfterLaunch(), .noAction)
        XCTAssertEqual(controller.registerCalls, [])

        coordinator.saveHandoff(BundleUpdateHandoff(
            token: "tok_handoff",
            oldVersion: "1.0.0",
            oldPID: 1001,
            oldLinkPID: 2002,
            createdAt: Date()
        ))

        let exitedOldNode = LockedValue(false)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "bundle_update.commit_exit":
                exitedOldNode.withLock { $0 = true }
                return ["ok": true, "exiting": true]
            case "ping":
                let updated = exitedOldNode.withLock { $0 }
                return ["ok": true, "version": updated ? "1.0.1" : "1.0.0", "pid": updated ? 3003 : 1001]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let outcome = coordinator.reconcileAfterLaunch(bundledNodeVersion: "1.0.1", pollTimeout: 2)
        guard case .reconciled(let registeredAgents, let verifiedVersion, _) = outcome else {
            return XCTFail("expected reconciled, got \(outcome)")
        }
        XCTAssertFalse(registeredAgents)
        XCTAssertEqual(verifiedVersion, "1.0.1")
        XCTAssertEqual(controller.registerCalls, [], "identical plists must not re-invoke SMAppService.register")
        XCTAssertFalse(coordinator.hasFreshHandoff())

        let signals = recordedSignals.withLock { $0 }
        XCTAssertEqual(signals.count, 1)
        XCTAssertEqual(signals.first?.0, 2002)
        XCTAssertEqual(signals.first?.1, SIGTERM)
        XCTAssertFalse(signals.contains { $0.1 == SIGKILL })
    }

    func testReconcileAfterLaunchReregistersOnPlistChangeAndStopsOnRequiresApproval() throws {
        let stateDir = try makeShortTempDir()
        let suite = makeSuiteName()
        let bundleV1 = try makeMockBundle(connectorPlist: "<plist>conn-1</plist>", nodePlist: "<plist>node-1</plist>")
        let controller = UpdaterMockController()
        controller.statuses = [.connector: .enabled, .node: .enabled]

        let coordV1 = BundleUpdateCoordinator(
            stateURL: stateDir,
            defaultsSuiteName: suite,
            serviceManager: ServiceManager(controller: controller, bundleURL: bundleV1)
        )
        XCTAssertEqual(coordV1.reconcileAfterLaunch(), .noAction)
        XCTAssertEqual(controller.registerCalls, [])

        let bundleV2 = try makeMockBundle(connectorPlist: "<plist>conn-2</plist>", nodePlist: "<plist>node-2</plist>")
        controller.postRegisterStatuses[.node] = .requiresApproval
        let coordV2 = BundleUpdateCoordinator(
            stateURL: stateDir,
            defaultsSuiteName: suite,
            serviceManager: ServiceManager(controller: controller, bundleURL: bundleV2)
        )
        let outcome = coordV2.reconcileAfterLaunch()
        guard case .requiresApproval(let snapshot) = outcome else {
            return XCTFail("expected requiresApproval, got \(outcome)")
        }
        XCTAssertEqual(controller.registerCalls, [.connector, .node])
        XCTAssertTrue(snapshot.requiresApproval)
    }

    func testAppUpdaterConfigValidationChannelsAndUnconfiguredNote() throws {
        XCTAssertFalse(AppUpdater.isConfigurationValid(infoDictionary: nil))
        XCTAssertFalse(AppUpdater.isConfigurationValid(infoDictionary: [
            "SUFeedURL": "__SPARKLE_FEED_URL__",
            "SUPublicEDKey": "__SPARKLE_PUBLIC_ED_KEY__",
        ]))
        XCTAssertFalse(AppUpdater.isConfigurationValid(infoDictionary: [
            "SUFeedURL": "https://github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "SUPublicEDKey": "__SPARKLE_PUBLIC_ED_KEY__",
        ]))
        XCTAssertFalse(AppUpdater.isConfigurationValid(infoDictionary: [
            "SUFeedURL": "https://github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "SUPublicEDKey": "   ",
        ]))
        XCTAssertFalse(AppUpdater.isConfigurationValid(infoDictionary: [
            "SUFeedURL": "http://example.com/appcast.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ]))
        XCTAssertTrue(AppUpdater.isConfigurationValid(infoDictionary: [
            "SUFeedURL": "https://github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ]))

        XCTAssertEqual(AppUpdater.normalizedChannel("BETA"), "beta")
        XCTAssertEqual(AppUpdater.normalizedChannel(" stable "), "stable")
        XCTAssertNil(AppUpdater.normalizedChannel("nightly"))
        XCTAssertNil(AppUpdater.normalizedChannel("   "))

        let betaBundleURL = try makeMockBundle(info: [
            "CFBundleIdentifier": "org.sample.persona.link",
            "CFBundleShortVersionString": "1.2.0-beta.1",
            "CFBundleVersion": "202611300001",
            "SUFeedURL": "https://example.com/appcast-beta.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ])
        let betaBundle = try XCTUnwrap(Bundle(url: betaBundleURL))
        let updater = AppUpdater(bundle: betaBundle, startSparkle: false)
        XCTAssertTrue(updater.isConfigured)
        XCTAssertEqual(updater.currentAllowedChannels, ["beta"])

        updater.checkForUpdates(channel: "stable", userInitiated: true)
        XCTAssertEqual(updater.currentAllowedChannels, [], "explicit stable channel must override beta prerelease default")
        XCTAssertNotNil(updater.note)

        updater.checkForUpdates(channel: "beta", userInitiated: false)
        XCTAssertEqual(updater.currentAllowedChannels, ["beta"])
        XCTAssertNil(updater.note, "background check without Sparkle controller must not set user-visible error note")
    }

    func testFeedURLStringSwitchesChannelsWithinSignedRepoAndRejectsTampering() {
        let stableInfo: [String: Any] = [
            "SUFeedURL": "https://github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ]
        XCTAssertEqual(
            AppUpdater.feedURLString(forAllowedChannels: [], infoDictionary: stableInfo),
            "https://github.com/nwverse/persona/releases/latest/download/appcast.xml"
        )
        XCTAssertEqual(
            AppUpdater.feedURLString(forAllowedChannels: ["beta"], infoDictionary: stableInfo),
            "https://github.com/nwverse/persona/releases/download/beta-channel/appcast-beta.xml"
        )

        let betaInfo: [String: Any] = [
            "SUFeedURL": "https://github.com/nwverse/persona/releases/download/beta-channel/appcast-beta.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ]
        XCTAssertEqual(
            AppUpdater.feedURLString(forAllowedChannels: ["beta"], infoDictionary: betaInfo),
            "https://github.com/nwverse/persona/releases/download/beta-channel/appcast-beta.xml"
        )
        XCTAssertEqual(
            AppUpdater.feedURLString(forAllowedChannels: [], infoDictionary: betaInfo),
            "https://github.com/nwverse/persona/releases/latest/download/appcast.xml"
        )

        // Custom non-GitHub HTTPS feeds remain untouched regardless of channel.
        let customInfo: [String: Any] = [
            "SUFeedURL": "https://updates.example.com/persona/appcast.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ]
        XCTAssertEqual(
            AppUpdater.feedURLString(forAllowedChannels: ["beta"], infoDictionary: customInfo),
            "https://updates.example.com/persona/appcast.xml"
        )

        // Lookalike GitHub host never rewrites to github.com.
        let lookalikeInfo: [String: Any] = [
            "SUFeedURL": "https://github.com.evil.com/nwverse/persona/releases/latest/download/appcast.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
        ]
        XCTAssertEqual(
            AppUpdater.feedURLString(forAllowedChannels: ["beta"], infoDictionary: lookalikeInfo),
            "https://github.com.evil.com/nwverse/persona/releases/latest/download/appcast.xml"
        )

        // Tampered, non-HTTPS, userinfo, custom-port, traversal, or unconfigured URLs are rejected.
        for badFeed in [
            "http://github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "https://user@github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "https://github.com:8443/nwverse/persona/releases/latest/download/appcast.xml",
            "https://github.com/../evil/releases/latest/download/appcast.xml",
            "https://github.com/nwverse/persona/archive/v1.0.0.zip",
            "__SPARKLE_FEED_URL__",
            "",
        ] {
            XCTAssertNil(
                AppUpdater.feedURLString(forAllowedChannels: ["beta"], infoDictionary: ["SUFeedURL": badFeed]),
                "expected nil for \(badFeed)"
            )
        }
    }

    func testPairLinkAndModelRouteUpdateCheckURLsSeparatelyFromPairing() {
        let betaCheck = PairLink.parseUpdateCheck(URL(string: "persona://check-updates?channel=beta")!)
        XCTAssertTrue(betaCheck.isUpdateCheck)
        XCTAssertEqual(betaCheck.channel, "beta")

        let invalidChannel = PairLink.parseUpdateCheck(URL(string: "persona://check-updates?channel=invalid")!)
        XCTAssertTrue(invalidChannel.isUpdateCheck)
        XCTAssertNil(invalidChannel.channel)

        let pairingURL = URL(string: "persona://link?url=https%3A%2F%2Fhub.example.com&token=jp_test")!
        XCTAssertFalse(PairLink.parseUpdateCheck(pairingURL).isUpdateCheck)

        let model = LinkModel()
        model.openLink(URL(string: "persona://check-updates?channel=beta")!)
        XCTAssertNil(model.incoming)
        XCTAssertNil(model.incomingNotice)
        XCTAssertEqual(model.pairRuns, 0)
    }

    func testScheduleInstallWhenIdleRetriesBusyNodeAndProceedsWhenIdle() async throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()

        let busyState = LockedValue(true)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.0", "pid": 555]
            case "bundle_update.prepare":
                if busyState.withLock({ $0 }) {
                    return ["ok": false, "error": "assistant busy"]
                }
                return ["ok": true, "parked": true, "token": "tok_retry_ok"]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let coord = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite)
        let updater = AppUpdater(
            coordinator: coord,
            startSparkle: false,
            retryDelay: .milliseconds(25),
            maxRetryDelay: .milliseconds(50)
        )

        let proceedCalled = LockedValue(false)
        let exp = expectation(description: "install proceeds once idle")
        updater.scheduleInstallWhenIdle {
            proceedCalled.withLock { $0 = true }
            exp.fulfill()
        }

        // First attempt hits busy node and sets waiting note.
        try await Task.sleep(for: .milliseconds(20))
        XCTAssertNotNil(updater.note)
        XCTAssertTrue(updater.hasPendingInstall)
        XCTAssertFalse(proceedCalled.withLock { $0 })

        // Node finishes turn and transitions to idle.
        busyState.withLock { $0 = false }
        await fulfillment(of: [exp], timeout: 2.0)
        XCTAssertTrue(proceedCalled.withLock { $0 })
        XCTAssertFalse(updater.hasPendingInstall)
        XCTAssertNil(updater.note)
        XCTAssertTrue(coord.hasFreshHandoff())
    }

    func testScheduleInstallWhenIdleExceedsSixRetriesWithoutDroppingHandler() async throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()

        let prepareAttempts = LockedValue(0)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.0", "pid": 555]
            case "bundle_update.prepare":
                let attempt = prepareAttempts.withLock {
                    $0 += 1
                    return $0
                }
                if attempt < 9 {
                    return ["ok": false, "error": "assistant busy"]
                }
                return ["ok": true, "parked": true, "token": "tok_after_9"]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let coord = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite)
        let updater = AppUpdater(
            coordinator: coord,
            startSparkle: false,
            retryDelay: .milliseconds(10),
            maxRetryDelay: .milliseconds(20)
        )

        let exp = expectation(description: "install proceeds after more than 6 busy attempts")
        let proceedCalled = LockedValue(false)
        updater.scheduleInstallWhenIdle {
            proceedCalled.withLock { $0 = true }
            exp.fulfill()
        }

        await fulfillment(of: [exp], timeout: 3.0)
        XCTAssertGreaterThanOrEqual(prepareAttempts.withLock { $0 }, 9)
        XCTAssertTrue(proceedCalled.withLock { $0 })
        XCTAssertFalse(updater.hasPendingInstall)
        XCTAssertNil(updater.note)
        XCTAssertTrue(coord.hasFreshHandoff())
    }

    func testUpdateAbortAndCycleFinishCleanUpPendingPostponeAndPark() async throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()

        let canceledTokens = LockedValue<[String]>([])
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.0", "pid": 555]
            case "bundle_update.prepare":
                return ["ok": false, "error": "assistant busy"]
            case "bundle_update.cancel":
                let input = req["input"] as? [String: Any]
                if let tok = input?["token"] as? String {
                    canceledTokens.withLock { $0.append(tok) }
                }
                return ["ok": true, "canceled": true]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let coord = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite)
        coord.saveHandoff(BundleUpdateHandoff(
            token: "tok_abort",
            oldVersion: "1.0.0",
            oldPID: 555,
            oldLinkPID: nil,
            createdAt: Date()
        ))

        let updater = AppUpdater(
            coordinator: coord,
            startSparkle: false,
            retryDelay: .milliseconds(15),
            maxRetryDelay: .milliseconds(30)
        )
        let proceedCalled = LockedValue(false)
        updater.scheduleInstallWhenIdle {
            proceedCalled.withLock { $0 = true }
        }
        try await Task.sleep(for: .milliseconds(25))
        XCTAssertTrue(updater.hasPendingInstall)

        updater.handleUpdateAborted()
        try await Task.sleep(for: .milliseconds(60))
        XCTAssertFalse(updater.hasPendingInstall)
        XCTAssertNil(updater.note)
        XCTAssertFalse(proceedCalled.withLock { $0 })
        XCTAssertFalse(coord.hasFreshHandoff())
        XCTAssertEqual(canceledTokens.withLock { $0 }, ["tok_abort"])

        // Normal cycle completion when no postpone task is waiting preserves a prepared relaunch handoff.
        coord.saveHandoff(BundleUpdateHandoff(
            token: "tok_keep",
            oldVersion: "1.0.0",
            oldPID: 555,
            oldLinkPID: nil,
            createdAt: Date()
        ))
        updater.handleUpdateCycleFinished(error: nil)
        try await Task.sleep(for: .milliseconds(40))
        XCTAssertTrue(coord.hasFreshHandoff())

        // Cycle completion while a postpone retry is active cancels both retry and park when error != nil.
        updater.scheduleInstallWhenIdle {
            proceedCalled.withLock { $0 = true }
        }
        try await Task.sleep(for: .milliseconds(25))
        updater.handleUpdateCycleFinished(error: NSError(domain: "SparkleTest", code: 1))
        try await Task.sleep(for: .milliseconds(60))
        XCTAssertFalse(updater.hasPendingInstall)
        XCTAssertNil(updater.note)
        XCTAssertFalse(proceedCalled.withLock { $0 })
        XCTAssertFalse(coord.hasFreshHandoff())
        XCTAssertEqual(canceledTokens.withLock { $0 }, ["tok_abort", "tok_keep"])
    }

    func testUpdateCycleFinishWithNilErrorPreservesPendingWillInstallUpdateOnQuit() async throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()

        let busyState = LockedValue(true)
        let canceled = LockedValue(false)
        let prepareHits = LockedValue(0)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.0", "pid": 555]
            case "bundle_update.prepare":
                prepareHits.withLock { $0 += 1 }
                if busyState.withLock({ $0 }) {
                    return ["ok": false, "error": "assistant busy"]
                }
                return ["ok": true, "parked": true, "token": "tok_bg_ok"]
            case "bundle_update.cancel":
                canceled.withLock { $0 = true }
                return ["ok": true, "canceled": true]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let coord = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite)
        let updater = AppUpdater(
            coordinator: coord,
            startSparkle: false,
            retryDelay: .milliseconds(20),
            maxRetryDelay: .milliseconds(40)
        )

        let proceedCalled = LockedValue(false)
        let exp = expectation(description: "background willInstallUpdateOnQuit proceeds when idle")
        updater.scheduleInstallWhenIdle {
            proceedCalled.withLock { $0 = true }
            exp.fulfill()
        }

        // Wait deterministically until the busy retry loop has hit bundle_update.prepare at least once,
        // then simulate Sparkle calling didFinishUpdateCycleFor(error: nil).
        for _ in 0..<50 where prepareHits.withLock({ $0 }) == 0 {
            try await Task.sleep(for: .milliseconds(10))
        }
        XCTAssertGreaterThan(prepareHits.withLock { $0 }, 0)
        updater.handleUpdateCycleFinished(error: nil)

        try await Task.sleep(for: .milliseconds(30))
        XCTAssertTrue(updater.hasPendingInstall)
        XCTAssertFalse(canceled.withLock { $0 })
        XCTAssertFalse(proceedCalled.withLock { $0 })

        busyState.withLock { $0 = false }
        await fulfillment(of: [exp], timeout: 2.0)
        XCTAssertTrue(proceedCalled.withLock { $0 })
        XCTAssertFalse(updater.hasPendingInstall)
        XCTAssertNil(updater.note)
        XCTAssertTrue(coord.hasFreshHandoff())
    }

    func testPrepareForInstallUses60SecondDefaultParkTTL() throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()

        let seenTTL = LockedValue<Int?>(nil)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.0", "pid": 555]
            case "bundle_update.prepare":
                let input = req["input"] as? [String: Any]
                seenTTL.withLock { $0 = input?["park_ttl_seconds"] as? Int }
                return ["ok": true, "parked": true, "token": "tok_60"]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let coord = BundleUpdateCoordinator(stateURL: stateDir, defaultsSuiteName: suite)
        guard case .ready = coord.prepareForInstall() else {
            return XCTFail("expected ready outcome")
        }
        XCTAssertEqual(seenTTL.withLock { $0 }, 60)
    }

    func testReconcileAfterLaunchRecoversFromBusyNodeAndEnforcesNewPIDAndVersion() throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()
        let bundleURL = try makeMockBundle()
        let controller = UpdaterMockController()
        controller.statuses = [.connector: .enabled, .node: .enabled]
        let manager = ServiceManager(controller: controller, bundleURL: bundleURL)

        let coordinator = BundleUpdateCoordinator(
            stateURL: stateDir,
            defaultsSuiteName: suite,
            serviceManager: manager,
            pollInterval: 0.02
        )
        XCTAssertEqual(coordinator.reconcileAfterLaunch(), .noAction)

        coordinator.saveHandoff(BundleUpdateHandoff(
            token: "tok_expired",
            oldVersion: "1.0.0",
            oldPID: 1001,
            oldLinkPID: nil,
            createdAt: Date()
        ))

        let commitAttempts = LockedValue(0)
        let prepareAttempts = LockedValue(0)
        let pingAfterCommit = LockedValue(0)
        let exited = LockedValue(false)
        let server = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "bundle_update.commit_exit":
                let token = (req["input"] as? [String: Any])?["token"] as? String
                let count = commitAttempts.withLock {
                    $0 += 1
                    return $0
                }
                if token == "tok_expired" {
                    return ["ok": false, "error": "node is busy; call bundle_update.prepare first"]
                }
                if token == "tok_repark" && count >= 2 {
                    exited.withLock { $0 = true }
                    return ["ok": true, "exiting": true]
                }
                return ["ok": false, "error": "node is busy"]
            case "bundle_update.prepare":
                let attempt = prepareAttempts.withLock {
                    $0 += 1
                    return $0
                }
                if attempt == 1 {
                    return ["ok": false, "error": "assistant busy"]
                }
                return ["ok": true, "parked": true, "token": "tok_repark"]
            case "ping":
                if !exited.withLock({ $0 }) {
                    return ["ok": true, "version": "1.0.0", "pid": 1001]
                }
                let p = pingAfterCommit.withLock {
                    $0 += 1
                    return $0
                }
                if p == 1 {
                    // Reject stale version even if PID changed transiently.
                    return ["ok": true, "version": "1.0.0", "pid": 4001]
                }
                return ["ok": true, "version": "1.0.1", "pid": 4002]
            default:
                return ["ok": false]
            }
        }
        defer { server.stop() }

        let outcome = coordinator.reconcileAfterLaunch(bundledNodeVersion: "1.0.1", pollTimeout: 3)
        guard case .reconciled(_, let verifiedVersion, _) = outcome else {
            return XCTFail("expected reconciled, got \(outcome)")
        }
        XCTAssertEqual(verifiedVersion, "1.0.1")
        XCTAssertGreaterThanOrEqual(prepareAttempts.withLock { $0 }, 2)
        XCTAssertGreaterThanOrEqual(commitAttempts.withLock { $0 }, 2)
    }

    func testReadBundledNodeVersionExecutesHelperAndFallsBackToPlist() throws {
        let tmp = try makeShortTempDir()
        let helperBundle = tmp.appendingPathComponent("WithHelper.app", isDirectory: true)
        let helperDir = helperBundle.appendingPathComponent("Contents/Helpers", isDirectory: true)
        try FileManager.default.createDirectory(at: helperDir, withIntermediateDirectories: true)
        let helper = helperDir.appendingPathComponent("persona-node")
        try "#!/bin/sh\necho '1.4.2-beta.3'\n".write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: helper.path)

        XCTAssertEqual(
            BundleUpdateCoordinator.readBundledNodeVersion(bundleURL: helperBundle, fallbackShortVersion: "0.1"),
            "1.4.2-beta.3"
        )

        let plistOnlyBundle = try makeMockBundle(info: [
            "CFBundleIdentifier": "org.sample.persona.link",
            "CFBundleShortVersionString": "2.0.0",
        ])
        XCTAssertEqual(
            BundleUpdateCoordinator.readBundledNodeVersion(bundleURL: plistOnlyBundle),
            "2.0.0"
        )
        XCTAssertEqual(
            BundleUpdateCoordinator.readBundledNodeVersion(bundleURL: plistOnlyBundle, fallbackShortVersion: "2.1.0"),
            "2.1.0"
        )
    }

    func testAutomaticallyUpdatesDefaultsAndToggle() throws {
        XCTAssertTrue(AppUpdater.defaultAutomaticallyUpdates(infoDictionary: ["SUAutomaticallyUpdate": true]))
        XCTAssertFalse(AppUpdater.defaultAutomaticallyUpdates(infoDictionary: ["SUAutomaticallyUpdate": false]))
        XCTAssertFalse(AppUpdater.defaultAutomaticallyUpdates(infoDictionary: nil))

        let bundleURL = try makeMockBundle(info: [
            "CFBundleIdentifier": "org.sample.persona.link",
            "CFBundleShortVersionString": "1.2.0",
            "CFBundleVersion": "202611300001",
            "SUFeedURL": "https://github.com/nwverse/persona/releases/latest/download/appcast.xml",
            "SUPublicEDKey": "dGVzdC1wdWJsaWMta2V5",
            "SUAutomaticallyUpdate": true,
        ])
        let bundle = try XCTUnwrap(Bundle(url: bundleURL))
        let updater = AppUpdater(bundle: bundle, startSparkle: false)
        XCTAssertTrue(updater.automaticallyUpdates)

        updater.setAutomaticallyUpdates(false)
        XCTAssertFalse(updater.automaticallyUpdates)

        updater.setAutomaticallyUpdates(true)
        XCTAssertTrue(updater.automaticallyUpdates)
    }

    func testReconcileAfterLaunchDoesNotKillRespawnedNodeAfterTwoSecondCooldown() throws {
        let stateDir = try makeShortTempDir()
        let sockURL = stateDir.appendingPathComponent("node.sock")
        let suite = makeSuiteName()
        let bundleURL = try makeMockBundle()
        let controller = UpdaterMockController()
        controller.statuses = [.connector: .enabled, .node: .enabled]
        let manager = ServiceManager(controller: controller, bundleURL: bundleURL)

        let coordinator = BundleUpdateCoordinator(
            stateURL: stateDir,
            defaultsSuiteName: suite,
            serviceManager: manager,
            pollInterval: 0.05
        )
        XCTAssertEqual(coordinator.reconcileAfterLaunch(), .noAction)

        coordinator.saveHandoff(BundleUpdateHandoff(
            token: "tok_old",
            oldVersion: "1.0.0",
            oldPID: 100,
            oldLinkPID: nil,
            createdAt: Date()
        ))

        let commitReceived = DispatchSemaphore(value: 0)
        let oldServer = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.0", "pid": 100]
            case "bundle_update.commit_exit":
                commitReceived.signal()
                return ["ok": true, "exiting": true]
            default:
                return ["ok": false]
            }
        }
        defer { oldServer.stop() }

        let capturedOutcome = LockedValue<BundleUpdateCoordinator.PostLaunchOutcome?>(nil)
        let done = DispatchSemaphore(value: 0)
        DispatchQueue.global(qos: .userInitiated).async {
            let result = coordinator.reconcileAfterLaunch(bundledNodeVersion: "1.0.1", pollTimeout: 8)
            capturedOutcome.withLock { $0 = result }
            done.signal()
        }

        XCTAssertEqual(commitReceived.wait(timeout: .now() + 3), .success)
        oldServer.stop()
        try? FileManager.default.removeItem(at: sockURL)

        // Simulate slow cold launch longer than the 2.0s commit cooldown while socket is absent.
        Thread.sleep(forTimeInterval: 2.2)

        let newNodeCommits = LockedValue(0)
        let newNodePrepares = LockedValue(0)
        let newServer = try TestUnixSocketServer(socketURL: sockURL) { req in
            switch req["kind"] as? String {
            case "ping":
                return ["ok": true, "version": "1.0.1", "pid": 200]
            case "bundle_update.commit_exit":
                newNodeCommits.withLock { $0 += 1 }
                return ["ok": true, "exiting": true]
            case "bundle_update.prepare":
                newNodePrepares.withLock { $0 += 1 }
                return ["ok": true, "parked": true, "token": "unexpected"]
            default:
                return ["ok": false]
            }
        }
        defer { newServer.stop() }

        XCTAssertEqual(done.wait(timeout: .now() + 6), .success)
        let outcome = capturedOutcome.withLock { $0 }
        guard case .reconciled(_, let verifiedVersion, _) = outcome else {
            return XCTFail("expected reconciled, got \(String(describing: outcome))")
        }
        XCTAssertEqual(verifiedVersion, "1.0.1")
        XCTAssertEqual(newNodeCommits.withLock { $0 }, 0, "newly spawned node must never receive commit_exit")
        XCTAssertEqual(newNodePrepares.withLock { $0 }, 0, "newly spawned node must never receive prepare")
    }
}
