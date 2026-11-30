package persona.feature.chat

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.OutboxMessage

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class QueuedOutboxDedupeChatTest {
    @get:Rule val rule = createComposeRule()

    private val key = SessionKey("m1", "s1")

    @Test fun rememberChatPageRequestsDedupesOwnQueuedAndPreservesRelayedSendingFailedAndTranscriptTransition() {
        var session by mutableStateOf(
            Session(
                machineId = "m1",
                sessionId = "s1",
                status = "working",
                assistant = true,
                queued = listOf("Follow-up one", "Relayed note"),
                queuedRelayed = 1,
            ),
        )
        var items by mutableStateOf<List<Item>>(emptyList())
        var allMessages by mutableStateOf(
            listOf(
                OutboxMessage("sent-queued", key, "Follow-up one", DeliveryState.Sent),
                OutboxMessage("sent-relayed-collision", key, "Relayed note", DeliveryState.Sent),
                OutboxMessage("still-sending", key, "Follow-up one", DeliveryState.Sending),
                OutboxMessage("failed-msg", key, "Follow-up one", DeliveryState.Refused),
            ),
        )
        var captured: List<String> = emptyList()

        rule.setContent {
            val requests = rememberChatPageRequests(
                key = key,
                chrome = ChatChromeBindings(),
                renderStyle = ChatRenderStyle.Assistant,
                composerService = null,
                snapshot = ChatSnapshot(items = items, loading = false),
                sessionList = listOf(session),
                machines = emptyList(),
                allRequests = emptyList(),
                allMessages = allMessages,
                session = session,
            )
            captured = requests.messages.map { it.clientMessageId }
        }

        rule.runOnIdle {
            // Only the user's own queued entry ("Follow-up one") dedupes the matching Sent bubble.
            // Relayed trailing entries, Sending, and Refused bubbles remain visible.
            assertEquals(listOf("sent-relayed-collision", "still-sending", "failed-msg"), captured)
        }

        // Dequeue "Follow-up one" and echo it in snapshot.items: no duplicate bubble appears.
        rule.runOnIdle {
            session = session.copy(queued = listOf("Relayed note"), queuedRelayed = 1)
            items = listOf(Item("l1#0", 1, role = "user", kind = "text", text = "Follow-up one", clientMsgId = "sent-queued"))
        }
        rule.runOnIdle {
            assertEquals(listOf("sent-relayed-collision", "still-sending", "failed-msg"), captured)
        }
    }
}
