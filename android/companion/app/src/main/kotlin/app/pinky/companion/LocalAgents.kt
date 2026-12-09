package app.pinky.companion

/**
 * Agents on this phone (internal/standalone/agents.go): while the person
 * has them on, the core serves its MCP tools over HTTP on the phone's
 * loopback address, for an agent that runs on the phone itself, such as
 * Claude Code in Termux. Settings turns it on and copies what the agent
 * needs. Free of Android, for unit tests.
 */
object LocalAgents {

    /** The command that adds Pinky to Claude Code, for the person to paste in Termux. */
    fun command(url: String, token: String): String =
        "claude mcp add --transport http pinky $url --header \"Authorization: Bearer $token\""
}
