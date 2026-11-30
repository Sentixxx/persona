package persona.core.domain.rewind

import persona.core.contracts.BranchGroup
import persona.core.contracts.ConversationBranch
import persona.core.contracts.FeedItem
import persona.core.contracts.Item
import persona.core.contracts.TailBranch

/** Currently selected historical branch in a conversation (`spec/fixtures/rewind-edit/branch_view.json`, #18238). */
data class SelectedBranch(
    val groupId: String,
    val branchId: String,
)

/** Top banner state when viewing a read-only historical branch. */
data class BranchBanner(
    val versionIndex: Int,
    val total: Int,
    val returnVersionIndex: Int,
)

/** Inline version switcher (`‹ 2/2 ›`) attached to an edited user message. */
data class BranchSwitcher(
    val groupId: String,
    val currentIndex: Int,
    val total: Int,
    val canPrev: Boolean,
    val canNext: Boolean,
)

/** Quiet disclosure row for detached pure-rewind branches when on the active branch. */
data class TailDisclosure(
    val count: Int,
    val branchIds: List<String>,
)

/** Target produced when stepping a version switcher left or right. */
sealed interface BranchNavigationTarget {
    data object Current : BranchNavigationTarget
    data class History(val groupId: String, val branchId: String) : BranchNavigationTarget
}

/** Resolved view projection combining active transcript/feed with an optional read-only historical branch (#18238). */
data class BranchViewState(
    val viewingHistory: Boolean,
    val composerReadOnly: Boolean,
    val banner: BranchBanner?,
    val visibleItems: List<Item>,
    val visibleFeed: List<FeedItem>,
    val switchers: Map<String, BranchSwitcher>,
    val tailDisclosure: TailDisclosure?,
)

/**
 * Pure branch-view projection matching `spec/fixtures/rewind-edit/branch_view.json`.
 *
 * Keeps the active prefix up to `anchor_item_id`, swaps the tail read-only with the selected branch's items and feed,
 * hides inner switchers superseded by an outer historical branch, and surfaces pure-rewind tail disclosures when active.
 */
object BranchView {
    fun resolve(
        activeItems: List<Item>,
        activeFeed: List<FeedItem> = emptyList(),
        tailBranches: List<TailBranch> = emptyList(),
        branchPayloads: Map<String, ConversationBranch> = emptyMap(),
        selectedBranch: SelectedBranch? = null,
    ): BranchViewState {
        val payload = selectedBranch?.let { branchPayloads[it.branchId] }
        if (selectedBranch == null || payload == null) {
            return activeView(activeItems, activeFeed, tailBranches)
        }
        val groupId = selectedBranch.groupId.ifEmpty { payload.groupId }
        val ownerIdx = activeItems.indexOfFirst { it.branchGroup?.groupId == groupId }
        val group = ownerIdx.takeIf { it >= 0 }?.let { activeItems[it].branchGroup }
        val anchorId = payload.anchorItemId.ifEmpty { group?.anchorItemId.orEmpty() }
        val prefixItems = when {
            anchorId.isEmpty() -> emptyList()
            else -> {
                val anchorIdx = activeItems.indexOfFirst { it.id == anchorId }
                when {
                    anchorIdx >= 0 -> activeItems.subList(0, anchorIdx + 1)
                    ownerIdx >= 0 -> activeItems.subList(0, ownerIdx)
                    else -> emptyList()
                }
            }
        }
        val prefixIds = prefixItems.mapTo(HashSet()) { it.id }
        val visibleItems = prefixItems + payload.items
        val visibleFeed = activeFeed.filter { it.afterItemId != null && it.afterItemId in prefixIds } + payload.feed

        val switchers = LinkedHashMap<String, BranchSwitcher>()
        prefixItems.forEach { item ->
            item.branchGroup?.takeIf { it.total > 1 }?.let { prefixGroup ->
                switchers[item.id] = BranchSwitcher(
                    groupId = prefixGroup.groupId,
                    currentIndex = prefixGroup.currentIndex,
                    total = prefixGroup.total,
                    canPrev = prefixGroup.currentIndex > 1,
                    canNext = prefixGroup.currentIndex < prefixGroup.total,
                )
            }
        }

        val banner = if (group != null) {
            val versionIndex = payload.versionIndex.takeIf { it > 0 }
                ?: group.versions.firstOrNull { it.branchId == payload.branchId }?.versionIndex
                ?: 1
            val total = group.total.coerceAtLeast(versionIndex)
            val returnVersionIndex = group.versions.firstOrNull { it.current }?.versionIndex
                ?: group.currentIndex.takeIf { it > 0 }
                ?: total
            val targetId = payload.replacedItemId.ifEmpty {
                payload.items.firstOrNull { it.role == "user" }?.id.orEmpty()
            }
            if (targetId.isNotEmpty() && total > 1) {
                switchers[targetId] = BranchSwitcher(
                    groupId = group.groupId,
                    currentIndex = versionIndex,
                    total = total,
                    canPrev = versionIndex > 1,
                    canNext = versionIndex < total,
                )
            }
            BranchBanner(
                versionIndex = versionIndex,
                total = total,
                returnVersionIndex = returnVersionIndex,
            )
        } else {
            val matchingTail = tailBranches.filter { it.groupId == groupId }
                .ifEmpty { listOfNotNull(tailBranches.firstOrNull { it.branchId == payload.branchId }) }
            val versionIndex = payload.versionIndex.takeIf { it > 0 } ?: 1
            val total = (matchingTail.size + 1).coerceAtLeast(versionIndex + 1)
            BranchBanner(
                versionIndex = versionIndex,
                total = total,
                returnVersionIndex = total,
            )
        }

        return BranchViewState(
            viewingHistory = true,
            composerReadOnly = true,
            banner = banner,
            visibleItems = visibleItems,
            visibleFeed = visibleFeed,
            switchers = switchers,
            tailDisclosure = null,
        )
    }

    /** Finds the [BranchGroup] for [groupId] on [activeItems]. */
    fun groupFor(activeItems: List<Item>, groupId: String): BranchGroup? =
        activeItems.firstNotNullOfOrNull { it.branchGroup?.takeIf { g -> g.groupId == groupId } }

    /** Computes the next navigation target when moving [delta] (`-1` or `+1`) from [currentIndex] inside [group]. */
    fun targetForStep(group: BranchGroup, currentIndex: Int, delta: Int): BranchNavigationTarget? {
        val nextIndex = currentIndex + delta
        if (nextIndex < 1 || nextIndex > group.total) return null
        val version = group.versions.firstOrNull { it.versionIndex == nextIndex } ?: return null
        if (version.current || version.branchId.isNullOrBlank()) return BranchNavigationTarget.Current
        return BranchNavigationTarget.History(groupId = group.groupId, branchId = version.branchId!!)
    }

    private fun activeView(
        activeItems: List<Item>,
        activeFeed: List<FeedItem>,
        tailBranches: List<TailBranch>,
    ): BranchViewState {
        val switchers = LinkedHashMap<String, BranchSwitcher>()
        activeItems.forEach { item ->
            item.branchGroup?.takeIf { it.total > 1 }?.let { group ->
                switchers[item.id] = BranchSwitcher(
                    groupId = group.groupId,
                    currentIndex = group.currentIndex,
                    total = group.total,
                    canPrev = group.currentIndex > 1,
                    canNext = group.currentIndex < group.total,
                )
            }
        }
        val disclosure = tailBranches.takeIf { it.isNotEmpty() }?.let {
            TailDisclosure(count = it.size, branchIds = it.map { branch -> branch.branchId })
        }
        return BranchViewState(
            viewingHistory = false,
            composerReadOnly = false,
            banner = null,
            visibleItems = activeItems,
            visibleFeed = activeFeed,
            switchers = switchers,
            tailDisclosure = disclosure,
        )
    }
}
