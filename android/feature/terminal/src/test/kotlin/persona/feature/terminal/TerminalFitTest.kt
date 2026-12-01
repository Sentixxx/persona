package persona.feature.terminal

import persona.core.contracts.*
import persona.core.contracts.api.*
import kotlinx.coroutines.*
import kotlinx.coroutines.test.*
import org.junit.Assert.*
import org.junit.Test

/**
 * An Orca terminal at the phone's size (#19324): the hub fits a terminal it cannot stream to the phone that drives it,
 * the page reads its screen at that size, keys go through /keys, and leaving or "Read-only" gives the size back.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class TerminalFitTest {
    private val key = SessionKey("machine", "session")
    private val fitFeatures = setOf("terminal_stream", "terminal_control", "terminal_fit")

    private fun fitted(cols: Int, rows: Int) = TerminalControlEvent("machine", "session", "fitted", cols, rows)

    @Test fun aFittedTerminalIsReadByScreenAtThePhonesSizeAndGivenBackOnLeaving() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        Dispatchers.setMain(dispatcher)
        try {
            val transport = FakeTerminal()
            transport.features.value = fitFeatures
            val model = TerminalViewModel(key, transport, dispatcher)
            model.grid(TerminalSize(44, 30))
            val run = launch { model.run() }
            runCurrent()
            try {
                val asked = transport.subscriptions.single()
                assertTrue("the page says it can drive a fitted terminal", asked.fit)
                assertEquals(TerminalSize(44, 30), asked.size)
                transport.events.emit(fitted(44, 30))
                advanceTimeBy(300); runCurrent()
                val state = model.state.value
                assertEquals(TerminalControl.Fitted, state.control)
                assertTrue(state.fitted)
                assertFalse("no keys go into a stream that does not exist", state.driving)
                assertEquals(TerminalSize(44, 30), state.fit)
                assertTrue(state.fittable)
                assertTrue("the screen is read at the phone's size", transport.screens > 0)
                model.type("ls")
                advanceTimeBy(300); runCurrent()
                assertEquals(listOf(FakeTerminal.Keys(emptyList(), "ls")), transport.keys)
                assertTrue(transport.inputs.isEmpty())
                model.grid(TerminalSize(44, 18)) // the keyboard came up: one fit per drive, nothing is sent
                advanceTimeBy(500); runCurrent()
                assertTrue(transport.inputs.isEmpty())
                advanceTimeBy(2000); runCurrent()
                assertEquals("reading the screen keeps it fitted", TerminalControl.Fitted, model.state.value.control)
                assertEquals(1, transport.subscriptions.size)
            } finally { run.cancelAndJoin() }
            assertEquals("leaving the page lets the hub give the size back", 1, transport.unsubscribes)
        } finally { Dispatchers.resetMain() }
    }

    @Test fun readOnlyGivesTheSizeBackAndTakingOverFitsAgain() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        Dispatchers.setMain(dispatcher)
        try {
            val transport = FakeTerminal()
            transport.features.value = fitFeatures
            val model = TerminalViewModel(key, transport, dispatcher)
            model.grid(TerminalSize(44, 30))
            val run = launch { model.run() }
            runCurrent()
            try {
                transport.events.emit(fitted(44, 30))
                advanceTimeBy(300); runCurrent()
                model.watch()
                runCurrent()
                val release = transport.subscriptions.last()
                assertNull("only watching: the hub hears no grid, which gives the size back", release.size)
                assertFalse(release.fit)
                assertEquals(TerminalControl.Watching, model.state.value.control)
                model.takeOver()
                runCurrent()
                val again = transport.subscriptions.last()
                assertTrue("taking it again fits it again", again.fit)
                assertEquals(TerminalSize(44, 30), again.size)
                assertEquals(TerminalControl.Starting, model.state.value.control)
            } finally { run.cancelAndJoin() }
        } finally { Dispatchers.resetMain() }
    }

    @Test fun takenBackAtTheComputerSaysSoAndOnlyWatches() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        Dispatchers.setMain(dispatcher)
        try {
            val transport = FakeTerminal()
            transport.features.value = fitFeatures
            val model = TerminalViewModel(key, transport, dispatcher)
            model.grid(TerminalSize(44, 30))
            val run = launch { model.run() }
            runCurrent()
            try {
                transport.events.emit(fitted(44, 30))
                advanceTimeBy(300); runCurrent()
                transport.events.emit(TerminalControlEvent("machine", "session", "taken", error = "Someone at the computer took this terminal back"))
                transport.events.emit(TerminalEvent("machine", "session", error = "unsupported: read by screen", unsupported = true))
                advanceTimeBy(2500); runCurrent()
                val state = model.state.value
                assertEquals(TerminalControl.Watching, state.control)
                assertEquals("what the hub said stays over the screen reads", TerminalNote.TakenOver, state.note)
                assertNull(state.fit)
                assertTrue("Read-only can take it again", state.fittable)
                val before = transport.subscriptions.size
                advanceTimeBy(3000); runCurrent()
                assertEquals("nothing fits it again on its own", before, transport.subscriptions.size)
            } finally { run.cancelAndJoin() }
        } finally { Dispatchers.resetMain() }
    }

    @Test fun orcasPhoneAppHasItTheQuestionStaysAndTakeOverFitsIt() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        Dispatchers.setMain(dispatcher)
        try {
            val transport = FakeTerminal()
            transport.features.value = fitFeatures
            val model = TerminalViewModel(key, transport, dispatcher)
            model.grid(TerminalSize(44, 30))
            val run = launch { model.run() }
            runCurrent()
            try {
                transport.events.emit(TerminalControlEvent("machine", "session", "busy", error = "Another program on the computer is using this terminal"))
                transport.events.emit(TerminalEvent("machine", "session", error = "unsupported: read by screen", unsupported = true))
                advanceTimeBy(1500); runCurrent()
                assertEquals("the question stays while the screen is read", TerminalControl.Busy, model.state.value.control)
                model.takeOver(force = true)
                runCurrent()
                val again = transport.subscriptions.last()
                assertTrue(again.fit)
                assertTrue("taking it from Orca's phone app is the user's word", again.takeover)
                transport.events.emit(fitted(44, 30))
                advanceTimeBy(300); runCurrent()
                assertEquals(TerminalControl.Fitted, model.state.value.control)
            } finally { run.cancelAndJoin() }
        } finally { Dispatchers.resetMain() }
    }

    @Test fun aHubWithoutFitsSubscribesAsBefore() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        Dispatchers.setMain(dispatcher)
        try {
            val transport = FakeTerminal()
            transport.features.value = setOf("terminal_stream", "terminal_control")
            val model = TerminalViewModel(key, transport, dispatcher)
            model.grid(TerminalSize(44, 30))
            val run = launch { model.run() }
            runCurrent()
            try {
                val asked = transport.subscriptions.single()
                assertFalse(asked.fit)
                assertEquals(TerminalSize(44, 30), asked.size)
            } finally { run.cancelAndJoin() }
        } finally { Dispatchers.resetMain() }
    }
}
