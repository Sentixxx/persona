package persona.feature.chat

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class AutoDegradedDismissStoreTest {
    private lateinit var context: Context

    @Before fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        context.getSharedPreferences(AUTO_DEGRADED_DISMISSED_PREFS, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After fun tearDown() {
        context.getSharedPreferences(AUTO_DEGRADED_DISMISSED_PREFS, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test fun dismissPersistsPerSessionKeyAcrossInstances() {
        val first = SessionKey("box", "s-1")
        val second = SessionKey("box", "s-2")
        val store = AutoDegradedDismissStore(context)
        assertFalse(store.isDismissed(first))
        assertFalse(store.isDismissed(second))

        store.dismiss(first, now = 1_000L)
        assertTrue(store.isDismissed(first))
        assertFalse(store.isDismissed(second))

        // Fresh store instance reads persisted SharedPreferences state (simulating recreation / cold start).
        val reloaded = AutoDegradedDismissStore(context)
        assertTrue(reloaded.isDismissed(first))
        assertFalse(reloaded.isDismissed(second))
    }

    @Test fun keptAutoDegradedDismissalsPrunesOldestPastLimit() {
        val atLimit = (1..AUTO_DEGRADED_DISMISSED_MAX).associate { "m/s-$it" to it.toLong() }
        assertEquals(atLimit, keptAutoDegradedDismissals(atLimit))

        val overLimit = (1..(AUTO_DEGRADED_DISMISSED_MAX + 5)).associate { "m/s-$it" to it.toLong() }
        val kept = keptAutoDegradedDismissals(overLimit)
        assertEquals(AUTO_DEGRADED_DISMISSED_KEPT, kept.size)
        val oldestKept = AUTO_DEGRADED_DISMISSED_MAX + 5 - AUTO_DEGRADED_DISMISSED_KEPT + 1
        assertFalse(kept.containsKey("m/s-1"))
        assertFalse(kept.containsKey("m/s-${oldestKept - 1}"))
        assertTrue(kept.containsKey("m/s-$oldestKept"))
        assertTrue(kept.containsKey("m/s-${AUTO_DEGRADED_DISMISSED_MAX + 5}"))
    }
}
