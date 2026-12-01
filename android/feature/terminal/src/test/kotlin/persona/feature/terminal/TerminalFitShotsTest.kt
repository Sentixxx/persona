package persona.feature.terminal

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.designsystem.*
import java.io.File

/**
 * An Orca terminal fitted to the phone (#19324): "Controlling" and the phone's grid under the title while the screen is
 * read at that size, in each style, light and dark. Written as PNGs to `build/i18n-shots/` (or `-Dpersona.shots=<dir>`).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class TerminalFitShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/i18n-shots").also { it.mkdirs() }

    /** A hub that fits the terminal (no stream comes) and a screen read at the phone's width. */
    private class Fitting : TerminalTransport {
        override val connection = MutableStateFlow(ConnectionState.Online)
        override val features = MutableStateFlow(setOf("terminal_stream", "terminal_control", "terminal_fit"))
        override val events = MutableSharedFlow<ServerEvent>(replay = 1)
        override fun subscribe(key: SessionKey, epoch: String?, after: Int, size: TerminalSize?, takeover: Boolean) = true
        var asked = false
        override fun subscribeFit(key: SessionKey, epoch: String?, after: Int, size: TerminalSize, takeover: Boolean): Boolean {
            asked = true
            return true
        }
        override fun unsubscribe(key: SessionKey) = Unit
        override fun input(key: SessionKey, text: String, size: TerminalSize?, scroll: Int, at: TerminalCellPosition?, click: TerminalCellPosition?) = false
        override suspend fun screen(key: SessionKey) = TerminalScreen(
            "✻ Thinking…\n\n  Read src/login.ts\n  Edit src/login.ts (+4 −1)\n\n╭────────────────────────────────╮\n│ > fix the redirect after login │\n╰────────────────────────────────╯\n  ? for shortcuts")
        override suspend fun keys(key: SessionKey, keys: List<String>, text: String) = Unit
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun fittedInEveryStyle() {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        val transport = Fitting()
        val model = TerminalViewModel(SessionKey("lab", "s1"), transport)
        model.grid(TerminalSize(44, 30))
        rule.mainClock.autoAdvance = false
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                Box(Modifier.width(400.dp).height(800.dp).background(PersonaTheme.palette.background)) {
                    TerminalScreen(model, onBack = {}, sessionTitle = "Fix the login flow")
                }
            }
        }
        fun settle() { repeat(8) { rule.mainClock.advanceTimeBy(250); Thread.sleep(20) }; rule.mainClock.advanceTimeByFrame() }
        settle()
        check(transport.asked) { "the page did not ask for the fit" }
        // The hub's answer: the computer decides the size it gives (Orca keeps a fit within its bounds), 44 × 30 here.
        check(transport.events.tryEmit(TerminalControlEvent("lab", "s1", "fitted", 44, 30)))
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s; dark = d
            settle()
            rule.onNodeWithText("Controlling").assertExists()
            rule.onNodeWithText("Phone 44×30").assertExists()
            val bitmap = rule.onRoot().captureToImage().asAndroidBitmap()
            File(out(), "terminal-fitted-en-${s.key}-${if (d) "dark" else "light"}.png").outputStream()
                .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }
}
