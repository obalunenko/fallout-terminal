// Package playbooks embeds the agent playbooks that each release ships as
// server skills, and builds their manifest of URIs, digests, and sizes
// (constitution 8.5.0, Local Agent Access, Playbooks). The playbooks are
// versioned with the application. Under the Local Agent Access dependency rule
// the package never imports Wails, an MCP SDK, or the root module package.
package playbooks
