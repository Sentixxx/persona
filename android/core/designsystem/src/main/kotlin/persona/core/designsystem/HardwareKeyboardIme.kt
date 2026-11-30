package persona.core.designsystem

import android.content.res.Configuration
import android.hardware.input.InputManager
import android.os.Handler
import android.os.Looper
import android.view.InputDevice
import android.view.KeyEvent as AndroidKeyEvent
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.ime
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity

/**
 * Overrides external-keyboard floating-IME detection in tests; null reads [LocalConfiguration], [InputManager],
 * physical key activity, and [WindowInsets.ime] / [WindowInsets.navigationBars].
 */
val LocalHardwareKeyboardFloatingIme = compositionLocalOf<Boolean?> { null }

/**
 * Net IME bottom height (after subtracting system navigation bars) at or above which a full on-screen software
 * keyboard is considered open. Floating candidate bars (e.g. WeType in hardware-keyboard mode) stay well below this.
 */
internal const val SOFT_KEYBOARD_MIN_HEIGHT_DP = 120f

internal fun netSoftKeyboardHeightDp(
    imeBottomPx: Int,
    navigationBarBottomPx: Int,
    density: Float,
): Float {
    if (density <= 0f) return 0f
    return (imeBottomPx - navigationBarBottomPx).coerceAtLeast(0) / density
}

internal fun isSoftKeyboardOpen(
    imeBottomPx: Int,
    navigationBarBottomPx: Int,
    density: Float,
): Boolean = netSoftKeyboardHeightDp(imeBottomPx, navigationBarBottomPx, density) >= SOFT_KEYBOARD_MIN_HEIGHT_DP

/**
 * Configuration-based hardware keyboard signal: matches either an exposed hard keyboard (`HARDKEYBOARDHIDDEN_NO`)
 * or a configured physical keyboard (`KEYBOARD_QWERTY` / `KEYBOARD_12KEY`) on OEMs (such as Samsung One UI foldables)
 * that keep `hardKeyboardHidden` at `YES` or `UNDEFINED` with Bluetooth keyboards.
 */
internal fun hasHardwareKeyboardConfiguration(
    hardKeyboardHidden: Int,
    keyboard: Int,
): Boolean = hardKeyboardHidden == Configuration.HARDKEYBOARDHIDDEN_NO ||
    (keyboard != Configuration.KEYBOARD_NOKEYS && keyboard != Configuration.KEYBOARD_UNDEFINED)

/**
 * True when an [InputDevice] represents a connected, enabled, non-virtual alphabetic keyboard (filtering out
 * virtual keyboards, touchscreens, mice, and non-alphabetic power/volume key devices).
 */
internal fun isPhysicalAlphabeticKeyboard(
    isVirtual: Boolean,
    isEnabled: Boolean,
    keyboardType: Int,
    sources: Int,
): Boolean = !isVirtual &&
    isEnabled &&
    keyboardType == InputDevice.KEYBOARD_TYPE_ALPHABETIC &&
    (sources and InputDevice.SOURCE_KEYBOARD) == InputDevice.SOURCE_KEYBOARD

internal fun hasConnectedAlphabeticKeyboard(inputManager: InputManager?): Boolean {
    if (inputManager == null) return false
    return runCatching {
        inputManager.inputDeviceIds.any { id ->
            val device = inputManager.getInputDevice(id) ?: return@any false
            isPhysicalAlphabeticKeyboard(
                isVirtual = device.isVirtual,
                isEnabled = device.isEnabled,
                keyboardType = device.keyboardType,
                sources = device.sources,
            )
        }
    }.getOrDefault(false)
}

/**
 * True when a [AndroidKeyEvent] originates from a physical keyboard key (ACTION_DOWN, not a software IME key,
 * virtual keyboard, or phone hardware button such as Back/Volume/Power).
 */
internal fun isPhysicalHardwareKeyEvent(
    action: Int,
    deviceId: Int,
    flags: Int,
    keyCode: Int,
    isVirtualDevice: Boolean = false,
): Boolean {
    if (action != AndroidKeyEvent.ACTION_DOWN) return false
    if ((flags and AndroidKeyEvent.FLAG_SOFT_KEYBOARD) != 0) return false
    // KeyCharacterMap.VIRTUAL_KEYBOARD is -1; allow deviceId >= 0 (external BT/USB and built-in/uinput HID bridges).
    if (deviceId < 0 || isVirtualDevice) return false
    return when (keyCode) {
        AndroidKeyEvent.KEYCODE_BACK,
        AndroidKeyEvent.KEYCODE_HOME,
        AndroidKeyEvent.KEYCODE_APP_SWITCH,
        AndroidKeyEvent.KEYCODE_VOLUME_UP,
        AndroidKeyEvent.KEYCODE_VOLUME_DOWN,
        AndroidKeyEvent.KEYCODE_VOLUME_MUTE,
        AndroidKeyEvent.KEYCODE_POWER,
        AndroidKeyEvent.KEYCODE_SLEEP,
        AndroidKeyEvent.KEYCODE_WAKEUP,
        AndroidKeyEvent.KEYCODE_HEADSETHOOK,
        AndroidKeyEvent.KEYCODE_CAMERA,
        AndroidKeyEvent.KEYCODE_MEDIA_PLAY_PAUSE,
        AndroidKeyEvent.KEYCODE_MEDIA_NEXT,
        AndroidKeyEvent.KEYCODE_MEDIA_PREVIOUS -> false
        else -> true
    }
}

/**
 * Process-local fallback latch recording observed physical keyboard events for Bluetooth/HID peripherals that
 * neither update [Configuration] nor expose [InputDevice.KEYBOARD_TYPE_ALPHABETIC] before typing begins.
 * Cleared automatically when a full software keyboard opens or when no external keyboards remain and focus leaves.
 */
internal object HardwareKeyboardActivity {
    var observed by mutableStateOf(false)
        private set

    fun recordPhysicalKey() {
        if (!observed) observed = true
    }

    fun clear() {
        if (observed) observed = false
    }
}

/**
 * Non-consuming preview key observer attached to [ComposerFrame] as the 4th-path physical-key fallback signal.
 */
internal fun Modifier.observePhysicalKeyboardKeys(softKeyboardOpen: Boolean): Modifier = onPreviewKeyEvent { event ->
    if (!softKeyboardOpen) {
        val native = event.nativeKeyEvent
        val isVirtual = runCatching { InputDevice.getDevice(native.deviceId)?.isVirtual == true }.getOrDefault(false)
        if (isPhysicalHardwareKeyEvent(native.action, native.deviceId, native.flags, native.keyCode, isVirtual)) {
            HardwareKeyboardActivity.recordPhysicalKey()
        }
    }
    false
}

@Composable
internal fun rememberConnectedAlphabeticKeyboard(): Boolean {
    val context = LocalContext.current
    val inputManager = remember(context) {
        runCatching { context.getSystemService(InputManager::class.java) }.getOrNull()
    }
    var connected by remember(inputManager) {
        mutableStateOf(hasConnectedAlphabeticKeyboard(inputManager))
    }
    DisposableEffect(inputManager) {
        if (inputManager == null) return@DisposableEffect onDispose {}
        val listener = object : InputManager.InputDeviceListener {
            private fun refresh() {
                val now = hasConnectedAlphabeticKeyboard(inputManager)
                connected = now
                if (!now) HardwareKeyboardActivity.clear()
            }

            override fun onInputDeviceAdded(deviceId: Int) = refresh()
            override fun onInputDeviceRemoved(deviceId: Int) = refresh()
            override fun onInputDeviceChanged(deviceId: Int) = refresh()
        }
        val handler = Handler(Looper.getMainLooper())
        try {
            inputManager.registerInputDeviceListener(listener, handler)
        } catch (_: Exception) {
            // Some restricted or headless test contexts reject listener registration; initial poll still holds.
        }
        connected = hasConnectedAlphabeticKeyboard(inputManager)
        onDispose {
            try {
                inputManager.unregisterInputDeviceListener(listener)
            } catch (_: Exception) {
                // Ignore if registration was rejected above.
            }
        }
    }
    return connected
}

/**
 * True when an external/physical hardware keyboard is detected (via [Configuration.hardKeyboardHidden] /
 * [Configuration.keyboard], [InputManager] connected alphabetic keyboards, or observed physical key events)
 * and no full on-screen software keyboard is open (net IME height after subtracting [WindowInsets.navigationBars]
 * is under [SOFT_KEYBOARD_MIN_HEIGHT_DP]), so floating IME candidate bars (such as WeType) anchor directly
 * to the composer input field near the bottom of the screen.
 */
@Composable
fun isHardwareKeyboardFloatingIme(
    hardKeyboardHidden: Int = LocalConfiguration.current.hardKeyboardHidden,
    keyboard: Int = LocalConfiguration.current.keyboard,
    connectedAlphabeticKeyboard: Boolean = rememberConnectedAlphabeticKeyboard(),
    physicalKeyObserved: Boolean = HardwareKeyboardActivity.observed,
    imeBottomPx: Int = WindowInsets.ime.getBottom(LocalDensity.current),
    navigationBarBottomPx: Int = WindowInsets.navigationBars.getBottom(LocalDensity.current),
    density: Float = LocalDensity.current.density,
    focused: Boolean = true,
): Boolean {
    val override = LocalHardwareKeyboardFloatingIme.current
    val softKeyboardOpen = isSoftKeyboardOpen(imeBottomPx, navigationBarBottomPx, density)
    val configKeyboard = hasHardwareKeyboardConfiguration(hardKeyboardHidden, keyboard)
    LaunchedEffect(softKeyboardOpen, focused, configKeyboard, connectedAlphabeticKeyboard) {
        if (softKeyboardOpen || (!focused && !configKeyboard && !connectedAlphabeticKeyboard)) {
            HardwareKeyboardActivity.clear()
        }
    }
    if (override != null) return override
    val hasHardwareKeyboard = configKeyboard ||
        connectedAlphabeticKeyboard ||
        physicalKeyObserved
    return hasHardwareKeyboard && !softKeyboardOpen
}
