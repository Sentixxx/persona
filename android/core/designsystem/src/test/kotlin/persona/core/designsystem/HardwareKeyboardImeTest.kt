package persona.core.designsystem

import android.content.res.Configuration
import android.view.InputDevice
import android.view.KeyEvent as AndroidKeyEvent
import android.view.View
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performKeyInput
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.designsystem.icons.PhIcons

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class HardwareKeyboardImeTest {
    @get:Rule val rule = createComposeRule()

    @After fun resetHardwareTracker() {
        HardwareKeyboardActivity.clear()
    }

    @Test fun configurationDetectsExposedOrQwertyHardwareKeyboardOnly() {
        assertTrue(hasHardwareKeyboardConfiguration(Configuration.HARDKEYBOARDHIDDEN_NO, Configuration.KEYBOARD_NOKEYS))
        assertTrue(hasHardwareKeyboardConfiguration(Configuration.HARDKEYBOARDHIDDEN_YES, Configuration.KEYBOARD_QWERTY))
        assertTrue(hasHardwareKeyboardConfiguration(Configuration.HARDKEYBOARDHIDDEN_UNDEFINED, Configuration.KEYBOARD_12KEY))
        assertFalse(hasHardwareKeyboardConfiguration(Configuration.HARDKEYBOARDHIDDEN_YES, Configuration.KEYBOARD_NOKEYS))
        assertFalse(hasHardwareKeyboardConfiguration(Configuration.HARDKEYBOARDHIDDEN_UNDEFINED, Configuration.KEYBOARD_UNDEFINED))
    }

    @Test fun alphabeticInputDeviceFilterAcceptsPhysicalKeyboardsAndRejectsNonTypingDevices() {
        assertTrue(
            isPhysicalAlphabeticKeyboard(
                isVirtual = false,
                isEnabled = true,
                keyboardType = InputDevice.KEYBOARD_TYPE_ALPHABETIC,
                sources = InputDevice.SOURCE_KEYBOARD or InputDevice.SOURCE_MOUSE,
            ),
        )
        assertFalse(
            isPhysicalAlphabeticKeyboard(
                isVirtual = true,
                isEnabled = true,
                keyboardType = InputDevice.KEYBOARD_TYPE_ALPHABETIC,
                sources = InputDevice.SOURCE_KEYBOARD,
            ),
        )
        assertFalse(
            isPhysicalAlphabeticKeyboard(
                isVirtual = false,
                isEnabled = false,
                keyboardType = InputDevice.KEYBOARD_TYPE_ALPHABETIC,
                sources = InputDevice.SOURCE_KEYBOARD,
            ),
        )
        assertFalse(
            isPhysicalAlphabeticKeyboard(
                isVirtual = false,
                isEnabled = true,
                keyboardType = InputDevice.KEYBOARD_TYPE_NON_ALPHABETIC,
                sources = InputDevice.SOURCE_KEYBOARD,
            ),
        )
        assertFalse(
            isPhysicalAlphabeticKeyboard(
                isVirtual = false,
                isEnabled = true,
                keyboardType = InputDevice.KEYBOARD_TYPE_NONE,
                sources = InputDevice.SOURCE_MOUSE,
            ),
        )
    }

    @Test fun physicalKeyEventClassifierRejectsSoftVirtualAndSystemKeys() {
        assertTrue(isPhysicalHardwareKeyEvent(AndroidKeyEvent.ACTION_DOWN, deviceId = 7, flags = 0, keyCode = AndroidKeyEvent.KEYCODE_A))
        assertTrue(isPhysicalHardwareKeyEvent(AndroidKeyEvent.ACTION_DOWN, deviceId = 0, flags = 0, keyCode = AndroidKeyEvent.KEYCODE_A))
        assertTrue(isPhysicalHardwareKeyEvent(AndroidKeyEvent.ACTION_DOWN, deviceId = 7, flags = 0, keyCode = AndroidKeyEvent.KEYCODE_ENTER))
        assertFalse(isPhysicalHardwareKeyEvent(AndroidKeyEvent.ACTION_UP, deviceId = 7, flags = 0, keyCode = AndroidKeyEvent.KEYCODE_A))
        assertFalse(
            isPhysicalHardwareKeyEvent(
                action = AndroidKeyEvent.ACTION_DOWN,
                deviceId = 7,
                flags = AndroidKeyEvent.FLAG_SOFT_KEYBOARD,
                keyCode = AndroidKeyEvent.KEYCODE_A,
            ),
        )
        assertFalse(isPhysicalHardwareKeyEvent(AndroidKeyEvent.ACTION_DOWN, deviceId = -1, flags = 0, keyCode = AndroidKeyEvent.KEYCODE_A))
        assertFalse(
            isPhysicalHardwareKeyEvent(
                action = AndroidKeyEvent.ACTION_DOWN,
                deviceId = 7,
                flags = 0,
                keyCode = AndroidKeyEvent.KEYCODE_A,
                isVirtualDevice = true,
            ),
        )
        for (systemKey in listOf(
            AndroidKeyEvent.KEYCODE_BACK,
            AndroidKeyEvent.KEYCODE_HOME,
            AndroidKeyEvent.KEYCODE_VOLUME_UP,
            AndroidKeyEvent.KEYCODE_VOLUME_DOWN,
            AndroidKeyEvent.KEYCODE_POWER,
        )) {
            assertFalse("system key $systemKey must not trigger hardware keyboard layout",
                isPhysicalHardwareKeyEvent(AndroidKeyEvent.ACTION_DOWN, deviceId = 7, flags = 0, keyCode = systemKey))
        }
    }

    @Test fun netSoftKeyboardHeightSubtractsNavigationBarAcrossDensities() {
        for (density in listOf(1f, 2f, 3f)) {
            val navPx = (48f * density).toInt()
            // 0dp, 48dp nav-only, and 48dp nav + 70dp floating WeType candidate bar all stay below 120dp net.
            assertFalse("density=$density ime=0", isSoftKeyboardOpen(0, navPx, density))
            assertFalse("density=$density ime=nav(48dp)", isSoftKeyboardOpen(navPx, navPx, density))
            assertFalse("density=$density ime=nav+70dp floating bar",
                isSoftKeyboardOpen((118f * density).toInt(), navPx, density))
            assertFalse("density=$density ime=nav+119dp",
                isSoftKeyboardOpen((167f * density).toInt(), navPx, density))
            // 48dp nav + 120dp and 48dp nav + 260dp full soft keyboard are open (>= 120dp net).
            assertTrue("density=$density ime=nav+120dp threshold",
                isSoftKeyboardOpen((168f * density).toInt(), navPx, density))
            assertTrue("density=$density ime=nav+260dp full soft keyboard",
                isSoftKeyboardOpen((308f * density).toInt(), navPx, density))
        }
    }

    @Test fun multiSourceSignalCombinesConfigInputManagerPhysicalKeyAndNetImeHeight() {
        var hardHidden by mutableStateOf(Configuration.HARDKEYBOARDHIDDEN_YES)
        var keyboard by mutableStateOf(Configuration.KEYBOARD_NOKEYS)
        var inputManagerKeyboard by mutableStateOf(false)
        var imeBottomPx by mutableStateOf(96) // 48dp nav + 48dp floating bar at mdpi (density = 1f)
        var signal = false

        rule.setContent {
            val config = Configuration(LocalConfiguration.current).apply {
                this.hardKeyboardHidden = hardHidden
                this.keyboard = keyboard
            }
            CompositionLocalProvider(LocalConfiguration provides config) {
                signal = isHardwareKeyboardFloatingIme(
                    connectedAlphabeticKeyboard = inputManagerKeyboard,
                    imeBottomPx = imeBottomPx,
                    navigationBarBottomPx = 48,
                    density = 1f,
                )
            }
        }

        // Touch-only: all 3 sources false -> false.
        rule.runOnIdle { assertFalse(signal) }

        // Fold 6 + Bluetooth keyboard: hardKeyboardHidden stays YES, but keyboard == QWERTY and net IME is 48dp < 120dp -> true.
        rule.runOnIdle { keyboard = Configuration.KEYBOARD_QWERTY }
        rule.runOnIdle { assertTrue("Fold 6 QWERTY + floating bar (net 48dp < 120dp) must return true", signal) }

        // Full soft keyboard opens (net 260dp >= 120dp) -> false.
        rule.runOnIdle { imeBottomPx = 308 }
        rule.runOnIdle { assertFalse("full soft keyboard open must return false", signal) }

        // Soft keyboard closes back to floating bar (net 48dp), Configuration clears, InputManager detects keyboard -> true.
        rule.runOnIdle {
            keyboard = Configuration.KEYBOARD_NOKEYS
            imeBottomPx = 96
            inputManagerKeyboard = true
        }
        rule.runOnIdle { assertTrue("InputManager alphabetic keyboard must return true", signal) }

        // InputManager clears, physical key event fallback activates -> true.
        rule.runOnIdle {
            inputManagerKeyboard = false
            HardwareKeyboardActivity.recordPhysicalKey()
        }
        rule.runOnIdle { assertTrue("physical key fallback must return true", signal) }

        // Full soft keyboard opens -> clears physical key fallback latch.
        rule.runOnIdle { imeBottomPx = 300 }
        rule.runOnIdle {
            assertFalse(signal)
            assertFalse("opening full soft keyboard clears physical key fallback latch", HardwareKeyboardActivity.observed)
        }
    }

    @Test fun physicalKeyEventInComposerFrameMovesToolbarAboveFieldWithoutDisposingField() {
        var value by mutableStateOf(TextFieldValue("hello"))
        var expanded by mutableStateOf(true)
        var disposals = 0
        var hostView: View? = null
        rule.setContent {
            hostView = LocalView.current
            val config = Configuration(LocalConfiguration.current).apply {
                hardKeyboardHidden = Configuration.HARDKEYBOARDHIDDEN_YES
                keyboard = Configuration.KEYBOARD_NOKEYS
            }
            CompositionLocalProvider(LocalConfiguration provides config) {
                PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                    ComposerFrame(
                        modifier = Modifier.width(360.dp).testTag("frame"),
                        expanded = expanded,
                        leading = { JIconButton(PhIcons.Plus, "Add", {}, Modifier.testTag("add")) },
                        trailing = { SendButton({}, Modifier.testTag("send")) },
                    ) {
                        DisposableEffect(Unit) { onDispose { disposals++ } }
                        BasicTextField(
                            value = value,
                            onValueChange = { value = it },
                            modifier = Modifier.fillMaxWidth().testTag("field"),
                            textStyle = PersonaTheme.type.body.copy(color = PersonaTheme.palette.ink),
                        )
                    }
                }
            }
        }

        // Initially no hardware keyboard is detected -> toolbar sits below field.
        rule.onNodeWithTag("field").performClick()
        val beforeField = rule.onNodeWithTag("field").getUnclippedBoundsInRoot()
        val beforeAdd = rule.onNodeWithTag("add").getUnclippedBoundsInRoot()
        assertTrue("before physical key, field sits above bottom toolbar", beforeField.bottom <= beforeAdd.top + 0.5.dp)

        // Synthetic key events (deviceId=-1 from performKeyInput) must NOT false-trigger physical keyboard mode.
        rule.onNodeWithTag("field").performKeyInput { keyDown(Key.A) }
        assertFalse("synthetic test key (deviceId=-1) must not trigger physical keyboard latch", HardwareKeyboardActivity.observed)

        // Deliver a genuine physical native KeyEvent (deviceId=7, non-soft) directly to the Compose host view.
        val physicalDown = AndroidKeyEvent(0L, 0L, AndroidKeyEvent.ACTION_DOWN, AndroidKeyEvent.KEYCODE_A, 0, 0, 7, 0)
        rule.runOnUiThread {
            checkNotNull(hostView).dispatchKeyEvent(physicalDown)
        }
        rule.waitForIdle()
        assertTrue("ComposerFrame preview key observer must record physical keyboard activity", HardwareKeyboardActivity.observed)

        val afterFrame = rule.onNodeWithTag("frame").getUnclippedBoundsInRoot()
        val afterField = rule.onNodeWithTag("field").getUnclippedBoundsInRoot()
        val afterAdd = rule.onNodeWithTag("add").getUnclippedBoundsInRoot()
        assertTrue("after physical key fallback, toolbar moves above field", afterAdd.bottom <= afterField.top + 0.5.dp)
        assertTrue("field bottom stays <= 14dp from frame bottom (${afterFrame.bottom - afterField.bottom})",
            afterFrame.bottom - afterField.bottom <= 14.dp)
        assertEquals("field must not be disposed on fallback transition", 0, disposals)

        // Losing focus when no external keyboard is connected resets the physical-key fallback latch.
        rule.runOnIdle { expanded = false }
        rule.waitForIdle()
        assertFalse("unfocusing with no connected hardware keyboard clears physical-key latch", HardwareKeyboardActivity.observed)
    }
}
