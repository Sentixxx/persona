package persona.core.designsystem

import android.view.View
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.core.graphics.Insets
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-mdpi")
class ToastDockTest {
    @get:Rule val rule = createComposeRule()

    private val state = JToastState()
    private val dock = ToastDockState()
    private val owner = Any()
    private lateinit var composeView: View

    private fun showHost() {
        rule.setContent {
            composeView = LocalView.current
            PersonaTheme(reduceMotion = true) {
                Box(Modifier.size(400.dp, 900.dp).testTag("scene")) {
                    JToastHost(
                        state,
                        Modifier.align(Alignment.TopCenter).statusBarsPadding().padding(top = ToastTopBarClearance),
                        dock,
                    )
                }
            }
        }
    }

    @Test fun activeDockPlacesToastAtBottomOfItsColumn() {
        showHost()
        rule.runOnIdle {
            dock.update(owner, visible = true, bounds = Rect(0f, 0f, 400f, 900f))
            state.show(FeedbackNotice("Marked 1 item as done"))
        }
        rule.waitForIdle()

        val scene = rule.onNodeWithTag("scene").getBoundsInRoot()
        val toast = rule.onNodeWithTag("toast").getBoundsInRoot()
        assertTrue("toast must be below the list's upper controls: $toast", toast.top > (scene.top + scene.bottom) / 2)
        assertTrue("toast must stay inside its column: $toast", toast.bottom <= scene.bottom)
    }

    @Test fun bottomPlacementStaysUntilThatNoticeGoes() {
        showHost()
        val bounds = Rect(0f, 0f, 400f, 900f)
        rule.runOnIdle {
            dock.update(owner, visible = true, bounds = bounds)
            state.show(FeedbackNotice("Marked 1 item as done"))
        }
        rule.waitForIdle()
        val middle = (rule.onNodeWithTag("scene").getBoundsInRoot().let { it.top + it.bottom }) / 2
        assertTrue(rule.onNodeWithTag("toast").getBoundsInRoot().top > middle)

        rule.runOnIdle { dock.update(owner, visible = false, bounds = bounds) }
        rule.waitForIdle()
        val kept = rule.onNodeWithTag("toast").getBoundsInRoot()
        assertTrue("a bottom toast must not jump to the top when an item opens: $kept", kept.top > middle)

        rule.runOnIdle { state.show(FeedbackNotice("Connection restored")) }
        rule.waitForIdle()
        val elsewhere = rule.onNodeWithTag("toast").getBoundsInRoot()
        assertTrue("a new notice outside the list keeps the top host: $elsewhere", elsewhere.bottom < middle)

        rule.runOnIdle { dock.update(owner, visible = true, bounds = bounds) }
        rule.waitForIdle()
        val returned = rule.onNodeWithTag("toast").getBoundsInRoot()
        assertTrue("the current toast follows the list when it comes back: $returned", returned.top > middle)
    }

    @Test fun dockedToastStaysAboveNavigationAndKeyboard() {
        showHost()
        rule.runOnIdle {
            dock.update(owner, visible = true, bounds = Rect(0f, 0f, 400f, 900f))
            state.show(FeedbackNotice("Marked 1 item as done"))
        }
        fun apply(navigation: Int, keyboard: Int) {
            val insets = WindowInsetsCompat.Builder()
                .setInsets(WindowInsetsCompat.Type.navigationBars(), Insets.of(0, 0, 0, navigation))
                .setInsets(WindowInsetsCompat.Type.ime(), Insets.of(0, 0, 0, keyboard))
                .setVisible(WindowInsetsCompat.Type.ime(), keyboard > 0)
                .build()
            rule.runOnIdle { ViewCompat.dispatchApplyWindowInsets(composeView, insets) }
            rule.waitForIdle()
            val scene = rule.onNodeWithTag("scene").getBoundsInRoot()
            val toast = rule.onNodeWithTag("toast").getBoundsInRoot()
            val expected = scene.bottom - maxOf(navigation, keyboard).dp - Tokens.Space.m
            assertEquals("bottom above navigation=$navigation keyboard=$keyboard", expected.value, toast.bottom.value, 0.5f)
        }
        apply(navigation = 48, keyboard = 0)
        apply(navigation = 48, keyboard = 300)
        apply(navigation = 48, keyboard = 0)
    }
}
