package app.pinky.companion

import org.junit.Assert.assertEquals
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
}
