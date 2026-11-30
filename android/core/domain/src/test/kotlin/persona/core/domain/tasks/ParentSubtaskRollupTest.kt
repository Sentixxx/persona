package persona.core.domain.tasks

import java.time.Instant
import java.time.ZoneOffset
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoState
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoStepCount
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.state

class ParentSubtaskRollupTest {
    private val now = Instant.parse("2026-11-30T12:00:00Z").toEpochMilli()
    private val runningSession = Session(
        machineId = "box",
        sessionId = "worker-1",
        state = "working",
        status = "working",
        updatedAt = "2026-11-30T11:55:00Z",
    )
    private val lookup: (SessionKey) -> Session? = { key ->
        if (key == runningSession.key) runningSession else null
    }

    @Test fun serverStepRollupViewLiftsParentOutOfNotStarted() {
        val parent = Todo(
            id = "todo_parent",
            title = "Parent goal",
            origin = "main-chat",
            createdAt = "2026-11-30T10:00:00Z",
            updatedAt = "2026-11-30T10:00:00Z",
            view = TodoSummary(
                phase = TodoPhase.Working,
                section = TodoListSection.Working,
                steps = TodoStepCount(done = 0, total = 1),
            ),
        )
        assertEquals(TodoState.Working, parent.state(lookup))
        assertEquals(TodoState.Working, parent.shownState(lookup, now))
        assertEquals(TriageStatus.Working, parent.triageStatus(lookup, now))
    }

    @Test fun runningPartOfSubtaskRollsUpInTriageAndAssistantEntries() {
        val parent = Todo(
            id = "todo_parent",
            title = "Parent goal",
            origin = "main-chat",
            createdAt = "2026-11-30T10:00:00Z",
            updatedAt = "2026-11-30T10:00:00Z",
        )
        val child = Todo(
            id = "todo_child",
            title = "Running child",
            origin = "main-chat",
            partOf = parent.id,
            createdAt = "2026-11-30T10:05:00Z",
            updatedAt = "2026-11-30T11:55:00Z",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "worker-1", linkedAt = "2026-11-30T10:05:00Z")),
        )
        assertEquals(TriageStatus.Working, activeSubtaskStatus(parent.id, listOf(parent, child), lookup, now))

        val triaged = triageTodos(listOf(parent, child), lookup, now, zone = ZoneOffset.UTC)
        assertTrue(triaged.rows(TriageSection.Working).any { it.lead.id == parent.id })
        assertTrue(triaged.rows(TriageSection.Other).none { it.lead.id == parent.id })

        val entries = assistantEntries(
            conversation = "main-chat",
            main = "main-chat",
            todos = listOf(parent, child),
            sessions = listOf(runningSession),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        val parentRunning = entries.running.filterIsInstance<RunningEntry.Task>().first { it.todo.id == parent.id }
        assertEquals(TriageStatus.Working, parentRunning.status)
    }
}
