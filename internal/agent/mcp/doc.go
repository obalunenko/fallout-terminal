// Package mcp adapts the agent service to Model Context Protocol revision
// 2026-07-28 over stateless Streamable HTTP, with the skills and tasks
// extensions (constitution 8.5.0, Local Agent Access, Protocol).
//
// It owns request admission (Host, Origin, key, limits), JSON-RPC dispatch of
// the closed method set, JSON Schema derivation from the agent protobuf
// descriptors, tasks, requestState signing, and listen streams. It uses only
// the standard library and protojson. Under the Local Agent Access dependency
// rule it never imports Wails, an MCP SDK, or the root module package.
package mcp
