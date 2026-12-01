import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Shared contract fixture replay (`spec/fixtures/rewind-edit/`) and behavioral tests for iOS
/// in-place message editing, Assistant rewind, and read-only historical branches (#18238).
@MainActor
struct RewindEditFixturesTests {
    private static let repo = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    // MARK: - Shared Contract Fixture: eligibility.json (28 cases)

    private struct EligibilityFixture: Decodable {
        var version: Int
        var cases: [Case]

        struct Case: Decodable {
            var name: String
            var description: String
            var input: RewindEditEligibilityInput
            var expected: RewindEditEligibility
        }
    }

    @Test func replaysAll28EligibilityFixtureCases() throws {
        let url = Self.repo.appending(path: "spec/fixtures/rewind-edit/eligibility.json")
        let data = try Data(contentsOf: url)
        let fixture = try JSON.decoder.decode(EligibilityFixture.self, from: data)
        #expect(fixture.cases.count == 28)

        for testCase in fixture.cases {
            let actual = RewindEditEligibility.evaluate(testCase.input)
            #expect(actual == testCase.expected, "eligibility fixture '\(testCase.name)' failed: \(testCase.description)")
        }
    }

    // MARK: - Shared Contract Fixture: branch_view.json (8 cases)

    private struct BranchViewFixture: Decodable {
        var version: Int
        var cases: [Case]

        struct Case: Decodable {
            var name: String
            var description: String
            var input: Input
            var expected: Expected
        }

        struct Input: Decodable {
            var activeItems: [Item]
            var activeFeed: [BranchFeedItem]
            var tailBranches: [BranchSummary]
            var branchPayloads: [String: ConversationBranch]
            var selectedBranch: BranchSelection?

            enum CodingKeys: String, CodingKey {
                case activeItems = "active_items"
                case activeFeed = "active_feed"
                case tailBranches = "tail_branches"
                case branchPayloads = "branch_payloads"
                case selectedBranch = "selected_branch"
            }
        }

        struct Expected: Decodable, Equatable {
            var viewingHistory: Bool
            var composerReadOnly: Bool
            var banner: BranchBannerState?
            var visibleItemIDs: [String]
            var visibleFeedIDs: [String]
            var switchers: [String: BranchSwitcherState]
            var tailDisclosure: TailDisclosureState?

            enum CodingKeys: String, CodingKey {
                case banner, switchers
                case viewingHistory = "viewing_history"
                case composerReadOnly = "composer_read_only"
                case visibleItemIDs = "visible_item_ids"
                case visibleFeedIDs = "visible_feed_ids"
                case tailDisclosure = "tail_disclosure"
            }
        }
    }

    @Test func replaysAll8BranchViewFixtureCases() throws {
        let url = Self.repo.appending(path: "spec/fixtures/rewind-edit/branch_view.json")
        let data = try Data(contentsOf: url)
        let fixture = try JSON.decoder.decode(BranchViewFixture.self, from: data)
        #expect(fixture.cases.count == 8)

        for testCase in fixture.cases {
            let activeFeed = testCase.input.activeFeed.enumerated().map { idx, entry in
                entry.asFeedItem(items: testCase.input.activeItems, conversationID: "conv-fixture", index: idx)
            }
            let projection = BranchView.project(
                activeItems: testCase.input.activeItems,
                activeFeed: activeFeed,
                tailBranches: testCase.input.tailBranches,
                branchPayloads: testCase.input.branchPayloads,
                selectedBranch: testCase.input.selectedBranch,
                conversationID: "conv-fixture"
            )
            let actual = BranchViewFixture.Expected(
                viewingHistory: projection.viewingHistory,
                composerReadOnly: projection.composerReadOnly,
                banner: projection.banner,
                visibleItemIDs: projection.visibleItemIDs,
                visibleFeedIDs: projection.visibleFeedIDs,
                switchers: projection.switchers,
                tailDisclosure: projection.tailDisclosure
            )
            #expect(actual == testCase.expected, "branch_view fixture '\(testCase.name)' failed: \(testCase.description)")
        }
    }

    // MARK: - Assistant & Agent Rewind + MessageActionBar Rules

    private func decodeSession(_ json: String) throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }

    private func makeModel(with hub: FakeHub, session: Session, items: [Item], history: String = "hist-1") -> (AppModel, SessionKey, ChatStore) {
        let folder = FileManager.default.temporaryDirectory.appending(path: "rewind-edit-\(UUID().uuidString)")
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.apiForTests = hub.client
        model.handle(.sessions(machineID: session.machineID, [session]), group: session.group)
        model.landPendingSessions()
        let key = session.key
        let store = model.chat(key)
        store.replace(with: items, hasMore: false, span: ItemSpan(history: history, from: nil, to: items.last?.seq ?? 0))
        return (model, key, store)
    }

    @Test func assistantRewindSupportIsCapabilityDrivenAndConversationOnly() throws {
        let supported = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-main",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        #expect(Rewind.block(supported) == "")
        let offer = Rewind.offer(supported)
        #expect(offer.assistant == true)
        #expect(offer.declared == true)
        #expect(offer.code == false)
        #expect(offer.editInPlace == true)

        // Never assumes support when capabilities.rewind is missing or false.
        let unsupported = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-legacy",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true }
        }
        """#)
        #expect(Rewind.block(unsupported) == nil)
    }

    @Test func rewindTargetSupportsImageOnlyMessagesWhenEditInPlaceEnabled() {
        let items = [
            Item(id: "u1#0", seq: 1, role: "user", kind: .image, text: nil),
            Item(id: "u2#0", seq: 2, role: "user", kind: .text, text: "Follow up"),
        ]
        #expect(Rewind.target(items, id: "u1#0", anyLine: true, allowImageOnly: false) == nil)
        let target = Rewind.target(items, id: "u1#0", anyLine: true, allowImageOnly: true)
        #expect(target == Rewind.Target(prompt: "", occurrence: 1, promptsAfter: 1))
    }

    @Test func rewindFailureExplainsBoundaryErrors() {
        let compactMsg = Rewind.failure(APIError(status: 409, message: "compact", fields: ["code": "before_compact"]))
        let retiredMsg = Rewind.failure(APIError(status: 409, message: "retired", fields: ["code": "retired_segment"]))
        #expect(!compactMsg.isEmpty && compactMsg != "compact")
        #expect(!retiredMsg.isEmpty && retiredMsg != "retired")
    }

    @Test func messageActionBarUsesHonestEditLabelsAndHidesMutationsInHistory() throws {
        let assistantSession = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-main",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let workingSession = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-main",
          "assistant": true,
          "status": "working",
          "state": "working",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let legacySession = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-old",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true }
        }
        """#)

        let u1 = Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Hello")
        let uCompact = Item(id: "u0#0", seq: 0, role: "user", kind: .text, text: "Old", beforeCompact: true)
        let uImg = Item(id: "uImg#0", seq: 2, role: "user", kind: .image, text: nil)
        let items = [uCompact, u1, uImg]

        // Eligible assistant message: "Edit" (not dimmed) + Rewind offered.
        let menu = MessageMenu()
        menu.rewind = { _, _, _ in }
        menu.rewindOffer = { Rewind.offer(assistantSession) }
        menu.editEligibility = { id in
            guard let it = items.first(where: { $0.id == id }) else { return nil }
            return RewindEditEligibility.evaluate(session: assistantSession, item: it, items: items)
        }
        let normalEdit = try #require(MessageActionBar.editAction(id: "u1#0", isUser: true, menu: menu, pending: false))
        #expect(normalEdit.title == String(localized: "Edit [Message Menu 051836]"))
        #expect(normalEdit.dimmed == false)
        #expect(MessageActionBar.rewinds(id: "u1#0", isUser: true, menu: menu) == true)
        #expect(MessageActionBar.count(id: "u1#0", isUser: true, menu: menu) == 6)

        // Boundary-blocked (before_compact): "Edit as new", no Rewind.
        let compactEdit = try #require(MessageActionBar.editAction(id: "u0#0", isUser: true, menu: menu, pending: false))
        #expect(compactEdit.title == String(localized: "Edit as new [Message Menu]"))
        #expect(MessageActionBar.rewinds(id: "u0#0", isUser: true, menu: menu) == false)

        // Image-only with edit_in_place: no Edit action, Rewind offered.
        #expect(MessageActionBar.editAction(id: "uImg#0", isUser: true, menu: menu, pending: false) == nil)
        #expect(MessageActionBar.rewinds(id: "uImg#0", isUser: true, menu: menu) == true)
        #expect(MessageActionBar.count(id: "uImg#0", isUser: true, menu: menu) == 5)

        // Transiently blocked (working): keeps "Edit" (dimmed) and never degrades to "Edit as new".
        menu.editEligibility = { id in
            guard let it = items.first(where: { $0.id == id }) else { return nil }
            return RewindEditEligibility.evaluate(session: workingSession, item: it, items: items)
        }
        let workingEdit = try #require(MessageActionBar.editAction(id: "u1#0", isUser: true, menu: menu, pending: false))
        #expect(workingEdit.title == String(localized: "Edit [Message Menu 051836]"))
        #expect(workingEdit.dimmed == true)

        // Unsupported legacy session: strictly "Edit as new" and no Rewind.
        menu.editEligibility = { id in
            guard let it = items.first(where: { $0.id == id }) else { return nil }
            return RewindEditEligibility.evaluate(session: legacySession, item: it, items: items)
        }
        let legacyEdit = try #require(MessageActionBar.editAction(id: "u1#0", isUser: true, menu: menu, pending: false))
        #expect(legacyEdit.title == String(localized: "Edit as new [Message Menu]"))
        #expect(MessageActionBar.rewinds(id: "u1#0", isUser: true, menu: menu) == false)

        // Read-only history view: hides Edit, Rewind, and Fork completely.
        menu.viewingHistory = { true }
        menu.editEligibility = { id in
            guard let it = items.first(where: { $0.id == id }) else { return nil }
            return RewindEditEligibility.evaluate(session: assistantSession, item: it, items: items)
        }
        #expect(MessageActionBar.editAction(id: "u1#0", isUser: true, menu: menu, pending: false) == nil)
        #expect(MessageActionBar.rewinds(id: "u1#0", isUser: true, menu: menu) == false)
    }

    // MARK: - Two-Phase In-Place Edit Flows

    @Test func cancelInlineEditSendsZeroRequestsAndKeepsComposerDraft() throws {
        let hub = FakeHub()
        let session = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-1",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let items = [
            Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Original prompt"),
            Item(id: "a1#0", seq: 2, role: "assistant", kind: .text, text: "Original answer"),
        ]
        let (model, key, store) = makeModel(with: hub, session: session, items: items)
        model.drafts[key] = "Unsent composer draft"

        let controller = ChatRewindEditController()
        let eligibility = RewindEditEligibility.evaluate(session: session, item: items[0], items: items)
        controller.beginEdit(key: key, item: items[0], items: items, session: session, store: store, eligibility: eligibility)
        #expect(controller.activeEdit?.draftText == "Original prompt")
        #expect(controller.activeEdit?.canSubmit == false, "unchanged text cannot submit")

        controller.activeEdit?.draftText = "Changed prompt"
        #expect(controller.activeEdit?.canSubmit == true)
        controller.cancelEdit()

        #expect(controller.activeEdit == nil)
        #expect(hub.requests.isEmpty, "cancel must send zero network requests")
        #expect(model.drafts[key] == "Unsent composer draft", "bottom composer draft must stay untouched")
    }

    @Test func phase1RewindFailureRollsBackPreservesDraftAndNeverSendsMessages() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/hub/conv-1/rewind") { _ in
            throw APIError(status: 409, message: "before compact", fields: ["code": "before_compact"])
        }
        let session = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-1",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let items = [
            Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "First"),
            Item(id: "a1#0", seq: 2, role: "assistant", kind: .text, text: "Reply"),
            Item(id: "u2#0", seq: 3, role: "user", kind: .text, text: "Second"),
        ]
        let (model, key, store) = makeModel(with: hub, session: session, items: items)
        let controller = ChatRewindEditController()
        let eligibility = RewindEditEligibility.evaluate(session: session, item: items[0], items: items)
        controller.beginEdit(key: key, item: items[0], items: items, session: session, store: store, eligibility: eligibility)
        controller.activeEdit?.draftText = "First edited"

        await controller.submitEdit(model: model, items: items, currentHistory: store.history, currentTailID: items.last?.id)

        #expect(hub.sent("POST", "/api/v1/sessions/hub/conv-1/rewind").count == 1)
        #expect(hub.sent("POST", "/api/v1/sessions/hub/conv-1/messages").isEmpty, "Phase 2 must not fire when Phase 1 fails")
        let edit = try #require(controller.activeEdit, "editor remains open on Phase 1 failure")
        #expect(edit.draftText == "First edited", "user draft must be preserved")
        #expect(edit.optimisticCutItemID == nil, "optimistic collapse must roll back")
        #expect(edit.submitting == false)
        #expect(edit.error != nil)
    }

    @Test func phase2SendFailureKeepsRetrySendBubbleAndRetriesOnlyMessagesWithoutRepeatingRewind() async throws {
        let hub = FakeHub()
        var sendAttempts = 0
        hub.on("POST", "/api/v1/sessions/hub/conv-1/rewind", json: #"{"prompt":"Plan Osaka","restore":"conversation","branch_id":"br_1","branch_group_id":"bg_1","history":"hist-2"}"#)
        hub.on("POST", "/api/v1/sessions/hub/conv-1/messages") { _ in
            sendAttempts += 1
            if sendAttempts == 1 {
                throw APIError(status: 500, message: "temporary hub error")
            }
            return Data(#"{"delivered":"sent"}"#.utf8)
        }
        hub.on("GET", "/api/v1/sessions/hub/conv-1/items", json: #"""
        {
          "items": [
            {
              "id": "u1_v2#0",
              "seq": 2,
              "role": "user",
              "kind": "text",
              "text": "Plan Kyoto",
              "branch_group": {
                "group_id": "bg_1",
                "anchor_item_id": "",
                "current_index": 2,
                "total": 2,
                "versions": [
                  { "branch_id": "br_1", "version_index": 1, "kind": "edit", "preview": "Plan Osaka", "item_count": 2 },
                  { "version_index": 2, "current": true, "item_id": "u1_v2#0", "preview": "Plan Kyoto" }
                ]
              }
            }
          ],
          "has_more": false,
          "history": "hist-2",
          "to_seq": 2
        }
        """#)

        let session = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-1",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let items = [
            Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Plan Osaka"),
            Item(id: "a1#0", seq: 2, role: "assistant", kind: .text, text: "Osaka itinerary"),
        ]
        let (model, key, store) = makeModel(with: hub, session: session, items: items)
        let controller = ChatRewindEditController()
        let eligibility = RewindEditEligibility.evaluate(session: session, item: items[0], items: items)
        controller.beginEdit(key: key, item: items[0], items: items, session: session, store: store, eligibility: eligibility)
        controller.activeEdit?.draftText = "Plan Kyoto"

        await controller.submitEdit(model: model, items: items, currentHistory: store.history, currentTailID: items.last?.id)

        // Phase 1 succeeded once with reason="edit"; Phase 2 attempted once and left a failed PendingMessage carrying edit_group_id.
        let rewinds = hub.sent("POST", "/api/v1/sessions/hub/conv-1/rewind")
        #expect(rewinds.count == 1)
        let firstRewind = try #require(rewinds.first)
        let rewindData = try #require(firstRewind.body)
        let rewindBody = try #require(try JSONSerialization.jsonObject(with: rewindData) as? [String: Any])
        #expect(rewindBody["target_item_id"] as? String == "u1#0")
        #expect(rewindBody["expected_history"] as? String == "hist-1")
        #expect(rewindBody["reason"] as? String == "edit")
        #expect(rewindBody["restore"] as? String == "conversation")

        let failedMsg = try #require(store.pending.first)
        #expect(failedMsg.state == .failed)
        #expect(failedMsg.editGroupID == "bg_1")
        #expect(failedMsg.text == "Plan Kyoto")

        // Retry send must retry ONLY /messages with the exact same edit_group_id, NEVER calling /rewind again.
        model.retry(key, failedMsg)
        for _ in 0..<50 where hub.sent("POST", "/api/v1/sessions/hub/conv-1/messages").count < 2 {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(hub.sent("POST", "/api/v1/sessions/hub/conv-1/rewind").count == 1, "Retry send must never repeat rewind")
        let sends = hub.sent("POST", "/api/v1/sessions/hub/conv-1/messages")
        #expect(sends.count == 2)
        let secondSend = try #require(sends.count >= 2 ? sends[1] : nil)
        let retryData = try #require(secondSend.body)
        let retryBody = try #require(try JSONSerialization.jsonObject(with: retryData) as? [String: Any])
        #expect(retryBody["edit_group_id"] as? String == "bg_1")
        #expect(retryBody["clear_draft"] == nil, "assistant session sends immediately without terminal clear_draft")
    }

    @Test func liveTranscriptChangeRequiresConfirmationAndLivePushPreservesBranchGroup() async throws {
        let hub = FakeHub()
        let session = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-1",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let bg = BranchGroup(
            groupID: "bg_live",
            anchorItemID: "a1#0",
            currentIndex: 2,
            total: 2,
            versions: [
                BranchVersion(branchID: "br_1", versionIndex: 1, kind: "edit", preview: "v1"),
                BranchVersion(versionIndex: 2, current: true, itemID: "u2#0", preview: "v2"),
            ]
        )
        let u1 = Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Hi")
        let a1 = Item(id: "a1#0", seq: 2, role: "assistant", kind: .text, text: "Hello")
        let u2 = Item(id: "u2#0", seq: 3, role: "user", kind: .text, text: "v2", branchGroup: bg)
        let (model, key, store) = makeModel(with: hub, session: session, items: [u1, a1, u2])

        // Simulate a live WS push replacing u2 without branch_group: ChatStore preserves branch_group in its overlay.
        let pushedU2 = Item(id: "u2#0", seq: 3, role: "user", kind: .text, text: "v2", branchGroup: nil)
        store.apply([pushedU2], span: ItemSpan(history: "hist-1", from: 2, to: 3))
        #expect(store.itemsWithBranchGroups.first(where: { $0.id == "u2#0" })?.branchGroup == bg)

        // Start editing u1, then simulate a new message arriving before submit.
        let controller = ChatRewindEditController()
        let eligibility = RewindEditEligibility.evaluate(session: session, item: u1, items: store.itemsWithBranchGroups)
        controller.beginEdit(key: key, item: u1, items: store.itemsWithBranchGroups, session: session, store: store, eligibility: eligibility)
        controller.activeEdit?.draftText = "Hi edited"
        controller.noteTranscriptChanged(history: "hist-1", tailID: "a2#0")
        #expect(controller.activeEdit?.branchChanged == true)
    }

    @Test func editablePayloadPreservesQuotesAttachedImageNoteAndReuseID() {
        let quote = ContextRef.quote("Earlier answer", from: "Persona", msg: "a1#0")
        let raw = ContextRef.message([quote], body: "Describe this\n<attached_images>\n/tmp/pic.jpg\n</attached_images>")
        let textItem = Item(id: "u2#0", seq: 3, role: "user", kind: .text, text: raw)
        let imgItem = Item(id: "u2#1", seq: 3, role: "user", kind: .image, text: nil)
        let payload = ChatRewindEditController.EditablePayload.prepare(
            item: textItem,
            items: [textItem, imgItem],
            canReuseImages: true
        )
        #expect(payload.editableText == "Describe this")
        #expect(payload.quotes.count == 1)
        #expect(payload.hasImages == true)
        #expect(payload.reuseImagesFromItemID == "u2#0")

        let rebuilt = payload.buildWireText("Describe this in detail")
        #expect(rebuilt.contains("Describe this in detail"))
        #expect(rebuilt.contains("<attached_images>"))
        #expect(rebuilt.contains("Earlier answer"))
    }

    @Test func historyBranchLazyFetchCacheErrorRetryAndArchivedJump() async throws {
        let hub = FakeHub()
        var branchFetches = 0
        hub.on("GET", "/api/v1/assistant/conversations/hub/conv-1/branches/node%3Abr_1") { _ in
            branchFetches += 1
            if branchFetches == 1 {
                throw APIError(status: 500, message: "backend unavailable")
            }
            return Data(#"""
            {
              "branch_id": "node:br_1",
              "group_id": "bg_1",
              "anchor_item_id": "a1#0",
              "replaced_item_id": "u2_v1#0",
              "superseded_by_item_id": "u2_v2#0",
              "version_index": 1,
              "kind": "edit",
              "source": "node",
              "read_only": true,
              "partial": true,
              "item_count": 2,
              "items": [
                { "id": "u2_v1#0", "seq": 3, "role": "user", "kind": "text", "text": "Old prompt" },
                { "id": "a2_v1#0", "seq": 4, "role": "assistant", "kind": "text", "text": "Old reply" }
              ],
              "feed": []
            }
            """#.utf8)
        }
        hub.on("GET", "/api/v1/sessions/hub/conv-1/items/u2_v1#0/full", json: #"""
        {
          "id": "u2_v1#0",
          "seq": 3,
          "role": "user",
          "kind": "text",
          "text": "Old prompt",
          "branch_ref": { "branch_id": "node:br_1", "group_id": "bg_1", "version_index": 1, "total": 2 }
        }
        """#)

        let session = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-1",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let group = BranchGroup(
            groupID: "bg_1",
            anchorItemID: "a1#0",
            currentIndex: 2,
            total: 2,
            versions: [
                BranchVersion(branchID: "node:br_1", versionIndex: 1, kind: "edit", preview: "Old prompt"),
                BranchVersion(versionIndex: 2, current: true, itemID: "u2_v2#0", preview: "New prompt"),
            ]
        )
        let items = [
            Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Start"),
            Item(id: "a1#0", seq: 2, role: "assistant", kind: .text, text: "Ready"),
            Item(id: "u2_v2#0", seq: 5, role: "user", kind: .text, text: "New prompt", branchGroup: group),
            Item(id: "a2_v2#0", seq: 6, role: "assistant", kind: .text, text: "New reply"),
        ]
        let (model, key, store) = makeModel(with: hub, session: session, items: items)
        model.drafts[key] = "Keep my draft"

        let controller = ChatRewindEditController()
        let sel = BranchSelection(groupID: "bg_1", branchID: "node:br_1")

        // First fetch fails -> records error.
        let firstOK = await controller.loadBranch(sel, key: key, model: model)
        #expect(firstOK == false)
        controller.selectedBranch = sel

        // Retry succeeds -> populates read-only projection.
        let secondOK = await controller.loadBranch(sel, key: key, model: model)
        #expect(secondOK == true)
        let proj = controller.projection(activeItems: store.itemsWithBranchGroups, activeFeed: [], tailBranches: [], conversationID: "conv-1")
        #expect(proj.viewingHistory == true)
        #expect(proj.composerReadOnly == true)
        #expect(proj.visibleItemIDs == ["u1#0", "a1#0", "u2_v1#0", "a2_v1#0"])
        #expect(proj.activePayload?.partial == true)
        #expect(proj.switchers["u2_v1#0"]?.currentIndex == 1)
        #expect(proj.switchers["u2_v1#0"]?.canNext == true)

        // Return to current preserves composer draft.
        controller.returnToCurrent()
        #expect(controller.viewingHistory == false)
        #expect(model.drafts[key] == "Keep my draft")

        // Re-opening uses cache without another HTTP request.
        controller.openBranch(sel, key: key, model: model)
        #expect(branchFetches == 2)

        // Archived item deep-link fallback resolves branch_ref and sets archived notice.
        controller.returnToCurrent()
        let jumped = await controller.openArchivedItemIfFound(key: key, itemID: "u2_v1#0", model: model)
        #expect(jumped == true)
        #expect(controller.selectedBranch == sel)
        #expect(controller.archivedNotice != nil)
    }

    @Test func terminalClaudeAgentNeedsSettleWhileAssistantAndCodexDoNot() throws {
        let claudeTerm = try decodeSession(#"{"machine_id":"m","session_id":"s1","agent":"claude","status":"idle","state":"idle"}"#)
        let assistant = try decodeSession(#"{"machine_id":"hub","session_id":"c1","assistant":true,"agent":"claude","status":"idle","state":"idle"}"#)
        let codex = try decodeSession(#"{"machine_id":"m","session_id":"s2","agent":"codex","source_kind":"codex_app_server","status":"idle","state":"idle"}"#)
        let agy = try decodeSession(#"{"machine_id":"m","session_id":"s3","agent":"agy","source_kind":"runtime","status":"idle","state":"idle"}"#)

        #expect(RewindEditEligibility.needsTerminalDraftSettle(claudeTerm) == true)
        #expect(RewindEditEligibility.needsTerminalDraftSettle(assistant) == false)
        #expect(RewindEditEligibility.needsTerminalDraftSettle(codex) == false)
        #expect(RewindEditEligibility.needsTerminalDraftSettle(agy) == false)
    }

    @Test func loadInitialPreservesTailBranchesAndBranchGroupsAcrossHistoryReset() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/hub/conv-1/items", json: #"""
        {
          "items": [
            { "id": "u1#0", "seq": 1, "role": "user", "kind": "text", "text": "Hi" },
            { "id": "a1#0", "seq": 2, "role": "assistant", "kind": "text", "text": "Hello" }
          ],
          "history": "hist-2",
          "has_more": false,
          "tail_branches": [
            {
              "branch_id": "br_tail_1",
              "group_id": "bg_tail_1",
              "anchor_item_id": "a1#0",
              "kind": "rewind",
              "preview": "Plan Osaka",
              "item_count": 3,
              "source": "hub"
            }
          ]
        }
        """#)
        let session = try decodeSession(#"""
        {
          "machine_id": "hub",
          "session_id": "conv-1",
          "assistant": true,
          "status": "idle",
          "state": "idle",
          "capabilities": { "read": true, "send": true, "rewind": true, "rewind_code": false, "edit_in_place": true }
        }
        """#)
        let initialItems = [
            Item(id: "u1#0", seq: 1, role: "user", kind: .text, text: "Hi"),
            Item(id: "a1#0", seq: 2, role: "assistant", kind: .text, text: "Hello"),
            Item(id: "u2#0", seq: 3, role: "user", kind: .text, text: "Plan Osaka"),
        ]
        let (model, key, store) = makeModel(with: hub, session: session, items: initialItems, history: "hist-1")

        // History changes from hist-1 -> hist-2 (triggers store.reset()); tail_branches must survive!
        await model.loadInitial(key)
        #expect(store.history == "hist-2")
        #expect(store.items.count == 2)
        #expect(store.tailBranches.count == 1)
        #expect(store.tailBranches.first?.branchID == "br_tail_1")
    }
}
