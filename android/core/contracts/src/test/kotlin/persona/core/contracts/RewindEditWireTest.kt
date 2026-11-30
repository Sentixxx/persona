package persona.core.contracts

import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.RewindResult

class RewindEditWireTest {
    @Test fun oldHubPayloadsWithoutRewindEditFieldsDecodeCleanly() {
        val session = JsonCodec.decodeFromString<Session>(
            """{"machine_id":"m1","session_id":"s1","assistant":true,"capabilities":{"read":true,"send":true,"rewind":true}}""",
        )
        assertEquals(true, session.capabilities?.rewind)
        assertNull(session.capabilities?.editInPlace)
        assertNull(session.capabilities?.rewindImpact)

        val response = JsonCodec.decodeFromString<ItemsResponse>(
            """{"items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"Hi"}],"history":"h1"}""",
        )
        assertTrue(response.tailBranches.isEmpty())
        val item = response.items.single()
        assertFalse(item.beforeCompact)
        assertFalse(item.retiredSegment)
        assertNull(item.branchGroup)

        val result = JsonCodec.decodeFromString<RewindResult>(
            """{"prompt":"Hi","restore":"conversation","code_restored":false,"input_cleared":true}""",
        )
        assertNull(result.branchId)
        assertNull(result.branchGroupId)
        assertNull(result.history)
    }

    @Test fun fullRewindEditProjectionAndBranchPayloadDecodeAndRoundTrip() {
        val caps = JsonCodec.decodeFromString<SessionCapabilities>(
            """{"read":true,"send":true,"rewind":true,"rewind_code":false,"edit_in_place":true,"rewind_impact":false}""",
        )
        assertEquals(true, caps.rewind)
        assertEquals(false, caps.rewindCode)
        assertEquals(true, caps.editInPlace)
        assertEquals(false, caps.rewindImpact)

        val itemsJson = """
            {
              "items": [
                {
                  "id": "u1#0",
                  "seq": 1,
                  "role": "user",
                  "kind": "text",
                  "text": "Old boundary",
                  "before_compact": true,
                  "retired_segment": false
                },
                {
                  "id": "u2_v2#0",
                  "seq": 5,
                  "role": "user",
                  "kind": "text",
                  "text": "Plan a 3-day Kyoto trip",
                  "branch_group": {
                    "group_id": "bg_1",
                    "anchor_item_id": "a1#0",
                    "current_index": 2,
                    "total": 2,
                    "versions": [
                      {
                        "branch_id": "br_1",
                        "version_index": 1,
                        "kind": "edit",
                        "preview": "Plan a 2-day Osaka trip",
                        "item_count": 4,
                        "created_at": "2026-12-01T10:00:00Z",
                        "source": "hub"
                      },
                      {
                        "version_index": 2,
                        "current": true,
                        "item_id": "u2_v2#0",
                        "preview": "Plan a 3-day Kyoto trip"
                      }
                    ]
                  }
                }
              ],
              "history": "h2",
              "tail_branches": [
                {
                  "branch_id": "br_tail",
                  "group_id": "bg_tail",
                  "anchor_item_id": "a2#0",
                  "kind": "rewind",
                  "preview": "Rewound question",
                  "item_count": 2,
                  "created_at": "2026-12-01T10:25:00Z",
                  "source": "hub"
                }
              ]
            }
        """.trimIndent()
        val response = JsonCodec.decodeFromString<ItemsResponse>(itemsJson)
        assertTrue(response.items[0].beforeCompact)
        assertFalse(response.items[0].retiredSegment)
        val group = requireNotNull(response.items[1].branchGroup)
        assertEquals("bg_1", group.groupId)
        assertEquals("a1#0", group.anchorItemId)
        assertEquals(2, group.currentIndex)
        assertEquals(2, group.total)
        assertEquals(2, group.versions.size)
        assertEquals("br_1", group.versions[0].branchId)
        assertTrue(group.versions[1].current)
        assertEquals("br_tail", response.tailBranches.single().branchId)

        val branchJson = """
            {
              "branch_id": "br_1",
              "group_id": "bg_1",
              "anchor_item_id": "a1#0",
              "replaced_item_id": "u2_v1#0",
              "superseded_by_item_id": "u2_v2#0",
              "version_index": 1,
              "kind": "edit",
              "source": "hub",
              "read_only": true,
              "partial": false,
              "item_count": 3,
              "created_at": "2026-12-01T10:00:00Z",
              "items": [
                { "id": "u2_v1#0", "seq": 3, "role": "user", "kind": "text", "text": "Plan a 2-day Osaka trip" },
                { "id": "f_old#0", "seq": 4, "role": "assistant", "kind": "fold", "fold": { "calls": 2, "errors": 0 } }
              ],
              "feed": [
                { "id": "feed_old", "kind": "conclusion", "after_item_id": "a2_v1#0", "title": "Osaka summary" }
              ]
            }
        """.trimIndent()
        val branch = JsonCodec.decodeFromString<ConversationBranch>(branchJson)
        assertEquals("br_1", branch.branchId)
        assertEquals("bg_1", branch.groupId)
        assertEquals("u2_v1#0", branch.replacedItemId)
        assertEquals(2, branch.items.size)
        assertEquals("fold", branch.items[1].kind)
        assertEquals("feed_old", branch.feed.single().id)
        assertEquals("conclusion", branch.feed.single().kind)
        assertEquals("a2_v1#0", branch.feed.single().afterItemId)

        val roundTripped = JsonCodec.decodeFromString<ConversationBranch>(
            JsonCodec.encodeToString(ConversationBranch.serializer(), branch),
        )
        assertEquals(branch, roundTripped)

        val event = ServerEvent.decode(
            """{"type":"items","machine_id":"m1","session_id":"s1","items":[],"history":"h3","tail_branches":[{"branch_id":"br_first","group_id":"bg_first","anchor_item_id":"","kind":"rewind","preview":"First","item_count":2}]}""",
        ) as ItemsEvent
        assertEquals("br_first", event.tailBranches?.single()?.branchId)

        val rewindResult = JsonCodec.decodeFromString<RewindResult>(
            """{"prompt":"Hi","restore":"conversation","branch_id":"br_1","branch_group_id":"bg_1","history":"h2"}""",
        )
        assertEquals("br_1", rewindResult.branchId)
        assertEquals("bg_1", rewindResult.branchGroupId)
        assertEquals("h2", rewindResult.history)
    }
}
