package persona.core.hub

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test

class PlanOverlapFailureTest {
    @Test fun fromParsesPlanOverlapTodoLinkFields() {
        val body = """
            {
              "error": "This work is already covered by “Fix parser edge cases”.",
              "code": "plan_overlap",
              "retryable": false,
              "todo_id": "todo_existing_1",
              "todo_title": "Fix parser edge cases",
              "todo_url": "https://hub.example.com/todos/todo_existing_1"
            }
        """.trimIndent()
        val response = Response.Builder()
            .request(Request.Builder().url("https://hub.example.com/api/v1/task-plans/plan_1/start").build())
            .protocol(Protocol.HTTP_1_1)
            .code(409)
            .message("Conflict")
            .body(body.toResponseBody("application/json".toMediaType()))
            .build()

        val failure = HubFailure.from(response)
        assertEquals(409, failure.status)
        assertEquals("plan_overlap", failure.code)
        assertFalse(failure.retryable)
        assertEquals("This work is already covered by “Fix parser edge cases”.", failure.message)
        assertEquals("todo_existing_1", failure.todoId)
        assertEquals("Fix parser edge cases", failure.todoTitle)
        assertEquals("https://hub.example.com/todos/todo_existing_1", failure.todoUrl)
    }
}
