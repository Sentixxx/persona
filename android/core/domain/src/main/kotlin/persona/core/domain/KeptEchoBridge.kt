package persona.core.domain

import persona.core.contracts.Item
import persona.core.contracts.MessageEcho
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.api.OutboxMessage

/**
 * The chat's kept bubbles ([shownUndelivered]) plus the logical inputs the hub just delivered whose transcript echo
 * cannot be read yet. A queued input leaves the row's undelivered list the moment it goes in, but right after an engine
 * switch the new runtime writes its transcript seconds later: the bubble vanished, then came back as the echo. Such an
 * input is drawn as it was last queued until its echo is in [Item]s, it is queued again, or [holdMillis] passed.
 *
 * Only inputs still on their way are carried: the owner cannot delete them (UndeliveredMessage.canDelete), so leaving
 * the row means they went in. A failed (expired) or legacy kept message the owner may delete is not carried.
 * One per chat page; not thread-safe.
 */
class KeptEchoBridge(private val holdMillis: Long = DEFAULT_HOLD_MILLIS) {
    private var session: SessionKey? = null
    private var onRow = emptyMap<String, UndeliveredMessage>()
    private val carried = LinkedHashMap<String, Pair<UndeliveredMessage, Long>>()

    /** True while a delivered input waits for its echo: the page asks again after [holdMillis] to let it go. */
    val carrying: Boolean get() = carried.isNotEmpty()

    fun shown(row: Session?, items: List<Item>, drawn: List<OutboxMessage>, nowMillis: Long): List<UndeliveredMessage> {
        val current = shownUndelivered(row, items, drawn)
        if (row?.key != session) {
            session = row?.key
            onRow = emptyMap()
            carried.clear()
        }
        if (row == null) return current
        val kept = row.undelivered.orEmpty().associateBy { it.id.lowercase() }
        val landed = items.filter(MessageEcho::candidate).flatMap { listOfNotNull(MessageEcho.tag(it), it.id) }
            .mapTo(HashSet()) { it.lowercase() }
        drawn.mapTo(landed) { it.clientMessageId.lowercase() }
        for ((id, message) in onRow) {
            if (id !in kept && id !in landed && id !in carried && message.hasDeliveryReason && !message.gaveUp)
                carried[id] = message to nowMillis
        }
        carried.entries.removeAll { (id, since) -> id in kept || id in landed || nowMillis - since.second >= holdMillis }
        onRow = kept
        if (carried.isEmpty()) return current
        val shown = current.mapTo(HashSet()) { it.id.lowercase() }
        return current + carried.values.map { it.first }.filter { it.id.lowercase() !in shown }
    }

    companion object {
        /** Longer than a runtime takes to write its first transcript after a switch, well under a delivery deadline. */
        const val DEFAULT_HOLD_MILLIS = 120_000L
    }
}
