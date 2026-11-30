import Foundation
import XCTest
@testable import PersonaLink

private final class MockAgentController: AgentServiceControlling, @unchecked Sendable {
    private let lock = NSLock()
    var statuses: [BundledAgent: AgentRegistrationStatus] = [
        .connector: .notRegistered,
        .node: .notRegistered,
    ]
    var postRegisterStatuses: [BundledAgent: AgentRegistrationStatus] = [:]
    var registerErrors: [BundledAgent: Error] = [:]
    var unregisterErrors: [BundledAgent: Error] = [:]
    private(set) var registerCalls: [BundledAgent] = []
    private(set) var unregisterCalls: [BundledAgent] = []
    private(set) var openLoginItemsCount = 0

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
        let err = unregisterErrors[agent]
        if err == nil {
            statuses[agent] = .notRegistered
        }
        lock.unlock()
        if let err { throw err }
    }

    func openSystemSettingsLoginItems() {
        lock.lock()
        openLoginItemsCount += 1
        lock.unlock()
    }
}

final class ServiceManagerTests: XCTestCase {
    private func makeBundle(plists: [BundledAgent]) throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("ServiceManagerTests-\(UUID().uuidString).app", isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        for agent in plists {
            let url = dir.appendingPathComponent(agent.relativePlistPath)
            try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try Data("<plist/>".utf8).write(to: url)
        }
        return dir
    }

    func testRegisterIfNeededSkipsEnabledAndSurfacesRequiresApprovalOnThrow() throws {
        let controller = MockAgentController()
        controller.statuses[.connector] = .enabled
        controller.registerErrors[.node] = NSError(domain: "BTM", code: -95)
        controller.postRegisterStatuses[.node] = .requiresApproval

        let manager = ServiceManager(controller: controller)
        XCTAssertEqual(try manager.registerIfNeeded(.connector), .enabled)
        XCTAssertEqual(controller.registerCalls, [], "already enabled agent must not be registered again")

        XCTAssertEqual(try manager.registerIfNeeded(.node), .requiresApproval)
        XCTAssertEqual(controller.registerCalls, [.node])
        XCTAssertTrue(manager.snapshot().requiresApproval)
        XCTAssertTrue(manager.snapshot().anyRegistered)
        XCTAssertTrue(manager.snapshot().nodeInstalled)
    }

    func testRegisterIfNeededThrowsWhenStatusRemainsUnregistered() throws {
        let controller = MockAgentController()
        controller.registerErrors[.connector] = NSError(domain: "BTM", code: 1)
        let manager = ServiceManager(controller: controller)
        XCTAssertThrowsError(try manager.registerIfNeeded(.connector))
    }

    func testUnregisterIfRegisteredSkipsNotRegistered() throws {
        let controller = MockAgentController()
        controller.statuses[.connector] = .requiresApproval
        controller.statuses[.node] = .notFound

        let manager = ServiceManager(controller: controller)
        try manager.unregisterAll(includeNode: true)
        XCTAssertEqual(controller.unregisterCalls, [.connector])
        XCTAssertEqual(manager.status(for: .connector), .notRegistered)
    }

    func testSupportsBundledAgentsRequiresBothPlistFiles() throws {
        let partial = try makeBundle(plists: [.connector])
        let full = try makeBundle(plists: BundledAgent.allCases)
        let controller = MockAgentController()

        XCTAssertFalse(ServiceManager(controller: controller, bundleURL: partial).supportsBundledAgents)
        XCTAssertTrue(ServiceManager(controller: controller, bundleURL: full).supportsBundledAgents)

        ServiceManager(controller: controller, bundleURL: full).openSystemSettingsLoginItems()
        XCTAssertEqual(controller.openLoginItemsCount, 1)
    }
}
