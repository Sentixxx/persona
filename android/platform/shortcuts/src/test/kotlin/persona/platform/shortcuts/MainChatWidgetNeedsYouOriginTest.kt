package persona.platform.shortcuts

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSnapshot

/**
 * The main chat widget's "Needs you" is the main chat's: its own cards and those of the conversations it runs
 * (scheduled tasks' needs_user escalations, chats it spawned), never an Inbox item's handling chat or another
 * channel's conversation, which the Inbox / that channel already surface.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class MainChatWidgetNeedsYouOriginTest {
    private val context: Context get() = ApplicationProvider.getApplicationContext()
    private val mainKey = SessionKey("hub", "main-chat")

    private fun chat(id: String, origin: String?, state: String = "needs_you") = Session(
        "hub", id, assistant = true, startedByPersona = true, origin = origin, status = "blocked", state = state,
    )

    private fun question(id: String, session: String, at: String) = Interaction(
        id, "hub", session, kind = "question", createdAt = at, questions = listOf(Question("Q $id?")),
    )

    private val main = Session(mainKey.machineId, mainKey.sessionId, assistant = true, status = "idle", state = "idle")
    private val inboxChat = chat("inbox-github", origin = "inbox")
    private val channelChat = chat("lark-chat", origin = "channel")
    private val larkAgentChat = chat("lark-agent", origin = "lark_agent")
    private val extensionChat = chat("ext-chat", origin = "extension")
    private val futureChat = chat("future-chat", origin = "some_future_origin")
    private val taskChat = chat("task-chat", origin = "task")
    private val spawnedChat = chat("spawned-chat", origin = "spawned")
    private val legacyChat = chat("legacy-chat", origin = null)

    private fun build(sessions: List<Session>, interactions: List<Interaction>) = MainChatWidgetState.build(
        paired = true,
        assistant = AssistantSnapshot(mainSession = mainKey, conversations = listOf(main)),
        sessions = sessions,
        interactions = interactions,
        resources = context.resources,
    )

    @Test
    fun inboxAndChannelCardsDoNotCountAsNeedsYou() {
        val snapshot = build(
            sessions = listOf(main, inboxChat, channelChat, larkAgentChat, extensionChat, futureChat),
            interactions = listOf(
                question("ix-inbox", inboxChat.sessionId, "2026-12-01T10:05:00Z"),
                question("ix-channel", channelChat.sessionId, "2026-12-01T10:04:00Z"),
                question("ix-lark", larkAgentChat.sessionId, "2026-12-01T10:03:00Z"),
                question("ix-ext", extensionChat.sessionId, "2026-12-01T10:02:00Z"),
                question("ix-future", futureChat.sessionId, "2026-12-01T10:01:00Z"),
            ),
        )
        assertEquals(0, snapshot.pendingCount)
        assertNull(snapshot.pending)
        assertEquals(MainChatPhase.Idle, snapshot.phase)
    }

    @Test
    fun mainChatTaskAndSpawnedCardsStillCount() {
        val snapshot = build(
            sessions = listOf(main, inboxChat, taskChat, spawnedChat, legacyChat),
            interactions = listOf(
                question("ix-inbox", inboxChat.sessionId, "2026-12-01T10:09:00Z"),
                question("ix-task", taskChat.sessionId, "2026-12-01T10:03:00Z"),
                question("ix-spawned", spawnedChat.sessionId, "2026-12-01T10:02:00Z"),
                question("ix-legacy", legacyChat.sessionId, "2026-12-01T10:01:00Z"),
                question("ix-main", mainKey.sessionId, "2026-12-01T10:00:00Z"),
            ),
        )
        assertEquals(MainChatPhase.NeedsYou, snapshot.phase)
        assertEquals(4, snapshot.pendingCount)
        // The main chat's own ask leads; the newer inbox card never takes the banner.
        assertEquals("ix-main", snapshot.pending?.id)
    }

    @Test
    fun taskEscalationAloneLeadsTheBanner() {
        val snapshot = build(
            sessions = listOf(main, inboxChat, taskChat),
            interactions = listOf(
                question("ix-inbox", inboxChat.sessionId, "2026-12-01T10:09:00Z"),
                question("ix-task", taskChat.sessionId, "2026-12-01T10:03:00Z"),
            ),
        )
        assertEquals(1, snapshot.pendingCount)
        assertEquals("ix-task", snapshot.pending?.id)
    }

    @Test
    fun originRuleMatchesTheProtocolTable() {
        assertTrue(MainChatWidgetState.countsForMainChat(legacyChat))
        assertTrue(MainChatWidgetState.countsForMainChat(chat("user-chat", origin = "user")))
        assertTrue(MainChatWidgetState.countsForMainChat(chat("blank", origin = "")))
        assertTrue(MainChatWidgetState.countsForMainChat(taskChat))
        assertTrue(MainChatWidgetState.countsForMainChat(spawnedChat))
        listOf("inbox", "channel", "lark_agent", "extension", "meeting", "meeting_followup", "some_future_origin").forEach {
            assertFalse(it, MainChatWidgetState.countsForMainChat(chat("x", origin = it)))
        }
    }
}
