package persona.feature.inbox

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.ZoneId
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxEntry
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.JToastHost
import persona.core.designsystem.JToastState
import persona.core.designsystem.LocalToastDock
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ToastDockState
import persona.core.designsystem.ToastTopBarClearance
import persona.core.domain.inbox.InboxItem
import persona.core.inbox.InboxDoneCursor
import persona.core.inbox.InboxDonePage
import persona.core.inbox.InboxPreferences
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxSnapshot
import persona.core.inbox.LarkConversation
import persona.core.inbox.LarkPart
import persona.core.inbox.ReplyDraft
import persona.core.inbox.ReplyRequest
import persona.core.inbox.ReplyTarget
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w800dp-h900dp-mdpi")
class InboxToastDockTest {
    @get:Rule val rule = createComposeRule()

    private class Repo : InboxRepository {
        override val entries = MutableStateFlow(emptyList<InboxEntry>())
        override val snapshot = MutableStateFlow(InboxSnapshot(records = listOf(
            InboxRecord(
                InboxItem("lark:1", account = "feishu", kind = "dm", title = "Budget sign-off", sender = "Example Person",
                    preview = "A short note.", tier = "action", updatedAt = "2026-11-30T10:00:00Z", version = "v1"),
                source = "lark", sourceLabel = "Lark",
            ),
        )))
        override val connectionState = flowOf(ConnectionState.Online)
        override val preferences = MutableStateFlow(InboxPreferences())
        override suspend fun savePreferences(value: InboxPreferences) = Unit
        override suspend fun refresh() = Unit
        override fun conversation(feedId: String, startPosition: Long?) = flowOf(LarkConversation())
        override suspend fun loadOlder(feedId: String) = Unit
        override suspend fun refreshConversation(feedId: String) = Unit
        override suspend fun setDone(itemId: String, done: Boolean) = Unit
        override suspend fun doneHistory(manager: String?, cursor: InboxDoneCursor?) = InboxDonePage()
        override suspend fun doneDays(manager: String?, zone: ZoneId) = null
        override suspend fun readDraft(target: ReplyTarget): ReplyDraft? = null
        override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) = Unit
        override suspend fun reply(target: ReplyTarget, request: ReplyRequest) = Unit
        override suspend fun downloadFile(file: LarkPart.File): String = error("not used")
    }

    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    @Test fun visibleInboxRegistersItsOwnColumnForTheSharedToastHost() {
        val state = JToastState()
        val dock = ToastDockState()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalToastDock provides dock, LocalInboxListVisible provides true) {
                    Box(Modifier.size(800.dp, 900.dp).background(PersonaTheme.palette.background).testTag("scene")) {
                        Box(Modifier.align(Alignment.TopStart).width(360.dp).fillMaxHeight().testTag("list-column")) {
                            InboxScreen(Repo(), navigator)
                        }
                        JToastHost(
                            state,
                            Modifier.align(Alignment.TopCenter).statusBarsPadding().padding(top = ToastTopBarClearance),
                            dock,
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.runOnIdle { state.show(FeedbackNotice("Marked 1 item as done")) }
        rule.waitForIdle()

        val column = rule.onNodeWithTag("list-column").getBoundsInRoot()
        val choice = rule.onNode(
            hasText("Needs you") and SemanticsMatcher.keyIsDefined(SemanticsProperties.Selected),
        ).getBoundsInRoot()
        val toast = rule.onNodeWithTag("toast").getBoundsInRoot()
        assertTrue("toast must clear the section bar: toast=$toast choice=$choice", toast.top > choice.bottom)
        assertTrue("toast must stay over the list column: toast=$toast column=$column",
            toast.left >= column.left && toast.right <= column.right)
        assertTrue("toast must stay at the list bottom: toast=$toast column=$column", toast.bottom <= column.bottom)
    }

    @Test fun inboxWithoutShellVisibilityDoesNotClaimTheSharedDock() {
        val dock = ToastDockState()
        val foregroundBounds = Rect(0f, 0f, 200f, 900f)
        dock.update(Any(), visible = true, bounds = foregroundBounds)
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalToastDock provides dock) {
                    Box(Modifier.size(800.dp, 900.dp)) {
                        InboxScreen(Repo(), navigator)
                    }
                }
            }
        }
        rule.waitForIdle()

        assertTrue("an Inbox without shell visibility must not displace the foreground dock: ${dock.bounds}",
            dock.bounds == foregroundBounds)
    }

    @Test fun capturesBottomDockAcrossStylesAndThemes() {
        val state = JToastState()
        val dock = ToastDockState()
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var tablet by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalToastDock provides dock, LocalInboxListVisible provides true) {
                    val width = if (tablet) 800.dp else 400.dp
                    val listWidth = if (tablet) 360.dp else width
                    Box(Modifier.size(width, 900.dp).background(PersonaTheme.palette.background).testTag("scene")) {
                        Box(Modifier.align(Alignment.TopStart).width(listWidth).fillMaxHeight().testTag("list-column")) {
                            InboxScreen(Repo(), navigator)
                        }
                        JToastHost(
                            state,
                            Modifier.align(Alignment.TopCenter).statusBarsPadding().padding(top = ToastTopBarClearance),
                            dock,
                        )
                    }
                }
            }
        }
        val out = File(System.getProperty("persona.shots") ?: "build/inbox-toast-dock-shots").also { it.mkdirs() }
        for (isTablet in listOf(false, true)) for (currentStyle in AppStyle.entries) for (isDark in listOf(false, true)) {
            rule.runOnIdle {
                tablet = isTablet
                style = currentStyle
                dark = isDark
                state.show(FeedbackNotice("Marked 1 item as done", FeedbackAction("Undo") {}))
            }
            rule.waitForIdle()
            val column = rule.onNodeWithTag("list-column").getBoundsInRoot()
            val toast = rule.onNodeWithTag("toast").getBoundsInRoot()
            assertTrue("column bounds for tablet=$isTablet style=$currentStyle dark=$isDark: $toast / $column",
                toast.left >= column.left && toast.right <= column.right && toast.bottom <= column.bottom)
            val name = "${if (isTablet) "tablet" else "phone"}-${currentStyle.key}-${if (isDark) "dark" else "light"}"
            val bitmap = rule.onNodeWithTag("scene").captureToImage().asAndroidBitmap()
            File(out, "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }
}
