package persona.core.domain.rewind

import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities

/** Edit action label resolved by the shared rewind/edit eligibility contract (`spec/fixtures/rewind-edit/eligibility.json`). */
enum class EditActionLabel(val wire: String) {
    Edit("edit"),
    EditAsNew("edit_as_new"),
    None("none"),
}

/** Reason why in-place edit or rewind is blocked or degraded (`spec/fixtures/rewind-edit/eligibility.json`). */
enum class EditBlockReason(val wire: String) {
    Archived("archived"),
    ReadOnly("read_only"),
    Guest("guest"),
    NonUserItem("non_user_item"),
    Unsupported("unsupported"),
    RetiredSegment("retired_segment"),
    BeforeCompact("before_compact"),
    Offline("offline"),
    Switching("switching"),
    NeedsYou("needs_you"),
    Working("working"),
    Queued("queued"),
    ImageOnly("image_only"),
    ImagesUnsupported("images_unsupported"),
}

/** Confirmation notice variant selected by the eligibility contract (`spec/fixtures/rewind-edit/eligibility.json`). */
enum class RewindConfirmNotice(val wire: String) {
    AgentConversation("agent_conversation"),
    AssistantBaseline("assistant_baseline"),
    AssistantImpactPreview("assistant_impact_preview"),
}

/** Contract-neutral input matching `spec/fixtures/rewind-edit/eligibility.json`. */
data class RewindEligibilityInput(
    val viewerRole: String = "full",
    val sessionId: String,
    val assistant: Boolean,
    val agent: String? = null,
    val sourceKind: String? = null,
    val isSubagent: Boolean = false,
    val guest: Boolean = false,
    val archived: Boolean = false,
    val readOnly: Boolean = false,
    val state: String = "idle",
    val starting: Boolean = false,
    val pendingInteractions: Int = 0,
    val hasQueuedMessages: Boolean = false,
    val hasPendingInput: Boolean = false,
    val switching: Boolean = false,
    val localSending: Boolean = false,
    val capabilities: SessionCapabilities? = null,
    val itemRole: String,
    val itemKind: String,
    val itemHasImages: Boolean = false,
    val itemImageOnly: Boolean = false,
    val itemQueued: Boolean = false,
    val itemWake: Boolean = false,
    val itemFrom: String = "",
    val itemInjected: Boolean = false,
    val itemSourceKind: String = "",
    val itemBeforeCompact: Boolean = false,
    val itemRetiredSegment: Boolean = false,
)

/** Per-message edit and rewind eligibility (#18238). */
data class RewindEligibility(
    val showEditAction: Boolean,
    val actionLabel: EditActionLabel,
    val canEditInPlace: Boolean,
    val canRewind: Boolean,
    val canRewindCode: Boolean,
    val blockReason: EditBlockReason? = null,
    val confirmNotice: RewindConfirmNotice? = null,
) {
    /** True when the session supports rewind in general, but is temporarily busy/offline/switching/queued. */
    val isTransientBlock: Boolean get() = blockReason in TRANSIENT_BLOCKS

    /** True when the Edit action should remain labeled "Edit" but disabled with a reason hint. */
    val isEditDisabled: Boolean get() = showEditAction && actionLabel == EditActionLabel.Edit && !canEditInPlace

    /** True when "Edit as new" (load into bottom composer) should be offered instead of in-place edit. */
    val isEditAsNew: Boolean get() = showEditAction && actionLabel == EditActionLabel.EditAsNew

    companion object {
        private val TRANSIENT_BLOCKS = setOf(
            EditBlockReason.Offline,
            EditBlockReason.Switching,
            EditBlockReason.NeedsYou,
            EditBlockReason.Working,
            EditBlockReason.Queued,
        )
    }
}

internal fun evaluateEligibility(input: RewindEligibilityInput): RewindEligibility {
    if (input.archived) {
        return RewindEligibility(
            showEditAction = false,
            actionLabel = EditActionLabel.None,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.Archived,
        )
    }
    val caps = input.capabilities
    if (input.viewerRole != "full" || input.readOnly || (caps != null && !caps.send)) {
        return RewindEligibility(
            showEditAction = false,
            actionLabel = EditActionLabel.None,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.ReadOnly,
        )
    }
    if (input.guest) {
        return RewindEligibility(
            showEditAction = true,
            actionLabel = EditActionLabel.EditAsNew,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.Guest,
        )
    }
    val isUser = input.itemRole == "user" &&
        !input.itemQueued &&
        !input.itemWake &&
        input.itemFrom.isEmpty() &&
        !input.itemInjected &&
        input.itemSourceKind.isEmpty() &&
        (input.itemKind == "text" || input.itemImageOnly)
    if (!isUser) {
        return RewindEligibility(
            showEditAction = false,
            actionLabel = EditActionLabel.None,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.NonUserItem,
        )
    }
    val rewindSupported = when {
        input.isSubagent || '@' in input.sessionId -> false
        input.assistant -> caps?.rewind == true
        caps?.rewind != null -> caps.rewind == true
        else -> input.sourceKind == null && (input.agent.isNullOrEmpty() || input.agent == "claude")
    }
    if (!rewindSupported) {
        return RewindEligibility(
            showEditAction = !input.itemImageOnly,
            actionLabel = if (input.itemImageOnly) EditActionLabel.None else EditActionLabel.EditAsNew,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.Unsupported,
        )
    }
    if (input.itemRetiredSegment) {
        return RewindEligibility(
            showEditAction = !input.itemImageOnly,
            actionLabel = if (input.itemImageOnly) EditActionLabel.None else EditActionLabel.EditAsNew,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.RetiredSegment,
        )
    }
    if (input.itemBeforeCompact) {
        return RewindEligibility(
            showEditAction = !input.itemImageOnly,
            actionLabel = if (input.itemImageOnly) EditActionLabel.None else EditActionLabel.EditAsNew,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.BeforeCompact,
        )
    }
    fun transientBlock(reason: EditBlockReason) = RewindEligibility(
        showEditAction = !input.itemImageOnly,
        actionLabel = if (input.itemImageOnly) EditActionLabel.None else EditActionLabel.Edit,
        canEditInPlace = false,
        canRewind = false,
        canRewindCode = false,
        blockReason = reason,
    )
    when {
        input.state == "offline" || input.starting -> return transientBlock(EditBlockReason.Offline)
        input.switching -> return transientBlock(EditBlockReason.Switching)
        input.state == "needs_you" || input.pendingInteractions > 0 -> return transientBlock(EditBlockReason.NeedsYou)
        input.state == "working" || input.localSending -> return transientBlock(EditBlockReason.Working)
        input.hasQueuedMessages || input.hasPendingInput -> return transientBlock(EditBlockReason.Queued)
    }
    val canCode = if (input.assistant) {
        false
    } else {
        caps?.rewindCode ?: (caps?.rewind != true)
    }
    val notice = when {
        !input.assistant -> RewindConfirmNotice.AgentConversation
        caps?.rewindImpact == true -> RewindConfirmNotice.AssistantImpactPreview
        else -> RewindConfirmNotice.AssistantBaseline
    }
    val editInPlace = caps?.editInPlace == true
    if (input.itemImageOnly) {
        return RewindEligibility(
            showEditAction = false,
            actionLabel = EditActionLabel.None,
            canEditInPlace = false,
            canRewind = editInPlace,
            canRewindCode = if (editInPlace) canCode else false,
            blockReason = EditBlockReason.ImageOnly,
            confirmNotice = if (editInPlace) notice else null,
        )
    }
    if (input.itemHasImages && !editInPlace) {
        return RewindEligibility(
            showEditAction = true,
            actionLabel = EditActionLabel.EditAsNew,
            canEditInPlace = false,
            canRewind = true,
            canRewindCode = canCode,
            blockReason = EditBlockReason.ImagesUnsupported,
            confirmNotice = notice,
        )
    }
    return RewindEligibility(
        showEditAction = true,
        actionLabel = EditActionLabel.Edit,
        canEditInPlace = true,
        canRewind = true,
        canRewindCode = canCode,
        blockReason = null,
        confirmNotice = notice,
    )
}

internal fun evaluateLiveEligibility(
    session: Session?,
    item: Item,
    viewerRole: String,
    readOnly: Boolean,
    localSending: Boolean,
    switching: Boolean,
    hasImages: Boolean,
    imageOnly: Boolean,
): RewindEligibility {
    if (session == null) {
        return RewindEligibility(
            showEditAction = false,
            actionLabel = EditActionLabel.None,
            canEditInPlace = false,
            canRewind = false,
            canRewindCode = false,
            blockReason = EditBlockReason.ReadOnly,
        )
    }
    val effectiveImageOnly = imageOnly || (item.kind == "image" && item.text.isNullOrBlank())
    val effectiveHasImages = hasImages || item.kind == "image"
    val isSwitching = switching || session.undelivered?.any { it.reason == "switch_pending" } == true
    val isWorking = session.agentState.wire == "working" || session.compaction?.state == "running"
    val effectiveState = if (isWorking && session.agentState.wire != "offline") "working" else session.agentState.wire
    return evaluateEligibility(
        RewindEligibilityInput(
            viewerRole = viewerRole,
            sessionId = session.sessionId,
            assistant = session.assistant,
            agent = session.agent,
            sourceKind = session.sourceKind,
            isSubagent = session.isSubagent,
            guest = session.guest || session.origin == "guest" || session.space == "guest",
            archived = session.archived,
            readOnly = readOnly || session.readOnlyReason != null,
            state = effectiveState,
            starting = session.starting,
            pendingInteractions = session.pendingInteractions,
            hasQueuedMessages = !session.queued.isNullOrEmpty(),
            hasPendingInput = !session.undelivered.isNullOrEmpty(),
            switching = isSwitching,
            localSending = localSending,
            capabilities = session.capabilities,
            itemRole = item.role,
            itemKind = item.kind,
            itemHasImages = effectiveHasImages,
            itemImageOnly = effectiveImageOnly,
            itemQueued = item.queued == true,
            itemWake = item.wake == true,
            itemFrom = item.from.orEmpty(),
            itemInjected = item.injected != null,
            itemSourceKind = item.source?.kind.orEmpty(),
            itemBeforeCompact = item.beforeCompact,
            itemRetiredSegment = item.retiredSegment,
        ),
    )
}
