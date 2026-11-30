package persona.core.designsystem

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsNode
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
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
import org.robolectric.annotation.GraphicsMode
import java.io.File

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class JResetChartTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @After
    fun resetDensity() {
        LayoutDensity.apply(LayoutDensity.Default)
    }

    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/parity-shots").also { it.mkdirs() }

    private fun zhTicks() = listOf(
        JResetChartTick(0f, "现在"),
        JResetChartTick(0.1125f, "6h"),
        JResetChartTick(0.225f, "12h"),
        JResetChartTick(0.45f, "1天"),
        JResetChartTick(0.633f, "3天"),
        JResetChartTick(0.817f, "5天"),
        JResetChartTick(1f, "7天"),
    )

    private fun enTicks() = listOf(
        JResetChartTick(0f, "Now"),
        JResetChartTick(0.1125f, "6h"),
        JResetChartTick(0.225f, "12h"),
        JResetChartTick(0.45f, "1d"),
        JResetChartTick(0.633f, "3d"),
        JResetChartTick(0.817f, "5d"),
        JResetChartTick(1f, "7d"),
    )

    private fun sampleRows() = listOf(
        JResetChartRowSpec("Codex", "Team", JResetBarSpec(0.08f, "1.5小时"), JResetBarSpec(0.60f, "2d 17h")),
        JResetChartRowSpec("Account 2", "Max", JResetBarSpec(0.16f, "4h"), JResetBarSpec(0.73f, "4d 4h")),
        JResetChartRowSpec("Account 3", "Team", null, JResetBarSpec(0.94f, "6d 6h")),
    )

    private fun sampleLegend(zh: Boolean) = if (zh) {
        listOf(
            JResetLegendKind.FiveHour to "5h 窗口恢复",
            JResetLegendKind.Week to "7d 窗口恢复",
            JResetLegendKind.Now to "现在",
        )
    } else {
        listOf(
            JResetLegendKind.FiveHour to "5h window recovers",
            JResetLegendKind.Week to "7d window recovers",
            JResetLegendKind.Now to "Now",
        )
    }

    private fun textLayoutOf(node: SemanticsNode): TextLayoutResult {
        val results = mutableListOf<TextLayoutResult>()
        val action = node.config[SemanticsActions.GetTextLayoutResult]
        assertTrue("Expected GetTextLayoutResult action on text node", action.action?.invoke(results) == true)
        assertTrue("Expected at least one TextLayoutResult", results.isNotEmpty())
        return results.first()
    }

    @Test
    fun planTicksPreservesEndpointsAndSkipsCollidingInteriorLabels() {
        val ticks = listOf(
            ResetTickMeasure(0f, 52),      // "现在" at large fontScale
            ResetTickMeasure(0.1125f, 28), // "6h" collides with "现在"
            ResetTickMeasure(0.225f, 40),  // "12h" collides with "现在"
            ResetTickMeasure(0.45f, 32),   // "1天"
            ResetTickMeasure(0.633f, 32),  // "3天"
            ResetTickMeasure(0.817f, 32),  // "5天" collides with right-anchored "7天"
            ResetTickMeasure(1f, 32),      // "7天"
        )
        val placed = planResetChartTicks(axisWidthPx = 220, ticks = ticks, minGapPx = 12)
        assertTrue("First anchor must be present", placed.first().index == 0)
        assertTrue("Last anchor must be preserved instead of crowded out", placed.last().index == ticks.lastIndex)
        assertFalse("6h must be skipped when it overlaps first tick", placed.any { it.index == 1 })
        assertFalse("5d must be skipped when it would collide with 7d", placed.any { it.index == 5 })
        for (i in 1 until placed.size) {
            val prev = placed[i - 1]
            val curr = placed[i]
            assertTrue(
                "Adjacent ticks ${prev.index} and ${curr.index} must not overlap: prevRight=${prev.leftPx + prev.widthPx}, currLeft=${curr.leftPx}",
                curr.leftPx >= prev.leftPx + prev.widthPx + 12,
            )
        }
        placed.forEach { p ->
            assertTrue("Tick ${p.index} left >= 0", p.leftPx >= 0)
            assertTrue("Tick ${p.index} right <= axisWidth", p.leftPx + p.widthPx <= 220)
        }
    }

    @Test
    fun planTicksDropsLastAnchorOnlyWhenEvenFirstAndLastCollide() {
        val ticks = listOf(ResetTickMeasure(0f, 70), ResetTickMeasure(1f, 50))
        val placed = planResetChartTicks(axisWidthPx = 100, ticks = ticks, minGapPx = 10)
        assertEquals(listOf(0), placed.map { it.index })
    }

    @Test
    fun nameColumnExpandsForShortNamesAtLargeScaleWhileStayingBounded() {
        // Standard scale: keeps original 72px floor when label is narrower.
        assertEquals(72, resetChartNameColumnWidthPx(totalWidthPx = 340, maxLabelWidthPx = 50, endGapPx = 8, minWidthPx = 72, maxWidthPx = 150))
        // Large scale: expands so "Codex" / "Account 1" doesn't truncate.
        assertEquals(100, resetChartNameColumnWidthPx(totalWidthPx = 340, maxLabelWidthPx = 92, endGapPx = 8, minWidthPx = 72, maxWidthPx = 150))
        // Very long name: capped at 36% of chart width so the timeline keeps most of the width.
        assertEquals(122, resetChartNameColumnWidthPx(totalWidthPx = 340, maxLabelWidthPx = 260, endGapPx = 8, minWidthPx = 72, maxWidthPx = 150))
    }

    @Test
    fun capsuleLabelFlipsInsideWhenOutsideWouldOverflowAtLargeFontScale() {
        val fitsOutside = planResetCapsuleLabel(
            plotWidthPx = 240,
            endFraction = 0.72f,
            dotSizePx = 8,
            labelWidthPx = 42,
            labelGapPx = 4,
            insideExtraWidthPx = 8,
        )
        assertFalse("Fits outside at normal font size", fitsOutside.inside)
        assertTrue(fitsOutside.leftPx + 42 <= 240)

        val overflowsOutside = planResetCapsuleLabel(
            plotWidthPx = 240,
            endFraction = 0.72f,
            dotSizePx = 8,
            labelWidthPx = 74,
            labelGapPx = 4,
            insideExtraWidthPx = 8,
        )
        assertTrue("Flips inside when large text would overflow right edge", overflowsOutside.inside)
        assertTrue("Inside label stays inside plot left edge", overflowsOutside.leftPx >= 0)
        assertTrue("Inside label stays left of dot", overflowsOutside.leftPx + 74 + 8 <= overflowsOutside.dotLeftPx)

        val edgeEnd = planResetCapsuleLabel(
            plotWidthPx = 240,
            endFraction = 1f,
            dotSizePx = 8,
            labelWidthPx = 50,
            labelGapPx = 4,
            insideExtraWidthPx = 8,
        )
        assertTrue(edgeEnd.inside)
        assertTrue("Dot stays within plot at end=1.0", edgeEnd.dotLeftPx + 8 <= 240)
        assertTrue("Bar stays within plot at end=1.0", edgeEnd.barWidthPx <= 240)
    }

    @Config(sdk = [35], qualifiers = "zh-w360dp-h900dp-xhdpi")
    @Test
    fun largeFontScaleAndCompactDensityKeepTextUnclippedAndNonOverlapping() {
        var fontScale by mutableStateOf(1.0f)
        var densityKey by mutableStateOf(LayoutDensity.Standard)
        rule.setContent {
            val base = LocalDensity.current
            LayoutDensity.apply(densityKey)
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalDensity provides Density(base.density, fontScale)) {
                    Box(Modifier.width(328.dp).background(PersonaTheme.palette.surface).padding(Tokens.Space.Standard.m)) {
                        JResetChart(
                            rows = sampleRows(),
                            ticks = zhTicks(),
                            legend = sampleLegend(zh = true),
                            description = "Reset chart",
                            modifier = Modifier.testTag("chart"),
                        )
                    }
                }
            }
        }

        val heights = mutableMapOf<Float, Float>()
        for (scale in listOf(1.0f, 1.3f, 1.5f, 2.0f)) {
            rule.runOnIdle { fontScale = scale; densityKey = LayoutDensity.Standard }
            rule.waitForIdle()
            val chartNode = rule.onNodeWithTag("chart", useUnmergedTree = true).fetchSemanticsNode()
            val chartBounds = chartNode.boundsInRoot
            heights[scale] = chartBounds.height

            val codexNode = rule.onNodeWithText("Codex", useUnmergedTree = true).fetchSemanticsNode()
            val codexLayout = textLayoutOf(codexNode)
            if (scale <= 1.5f) {
                assertFalse("Codex must not ellipsize at fontScale=$scale", codexLayout.isLineEllipsized(0))
                assertFalse("Codex must not overflow height at fontScale=$scale", codexLayout.didOverflowHeight)
                assertEquals("All characters of Codex must be visible at fontScale=$scale", "Codex".length, codexLayout.getLineEnd(0, visibleEnd = true))
            }
            assertTrue(
                "Codex must not clip vertically at fontScale=$scale: bounds=${codexNode.boundsInRoot.height}, layout=${codexLayout.size.height}",
                codexNode.boundsInRoot.height + 1f >= codexLayout.size.height,
            )

            val fiveNode = rule.onNodeWithText("1.5小时", useUnmergedTree = true).fetchSemanticsNode()
            val weekNode = rule.onNodeWithText("2d 17h", useUnmergedTree = true).fetchSemanticsNode()
            val insideNode = rule.onNodeWithText("6d 6h", useUnmergedTree = true).fetchSemanticsNode()
            val midRightNode = rule.onNodeWithText("4d 4h", useUnmergedTree = true).fetchSemanticsNode()

            for ((name, node) in listOf("1.5小时" to fiveNode, "2d 17h" to weekNode, "6d 6h" to insideNode, "4d 4h" to midRightNode)) {
                val layout = textLayoutOf(node)
                val bounds = node.boundsInRoot
                assertTrue(
                    "$name must not clip vertically at fontScale=$scale: bounds=${bounds.height}, layout=${layout.size.height}",
                    bounds.height + 1f >= layout.size.height,
                )
                assertTrue(
                    "$name must stay horizontally inside chart at fontScale=$scale: bounds=$bounds, chart=$chartBounds",
                    bounds.left >= chartBounds.left - 1f && bounds.right <= chartBounds.right + 1f,
                )
                assertTrue(
                    "$name must stay vertically inside chart at fontScale=$scale: bounds=$bounds, chart=$chartBounds",
                    bounds.top >= chartBounds.top - 1f && bounds.bottom <= chartBounds.bottom + 1f,
                )
            }
            assertTrue(
                "5h and 7d lanes must not overlap vertically at fontScale=$scale: five=${fiveNode.boundsInRoot}, week=${weekNode.boundsInRoot}",
                fiveNode.boundsInRoot.bottom <= weekNode.boundsInRoot.top + 1f,
            )
        }

        assertTrue("Chart height must grow from 1.0x to 1.3x: $heights", heights.getValue(1.3f) > heights.getValue(1.0f))
        assertTrue("Chart height must grow from 1.3x to 1.5x: $heights", heights.getValue(1.5f) > heights.getValue(1.3f))
        assertTrue("Chart height must grow from 1.5x to 2.0x: $heights", heights.getValue(2.0f) > heights.getValue(1.5f))

        // Compact density at 1.3x must still keep labels unclipped and "Codex" untruncated.
        rule.runOnIdle { fontScale = 1.3f; densityKey = LayoutDensity.Compact }
        rule.waitForIdle()
        val compactCodex = rule.onNodeWithText("Codex", useUnmergedTree = true).fetchSemanticsNode()
        val compactCodexLayout = textLayoutOf(compactCodex)
        assertFalse("Codex must not ellipsize in Compact density at 1.3x", compactCodexLayout.isLineEllipsized(0))
        assertEquals("Codex".length, compactCodexLayout.getLineEnd(0, visibleEnd = true))
        val compactWeek = rule.onNodeWithText("2d 17h", useUnmergedTree = true).fetchSemanticsNode()
        assertTrue(
            "2d 17h must not clip in Compact density",
            compactWeek.boundsInRoot.height + 1f >= textLayoutOf(compactWeek).size.height,
        )
    }

    @Config(sdk = [35], qualifiers = "zh-w380dp-h1400dp-xhdpi")
    @Test
    fun capturesLightAndDarkShotsAcrossFontScales() {
        var dark by mutableStateOf(false)
        var zh by mutableStateOf(true)
        rule.setContent {
            val base = LocalDensity.current
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                Column(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.Standard.m),
                    verticalArrangement = androidx.compose.foundation.layout.Arrangement.spacedBy(Tokens.Space.Standard.m),
                ) {
                    for (scale in listOf(1.0f, 1.3f, 1.5f)) {
                        CompositionLocalProvider(LocalDensity provides Density(base.density, scale)) {
                            Box(
                                Modifier
                                    .background(PersonaTheme.palette.surface, androidx.compose.foundation.shape.RoundedCornerShape(Tokens.Radius.card))
                                    .padding(Tokens.Space.Standard.m),
                            ) {
                                JResetChart(
                                    rows = sampleRows(),
                                    ticks = if (zh) zhTicks() else enTicks(),
                                    legend = sampleLegend(zh),
                                    description = "Reset chart $scale",
                                )
                            }
                        }
                    }
                }
            }
        }

        for (isZh in listOf(true, false)) {
            for (isDark in listOf(false, true)) {
                rule.runOnIdle { zh = isZh; dark = isDark }
                rule.waitForIdle()
                val bounds = rule.onNodeWithTag("shot").getUnclippedBoundsInRoot()
                assertTrue("Shot container has positive height", bounds.bottom > bounds.top)
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out(), "reset-chart-${if (isZh) "zh" else "en"}-${if (isDark) "dark" else "light"}.png")
                    .outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
            }
        }
    }
}
