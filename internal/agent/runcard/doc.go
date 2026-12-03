// Package runcard renders the Overseer-only run card of a terminal handout
// pack: a deterministic Russian Markdown document built from the domain
// session and player configuration (constitution 8.5.0, Local Agent Access,
// File access). It is pure: it reads no files and writes none. Under the Local
// Agent Access dependency rule it never imports Wails, an MCP SDK, or the root
// module package.
package runcard
