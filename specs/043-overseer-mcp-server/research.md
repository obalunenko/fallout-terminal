# Research: Overseer MCP Server for Claude

**Feature**: [spec.md](spec.md) | **Plan**: [plan.md](plan.md) | **Date**: 2026-11-30

These sources were read on 2026-11-30:

- Claude article «MCP servers can now ship skills, run tasks, and more» (2026-11-24).
- MCP specification 2026-07-28: the changelog, lifecycle, Streamable HTTP, MRTR, `server/discover`, tools, and security pages.
- The tasks extension specification and schema, `modelcontextprotocol/ext-tasks`, `specification/2026-07-28/tasks.md`.
- The skills extension overview.
- The Claude Code MCP documentation: server setup, tasks for server authors, elicitation, skills, limits, and reconnects.
- The official Go SDK: README, releases, `docs/server.md`, `docs/protocol.md`, and `go.mod`.
- `mark3labs/mcp-go`.
- The `modelcontextprotocol/conformance` README.
- This repository: the desktop service, App, control, session, playerconfig, platform, and Overseer frontend.

## R1. Protocol revision and transport

**Decision**: The endpoint speaks MCP revision `2026-07-28` over stateless Streamable HTTP at `POST http://127.0.0.1:3691/mcp`.
- Only `POST` is accepted. `GET` and `DELETE` with the key return 405; without it, the key check refuses them first, so the refusal is logged.
- Every request carries `MCP-Protocol-Version: 2026-07-28`, `Mcp-Method`, and `Mcp-Name` where the method requires it. They MUST match the body's `_meta["io.modelcontextprotocol/protocolVersion"]`, method, and name, or the request gets a 400 with `-32020`.
- A legacy `initialize`, or any other revision, gets JSON-RPC `-32022` with `data.supported: ["2026-07-28"]`.

**Rationale**:
- Server skills need Claude Code v2.1.331 or later with feature-flag fetching on. That is the v2 MCP runtime, and on 2026-07-28 servers it holds a `subscriptions/listen` stream open.
- 2026-07-28 removes sessions and the `initialize` handshake. Every request carries its own version and capabilities, so a loopback server needs no per-connection state.
- The tasks extension and MRTR elicitation are defined for 2026-07-28.

**Alternatives rejected**:
- *stdio launched by Claude Code*: The client would start a second copy of the desktop binary, which the single-instance guard of feature 027 folds into the running window. The copy would also need its own IPC to reach the live state of the running process.
- *2025-11-25 with `initialize` and `Mcp-Session-Id`*: That revision has no tasks extension and no MRTR, and it is deprecated in 2026-07-28.
- *Both eras on one endpoint*: No supported client needs it, and it doubles the protocol surface to test.

## R2. Protocol implementation: an in-repo adapter, not an SDK

**Decision**: `internal/agent/mcp` is a narrow standard-library adapter.
- It uses `net/http` and uses `encoding/json` for the MCP envelope, with typed Go structs for the third-party protocol structures.
- It uses `protojson` for every application payload (R6).
- It dispatches only the methods listed in [contracts/mcp-endpoint.md](contracts/mcp-endpoint.md).
- It is checked against the official conformance suite (R15).

**Rationale**:
- The official Go SDK v1.8.0 (latest stable; v1.9.0-pre.1 adds no revision) supports 2026-07-28 statelessly, MRTR, and an opt-in skills package. It has **no tasks extension**: `extensions/` contains only `skills`, and server.md never mentions tasks.
- Tool handlers return `CallToolResult`, so a task answer (`resultType: "task"`) would mean intercepting `tools/call` outside the SDK. That would split the router in two.
- The feature also needs things the SDK does not expose:
  - counting and closing open `subscriptions/listen` streams (FR-001, FR-007, FR-010);
  - revoking the key at once;
  - deciding confirmations per request from client capabilities.
- The SDK would bring `jwt`, `oauth2`, `jsonschema-go`, `segmentio/encoding`, `uritemplate`, and `x/tools` into a server that is loopback-only and authenticated with a static key.
- The stateless subset is small: 11 methods, three headers, and two result types plus the task result.
- Constitution 8.5.0 (Principle III and Local Agent Access) allows this adapter and requires conformance evidence.

**Alternatives rejected**:
- *go-sdk v1.8.0 plus HTTP-level task interception*: The protocol logic would live in two places, and the task path would bypass the SDK's header and version checks.
- *mark3labs/mcp-go*: It supports revision 2025-11-25 only. It offers `tasks/result` but not `tasks/get` or `tasks/update`, and it has neither MRTR nor skills.

## R3. Address, binding, and limits

**Decision**:
- **Address**: `127.0.0.1:3691`, from a new `ApplicationConfig.agent_server.address`. It is fixed, so a configured client reconnects after a restart (FR-008). Binding to `0.0.0.0` or `[::]` is rejected when the configuration is validated. When the bind fails, the status is `ADDRESS_IN_USE` and nothing else is affected.
- **Limits**:
  - request bodies up to 4 MiB, the largest valid `apply_authoring_changes` step plus margin;
  - at most 32 requests in flight;
  - at most 4 open `subscriptions/listen` streams, which are the connections of FR-010, with the fifth refused with `429`;
  - an SSE comment keep-alive every 15 s on listen streams.

**Rationale**:
- Port 3690 belongs to the player server. 3691 is unused in the repository.
- Claude Code holds one listen stream per 2026-07-28 server and reopens it after drops. An open stream is therefore the only observable sign of a «connection» in a stateless protocol.

**Alternative rejected**: *Count TCP connections.* HTTP keep-alive pools make that count meaningless.

## R4. Authentication, Origin, and Host

**Decision**:
- **Key**: 32 random bytes from `crypto/rand`, encoded as base64url without padding and prefixed `ftk_`.
- **Storage**: the OS secure store, in a new service `com.vaulttec.fallout-terminal[.dev].agent-access`, account `agent-access-key`.
- **Runtime copy**: When access is enabled or the application starts, the composition reads the key through a callback-scoped secure-store use and keeps only `SHA-256(key)`. Each request compares `SHA-256(presented)` against it with `subtle.ConstantTimeCompare`.
- **Check order** before the body is parsed:
  1. A `Host` other than `127.0.0.1:3691` gets 421.
  2. Any `Origin` header gets 403.
  3. A missing or wrong `Authorization: Bearer` gets 401, with no `WWW-Authenticate` realm details.
  4. The in-flight limit is checked.
  5. The body limit is checked.
- Refusals use one generic body, and the key is never echoed.
- **Connection command**, shown once: `claude mcp add --transport http --scope user fallout-terminal http://127.0.0.1:3691/mcp --header "Authorization: Bearer ftk_…"`. After «Новый ключ» it is preceded by `claude mcp remove --scope user fallout-terminal`.

**Rationale**:
- The spec requires Origin validation, and browsers always send `Origin` on cross-site POST. Rejecting any Origin and any foreign Host closes DNS rebinding.
- The key covers other local processes, as the security best practices recommend for local HTTP servers.
- User scope makes the server available in every project, including the campaign repository.

**Alternatives rejected**:
- *`headersHelper` that reads the key from the secure store*: Claude Code would need a helper command, either a CLI mode of the GUI binary (a single-instance conflict) or a separate signed executable. It is kept as a follow-up. The panel discloses the plain-text copy in `~/.claude.json` instead (constitution Secret Governance).
- *Unix socket*: Claude Code has no Unix-socket MCP transport.

## R5. Confirmation mechanics

**Decision**: An action needs confirmation when the rules in [contracts/agent-tools.md](contracts/agent-tools.md#confirmation-rules) (FR-033) say so. The path then depends on the client's declared capabilities in `_meta["io.modelcontextprotocol/clientCapabilities"]`:

| Client declares | Path |
|---|---|
| tasks and `elicitation.form` | `tools/call` returns a task with status `input_required`. Its `inputRequests` hold one `elicitation/create` form keyed `confirm-<n>` (one key per task, never reused), whose fields are described in [contracts/mcp-endpoint.md](contracts/mcp-endpoint.md#confirmation-elicitation). `tasks/update` carries the answer. The task completes with the outcome. |
| tasks, no elicitation | The task status is `working`, with `statusMessage` «Ожидает подтверждения мастера в Overseer». A «Claude просит подтвердить» card and a system notification appear (feature 028). The Overseer decision completes the task. |
| `elicitation.form`, no tasks | MRTR: `tools/call` returns `InputRequiredResult` with the same elicitation and an HMAC-SHA256-protected `requestState`. The retry with `inputResponses` applies the action. |
| neither | A tool result with `isError: true` and code `CONFIRMATION_UNSUPPORTED` (FR-038). |

**Rules**:
- The prepared action is held server-side as a **pending confirmation**. It records the action, its Russian description, its dependency guard (R7), the client capabilities, the creation time, and an expiry 10 minutes later.
- It ends in exactly one outcome: `CONFIRMED` (applied), `STALE`, `DECLINED`, `EXPIRED`, or `WITHDRAWN`.
- Elicitation `decline` and `cancel` both map to `DECLINED`.
- An answer that arrives after the outcome is ignored, and the existing outcome is returned.
- Withdrawal (FR-037):
  - the guard fails on a published state change;
  - access is disabled, the key replaced, or the application shut down;
  - the confirmation is on the dialog-task path and has had no `tasks/get` for 60 s. On the MRTR path no polling exists, so the confirmation ends at the 10-minute expiry.
- The `requestState` payload is `{confirmation_id, tool, sha256(arguments), expires_at}`. It is signed with a 32-byte secret generated each run and verified before use. A failed check is refused as `-32602` without revealing the cause.

**Rationale**:
- Tasks keep Claude free while the GM is busy at the table (FR-038).
- An elicitation inside the task's `input_required` is the path Claude Code serves («`elicitation/create` reaches a person in interactive terminal sessions»).
- MRTR covers dialog-only clients without long operations.
- The tasks spec places «input needed during execution» in task `inputRequests`, and keys must be unique for the task's lifetime.

**Alternatives rejected**:
- *Always show the card in the Overseer*: The user chose Claude's dialog first (Clarifications).
- *Encode the whole action in `requestState` with no server record*: Withdrawal, expiry, and the Overseer indicator could not work.

## R6. Application payload contracts

**Decision**:
- **Package**: a new protobuf package `fallout.terminal.agent.v1` (`proto/fallout/terminal/agent/v1/*.proto`) defines every tool's arguments and structured result.
- **Reuse**: It reuses `fallout.terminal.persistence.v1` messages for authored entities and `fallout.terminal.private.v1` results where an Overseer contract exists, so field meaning stays identical.
- **Encoding**: The adapter decodes arguments with `protojson.UnmarshalOptions{DiscardUnknown: false}`, so unknown fields are refused with the field name. It encodes `structuredContent` with `protojson.MarshalOptions{EmitUnpopulated: false}`, and mirrors the same JSON in one `text` content block.
- **Schemas**:
  - `inputSchema` and `outputSchema` are JSON Schema 2020-12, derived at startup from the message descriptors by `internal/agent/mcp/schema.go`.
  - Field names are lowerCamelCase.
  - Enums are string `enum` lists without `*_UNSPECIFIED`.
  - `oneof` becomes separate optional properties, with «ровно одно из» in the description.
  - `int64` and `uint64` become strings.
  - Leading proto comments become `description` text.
  - Golden files pin the result deterministically.
- **Exclusions**: MCP envelope structures are third-party schemas. They stay Go structs and are not duplicated in protobuf (Principle II).

**Rationale**: Constitution 8.5.0, Principle II. Reusing persistence messages means an authored node in a tool call has the same shape as in session JSON, which the playbooks teach.

**Alternatives rejected**:
- *`jsonschema-go` inference from Go structs*: Generated protobuf structs produce unusable schemas, and it adds a dependency.
- *A build-time protoc JSON Schema plugin*: It would need a new isolated tool module, and the runtime descriptor walk is under 300 lines and fully tested.

## R7. Parity and dependency guards

**Decision**:
- **Parity**: Every agent operation calls the same `*App` method the desktop service forwards to, through a narrow `agent.Overseer` port implemented in root composition (`agent_overseer.go`). It therefore shares the same locks (`coordinationCommandMu`), validation, publication, persistence, and logging. `approvalNotificationService` already calls `App` in-process the same way.
- **New App code**: The only new App surface is:
  - path-based session and player-configuration open and create (R10);
  - an `actor` parameter on internal authoring and facility-play helpers (R12);
  - the observers for activity and state (R9).
- **Staleness (FR-029)**: Each operation has a **dependency guard**. A guard pairs a fingerprint function over the current snapshot with the revision the App call expects.
  - Authoring and facility operations pass the captured authoring or facility revision straight to App, whose own check is the guard.
  - Player-request decisions match the captured `request_id`.
  - Activation, broadcast start and stop, and handover compare the broadcast identity, the active terminal, the controller, and the connected logical sessions.
  - Character operations compare a digest of the player configuration's roster.
  - Hacking operations compare the active terminal, the current hacking `PuzzleID`, and the puzzle's stage (in progress, solved, or locked out): a puzzle the GM or the players resolve keeps its ID.
- **Coordination revision**: App calls that require the coordination revision (character CRUD, `ReplaceTerminalGroups`) receive the *current* revision at apply time. If App refuses for coordination staleness while the guard still holds (a player navigated meanwhile), the agent retries up to three times.

**Rationale**:
- The coordination revision advances on every player navigation and hacking move. Using it directly would make every pending action stale, against Clarification Q3.
- The guard scopes staleness to what the action depends on, while App stays the sole validator.

**Alternative rejected**: *Add fine-grained revisions to control.* That needs protobuf, state, and test changes across control for no player-visible gain.

## R8. «Visible now» detection

**Decision**: During a broadcast, `apply_authoring_changes` builds its candidate session and compares the active terminal's player view before and after. The view comes from the pure `live.ExplainSession(session)` (the source of `DescribePresentation`), plus the terminal's `intro_text` and `hack_level`. It covers each node's player name, visibility, availability, and block texts, and each command's output text as players read it when they run the command: the frozen result of an executed state change, or the authored text.
- A difference means the step needs confirmation.
- No `change_character` change is visible now: during a broadcast every roster change is refused, as in the Overseer (FR-054).
- Deletions are always confirmed (FR-033).

**Rationale**:
- `ExplainSession` is exactly what the Overseer preview and the player projection use, so the detection agrees with what players see.
- The detection is pure, so it is testable without a broadcast.

## R9. Player-action history and event waits

**Decision**:
- **Feed**: `App.recordAuditEvents` already receives every `controlservice.AuditEvent`, which is the Principle VIII semantic trail. It gains an `activityObserver` fan-out to `agent.History`.
- **Entries**: Each entry stores the safe identifiers from the event: sequence, time, name category, logical session, terminal, command, request, decision, outcome, and puzzle.
- **Returns**: The coordinator does not audit a «НАЗАД» return request or its decision. They reach the history from published states instead: a state that gains a return request (`PendingTerminalNavigation` with direction `return`) adds TERMINAL_NAVIGATION_REQUESTED, and the first later state without it adds TERMINAL_NAVIGATION_DECIDED, its outcome read from where the players are and what the coordinator left (data-model.md § audit events). An end the state does not tell apart from other causes is recorded `superseded`, never as a GM decision. One case stays ambiguous: on a route of one point, the GM showing the target by hand also leaves the route empty, so it reads as approved.
- **Labels**: Character and item labels are resolved at read time from the current snapshot, so a renamed character reads with its current name.
- **Broadcast scope**: The history covers one broadcast. It is cleared on `broadcast.start` and on `broadcast.end` after waiters are released.
- **Cap**: 10 000 entries. Beyond that the oldest entries drop and the page reports `truncatedBeforeSequence`.
- **Waits**: `wait_for_game_event` registers a waiter on the history and on the state observer (R11), with kinds: decision needed, any player action, controller change, connect or leave, facility change, and broadcast end. It completes on the first match. With `after_sequence` it first replays matching entries, so a match ends the wait at once.
- **Polling**: The task's `pollIntervalMs` is 1000. Claude Code clamps it to 250–30 000 and re-reads it on every poll, which keeps detection within the 2 s goal (SC-004).

**Rationale**:
- The audit trail, which is also the retained log's source, keeps the history, the log, and the Overseer consistent. Returns, which the trail leaves out, come from the published states the Overseer shows.
- Names stay out of the retained log because history entries never reach the logger.

**Alternative rejected**: *Parse the retained log files.* That is forbidden by Principle VIII («not a source for replay») and by FR-030a.

## R10. Opening and creating files by path

**Decision**:
- **Sessions**: `session.Service` gains `CreateAt(ctx, path, name)` and `OpenAt(ctx, path)`. They factor out the native-dialog step of `Create` and `Open` and keep `writableTarget`, `userDocumentPath`, the bundled-demo refusal, `verifySessionContract`, `WriteAtomic`, and `activate`.
- **Player configurations**: `playerconfig.Service` gains `CreateAt` and `OpenAt` in the same way.
- **App**: `App.CreateSessionAt`, `App.OpenSessionAt`, `App.CreatePlayerConfigAt`, and `App.OpenPlayerConfigAt` run through the existing `runSessionCommand` and the player-configuration precondition, so the broadcast refusal and the facility and player-configuration reset are unchanged. Each also takes the authoring revision the agent call was decided or confirmed on (0 with no session open) and refuses, under `coordinationCommandMu`, when it is no longer current; the agent reports that as `STALE` with the current revision. The Overseer's dialog commands hold that lock while their dialog is open, so a session the GM opens meanwhile is never replaced or relinked unconfirmed (FR-036).
- **Agent path rules**, applied before App is called:
  - the path is absolute and `filepath.Clean(p) == p`;
  - the extension is `.json`, or `.md` for the run card;
  - the parent directory exists, and with symlinks resolved it lies outside the application bundle and the Application Support directory;
  - the path is at most 4096 bytes and contains no NUL;
  - creating a file over an existing one needs the confirmation of FR-025.

**Rationale**:
- One code path for dialog and path flows keeps parity.
- Path rules are enforced again at the privileged boundary (Principle IV).

## R11. Long operations (tasks)

**Decision**:
- **Store**: `agent.Operations` is an in-memory store owned by `internal/agent`.
- **Task IDs**: `t_` followed by 26 base32 characters from 128 random bits. That is printable ASCII, at most 128 characters, with no spaces.
- **Kinds and timing**:

  | Kind | Runs for | `pollIntervalMs` | `ttlMs` |
  |---|---|---|---|
  | Event wait | up to 60 min | 1000 | the requested limit + 3 600 000 |
  | Confirmation | up to 10 min | 1000 | 4 200 000 |
  | Session check | — | 2000 | 3 600 000 after completion |

- **Retention**: Finished results are kept at least 1 hour (FR-039, Claude Code guidance).
- **Abandoned waits**: An event wait with no `tasks/get` for 60 s ends as cancelled (FR-039). Without tasks, the HTTP request context cancels the wait when the client disconnects.
- **Disable and key replacement**: Running operations end as cancelled, and then the store is cleared. Afterwards every handle is unknown (FR-007).
- **Store limits**: at most 4 096 tasks. A finished task is never evicted before its retention ends, and a store full of tasks that are running or within their retention refuses with `OPERATION_LIMIT` (data-model.md § LongOperation).
- **Methods**:
  - `tasks/get` returns the `DetailedTask` union.
  - `tasks/update` accepts `inputResponses` only for an outstanding key.
  - `tasks/cancel` is cooperative and returns an empty acknowledgement.
  - An unknown or expired ID gets `-32602`, which also covers every ID after a restart.
- **Status mapping**:
  - `isError: true` tool results end as `completed`, as the spec requires.
  - `failed` is used only for internal JSON-RPC errors.
  - Disabling access and key replacement clear the store, so later polls get `-32602`.
- **Clients without tasks**:
  - `wait_for_game_event` runs synchronously up to min(limit, 50 s) and then returns «ничего не произошло». That keeps it inside Claude Code's 60 s per-request timer.
  - `check_session` runs synchronously.

**Rationale**: This follows the ext-tasks 2026-07-28 schema and the Claude Code «MCP tasks for server authors» guidance, quoted in the research notes.

## R12. Attribution in the Overseer

**Decision**:
- **Feed actor**: `domain.FacilityChange` gains a runtime-only `Actor` (`overseer` or `agent`). Proto `fallout.terminal.private.v1.FacilityChange` gains `FacilityChangeActor actor = 12`, where `UNSPECIFIED` reads as the Overseer. The control play builders take the actor. The desktop service passes the Overseer and the agent port passes the agent. The frontend renders «Claude».
- **Undo attribution**: `SessionStateEvent` gains an optional `authoring_change {actor, label, previous_authoring_revision, authoring_revision}`. When `actor` is the agent and `previous_authoring_revision` equals the frontend's `authoring.revision`, the Overseer pushes `{label: "CLAUDE: " + label, before: lastSaved, after: session}` onto its existing undo stack (feature 039, limit 20), even while its own save is in flight; that save is then refused as stale and its edits fall into the existing held-edit path. (Updated during implement: the first design skipped the entry while a save was in flight, which broke FR-018.)

**Rationale**: Undo exists only in `overseer.js` (`authoring.undo`), so the event must carry enough for the frontend to record the step. The step's label lets «ОТМЕНИТЬ: CLAUDE: …» tell the GM what is undone.

## R13. Handout pack and run card

**Decision**:
- **Session**: The pack covers the open session at its own path and writes no session JSON of its own (analysis decision C2, Local Agent Access parity). To pack at a new path, Claude first calls `create_session` or `open_session` there.
  - The pack calls a new `session.Service.WaitSaved(ctx)` through the `agent.Overseer` port. The method blocks until the ordered save worker holds no pending payload for the active session, or until `ctx` ends (bounded to 2 s by the caller). The pack then checks that the file holds the canonical session: it decodes with `domain.DecodeSession` (normalized with `domain.NormalizeTerminalGroups`, as the session service opens a file) to a session whose `domain.EncodeSession` equals that of the canonical session. A valid file the application did not write, such as a session saved before this feature and not changed since it was opened, therefore counts as saved; a file that holds another session does not.
  - The stored `playerConfig` reference, written relative by `session.Service.AssociatePlayerConfig`, must resolve from the session's folder to the open player configuration. A non-relative reference, a `Rel` error, or files on different volumes (different device IDs from `os.Stat`) refuse the pack with `NO_RELATIVE_LINK` (Clarification Q4).
- **Run card**: `internal/agent/runcard` renders a deterministic Russian Markdown document from the domain session and player configuration ([contracts/run-card.md](contracts/run-card.md)), with the header and notes Claude supplies inserted verbatim. It is written with `session.Storage.WriteAtomic` through a file port method in `agent_overseer.go`.
- **Order**:
  1. All checks. A missing player configuration is a problem, and only problems block the pack.
  2. The overwrite confirmation, if the run card exists.
  3. The session-saved verification.
  4. The run card.

## R14. Session check

**Decision**: A pure `domain.CheckSession(session, playerConfig, playerConfigResolved)` returns findings in the closed kinds of FR-047, with stable ordering and the IDs of the item concerned. It reuses the existing validation for the «Overseer would reject» problems. It adds a facility-graph reachability analysis:
- states reachable from the initial state through authored transitions;
- transitions referenced by commands, recovery programs, or recovery paths;
- capability blocks with no recovery reference;
- exact-one group membership;
- player-configuration resolution;
- roster field ranges.

The demo sessions are the zero-problem baseline (SC-010).

**Overseer counterpart**: `App.CheckSession` runs this function on the canonical session and player configuration. Both the desktop method `CheckSession` («ПРОВЕРИТЬ СЕССИЮ») and the agent's `check_session` call it, so the check is no agent-only rule (analysis decision C1, Local Agent Access parity).

**Rationale**: This is domain logic, so it belongs in `internal/domain` (Principle I). It is transport-independent and table-tested.

## R15. Conformance evidence

**Decision**:
- **Pin**: `tests/agent-conformance/` pins `@modelcontextprotocol/conformance`, with an exact version that is at least 2 weeks old when the work is implemented, in a committed `package-lock.json`.
- **Task**: `task agent:conformance` builds `tests/agent-conformance/fixture` and runs `conformance server --url http://127.0.0.1:<ephemeral>/mcp --requirements 2026-07-28 --expected-failures baseline.yml`.
- **Fixture**: a test binary that composes `internal/agent/mcp` with fakes and a fixture key. It plays the suite's reference tools that fit the agent service (`greet`, `slow_compute`, `failing_job`, `protocol_error_job`, `confirm_delete`, and the single-round elicitation tools) with fixture-only handlers registered under catalogue tools, so the tasks and MRTR checks run through the agent's own machinery.
- **Baseline**: It lists every failing check with its reason. The suite enforces the entries of the scenarios the 2026-07-28 requirements score: a scored check that fails without an entry, or passes with one, fails the run. The scenarios the requirements do not score (the tasks extension and the pending scenarios) only run and are reported, so their entries are a record that the suite does not check.
- **When it cannot run**: If the suite cannot send an `Authorization` header, the fixture accepts requests on its ephemeral port with a fixture-only authenticator. That authenticator is never compiled into the application. An unavailable run is `NOT RUN`.

**Rationale**: The constitution requires conformance evidence, and the suite validates every message against the 2026-07-28 JSON schema (`wire-schema-valid`).

## R16. Playbooks (server skills)

**Decision**:
- **Location**: `internal/agent/playbooks/skills/<name>/SKILL.md`, plus `references/*.md`, embedded with `embed.FS`. The four names are `build-terminal-pack`, `run-live-game`, `design-facility-scenario`, and `rehearse-session`.
- **Frontmatter**: `name`, a Russian `description`, and `metadata.application-version`.
- **Manifest**: `skill://<name>/SKILL.md` and `skill://<name>/references/<file>.md`, with `sha256:` digests and sizes computed once at startup.
- **Capability**: `io.modelcontextprotocol/skills` advertised as `{}` under `capabilities.extensions` in `server/discover`, as [contracts/mcp-endpoint.md § Methods](contracts/mcp-endpoint.md#methods) shows. The `directoryRead` flag is omitted, which the extension treats as not declared, so `resources/directory/read` is not served. The playbook files are reached through `skills/list`, `skills/get`, and `resources/read`.
- **Caching**: `skills/list` and `skills/get` answer with `ttlMs: 3600000` and `cacheScope: "public"`.
- **Size**: each file at most 100 KB and each skill at most 400 KB (the Claude Code limits), checked by a test.
- **Examples**: Fenced ```` ```json tool=<name> ```` examples are extracted by a test and run through the agent service against the demo sessions. Every example must pass validation (FR-050, SC-009).

**Rationale**:
- These are the skills extension rules: the directory name equals `name`, the manifest is complete, and digests are verified.
- A version bump changes the digests, so Claude Code asks again under «Allow this version» when the skills change.

## Constitution amendment (prerequisite, done)

`.specify/memory/constitution.md` was amended from 8.4.0 to 8.5.0 on 2026-11-30, as Clarification Q1 decided:
- a new «Local Agent Access» section;
- reconciled Principles I–IV and Secret and Credential Governance;
- dependency rules for `internal/agent/`;
- the agent verification gates;
- planning and review obligations.

The Sync Impact Report at the top of the file lists every change.
