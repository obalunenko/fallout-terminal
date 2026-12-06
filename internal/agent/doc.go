// Package agent is the transport-independent core of local agent access
// (constitution 8.5.0, Local Agent Access). It owns the tool catalogue, tool
// dispatch, confirmations, dependency guards, long operations, the
// player-action history, and the agent.* log records.
//
// Under Principle I the package reaches application behavior only through the
// Overseer port, which root composition implements by calling the same *App
// methods the desktop service uses. It never imports Wails, an MCP SDK, or the
// root module package, so it stays testable with fakes. The MCP wire protocol
// lives in the mcp subpackage.
package agent
