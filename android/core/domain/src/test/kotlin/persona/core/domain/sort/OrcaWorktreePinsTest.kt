package persona.core.domain.sort

import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.AgentWorkspace

/**
 * #19323: a worktree pinned in Orca comes first in By repository, with the pin mark, its repository ahead of the unpinned
 * ones, in the hub's order (`pin_order`); Orca's worktrees stay placed by their paths.
 */
class OrcaWorktreePinsTest {
    private val machine = Machine("computer", "Computer", online = true, engine = "orca")
    private val repo = "/code/app"
    private fun orca(name: String, order: Int? = null, main: Boolean = false, project: String = repo) = AgentWorkspace(
        id = "computer/orca/$name", machineId = machine.id, source = "orca", sourceId = "repo::$project/$name".takeUnless { main } ?: "repo::$project",
        title = name, cwd = if (main) project else "/home/me/orca/workspaces/app/$name", projectId = "repo", projectName = "app",
        projectPath = project, isMain = main, workspaceKind = "git", branch = name, pinOrder = order, online = true, available = true)
    private fun session(id: String, w: AgentWorkspace, state: String = "idle") = AgentSession(Session(machineId = machine.id,
        sessionId = id, title = id, cwd = w.cwd, state = state, status = state, repoRoot = w.projectPath, worktree = w.cwd,
        branch = w.branch, spaceKind = "orca", spaceId = w.sourceId))

    @Test fun pinOrderDecodesAndOnlyAPositiveOrderOrAValidTimeIsAPin() {
        assertEquals(2, JsonCodec.decodeFromString<AgentWorkspace>("""{"source":"orca","pin_order":2}""").pinOrder)
        assertNull(JsonCodec.decodeFromString<AgentWorkspace>("""{"source":"orca"}""").pinOrder)
        assertNull(orca("zero", 0).nativePin)
        assertNull(orca("negative", -1).nativePin)
        assertTrue(orca("first", 1).nativePin!! < orca("second", 2).nativePin!!)
        // The hub's number wins over Paseo's time; an older hub's time still pins.
        val timed = AgentWorkspace(source = "paseo", pinnedAt = "2026-11-16T10:00:00Z")
        assertNotNull(timed.nativePin)
        assertEquals(orca("x", 3).nativePin, timed.copy(pinOrder = 3).nativePin)
        assertFalse(orca("plain").isPinnedOrcaWorktree)
        assertTrue(orca("pinned", 1).isPinnedOrcaWorktree)
        assertFalse(orca("pinned", 1).copy(source = "paseo").isPinnedOrcaWorktree)
    }

    @Test fun pinnedOrcaWorktreesComeFirstInTheHubsOrderAndLiftTheirRepository() {
        val second = orca("second", 2)
        val first = orca("first", 1)
        val plain = orca("a-plain")
        val main = orca("main", main = true)
        val other = AgentSession(Session(machineId = machine.id, sessionId = "other", cwd = "/code/aaa", state = "idle", status = "idle"))
        val rows = listOf(session("in-second", second), session("in-plain", plain), session("in-main", main), other)
        val repos = agentRepos(rows, listOf(second, first, plain, main))
        assertEquals(listOf(repo, "/code/aaa"), repos.map { it.path })
        val trees = repos.first().worktrees
        // The empty pinned worktree is listed too, in its repository; then the main checkout, then by name.
        assertEquals(listOf("first", "second", "main", "a-plain"), trees.map { it.name })
        assertTrue(trees.first().members.isEmpty())
        assertEquals(listOf("in-second"), trees[1].members.map { it.session.sessionId })
        assertEquals(trees.map { it.id }.distinct(), trees.map { it.id })
        // The pinned trees keep the ids their paths give them, so a fold survives a pin or a session coming and going.
        val unpinned = agentRepos(rows, listOf(second.copy(pinOrder = null), first.copy(pinOrder = null), plain, main))
        assertEquals(listOf("/code/aaa", repo), unpinned.map { it.path })
        assertEquals(listOf("main", "a-plain", "second"), unpinned.last().worktrees.map { it.name })
        assertEquals(trees[1].id, unpinned.last().worktrees.last().id)
        assertTrue(unpinned.flatMap { it.worktrees }.none { it.pin != null })
    }

    @Test fun theListShowsThePinMarkAndKeepsAnEmptyPinnedWorktreeOfAnOtherwiseQuietComputer() {
        val pinned = orca("pinned", 1)
        val busy = AgentSession(Session(machineId = machine.id, sessionId = "busy", cwd = "/code/aaa", state = "working", status = "working"))
        val settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(pinned, orca("unpinned")))
        val list = buildAgentList(listOf(busy), listOf(machine), settings = settings)
        val pin = list.groups.single { it.worktree?.pinned == true }
        assertTrue(pin.rows.isEmpty())
        assertEquals(list.machines.single().groups.first(), pin.under)
        assertTrue(list.groups.none { it.id.contains("unpinned") })
        assertTrue(buildAgentList(emptyList(), listOf(machine), settings = settings).groups.any { it.worktree?.pinned == true })
        // A search or a state filter still applies: an empty pinned worktree they do not match is left out.
        assertTrue(buildAgentList(listOf(busy), listOf(machine), settings = settings.copy(query = "busy")).groups.none { it.worktree?.pinned == true })
        assertTrue(buildAgentList(listOf(busy), listOf(machine), settings = settings.copy(quick = AgentQuickFilter.Working))
            .groups.none { it.worktree?.pinned == true })
        // A shown Orca session keeps its worktree's pin under a filter.
        val working = session("working", pinned, "working")
        assertTrue(buildAgentList(listOf(working), listOf(machine), settings = settings.copy(quick = AgentQuickFilter.Working))
            .groups.any { it.worktree?.pinned == true && it.rows.map { row -> row.session.sessionId } == listOf("working") })
    }

    @Test fun aLonePinnedMainCheckoutKeepsItsOwnRowWithThePinMark() {
        val main = orca("main", 1, main = true).copy(branch = null) // unnamed: drawn as one level unless pinned
        val list = buildAgentList(listOf(session("agent", main)), listOf(machine),
            settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(main)))
        assertTrue(list.groups.any { it.worktree?.pinned == true })
        val unpinned = buildAgentList(listOf(session("agent", main)), listOf(machine),
            settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(main.copy(pinOrder = null))))
        assertTrue(unpinned.groups.none { it.worktree?.pinned == true })
    }
}
