package persona.core.domain

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.UndeliveredReason

class KeptEchoBridgeTest {
    private val queued = UndeliveredMessage("Msg-1", "Book the tickets.", at = "2026-12-01T04:30:40Z", state = "waiting",
        reason = UndeliveredReason.SWITCH_PENDING)
    private fun row(vararg kept: UndeliveredMessage) =
        Session("m1", "s1", assistant = true, undelivered = kept.toList().ifEmpty { null })

    /** The switch case: queued, delivered (off the row) before the new runtime's transcript is readable, then echoed. */
    @Test fun deliveredInputStaysQueuedUntilItsEchoIsRead() {
        val bridge = KeptEchoBridge()
        assertEquals(listOf(queued), bridge.shown(row(queued), emptyList(), emptyList(), 0))
        // Delivered: the row no longer lists it, and the history read still has nothing (or failed: no new items).
        assertEquals(listOf(queued), bridge.shown(row(), emptyList(), emptyList(), 6_000))
        assertTrue(bridge.carrying)
        assertEquals(listOf(queued), bridge.shown(row(), emptyList(), emptyList(), 30_000))
        // The transcript echo arrives: the transcript draws it now, once.
        val echo = Item("l7#0", 7, role = "user", kind = "text", text = queued.text, clientMsgId = "msg-1")
        assertEquals(emptyList<UndeliveredMessage>(), bridge.shown(row(), listOf(echo), emptyList(), 31_000))
        assertFalse(bridge.carrying)
    }

    @Test fun carriedInputIsLetGoAfterTheHold() {
        val bridge = KeptEchoBridge(holdMillis = 1_000)
        bridge.shown(row(queued), emptyList(), emptyList(), 0)
        assertEquals(listOf(queued), bridge.shown(row(), emptyList(), emptyList(), 100))
        assertEquals(emptyList<UndeliveredMessage>(), bridge.shown(row(), emptyList(), emptyList(), 1_100))
    }

    @Test fun failedOrLegacyKeptMessagesAreNotCarried() {
        val expired = UndeliveredMessage("m2", "old", state = "failed", reason = UndeliveredReason.RECEIPT_EXPIRED)
        val legacy = UndeliveredMessage("m3", "kept", state = "waiting")
        val bridge = KeptEchoBridge()
        bridge.shown(row(expired, legacy), emptyList(), emptyList(), 0)
        // Deleted by the owner (or a legacy kept message gone): nothing proves it went in, so it is not drawn.
        assertEquals(emptyList<UndeliveredMessage>(), bridge.shown(row(), emptyList(), emptyList(), 10))
        assertFalse(bridge.carrying)
    }

    @Test fun anotherConversationStartsClean() {
        val bridge = KeptEchoBridge()
        bridge.shown(row(queued), emptyList(), emptyList(), 0)
        bridge.shown(row(), emptyList(), emptyList(), 10)
        val other = Session("m1", "other", assistant = true)
        assertEquals(emptyList<UndeliveredMessage>(), bridge.shown(other, emptyList(), emptyList(), 20))
        assertFalse(bridge.carrying)
    }

    @Test fun requeuedInputIsDrawnFromTheRowOnly() {
        val bridge = KeptEchoBridge()
        bridge.shown(row(queued), emptyList(), emptyList(), 0)
        bridge.shown(row(), emptyList(), emptyList(), 10)
        val again = queued.copy(reason = UndeliveredReason.QUEUED)
        assertEquals(listOf(again), bridge.shown(row(again), emptyList(), emptyList(), 20))
        assertFalse(bridge.carrying)
    }
}
