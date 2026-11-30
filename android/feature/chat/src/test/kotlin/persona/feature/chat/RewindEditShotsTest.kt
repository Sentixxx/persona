package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.BranchGroup
import persona.core.contracts.BranchVersion
import persona.core.contracts.ConversationBranch
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.TailBranch
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.rewind.BranchBanner
import persona.core.domain.rewind.BranchSwitcher
import persona.core.domain.rewind.BranchViewState
import persona.core.domain.rewind.TailDisclosure

/**
 * Visual verification screenshots across all 3 AppStyles (Glass, Brief, Board) × Light & Dark (#18238).
 * Writes PNGs to `-Dpersona.shots=<dir>` (default `build/rewind-edit-shots/`, never committed to git).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-xhdpi")
class RewindEditShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun outDir(): File = File(System.getProperty("persona.shots") ?: "build/rewind-edit-shots").also { it.mkdirs() }

    private fun rowActions(menu: MessageMenuState) = ChatRowActions(
        session = SessionKey("m1", "conv-main"),
        fullText = { it.text.orEmpty() },
        openPath = null,
        photos = null,
        pictures = { emptyList() },
        openImages = { _, _ -> },
        menu = menu,
        retryLineId = null,
        onRetry = {},
    )

    @Test fun captureInPlaceEditAndHistoryBranchesAcrossAllThreeStylesLightAndDark() {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val menu = MessageMenuState().apply {
                quote = {}
                edit = {}
            }
            val group = BranchGroup(
                groupId = "bg_trip",
                anchorItemId = "a1#0",
                currentIndex = 2,
                total = 2,
                versions = listOf(
                    BranchVersion(versionIndex = 1, branchId = "br_v1", kind = "edit", preview = "帮我规划两天大阪行程"),
                    BranchVersion(versionIndex = 2, current = true, itemId = "u2_v2#0", preview = "帮我规划三天京都行程"),
                ),
            )
            val activeItem = Item("u2_v2#0", seq = 5, role = "user", kind = "text", text = "帮我规划三天京都行程，偏重安静的寺庙和咖啡馆", ts = "2026-11-30T10:12:00Z", branchGroup = group)
            val activeReply = Item("a2_v2#0", seq = 6, role = "assistant", kind = "text", text = "好的，这是三天京都慢游路线：\n\n1. 第一天：哲学之道与南禅寺周边。\n2. 第二天：岚山清早漫步与嵯峨野。", ts = "2026-11-30T10:12:30Z")
            val historyItem = Item("u2_v1#0", seq = 3, role = "user", kind = "text", text = "帮我规划两天大阪行程", ts = "2026-11-30T10:05:00Z")
            val historyReply = Item("a2_v1#0", seq = 4, role = "assistant", kind = "text", text = "好的，两天大阪可以安排心斋桥、大阪城和道顿堀美食。", ts = "2026-11-30T10:05:25Z")

            val branchController = BranchHistoryController(
                scope = scope,
                loadBranch = { ConversationBranch(branchId = "br_v1", groupId = "bg_trip", items = listOf(historyItem, historyReply)) },
                formatFailure = { it.message.orEmpty() },
                currentActiveItems = { listOf(activeItem, activeReply) },
            )
            val activeView = BranchViewState(
                viewingHistory = false,
                composerReadOnly = false,
                banner = null,
                visibleItems = listOf(activeItem, activeReply),
                visibleFeed = emptyList(),
                switchers = mapOf(
                    "u2_v2#0" to BranchSwitcher("bg_trip", currentIndex = 2, total = 2, canPrev = true, canNext = false),
                ),
                tailDisclosure = TailDisclosure(count = 1, branchIds = listOf("br_tail")),
            )
            val historyView = BranchViewState(
                viewingHistory = true,
                composerReadOnly = true,
                banner = BranchBanner(versionIndex = 1, total = 2, returnVersionIndex = 2),
                visibleItems = listOf(historyItem, historyReply),
                visibleFeed = emptyList(),
                switchers = mapOf(
                    "u2_v1#0" to BranchSwitcher("bg_trip", currentIndex = 1, total = 2, canPrev = false, canNext = true),
                ),
                tailDisclosure = null,
            )
            val editingSession = InPlaceEditSession(
                itemId = "u2_edit#0",
                originalText = "帮我规划两天大阪行程",
                draftText = "帮我规划三天京都行程，顺便推荐两家安静的手冲咖啡馆",
                hasImages = true,
                startedHistory = "h1",
                laterTurns = 2,
                hasItemsAfter = true,
                assistant = true,
                phase = InPlaceEditPhase.Editing(),
            )

            var style by mutableStateOf(AppStyle.Glass)
            var dark by mutableStateOf(false)
            var scene by mutableStateOf(0)

            rule.setContent {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                    val currentView = if (scene == 1) historyView else activeView
                    CompositionLocalProvider(
                        LocalChatRowActions provides rowActions(menu),
                        LocalBranchHistory provides branchController,
                        LocalBranchView provides currentView,
                    ) {
                        Column(
                            Modifier
                                .testTag("shot")
                                .width(400.dp)
                                .background(PersonaTheme.palette.background)
                                .padding(Tokens.Space.l),
                            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                        ) {
                            when (scene) {
                                0 -> {
                                    // Scene 0: In-place edit bubble + Phase 2 send-failed retry state.
                                    InPlaceEditBubble(
                                        session = editingSession,
                                        onDraftChange = {},
                                        onCancel = {},
                                        onSubmit = {},
                                    )
                                    InPlaceEditSendFailedBubble(
                                        text = "改成三天京都行程",
                                        error = "对话已回退，但发送失败：网络连接已中断",
                                        onRetrySend = {},
                                        onDismiss = {},
                                    )
                                }
                                1 -> {
                                    // Scene 1: Read-only historical branch (banner, ‹ 1/2 › pill, reply, locked composer).
                                    HistoryBranchBanner(
                                        banner = historyView.banner,
                                        loading = false,
                                        error = null,
                                        onReturnToCurrent = {},
                                        onRetry = {},
                                    )
                                    MergedUserBubble(listOf(historyItem), isLatest = false)
                                    MessageContent(historyReply, user = false, boxed = true)
                                    Spacer(Modifier.height(Tokens.Space.s))
                                    HistoryReadOnlyComposerBar(historyView.banner!!, onReturnToCurrent = {})
                                }
                                else -> {
                                    // Scene 2: Active branch with ‹ 2/2 › switcher beside action bar + tail disclosure.
                                    MergedUserBubble(listOf(activeItem), isLatest = true)
                                    MessageContent(activeReply, user = false, boxed = true)
                                    RewoundTailDisclosureRow(
                                        disclosure = TailDisclosure(1, listOf("br_tail")),
                                        loading = false,
                                        onOpen = {},
                                    )
                                }
                            }
                        }
                    }
                }
            }

            val scenes = listOf("inplace-edit", "branch-history", "active-switcher")
            for ((sceneIndex, sceneName) in scenes.withIndex()) {
                for (s in AppStyle.entries) {
                    for (d in listOf(false, true)) {
                        rule.runOnUiThread {
                            scene = sceneIndex
                            style = s
                            dark = d
                        }
                        rule.waitForIdle()
                        val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                        val file = File(outDir(), "$sceneName-${s.name.lowercase()}-${if (d) "dark" else "light"}.png")
                        file.outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
                        assertTrue("Screenshot written: ${file.name}", file.length() > 0L)
                    }
                }
            }
        } finally {
            scope.cancel()
        }
    }
}
