package persona.feature.chat

import android.content.Context
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.BranchGroup
import persona.core.contracts.BranchVersion
import persona.core.contracts.ConversationBranch
import persona.core.contracts.Fold
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.TailBranch
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.RewindFailure
import persona.core.contracts.api.RewindReason
import persona.core.contracts.api.RewindRestore
import persona.core.contracts.api.RewindTarget
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.rewind.Rewind

/** End-to-end UI and state-machine tests for in-place editing, Assistant rewind, and read-only history branches (#18238). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-xhdpi")
class InPlaceEditFlowTest {
    @get:Rule val rule = createComposeRule()

    private val context: Context get() = ApplicationProvider.getApplicationContext()
    private val res get() = context.resources

    private data class SentEdit(
        val text: String,
        val clientMessageId: String,
        val editGroupId: String?,
        val reuseImagesFromItemId: String?,
        val clearDraft: String?,
    )

    private class FakeEditActions(
        var rewindHandler: suspend (Session, RewindTarget, RewindRestore) -> persona.core.contracts.api.RewindResult =
            { _, target, restore ->
                persona.core.contracts.api.RewindResult(
                    prompt = target.prompt,
                    restore = restore.wire,
                    branchId = "br_new",
                    branchGroupId = "bg_1",
                    history = "h_after_rewind",
                )
            },
        var sendHandler: suspend (SentEdit) -> Unit = {},
    ) : ChatActions {
        val rewinds = mutableListOf<Triple<Session, RewindTarget, RewindRestore>>()
        val sends = mutableListOf<SentEdit>()
        val callOrder = mutableListOf<String>()

        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done

        override suspend fun rewind(
            session: Session,
            target: RewindTarget,
            restore: RewindRestore,
        ): persona.core.contracts.api.RewindResult {
            callOrder += "rewind"
            rewinds += Triple(session, target, restore)
            return rewindHandler(session, target, restore)
        }

        override suspend fun sendEditedMessage(
            session: Session,
            text: String,
            clientMessageId: String,
            editGroupId: String?,
            reuseImagesFromItemId: String?,
            clearDraft: String?,
        ) {
            callOrder += "send"
            val call = SentEdit(text, clientMessageId, editGroupId, reuseImagesFromItemId, clearDraft)
            sends += call
            sendHandler(call)
        }
    }

    private fun assistantSession(
        rewind: Boolean? = true,
        editInPlace: Boolean? = true,
        state: String = "idle",
        queued: List<String>? = null,
    ) = Session(
        machineId = "m1",
        sessionId = "conv-main",
        assistant = true,
        agent = "claude",
        status = state,
        state = state,
        queued = queued,
        capabilities = SessionCapabilities(
            read = true,
            send = true,
            rewind = rewind,
            rewindCode = false,
            editInPlace = editInPlace,
        ),
    )

    private fun sampleItems(): List<Item> = listOf(
        Item("u1#0", seq = 1, role = "user", kind = "text", text = "Hi"),
        Item("a1#0", seq = 2, role = "assistant", kind = "text", text = "Hello!"),
        Item("u2#0", seq = 3, role = "user", kind = "text", text = "Plan a 2-day Osaka trip"),
        Item("a2#0", seq = 4, role = "assistant", kind = "text", text = "Here is Osaka."),
        Item("u3#0", seq = 5, role = "user", kind = "text", text = "Add dinner spots"),
        Item("a3#0", seq = 6, role = "assistant", kind = "text", text = "Try Dotonbori."),
    )

    @Test fun menuLabelsFollowEligibilityAcrossAssistantBoundariesTransientBlocksAndHistory() {
        val u2 = Item("u2#0", seq = 3, role = "user", kind = "text", text = "Plan a trip")
        val target = MessageTarget(u2.id, u2.text.orEmpty(), user = true, editText = u2.text.orEmpty(), starItem = u2)

        // 1. Rewind-capable Assistant -> Edit + Rewind (conversation only).
        val asstElig = Rewind.eligibility(assistantSession(), u2)
        assertTrue(asstElig.canEditInPlace)
        assertTrue(asstElig.canRewind)
        assertFalse(asstElig.canRewindCode)
        val asstActions = messageMenuActions(target, writes = true, forward = false, resources = res,
            extras = MessageExtras(rewind = true, eligibility = asstElig)) {}
        assertTrue(asstActions.any { it.label == res.getString(R.string.chat_menu_edit) && it.enabled })
        assertTrue(asstActions.any { it.label == res.getString(R.string.chat_menu_rewind) && it.enabled })

        // 2. Old hub / Assistant without capabilities.rewind -> "Edit as new", no Rewind.
        val oldAsstElig = Rewind.eligibility(assistantSession(rewind = null, editInPlace = null), u2)
        val oldActions = messageMenuActions(target, writes = true, forward = false, resources = res,
            extras = MessageExtras(rewind = true, eligibility = oldAsstElig)) {}
        assertTrue(oldActions.any { it.label == res.getString(R.string.chat_menu_edit_as_new) && it.enabled })
        assertFalse(oldActions.any { it.label == res.getString(R.string.chat_menu_edit) })
        assertFalse(oldActions.any { it.label.startsWith(res.getString(R.string.chat_menu_rewind)) })

        // 3. Before-compact message -> "Edit as new", no Rewind.
        val beforeCompact = Rewind.eligibility(assistantSession(), u2.copy(beforeCompact = true))
        val compactActions = messageMenuActions(target, writes = true, forward = false, resources = res,
            extras = MessageExtras(rewind = true, eligibility = beforeCompact)) {}
        assertTrue(compactActions.any { it.label == res.getString(R.string.chat_menu_edit_as_new) && it.enabled })
        assertFalse(compactActions.any { it.label.startsWith(res.getString(R.string.chat_menu_rewind)) })

        // 4. Working rewind-capable session -> Edit stays "Edit (Working)" disabled, never degrades to "Edit as new".
        val workingElig = Rewind.eligibility(assistantSession(state = "working"), u2)
        val workingActions = messageMenuActions(target, writes = true, forward = false, resources = res,
            extras = MessageExtras(rewind = true, eligibility = workingElig)) {}
        assertTrue(workingActions.any {
            it.label == res.getString(R.string.chat_menu_edit_blocked, res.getString(R.string.chat_rewind_block_working)) && !it.enabled
        })
        assertFalse(workingActions.any { it.label == res.getString(R.string.chat_menu_edit_as_new) })

        // 5. Read-only historical branch -> hides Edit, EditAsNew, Rewind, Context; keeps Copy, Select, Quote, Share.
        val historyActions = messageActions(target, writes = true, forward = false,
            extras = MessageExtras(rewind = true, eligibility = asstElig, viewingHistory = true))
        assertEquals(listOf(MessageAction.Copy, MessageAction.Select, MessageAction.Quote, MessageAction.Share), historyActions)
    }

    @Test fun cancelSendsZeroRequestsAndSubmitRunsRewindThenSend() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = CoroutineScope(SupervisorJob() + dispatcher)
        try {
            val actions = FakeEditActions()
            val items = sampleItems()
            var history: String? = "hist_1"
            val controller = InPlaceEditController(
                scope = scope,
                actions = { actions },
                currentSession = { assistantSession() },
                currentItems = { items },
                currentHistory = { history },
                refreshSessions = {},
                formatFailure = { it.message ?: "error" },
                formatRewindFailure = { it.hubMessage ?: it.reason.name },
                formatSendFailure = { "Send failed: $it" },
                noTextError = { "No text" },
                branchChangedError = { "Branch changed" },
                legacyClaudeDelayMillis = 0L,
                newOpId = { "op-edit-1" },
            )
            val target = MessageTarget("u2#0", "Plan a 2-day Osaka trip", user = true, editText = "Plan a 2-day Osaka trip")
            controller.begin(target, hasImages = true)
            assertNotNull(controller.active)
            assertFalse("Unchanged text must not be dirty", controller.active!!.isDirty)

            // Cancel makes zero requests.
            controller.updateDraft("Draft before cancel")
            controller.cancel()
            advanceUntilIdle()
            assertNull(controller.active)
            assertTrue(actions.rewinds.isEmpty())
            assertTrue(actions.sends.isEmpty())

            // Re-open, edit, and submit: rewind runs strictly before sendEditedMessage with expected fields.
            controller.begin(target, hasImages = true)
            controller.updateDraft("Plan a 3-day Kyoto trip")
            assertTrue(controller.active!!.isDirty)
            controller.submit()
            // Immediate optimistic collapse while Phase 1/2 are in flight.
            assertTrue(controller.active?.phase is InPlaceEditPhase.Updating)
            assertEquals(listOf("u1#0", "a1#0", "u2#0"), controller.projectActiveItems(items).map { it.id })

            advanceUntilIdle()
            assertNull(controller.active)
            assertEquals(listOf("rewind", "send"), actions.callOrder)
            val (_, rewindTarget, restore) = actions.rewinds.single()
            assertEquals(RewindRestore.Conversation, restore)
            assertEquals("u2#0", rewindTarget.targetItemId)
            assertEquals("hist_1", rewindTarget.expectedHistory)
            assertEquals(RewindReason.Edit, rewindTarget.reason)
            assertEquals(1, rewindTarget.promptsAfter)

            val sent = actions.sends.single()
            assertEquals("Plan a 3-day Kyoto trip", sent.text)
            assertEquals("op-edit-1", sent.clientMessageId)
            assertEquals("bg_1", sent.editGroupId)
            assertEquals("u2#0", sent.reuseImagesFromItemId)
            assertNull(sent.clearDraft)
        } finally {
            scope.cancel()
        }
    }

    @Test fun rewindFailureKeepsDraftAndSkipsSendWhileSendFailureRetriesSendOnly() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = CoroutineScope(SupervisorJob() + dispatcher)
        try {
            var failRewind = true
            var failSend = true
            var opCounter = 0
            val actions = FakeEditActions(
                rewindHandler = { _, target, restore ->
                    if (failRewind) throw RewindFailure(RewindFailure.Reason.Refused, "Session busy", code = "rewind_busy")
                    persona.core.contracts.api.RewindResult(target.prompt, restore.wire, branchId = "br_1", branchGroupId = "bg_1")
                },
                sendHandler = {
                    if (failSend) throw IllegalStateException("network timeout")
                },
            )
            var currentItems = sampleItems()
            var history: String? = "h1"
            val controller = InPlaceEditController(
                scope = scope,
                actions = { actions },
                currentSession = { assistantSession() },
                currentItems = { currentItems },
                currentHistory = { history },
                refreshSessions = {},
                formatFailure = { it.message ?: "error" },
                formatRewindFailure = { it.hubMessage ?: it.reason.name },
                formatSendFailure = { "Rewound, send failed: $it" },
                noTextError = { "No text" },
                branchChangedError = { "Branch changed" },
                legacyClaudeDelayMillis = 0L,
                newOpId = { "op-${++opCounter}" },
            )
            val target = MessageTarget("u2#0", "Plan a 2-day Osaka trip", user = true, editText = "Plan a 2-day Osaka trip")
            controller.begin(target, hasImages = false)
            controller.updateDraft("Plan a 3-day Kyoto trip")

            // Phase 1 fails -> keeps full draft text in Editing phase, shows reason, never sends!
            controller.submit()
            advanceUntilIdle()
            val afterRewindFail = controller.active!!
            assertEquals("Plan a 3-day Kyoto trip", afterRewindFail.draftText)
            assertEquals("Session busy", (afterRewindFail.phase as InPlaceEditPhase.Editing).error)
            assertEquals(1, actions.rewinds.size)
            assertEquals(0, actions.sends.size)

            // Phase 1 succeeds, Phase 2 fails -> enters SendFailed, preserves text, server truncates u2#0 from items.
            failRewind = false
            controller.submit()
            advanceUntilIdle()
            val afterSendFail = controller.active!!
            assertEquals("Plan a 3-day Kyoto trip", afterSendFail.draftText)
            val failedPhase = afterSendFail.phase as InPlaceEditPhase.SendFailed
            assertTrue(failedPhase.error.contains("network timeout"))
            assertEquals(2, actions.rewinds.size)
            assertEquals(1, actions.sends.size)

            // Even after the rewind push removes u2#0 from active items, detached overlay stays visible.
            currentItems = currentItems.take(2)
            assertTrue(controller.hasDetachedOverlay(currentItems))

            // Retry send -> calls ONLY sendEditedMessage (NEVER retries rewind!), reuses opId on uncertain network failure.
            failSend = false
            controller.retrySend()
            advanceUntilIdle()
            assertNull(controller.active)
            assertEquals("Rewind must NOT be retried on Retry send", 2, actions.rewinds.size)
            assertEquals(2, actions.sends.size)
            assertEquals(actions.sends[0].clientMessageId, actions.sends[1].clientMessageId)
            assertEquals("bg_1", actions.sends[1].editGroupId)
        } finally {
            scope.cancel()
        }
    }

    @Test fun branchChangeWhileEditingBlocksUntilExplicitReconfirmation() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = CoroutineScope(SupervisorJob() + dispatcher)
        try {
            val actions = FakeEditActions()
            val items = sampleItems()
            var history: String? = "h1"
            val controller = InPlaceEditController(
                scope = scope,
                actions = { actions },
                currentSession = { assistantSession() },
                currentItems = { items },
                currentHistory = { history },
                refreshSessions = {},
                formatFailure = { it.message ?: "error" },
                formatRewindFailure = { it.hubMessage ?: it.reason.name },
                formatSendFailure = { it },
                noTextError = { "No text" },
                branchChangedError = { "Conversation updated while editing" },
                legacyClaudeDelayMillis = 0L,
            )
            controller.begin(MessageTarget("u2#0", "Plan a 2-day Osaka trip", user = true), hasImages = false)
            controller.updateDraft("Updated Kyoto prompt")
            history = "h2"
            controller.onTranscriptChanged("h2", items)

            // First submit without confirm blocks and preserves draft.
            controller.submit(confirmAfterBranchChange = false)
            advanceUntilIdle()
            assertEquals(0, actions.rewinds.size)
            assertEquals("Updated Kyoto prompt", controller.active?.draftText)
            assertTrue((controller.active?.phase as InPlaceEditPhase.Editing).branchChangedWarning)

            // Explicit re-confirm sends with the fresh expectedHistory = "h2".
            controller.submit(confirmAfterBranchChange = true)
            advanceUntilIdle()
            assertEquals(1, actions.rewinds.size)
            assertEquals("h2", actions.rewinds.single().second.expectedHistory)
            assertEquals(1, actions.sends.size)
        } finally {
            scope.cancel()
        }
    }

    @Test fun inlineEditBubbleAndHistoryBranchSwitcherWorkInteractivelyInCompose() {
        val fetchedBranches = mutableListOf<String>()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val editedGroup = BranchGroup(
                groupId = "bg_trip",
                anchorItemId = "a1#0",
                currentIndex = 2,
                total = 2,
                versions = listOf(
                    BranchVersion(versionIndex = 1, branchId = "br_v1", kind = "edit", preview = "Plan Osaka", itemCount = 3, source = "hub"),
                    BranchVersion(versionIndex = 2, current = true, itemId = "u2_v2#0", preview = "Plan Kyoto"),
                ),
            )
            val activeItems = listOf(
                Item("u1#0", seq = 1, role = "user", kind = "text", text = "Hi"),
                Item("a1#0", seq = 2, role = "assistant", kind = "text", text = "Hello!"),
                Item("u2_v2#0", seq = 5, role = "user", kind = "text", text = "Plan Kyoto", branchGroup = editedGroup),
                Item("a2_v2#0", seq = 6, role = "assistant", kind = "text", text = "Kyoto plan."),
            )
            val historicalBranch = ConversationBranch(
                branchId = "br_v1",
                groupId = "bg_trip",
                anchorItemId = "a1#0",
                replacedItemId = "u2_v1#0",
                supersededByItemId = "u2_v2#0",
                versionIndex = 1,
                kind = "edit",
                source = "hub",
                readOnly = true,
                itemCount = 3,
                items = listOf(
                    Item("u2_v1#0", seq = 3, role = "user", kind = "text", text = "Plan Osaka"),
                    Item("f_old#0", seq = 4, role = "assistant", kind = "fold", fold = Fold(items = 2, tools = 2, throughSeq = 4)),
                    Item("a2_v1#0", seq = 5, role = "assistant", kind = "text", text = "Osaka plan."),
                ),
            )
            val actions = FakeEditActions()
            val editController = InPlaceEditController(
                scope = scope,
                actions = { actions },
                currentSession = { assistantSession() },
                currentItems = { activeItems },
                currentHistory = { "h2" },
                refreshSessions = {},
                formatFailure = { it.message ?: "error" },
                formatRewindFailure = { it.hubMessage ?: it.reason.name },
                formatSendFailure = { it },
                noTextError = { "No text" },
                branchChangedError = { "Changed" },
                legacyClaudeDelayMillis = 0L,
            )
            val branchController = BranchHistoryController(
                scope = scope,
                loadBranch = { id ->
                    fetchedBranches += id
                    historicalBranch
                },
                formatFailure = { it.message ?: "error" },
                currentActiveItems = { activeItems },
            )
            val composerDraft = ChatComposerState().apply { restoreMessage("Unrelated bottom draft") }

            rule.setContent {
                val view = branchController.resolve(activeItems, emptyList(), emptyList())
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    CompositionLocalProvider(
                        LocalInPlaceEdit provides editController,
                        LocalBranchHistory provides branchController,
                        LocalBranchView provides view,
                    ) {
                        Column {
                            HistoryBranchBanner(
                                banner = view.banner,
                                loading = branchController.loadingBranchId != null,
                                error = branchController.error,
                                onReturnToCurrent = branchController::returnToCurrent,
                                onRetry = branchController::retryLoad,
                            )
                            view.visibleItems.filter { it.role == "user" }.forEach { userItem ->
                                MergedUserBubble(listOf(userItem), isLatest = false)
                            }
                            if (view.composerReadOnly && view.banner != null) {
                                HistoryReadOnlyComposerBar(view.banner!!, branchController::returnToCurrent)
                            }
                        }
                    }
                }
            }
            rule.waitForIdle()

            // Active view shows 2/2 switcher and no history banner or locked composer.
            rule.onNodeWithTag("branch-switcher-bg_trip").assertIsDisplayed()
            rule.onNodeWithText("2/2").assertIsDisplayed()
            rule.onNodeWithTag("branch-history-banner").assertDoesNotExist()
            rule.onNodeWithTag("branch-readonly-composer").assertDoesNotExist()

            // Tap ‹ lazily fetches br_v1, swaps to 1/2 read-only view, shows banner and locked composer.
            rule.onNodeWithTag("branch-prev-bg_trip").performClick()
            rule.waitForIdle()
            assertEquals(listOf("br_v1"), fetchedBranches)
            rule.onNodeWithText("1/2").assertIsDisplayed()
            rule.onNodeWithText("Plan Osaka").assertIsDisplayed()
            rule.onNodeWithTag("branch-history-banner").assertIsDisplayed()
            rule.onNodeWithTag("branch-readonly-composer").assertIsDisplayed()

            // Return to current (2/2) restores active branch and unlocks composer.
            rule.onNodeWithTag("branch-return-current").performClick()
            rule.waitForIdle()
            rule.onNodeWithText("2/2").assertIsDisplayed()
            rule.onNodeWithText("Plan Kyoto").assertIsDisplayed()
            rule.onNodeWithTag("branch-history-banner").assertDoesNotExist()
            rule.onNodeWithTag("branch-readonly-composer").assertDoesNotExist()

            // Re-entering 1/2 uses cache (no second fetch).
            rule.onNodeWithTag("branch-prev-bg_trip").performClick()
            rule.waitForIdle()
            assertEquals("Cached branch must not refetch", listOf("br_v1"), fetchedBranches)
            rule.onNodeWithTag("branch-composer-return").performClick()
            rule.waitForIdle()

            // Enter in-place edit on u2_v2#0: bottom composer draft stays untouched, Send disabled until changed.
            rule.runOnUiThread {
                editController.begin(MessageTarget("u2_v2#0", "Plan Kyoto", user = true), hasImages = false)
            }
            rule.waitForIdle()
            assertEquals("Unrelated bottom draft", composerDraft.value.text)
            rule.onNodeWithTag("in-place-edit-bubble-u2_v2#0").assertIsDisplayed()
            rule.onNodeWithTag("in-place-edit-send").assertIsNotEnabled()
            rule.onNode(
                hasSetTextAction() and (hasTestTag("in-place-edit-input") or hasAnyAncestor(hasTestTag("in-place-edit-input"))),
                useUnmergedTree = true,
            ).performTextReplacement("Plan 4-day Nara trip")
            rule.waitForIdle()
            rule.onNodeWithTag("in-place-edit-send").assertIsEnabled()

            // Cancel restores original bubble with 0 requests.
            rule.onNodeWithTag("in-place-edit-cancel").performClick()
            rule.waitForIdle()
            rule.onNodeWithTag("in-place-edit-bubble-u2_v2#0").assertDoesNotExist()
            rule.onNodeWithText("Plan Kyoto").assertIsDisplayed()
            assertTrue(actions.rewinds.isEmpty())
            assertTrue(actions.sends.isEmpty())
        } finally {
            scope.cancel()
        }
    }

    @Test fun pureRewindTailDisclosureOpensDetachedTailBranchAndOldHubDoesNotCrash() {
        val tail = TailBranch(
            branchId = "br_tail",
            groupId = "bg_tail",
            anchorItemId = "a1#0",
            kind = "rewind",
            preview = "Rewound question",
            itemCount = 2,
            source = "hub",
        )
        val payload = ConversationBranch(
            branchId = "br_tail",
            groupId = "bg_tail",
            anchorItemId = "a1#0",
            replacedItemId = "u2_old#0",
            versionIndex = 1,
            kind = "rewind",
            source = "hub",
            readOnly = true,
            items = listOf(Item("u2_old#0", seq = 3, role = "user", kind = "text", text = "Rewound question")),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val active = listOf(
                Item("u1#0", seq = 1, role = "user", kind = "text", text = "Keep this"),
                Item("a1#0", seq = 2, role = "assistant", kind = "text", text = "Kept."),
            )
            val branchController = BranchHistoryController(
                scope = scope,
                loadBranch = { payload },
                formatFailure = { it.message ?: "error" },
                currentActiveItems = { active },
            )
            rule.setContent {
                val view = branchController.resolve(active, emptyList(), listOf(tail))
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                    Column {
                        HistoryBranchBanner(
                            banner = view.banner,
                            loading = branchController.loadingBranchId != null,
                            error = branchController.error,
                            onReturnToCurrent = branchController::returnToCurrent,
                            onRetry = branchController::retryLoad,
                        )
                        view.tailDisclosure?.let { disclosure ->
                            RewoundTailDisclosureRow(disclosure, loading = false, onOpen = {
                                branchController.openFirstTailBranch(listOf(tail))
                            })
                        }
                        view.visibleItems.filter { it.role == "user" }.forEach {
                            MergedUserBubble(listOf(it), isLatest = false)
                        }
                    }
                }
            }
            rule.waitForIdle()
            rule.onNodeWithTag("branch-tail-disclosure").assertIsDisplayed().performClick()
            rule.waitForIdle()
            rule.onNodeWithTag("branch-tail-disclosure").assertDoesNotExist()
            rule.onNodeWithTag("branch-history-banner").assertIsDisplayed()
            rule.onNodeWithText("Rewound question").assertIsDisplayed()

            // Old hub snapshot (empty tailBranches, null branchGroup, null capabilities) resolves cleanly.
            val oldView = branchController.apply { returnToCurrent() }.resolve(
                listOf(Item("u1#0", seq = 1, role = "user", kind = "text", text = "Legacy")),
                emptyList(),
                emptyList(),
            )
            assertFalse(oldView.viewingHistory)
            assertNull(oldView.tailDisclosure)
            assertTrue(oldView.switchers.isEmpty())
        } finally {
            scope.cancel()
        }
    }
}
