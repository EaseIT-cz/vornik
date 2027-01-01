package agentns

// The two facts every text about a suspended or withheld server tool states
// (agent-administered design §6.4, GitHub #1256). They are here because the
// MCP manager, the renderer, the service and the doctor all say them.

// ReadHint is how a tool that only reads gets approved as a read: the server
// says so.
const ReadHint = "A tool that only reads becomes a read when the server declares readOnlyHint: true for it."

// RemovalCost is what removing a server takes with it, said wherever a text
// asks for a removal.
const RemovalCost = "Removing the server deletes its stored sign-in and suspends the standing grants that write through it."
