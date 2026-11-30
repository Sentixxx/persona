import Foundation
import PersonaWire

/// Server-ranked Agents Highlights projection (`GET /api/v1/agents/highlights`, #18803, #18885).
/// Matches the cross-client wire contract pinned in `spec/fixtures/agent-highlights/ranking.json`.
nonisolated struct AgentsHighlights: Codable, Equatable, Sendable {
    /// Ranking mode returned by the server; newer modes decode as `.unknown`.
    enum Mode: Equatable, Hashable, Sendable, Codable {
        case rules
        case ai
        case unknown(String)

        var rawValue: String {
            switch self {
            case .rules: "rules"
            case .ai: "ai"
            case .unknown(let raw): raw
            }
        }

        init(rawValue: String) {
            switch rawValue {
            case "rules": self = .rules
            case "ai": self = .ai
            default: self = .unknown(rawValue)
            }
        }

        init(from decoder: Decoder) throws {
            let raw = try decoder.singleValueContainer().decode(String.self)
            self.init(rawValue: raw)
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            try container.encode(rawValue)
        }
    }

    /// Tier kind returned by the server; future AI cluster or other kinds decode as `.unknown`.
    enum GroupKind: Equatable, Hashable, Sendable, Codable {
        case needsYou
        case focused
        case recentQuiet
        case unknown(String)

        var rawValue: String {
            switch self {
            case .needsYou: "needs_you"
            case .focused: "focused"
            case .recentQuiet: "recent_quiet"
            case .unknown(let raw): raw
            }
        }

        init(rawValue: String) {
            switch rawValue {
            case "needs_you": self = .needsYou
            case "focused": self = .focused
            case "recent_quiet": self = .recentQuiet
            default: self = .unknown(rawValue)
            }
        }

        init(from decoder: Decoder) throws {
            let raw = try decoder.singleValueContainer().decode(String.self)
            self.init(rawValue: raw)
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            try container.encode(rawValue)
        }
    }

    /// Primary positive signal that surfaced an item; newer codes decode as `.unknown`.
    enum ReasonCode: Equatable, Hashable, Sendable, Codable {
        case needsYou
        case pinned
        case unread
        case justFinished
        case newProgress
        case recentMsg
        case recentOpen
        case working
        case direction
        case todo
        case unknown(String)

        var rawValue: String {
            switch self {
            case .needsYou: "needs_you"
            case .pinned: "pinned"
            case .unread: "unread"
            case .justFinished: "just_finished"
            case .newProgress: "new_progress"
            case .recentMsg: "recent_msg"
            case .recentOpen: "recent_open"
            case .working: "working"
            case .direction: "direction"
            case .todo: "todo"
            case .unknown(let raw): raw
            }
        }

        init(rawValue: String) {
            switch rawValue {
            case "needs_you": self = .needsYou
            case "pinned": self = .pinned
            case "unread": self = .unread
            case "just_finished": self = .justFinished
            case "new_progress": self = .newProgress
            case "recent_msg": self = .recentMsg
            case "recent_open": self = .recentOpen
            case "working": self = .working
            case "direction": self = .direction
            case "todo": self = .todo
            default: self = .unknown(rawValue)
            }
        }

        init(from decoder: Decoder) throws {
            let raw = try decoder.singleValueContainer().decode(String.self)
            self.init(rawValue: raw)
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            try container.encode(rawValue)
        }
    }

    struct Item: Codable, Equatable, Identifiable, Sendable {
        var machineID: String
        var sessionID: String
        var score: Double
        var reasonCode: ReasonCode
        var reasonArg: String
        var pinned: Bool
        var lastOpenedAt: Date?
        var summary: Session?

        var id: String { "\(machineID)/\(sessionID)" }

        func sessionKey(group: String = "") -> SessionKey {
            SessionKey(group: group, machineID: machineID, sessionID: sessionID)
        }

        enum CodingKeys: String, CodingKey {
            case machineID = "machine_id"
            case sessionID = "session_id"
            case score
            case reasonCode = "reason_code"
            case reasonArg = "reason_arg"
            case pinned
            case lastOpenedAt = "last_opened_at"
            case summary
        }

        init(machineID: String, sessionID: String, score: Double = 0, reasonCode: ReasonCode = .recentOpen,
             reasonArg: String = "", pinned: Bool = false, lastOpenedAt: Date? = nil, summary: Session? = nil) {
            self.machineID = machineID
            self.sessionID = sessionID
            self.score = score
            self.reasonCode = reasonCode
            self.reasonArg = reasonArg
            self.pinned = pinned
            self.lastOpenedAt = lastOpenedAt
            self.summary = summary
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            machineID = try c.decode(String.self, forKey: .machineID)
            sessionID = try c.decode(String.self, forKey: .sessionID)
            score = try c.decodeIfPresent(Double.self, forKey: .score) ?? 0
            reasonCode = try c.decodeIfPresent(ReasonCode.self, forKey: .reasonCode) ?? .unknown("")
            reasonArg = try c.decodeIfPresent(String.self, forKey: .reasonArg) ?? ""
            pinned = try c.decodeIfPresent(Bool.self, forKey: .pinned) ?? false
            lastOpenedAt = (try? c.decodeIfPresent(Date.self, forKey: .lastOpenedAt)).flatMap { $0 }
            summary = (try? c.decodeIfPresent(Session.self, forKey: .summary)).flatMap { $0 }
        }
    }

    struct Group: Codable, Equatable, Identifiable, Sendable {
        var id: String
        var kind: GroupKind
        var title: String
        var defaultFolded: Bool
        var items: [Item]

        enum CodingKeys: String, CodingKey {
            case id, kind, title, items
            case defaultFolded = "default_folded"
        }

        init(id: String, kind: GroupKind, title: String = "", defaultFolded: Bool = false, items: [Item] = []) {
            self.id = id
            self.kind = kind
            self.title = title
            self.defaultFolded = defaultFolded
            self.items = items
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            kind = try c.decode(GroupKind.self, forKey: .kind)
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            defaultFolded = try c.decodeIfPresent(Bool.self, forKey: .defaultFolded) ?? false
            items = try c.decodeIfPresent([Item].self, forKey: .items) ?? []
        }
    }

    var mode: Mode
    var fallbackReason: String
    var generatedAt: Date?
    var groups: [Group]

    /// Maximum rows shown initially in the Focused tier before the "Show N more" control.
    static let focusedPreviewLimit = 10

    enum CodingKeys: String, CodingKey {
        case mode, groups
        case fallbackReason = "fallback_reason"
        case generatedAt = "generated_at"
    }

    init(mode: Mode = .rules, fallbackReason: String = "", generatedAt: Date? = nil, groups: [Group] = []) {
        self.mode = mode
        self.fallbackReason = fallbackReason
        self.generatedAt = generatedAt
        self.groups = groups
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        mode = try c.decode(Mode.self, forKey: .mode)
        fallbackReason = try c.decodeIfPresent(String.self, forKey: .fallbackReason) ?? ""
        generatedAt = (try? c.decodeIfPresent(Date.self, forKey: .generatedAt)).flatMap { $0 }
        groups = try c.decode([Group].self, forKey: .groups)
    }

    /// True when an older hub lacks `GET /api/v1/agents/highlights` (plain 404, not an unknown-manager error).
    static func isUnsupported(_ error: Error) -> Bool {
        guard let apiError = error as? APIError, apiError.status == 404 else { return false }
        return apiError.code != "no_manager"
    }

    /// Resolves the live session for a highlight item, falling back to the server-provided lightweight summary
    /// (for paged lists that have not loaded that row) and finally a minimal placeholder session.
    static func resolveSession(for item: Item, hubGroup: String = "", live: (SessionKey) -> Session?) -> Session {
        let key = item.sessionKey(group: hubGroup)
        if var existing = live(key) {
            if existing.view == nil, let view = item.summary?.view {
                existing.view = view
            }
            return existing
        }
        if var summary = item.summary {
            if summary.machineID.isEmpty { summary.machineID = item.machineID }
            if summary.sessionID.isEmpty { summary.sessionID = item.sessionID }
            if !hubGroup.isEmpty, summary.hubGroup == nil { summary.hubGroup = hubGroup }
            return summary
        }
        return Session(placeholderMachineID: item.machineID, sessionID: item.sessionID, group: hubGroup, updatedAt: item.lastOpenedAt)
    }

    /// Formats the localized group heading, falling back to the server's explicit title when provided (Phase 2 AI clusters).
    static func groupTitle(_ group: Group) -> String {
        let explicit = group.title.trimmingCharacters(in: .whitespacesAndNewlines)
        if !explicit.isEmpty { return explicit }
        switch group.kind {
        case .needsYou:
            return StateName.needsYou.text
        case .focused:
            return String(localized: "Focused [Agent Highlights]")
        case .recentQuiet:
            return String(localized: "Recently viewed [Agent Highlights]")
        case .unknown:
            return group.id
        }
    }

    /// Formats a short relative age matching the Web Highlights reason format.
    static func formatAge(_ date: Date?, now: Date) -> String {
        guard let date else { return "" }
        let elapsedSeconds = max(0, Int(now.timeIntervalSince(date)))
        if elapsedSeconds < 60 {
            return String(localized: "just now [Agent Highlights]")
        }
        let minutes = elapsedSeconds / 60
        if minutes < 60 {
            return String(localized: "\(minutes)m ago [Agent Highlights]")
        }
        let hours = minutes / 60
        if hours < 24 {
            return String(localized: "\(hours)h ago [Agent Highlights]")
        }
        let days = hours / 24
        return String(localized: "\(days)d ago [Agent Highlights]")
    }

    /// Formats the short localized explanation for why a session surfaced in Highlights.
    static func formatReason(_ item: Item, now: Date) -> String {
        let arg = item.reasonArg.trimmingCharacters(in: .whitespacesAndNewlines)
        switch item.reasonCode {
        case .needsYou:
            return StateName.needsYou.text
        case .pinned:
            return String(localized: "Pinned [Agent Highlights]")
        case .unread:
            return String(localized: "Unread reply [Agent Highlights]")
        case .justFinished:
            return StateName.justFinished.text
        case .newProgress:
            return String(localized: "New progress [Agent Highlights]")
        case .recentMsg:
            return String(localized: "Replied recently [Agent Highlights]")
        case .recentOpen:
            let age = formatAge(item.lastOpenedAt, now: now)
            return age.isEmpty
                ? String(localized: "Recently viewed [Agent Highlights]")
                : String(localized: "Opened \(age) [Agent Highlights]")
        case .working:
            return StateName.working.text
        case .direction:
            return arg.isEmpty
                ? String(localized: "Direction [Agent Highlights]")
                : String(localized: "Direction · \(arg) [Agent Highlights]")
        case .todo:
            return arg.isEmpty
                ? String(localized: "To-do [Agent Highlights]")
                : String(localized: "To-do · \(arg) [Agent Highlights]")
        case .unknown:
            return arg
        }
    }

    /// Authoritative count for a tier header: for `needs_you`, counts sessions whose `Session.View.counted` is true
    /// (falling back to item count when no session carries `view.counted`).
    static func headerCount(for group: Group, hubGroup: String = "", live: (SessionKey) -> Session?) -> Int {
        guard group.kind == .needsYou else { return group.items.count }
        let counted = group.items.reduce(0) { acc, item in
            let session = resolveSession(for: item, hubGroup: hubGroup, live: live)
            return acc + (session.view?.counted == true ? 1 : 0)
        }
        return counted > 0 ? counted : group.items.count
    }

    /// Applies the 10-row preview cap to the `focused` tier unless expanded or searching.
    static func visibleItems(in group: Group, expandedFocused: Bool, searching: Bool = false) -> (items: [Item], hiddenCount: Int) {
        let canCap = group.kind == .focused && !searching && group.items.count > focusedPreviewLimit
        guard canCap && !expandedFocused else { return (group.items, 0) }
        let shown = Array(group.items.prefix(focusedPreviewLimit))
        return (shown, group.items.count - shown.count)
    }

    /// Whether a tier is currently folded: search always opens folded sections, `needs_you` never folds,
    /// otherwise explicit user choice wins over the server's `default_folded`.
    static func isFolded(_ group: Group, overrides: [String: Bool], searching: Bool) -> Bool {
        if searching || group.kind == .needsYou { return false }
        return overrides[group.id] ?? group.defaultFolded
    }

    /// Keeps displayed group and item order frozen while the user is scrolling or returning from a chat,
    /// updating each item's metadata in place so rows never jump under the finger.
    static func lockGroupsOrder(displayed: [Group], incoming: [Group]) -> [Group] {
        guard !displayed.isEmpty else { return incoming }
        var latestByID: [String: Item] = [:]
        for group in incoming {
            for item in group.items {
                latestByID[item.id] = item
            }
        }
        return displayed.map { group in
            var copy = group
            copy.items = group.items.map { latestByID[$0.id] ?? $0 }
            return copy
        }
    }

    /// Filters highlighted groups by whitespace-separated search terms across title, path, branch, space, repo,
    /// linked to-do, reason arg, and machine ID.
    static func filterGroups(_ groups: [Group], query: String, hubGroup: String = "", live: (SessionKey) -> Session?) -> [Group] {
        let terms = query.trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()
            .split(whereSeparator: \.isWhitespace)
            .map(String.init)
        guard !terms.isEmpty else { return groups }
        var out: [Group] = []
        for group in groups {
            let matching = group.items.filter { item in
                let session = resolveSession(for: item, hubGroup: hubGroup, live: live)
                let haystack = [
                    session.title,
                    session.cwd,
                    session.branch ?? "",
                    session.spaceName ?? "",
                    session.repoRoot ?? "",
                    session.todo?.title ?? "",
                    item.reasonArg,
                    item.machineID,
                ].filter { !$0.isEmpty }.joined(separator: " ").lowercased()
                return terms.allSatisfy { haystack.contains($0) }
            }
            if !matching.isEmpty {
                var filtered = group
                filtered.items = matching
                out.append(filtered)
            }
        }
        return out
    }
}

/// Constants for the Agents Highlights tab in `CapsuleFilterBar` / `QuickFilterBar`.
nonisolated enum AgentHighlightsTab {
    static let id = "highlights"
    static let storedSelectionKey = "agents.highlightsSelected"
    static var title: String { String(localized: "Highlights [Agent Highlights]") }

    /// Resolves whether the Highlights tab should currently be active:
    /// off by default, never auto-switched on when enabled, remembered once manually chosen,
    /// and cleanly falls back to standard Agents when disabled or unsupported by an older hub.
    static func isShowing(enabled: Bool, unsupported: Bool, selected: Bool, agentConsole: Bool = false) -> Bool {
        enabled && !unsupported && !agentConsole && selected
    }
}

nonisolated extension Session {
    /// Minimal placeholder session when a Highlights item omits `summary` and is not yet in the live session cache.
    init(placeholderMachineID: String, sessionID: String, group: String = "", updatedAt: Date? = nil) {
        self.machineID = placeholderMachineID
        self.sessionID = sessionID
        self.title = sessionID
        self.cwd = ""
        self.status = .idle
        self.startedByPersona = false
        self.assistant = false
        self.state = .idle
        self.updatedAt = updatedAt
        self.pendingInteractions = 0
        self.hubGroup = group.isEmpty ? nil : group
    }
}
