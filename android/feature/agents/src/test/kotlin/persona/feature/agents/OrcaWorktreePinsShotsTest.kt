package persona.feature.agents

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onRoot
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.WorktreeManagement
import persona.core.designsystem.AppStyle
import persona.core.designsystem.HomeChrome
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.PersonaTheme
import java.io.File

/**
 * #19323: the real Agents page on a computer whose engine is Orca, with two worktrees pinned in Orca (one of them empty)
 * first, in the hub's `pin_order`, with the pin mark, in every Android style and appearance. PNGs in
 * `build/orca-pin-shots/` (or `-Dpersona.shots=<dir>`).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class OrcaWorktreePinsShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val repo = "/code/trip"
    private fun worktree(name: String, order: Int? = null, main: Boolean = false) = AgentWorkspace(
        id = "computer/orca/$name", machineId = "computer", source = "orca", sourceId = if (main) "repo::$repo" else "repo::/code/orca/trip/$name",
        title = name, cwd = if (main) repo else "/code/orca/trip/$name", projectId = "repo", projectName = "trip", projectPath = repo,
        isMain = main, branch = name, workspaceKind = "git", pinOrder = order, online = true, available = true)
    private val review = worktree("review-draft", 2)
    private val next = worktree("next-trip", 1)
    private val main = worktree("main", main = true)
    private val plain = worktree("budget")
    private fun session(id: String, title: String, w: AgentWorkspace, state: String) = Session(machineId = "computer", sessionId = id,
        title = title, cwd = w.cwd, repoRoot = repo, worktree = w.cwd, branch = w.branch, spaceKind = "orca", spaceId = w.sourceId,
        state = state, status = state)
    private val sessions = listOf(
        session("draft", "Review the weekend plan", review, "idle"),
        session("plan", "Prepare the itinerary", main, "working"),
        session("costs", "Compare hotel prices", plain, "idle"),
    )

    @Test fun glassLight() = shoot(AppStyle.Glass, false)
    @Test fun glassDark() = shoot(AppStyle.Glass, true)
    @Test fun briefLight() = shoot(AppStyle.Brief, false)
    @Test fun briefDark() = shoot(AppStyle.Brief, true)
    @Test fun boardLight() = shoot(AppStyle.Board, false)
    @Test fun boardDark() = shoot(AppStyle.Board, true)

    private fun shoot(style: AppStyle, dark: Boolean) {
        val service = object : PaseoCatalogTestService() {
            override val worktrees: WorktreeManagement = FakeWorktrees()
        }.apply { rows = listOf(main, review, next, plain) }
        val model = agentsModel(sessions, listOf(Machine("computer", "Computer", online = true, engine = "orca")))
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalAgentCreationService provides service,
                    LocalHomeChrome provides HomeChrome(emptyList(), "Agents", onSelect = {}, leading = {})) {
                    AgentsScreen(model, NoNavigation, AgentsMetadata())
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.list.groups.count { it.worktree?.pinned == true } == 2 }
        rule.waitForIdle()
        val groups = model.page.value.list.groups.filter { it.worktree != null }
        // A tree's id is its path, scoped to its repository when the path alone would place it elsewhere.
        assertEquals(listOf("next-trip", "review-draft", "trip", "budget"), groups.map { it.id.substringBefore('\u0000').substringAfterLast('/') })
        assertEquals(listOf(true, true, false, false), groups.map { it.worktree?.pinned == true })
        assertTrue(groups.first().visibleRows.isEmpty())
        assertEquals(listOf("draft"), groups[1].visibleRows.map { it.session.sessionId })
        val directory = File(System.getProperty("persona.shots") ?: "build/orca-pin-shots").also { it.mkdirs() }
        rule.onRoot().captureToImage().asAndroidBitmap().let { bitmap ->
            directory.resolve("orca-pins-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png").outputStream().use {
                assertTrue(bitmap.compress(android.graphics.Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }
}
