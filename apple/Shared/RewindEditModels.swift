import Foundation
import PersonaWire

// Wire models for in-place message editing and read-only historical branches
// (docs/protocol/protocol.md, spec/fixtures/rewind-edit/, #18238).
// Kept watchOS-compatible and scoped to conversation-only rewind and read-only branch history.

/// One version entry inside a message's `branch_group` metadata.
nonisolated struct BranchVersion: Codable, Hashable, Sendable {
    var branchID: String?
    var versionIndex: Int
    var current: Bool?
    var itemID: String?
    var kind: String?
    var preview: String?
    var itemCount: Int?
    var createdAt: Date?
    var source: String?

    enum CodingKeys: String, CodingKey {
        case current, kind, preview, source
        case branchID = "branch_id"
        case versionIndex = "version_index"
        case itemID = "item_id"
        case itemCount = "item_count"
        case createdAt = "created_at"
    }

    init(branchID: String? = nil, versionIndex: Int, current: Bool? = nil, itemID: String? = nil,
         kind: String? = nil, preview: String? = nil, itemCount: Int? = nil,
         createdAt: Date? = nil, source: String? = nil) {
        self.branchID = branchID
        self.versionIndex = versionIndex
        self.current = current
        self.itemID = itemID
        self.kind = kind
        self.preview = preview
        self.itemCount = itemCount
        self.createdAt = createdAt
        self.source = source
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        branchID = try? c.decodeIfPresent(String.self, forKey: .branchID)
        versionIndex = (try? c.decodeIfPresent(Int.self, forKey: .versionIndex)) ?? 1
        current = try? c.decodeIfPresent(Bool.self, forKey: .current)
        itemID = try? c.decodeIfPresent(String.self, forKey: .itemID)
        kind = try? c.decodeIfPresent(String.self, forKey: .kind)
        preview = try? c.decodeIfPresent(String.self, forKey: .preview)
        itemCount = try? c.decodeIfPresent(Int.self, forKey: .itemCount)
        createdAt = try? c.decodeIfPresent(Date.self, forKey: .createdAt)
        source = try? c.decodeIfPresent(String.self, forKey: .source)
    }
}

/// Version metadata attached to a user item that replaced an earlier version via in-place edit.
nonisolated struct BranchGroup: Codable, Hashable, Sendable {
    var groupID: String
    var anchorItemID: String
    var currentIndex: Int
    var total: Int
    var versions: [BranchVersion]

    enum CodingKeys: String, CodingKey {
        case total, versions
        case groupID = "group_id"
        case anchorItemID = "anchor_item_id"
        case currentIndex = "current_index"
    }

    init(groupID: String, anchorItemID: String, currentIndex: Int, total: Int, versions: [BranchVersion]) {
        self.groupID = groupID
        self.anchorItemID = anchorItemID
        self.currentIndex = currentIndex
        self.total = total
        self.versions = versions
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        groupID = try c.decode(String.self, forKey: .groupID)
        anchorItemID = (try? c.decodeIfPresent(String.self, forKey: .anchorItemID)) ?? ""
        currentIndex = (try? c.decodeIfPresent(Int.self, forKey: .currentIndex)) ?? 1
        total = (try? c.decodeIfPresent(Int.self, forKey: .total)) ?? 1
        versions = (try? c.decodeIfPresent([BranchVersion].self, forKey: .versions)) ?? []
    }
}

/// Summary of a detached historical branch returned in `tail_branches` after a pure rewind.
nonisolated struct BranchSummary: Codable, Hashable, Identifiable, Sendable {
    var branchID: String
    var groupID: String
    var anchorItemID: String
    var kind: String
    var preview: String?
    var itemCount: Int
    var createdAt: Date?
    var source: String

    var id: String { branchID }

    enum CodingKeys: String, CodingKey {
        case kind, preview, source
        case branchID = "branch_id"
        case groupID = "group_id"
        case anchorItemID = "anchor_item_id"
        case itemCount = "item_count"
        case createdAt = "created_at"
    }

    init(branchID: String, groupID: String, anchorItemID: String = "", kind: String = "rewind",
         preview: String? = nil, itemCount: Int = 0, createdAt: Date? = nil, source: String = "hub") {
        self.branchID = branchID
        self.groupID = groupID
        self.anchorItemID = anchorItemID
        self.kind = kind
        self.preview = preview
        self.itemCount = itemCount
        self.createdAt = createdAt
        self.source = source
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        branchID = try c.decode(String.self, forKey: .branchID)
        groupID = (try? c.decodeIfPresent(String.self, forKey: .groupID)) ?? ""
        anchorItemID = (try? c.decodeIfPresent(String.self, forKey: .anchorItemID)) ?? ""
        kind = (try? c.decodeIfPresent(String.self, forKey: .kind)) ?? "rewind"
        preview = try? c.decodeIfPresent(String.self, forKey: .preview)
        itemCount = (try? c.decodeIfPresent(Int.self, forKey: .itemCount)) ?? 0
        createdAt = try? c.decodeIfPresent(Date.self, forKey: .createdAt)
        source = (try? c.decodeIfPresent(String.self, forKey: .source)) ?? "hub"
    }
}

/// Reference returned on `GET .../items/{iid}/full` when a deep-linked item lives in an archived branch.
nonisolated struct BranchRef: Codable, Hashable, Sendable {
    var branchID: String
    var groupID: String
    var versionIndex: Int
    var total: Int

    enum CodingKeys: String, CodingKey {
        case total
        case branchID = "branch_id"
        case groupID = "group_id"
        case versionIndex = "version_index"
    }
}

/// Feed item embedded inside a `ConversationBranch` payload; accepts both live server `FeedItem`
/// fields and lightweight fixture fields (`after_item_id`, `title`).
nonisolated struct BranchFeedItem: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var conversation: String?
    var at: Date?
    var kind: String
    var ref: String?
    var body: JSONValue?
    var afterItemID: String?
    var title: String?

    enum CodingKeys: String, CodingKey {
        case id, conversation, at, kind, ref, body, title
        case afterItemID = "after_item_id"
    }

    init(id: String, conversation: String? = nil, at: Date? = nil, kind: String,
         ref: String? = nil, body: JSONValue? = nil, afterItemID: String? = nil, title: String? = nil) {
        self.id = id
        self.conversation = conversation
        self.at = at
        self.kind = kind
        self.ref = ref
        self.body = body
        self.afterItemID = afterItemID
        self.title = title
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        conversation = try? c.decodeIfPresent(String.self, forKey: .conversation)
        at = try? c.decodeIfPresent(Date.self, forKey: .at)
        kind = (try? c.decodeIfPresent(String.self, forKey: .kind)) ?? "notice"
        ref = try? c.decodeIfPresent(String.self, forKey: .ref)
        body = try? c.decodeIfPresent(JSONValue.self, forKey: .body)
        afterItemID = try? c.decodeIfPresent(String.self, forKey: .afterItemID)
        title = try? c.decodeIfPresent(String.self, forKey: .title)
    }

    /// Converts into a renderable `FeedItem` aligned with the branch's transcript timestamps.
    func asFeedItem(items: [Item], conversationID: String, index: Int) -> FeedItem {
        let anchorDate = afterItemID.flatMap { aid in items.first(where: { $0.id == aid })?.ts }
        let fallbackDate = items.last(where: { $0.ts != nil })?.ts ?? Date(timeIntervalSince1970: 0)
        let resolvedDate: Date
        if let at {
            resolvedDate = at
        } else {
            let base = anchorDate ?? fallbackDate
            resolvedDate = base.addingTimeInterval(TimeInterval(index + 1) / 1000.0)
        }
        let parsedKind = FeedItem.Kind(rawValue: kind) ?? .notice
        let resolvedKind: FeedItem.Kind = parsedKind == .unknown ? .notice : parsedKind
        let resolvedBody: JSONValue?
        if let body {
            resolvedBody = body
        } else if let title, !title.isEmpty {
            resolvedBody = .object(["title": .string(title), "summary": .string(title), "text": .string(title)])
        } else {
            resolvedBody = nil
        }
        return FeedItem(
            id: id,
            conversation: conversation ?? conversationID,
            at: resolvedDate,
            kind: resolvedKind,
            ref: ref,
            body: resolvedBody,
            afterItemID: afterItemID
        )
    }
}

/// Full read-only historical branch returned by `GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}`.
nonisolated struct ConversationBranch: Codable, Hashable, Identifiable, Sendable {
    var branchID: String
    var groupID: String
    var anchorItemID: String
    var replacedItemID: String
    var supersededByItemID: String?
    var versionIndex: Int
    var kind: String
    var source: String
    var readOnly: Bool
    var partial: Bool
    var itemCount: Int
    var createdAt: Date?
    var items: [Item]
    var feed: [BranchFeedItem]

    var id: String { branchID }

    enum CodingKeys: String, CodingKey {
        case kind, source, partial, items, feed
        case branchID = "branch_id"
        case groupID = "group_id"
        case anchorItemID = "anchor_item_id"
        case replacedItemID = "replaced_item_id"
        case supersededByItemID = "superseded_by_item_id"
        case versionIndex = "version_index"
        case readOnly = "read_only"
        case itemCount = "item_count"
        case createdAt = "created_at"
    }

    init(branchID: String, groupID: String, anchorItemID: String = "", replacedItemID: String = "",
         supersededByItemID: String? = nil, versionIndex: Int = 1, kind: String = "edit",
         source: String = "hub", readOnly: Bool = true, partial: Bool = false, itemCount: Int = 0,
         createdAt: Date? = nil, items: [Item] = [], feed: [BranchFeedItem] = []) {
        self.branchID = branchID
        self.groupID = groupID
        self.anchorItemID = anchorItemID
        self.replacedItemID = replacedItemID
        self.supersededByItemID = supersededByItemID
        self.versionIndex = versionIndex
        self.kind = kind
        self.source = source
        self.readOnly = readOnly
        self.partial = partial
        self.itemCount = itemCount
        self.createdAt = createdAt
        self.items = items
        self.feed = feed
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        branchID = try c.decode(String.self, forKey: .branchID)
        groupID = (try? c.decodeIfPresent(String.self, forKey: .groupID)) ?? ""
        anchorItemID = (try? c.decodeIfPresent(String.self, forKey: .anchorItemID)) ?? ""
        replacedItemID = (try? c.decodeIfPresent(String.self, forKey: .replacedItemID)) ?? ""
        supersededByItemID = try? c.decodeIfPresent(String.self, forKey: .supersededByItemID)
        versionIndex = (try? c.decodeIfPresent(Int.self, forKey: .versionIndex)) ?? 1
        kind = (try? c.decodeIfPresent(String.self, forKey: .kind)) ?? "edit"
        source = (try? c.decodeIfPresent(String.self, forKey: .source)) ?? "hub"
        readOnly = (try? c.decodeIfPresent(Bool.self, forKey: .readOnly)) ?? true
        partial = (try? c.decodeIfPresent(Bool.self, forKey: .partial)) ?? false
        itemCount = (try? c.decodeIfPresent(Int.self, forKey: .itemCount)) ?? 0
        createdAt = try? c.decodeIfPresent(Date.self, forKey: .createdAt)
        items = (try? c.decodeIfPresent([Item].self, forKey: .items)) ?? []
        feed = (try? c.decodeIfPresent([BranchFeedItem].self, forKey: .feed)) ?? []
    }
}
