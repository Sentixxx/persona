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
        let thread = Thread { [weak self] in
            self?.serve(handler: handler)
        }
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
            retryAttempts: 4,
            retryDelay: .milliseconds(25)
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
        XCTAssertFalse(proceedCalled.withLock { $0 })

        // Node finishes turn and transitions to idle.
        busyState.withLock { $0 = false }
        await fulfillment(of: [exp], timeout: 2.0)
        XCTAssertTrue(proceedCalled.withLock { $0 })
        XCTAssertNil(updater.note)
        XCTAssertTrue(coord.hasFreshHandoff())
    }
}
