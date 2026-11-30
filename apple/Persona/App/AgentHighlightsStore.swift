import Foundation
import Observation

/// Fetches, caches, throttles, and stabilizes the server-ranked Agents Highlights projection
/// (`GET /api/v1/agents/highlights`, #18803, #18885).
///
/// Follows Apple performance rules:
/// - P3: trivial `init` and stored-property initializers so `@State` construction in `AgentsList` is free.
/// - P4/P5: derives displayed order in the store, never inside SwiftUI `body`.
/// - P9: performs no background polling; refreshes only while visible on explicit invalidations or pull-to-refresh.
/// - P11: keeps the in-memory per-scope cache bounded (`maxCachedScopes`).
@MainActor @Observable final class AgentHighlightsStore {
    struct Deps {
        var api: () -> APIClient?
        var now: () -> Date
        var throttleInterval: TimeInterval

        @MainActor static var live: Deps {
            Deps(api: { AppModel.shared.api?.currentAssistantSettings() },
                 now: { Date() },
                 throttleInterval: 5)
        }
    }

    static let maxCachedScopes = 8

    private(set) var data: AgentsHighlights? = nil
    private(set) var displayedGroups: [AgentsHighlights.Group] = []
    private(set) var renderedAt: Date? = nil
    private(set) var loading = false
    private(set) var error: String? = nil
    private(set) var isUnsupported = false

    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var scopeKey: String = ""
    @ObservationIgnored private var generation: Int = 0
    @ObservationIgnored private var lastFetchAt: Date? = nil
    @ObservationIgnored private var held = false
    @ObservationIgnored private var pendingRefresh = false
    @ObservationIgnored private var cache: [String: AgentsHighlights] = [:]
    @ObservationIgnored private var cacheOrder: [String] = []
    @ObservationIgnored private var unsupportedScopes: Set<String> = []

    init(deps: Deps = .live) {
        self.deps = deps
    }

    static func scopeIdentifier(group: String?, manager: String?) -> String {
        let g = group ?? ""
        let m = (manager?.isEmpty == false ? manager : nil) ?? "__default__"
        return "\(g)|\(m)"
    }

    /// Switches to the active `(hubGroup, assistantManager)` scope, restoring any cached projection immediately.
    /// Pass `resetUnsupported: true` on a hub reconnect (`hello`) so an upgraded hub can be probed again.
    func configure(group: String?, manager: String?, resetUnsupported: Bool = false) {
        let next = Self.scopeIdentifier(group: group, manager: manager)
        if resetUnsupported {
            unsupportedScopes.remove(next)
            if next == scopeKey, isUnsupported { isUnsupported = false }
        }
        guard next != scopeKey else { return }
        scopeKey = next
        generation &+= 1
        lastFetchAt = nil
        pendingRefresh = false
        error = nil
        loading = false
        isUnsupported = unsupportedScopes.contains(next)
        if let cached = cache[next] {
            data = cached
            displayedGroups = cached.groups
            renderedAt = cached.generatedAt ?? deps.now()
        } else {
            data = nil
            displayedGroups = []
            renderedAt = nil
        }
    }

    /// Holds row reordering while the list is scrolling or just returning from a chat; releases pending order on idle.
    func setHeld(_ isHeld: Bool) {
        guard held != isHeld else { return }
        held = isHeld
        if !isHeld {
            if let latest = data?.groups, displayedGroups != latest {
                displayedGroups = latest
            }
            if pendingRefresh {
                pendingRefresh = false
                Task { await refresh(force: false) }
            }
        }
    }

    /// Requests a throttled refresh when underlying fleet/pin/todo/direction data changed.
    func invalidate(force: Bool = false) {
        guard !isUnsupported else { return }
        if held && !force {
            pendingRefresh = true
            return
        }
        if !force, let last = lastFetchAt, deps.now().timeIntervalSince(last) < deps.throttleInterval {
            pendingRefresh = true
            return
        }
        Task { await refresh(force: force) }
    }

    /// Fetches `GET /api/v1/agents/highlights` for the active scope.
    func refresh(force: Bool = false) async {
        guard !isUnsupported else { return }
        if !force, let last = lastFetchAt, deps.now().timeIntervalSince(last) < deps.throttleInterval {
            pendingRefresh = true
            return
        }
        guard let api = deps.api() else { return }
        let scope = scopeKey
        generation &+= 1
        let requestID = generation
        lastFetchAt = deps.now()
        pendingRefresh = false
        if data == nil { loading = true }
        do {
            let result = try await api.agentsHighlights()
            guard scope == scopeKey, requestID == generation else { return }
            storeCache(result, for: scope)
            data = result
            renderedAt = result.generatedAt ?? deps.now()
            error = nil
            loading = false
            isUnsupported = false
            if held && !force && !displayedGroups.isEmpty {
                displayedGroups = AgentsHighlights.lockGroupsOrder(displayed: displayedGroups, incoming: result.groups)
            } else {
                displayedGroups = result.groups
            }
        } catch {
            guard scope == scopeKey, requestID == generation, !error.isCancellation else { return }
            loading = false
            if AgentsHighlights.isUnsupported(error) {
                unsupportedScopes.insert(scope)
                cache.removeValue(forKey: scope)
                cacheOrder.removeAll { $0 == scope }
                isUnsupported = true
                data = nil
                displayedGroups = []
                self.error = nil
            } else {
                self.error = error.shown ?? String(localized: "Can't reach the hub")
            }
        }
    }

    /// Clears cached projections when hub credentials or pairing change.
    func clearCache() {
        generation &+= 1
        cache = [:]
        cacheOrder = []
        unsupportedScopes = []
        lastFetchAt = nil
        pendingRefresh = false
        data = nil
        displayedGroups = []
        error = nil
        loading = false
        isUnsupported = false
    }

    private func storeCache(_ value: AgentsHighlights, for key: String) {
        cache[key] = value
        cacheOrder.removeAll { $0 == key }
        cacheOrder.append(key)
        while cacheOrder.count > Self.maxCachedScopes {
            let evicted = cacheOrder.removeFirst()
            cache.removeValue(forKey: evicted)
        }
    }
}
