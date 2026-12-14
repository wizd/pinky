package app.pinky.companion

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class LocalAgentsTest {

    @Test
    fun commandForClaudeCode() {
        // As docs/mcp.md has it for an agent on a computer.
        assertEquals(
            "claude mcp add --transport http pinky http://127.0.0.1:7465/mcp --header \"Authorization: Bearer abc123\"",
            LocalAgents.command("http://127.0.0.1:7465/mcp", "abc123"),
        )
    }

    @Test
    fun anAgentOrAComputerHasThePhone() {
        // The core's state (standalone.State) names whoever else works on
        // the phone: the floating button hides and Start waits meanwhile.
        assertTrue(LocalAgents.othersWork(JSONObject("""{"remote":{"agent":"Claude Code","task":"Lunch","state":"working"}}""")))
        assertTrue(LocalAgents.othersWork(JSONObject("""{"computer":{"task":"Lunch","stoppable":true}}""")))
        assertFalse(LocalAgents.othersWork(JSONObject("""{"agent":{"running":true},"agents":{"on":true}}""")))
        assertFalse(LocalAgents.othersWork(null))
    }
}
