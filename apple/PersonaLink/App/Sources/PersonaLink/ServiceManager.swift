import Foundation
import ServiceManagement

/// Bundled LaunchAgent plists shipped inside `Persona Link.app/Contents/Library/LaunchAgents/`.
nonisolated enum BundledAgent: String, CaseIterable, Sendable {
    case connector = "com.persona.link.agent.plist"
    case node = "com.persona.node.agent.plist"

    var plistName: String { rawValue }

    var label: String {
        switch self {
        case .connector: "com.persona.link.connector"
        case .node: "com.persona.link.node"
        }
    }

    var relativePlistPath: String {
        "Contents/Library/LaunchAgents/\(rawValue)"
    }
}

/// Platform-independent projection of `SMAppService.Status` for testing and state reporting.
nonisolated enum AgentRegistrationStatus: Equatable, Sendable {
    case notRegistered
    case enabled
    case requiresApproval
    case notFound

    init(smStatus: SMAppService.Status) {
        switch smStatus {
        case .notRegistered:
            self = .notRegistered
        case .enabled:
            self = .enabled
        case .requiresApproval:
            self = .requiresApproval
        case .notFound:
            self = .notFound
        @unknown default:
            self = .notFound
        }
    }

    var isRegistered: Bool {
        self == .enabled || self == .requiresApproval
    }
}

/// Protocol seam over `SMAppService.agent(plistName:)` so unit tests can exercise registration,
/// approval prompts, and rollback deterministically without touching BTM/launchd.
nonisolated protocol AgentServiceControlling: Sendable {
    func status(for agent: BundledAgent) -> AgentRegistrationStatus
    func register(_ agent: BundledAgent) throws
    func unregister(_ agent: BundledAgent) throws
    func openSystemSettingsLoginItems()
}

/// Production controller backed by macOS `ServiceManagement`.
nonisolated struct SystemAgentServiceController: AgentServiceControlling {
    func status(for agent: BundledAgent) -> AgentRegistrationStatus {
        AgentRegistrationStatus(smStatus: SMAppService.agent(plistName: agent.plistName).status)
    }

    func register(_ agent: BundledAgent) throws {
        try SMAppService.agent(plistName: agent.plistName).register()
    }

    func unregister(_ agent: BundledAgent) throws {
        try SMAppService.agent(plistName: agent.plistName).unregister()
    }

    func openSystemSettingsLoginItems() {
        DispatchQueue.main.async {
            SMAppService.openSystemSettingsLoginItems()
        }
    }
}

/// Idempotent manager for the bundled `Persona Link.app` connector and resident-node `SMAppService` agents.
nonisolated struct ServiceManager: Sendable {
    struct Snapshot: Equatable, Sendable {
        var connector: AgentRegistrationStatus
        var node: AgentRegistrationStatus

        var requiresApproval: Bool {
            connector == .requiresApproval || node == .requiresApproval
        }

        var anyRegistered: Bool {
            connector.isRegistered || node.isRegistered
        }

        var connectorInstalled: Bool {
            connector.isRegistered
        }

        var nodeInstalled: Bool {
            node.isRegistered
        }
    }

    let controller: any AgentServiceControlling
    let bundleURL: URL

    init(
        controller: any AgentServiceControlling = SystemAgentServiceController(),
        bundleURL: URL = Bundle.main.bundleURL
    ) {
        self.controller = controller
        self.bundleURL = bundleURL
    }

    func hasBundledPlist(for agent: BundledAgent) -> Bool {
        FileManager.default.isReadableFile(
            atPath: bundleURL.appendingPathComponent(agent.relativePlistPath).path
        )
    }

    var supportsBundledAgents: Bool {
        BundledAgent.allCases.allSatisfy(hasBundledPlist(for:))
    }

    static var defaultHasBundledAgents: Bool {
        ServiceManager().supportsBundledAgents
    }

    func status(for agent: BundledAgent) -> AgentRegistrationStatus {
        controller.status(for: agent)
    }

    func snapshot() -> Snapshot {
        Snapshot(
            connector: status(for: .connector),
            node: status(for: .node)
        )
    }

    /// Registers `agent` only when it is not already `.enabled`.
    /// When `register()` surfaces `.requiresApproval` (even alongside a thrown error on macOS BTM),
    /// it returns `.requiresApproval` cleanly so the UI can guide the user to Login Items.
    @discardableResult
    func registerIfNeeded(_ agent: BundledAgent) throws -> AgentRegistrationStatus {
        let current = status(for: agent)
        if current == .enabled {
            return .enabled
        }
        return try reregister(agent)
    }

    /// Unconditionally registers `agent` so LaunchAgent plist changes take effect across bundle updates.
    @discardableResult
    func reregister(_ agent: BundledAgent) throws -> AgentRegistrationStatus {
        do {
            try controller.register(agent)
            return controller.status(for: agent)
        } catch {
            let after = controller.status(for: agent)
            if after == .requiresApproval || after == .enabled {
                return after
            }
            throw error
        }
    }

    func unregisterIfRegistered(_ agent: BundledAgent) throws {
        let current = status(for: agent)
        guard current.isRegistered else { return }
        try controller.unregister(agent)
    }

    @discardableResult
    func registerAll(includeNode: Bool = true) throws -> Snapshot {
        _ = try registerIfNeeded(.connector)
        if includeNode {
            _ = try registerIfNeeded(.node)
        }
        return snapshot()
    }

    func unregisterAll(includeNode: Bool = true) throws {
        var firstError: Error?
        do {
            try unregisterIfRegistered(.connector)
        } catch {
            firstError = error
        }
        if includeNode {
            do {
                try unregisterIfRegistered(.node)
            } catch {
                if firstError == nil { firstError = error }
            }
        }
        if let firstError {
            throw firstError
        }
    }

    func openSystemSettingsLoginItems() {
        controller.openSystemSettingsLoginItems()
    }
}
