# Implementation Plan: Overseer MCP Server for Claude

**Branch**: `043-overseer-mcp-server` | **Date**: 2026-11-30 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `/specs/043-overseer-mcp-server/spec.md`

**Artifacts**: [research.md](research.md) · [data-model.md](data-model.md) · [quickstart.md](quickstart.md) · [contracts/](contracts/): [agent-v1.proto](contracts/agent-v1.proto), [agent-tools.md](contracts/agent-tools.md), [mcp-endpoint.md](contracts/mcp-endpoint.md), [desktop-bridge.md](contracts/desktop-bridge.md), [playbooks.md](contracts/playbooks.md), [run-card.md](contracts/run-card.md)

## Summary

The running application serves a local MCP endpoint at `http://127.0.0.1:3691/mcp`. It speaks protocol revision 2026-07-28 over stateless Streamable HTTP, with the skills and tasks extensions and form elicitation. It is off by default and the Overseer turns it on in a new «ПОМОЩНИК CLAUDE» panel. A random access key kept in the OS secure store protects it.

Through 20 tools Claude can:
- read the session and the game situation;
- prepare content in atomic steps;
- run live play;
- wait for game events;
- check a session;
- maintain characters;
- write a terminal handout pack with a generated run card.

Every operation calls the same `*App` method the desktop service uses, so validation, revisions, publication, persistence, and logging stay identical. The session check is shared with a new Overseer action, «ПРОВЕРИТЬ СЕССИЮ». The pack covers only the open session at its own path, plus a run card. Player-visible and destructive actions wait for the GM's confirmation: in a Claude Code dialog carried by an MCP task, or in an Overseer card when the client has no dialogs. Four Russian playbooks ship embedded as server skills.

The protocol adapter is a narrow in-repo package, because the official Go SDK lacks the tasks extension (research R2). Tool payloads are protobuf messages in a new `fallout.terminal.agent.v1` package, exposed as ProtoJSON.

## Technical Context

- **Language/Version**: Go 1.27, plus browser JavaScript modules with Node.js 26.13.0+ build and test tooling.
- **Primary Dependencies**: Wails v3.0.0, `connectrpc.com/connect/v2` v2.0.0, `google.golang.org/protobuf` v1.36.12 (`protojson` and `protoreflect` for agent payloads and schemas), `@connectrpc/connect` and `@connectrpc/connect-web` 2.1.2, Vite 8.3.4, and Playwright 1.64.0.
  - The application module gets **no new Go dependency**. The MCP adapter uses only the standard library (`net/http`, `encoding/json`, `crypto/*`, `embed`).
  - A new test-only npm workspace `tests/agent-conformance/` pins `@modelcontextprotocol/conformance` exactly (research R15).
- **Storage**:
  - Session and player-configuration JSON version 1 are unchanged.
  - A new `<Application Support>/agent-access.json` holds the preference, version 1, defined in protobuf.
  - The access key lives in the OS secure store.
  - Confirmations, long operations, the player-action history, and listen streams are in process memory only.
- **Testing**:
  - Colocated Go tests with fakes for the App port, secure store, clock, and randomness.
  - An HTTP-level adapter test with `httptest` on a loopback listener.
  - Golden files for tool schemas and run cards.
  - Playbook example execution against the demo sessions.
  - Playwright journeys for the panel and the confirmation cards.
  - The MCP conformance suite.
  - `task test:race`.
- **Target Platform**: The Wails desktop application on `darwin/arm64`, `windows/amd64`, `windows/arm64`, `linux/amd64`, and `linux/arm64`. The agent client is Claude Code on the same computer.
- **Project Type**: A Go modular desktop monolith with a Wails Overseer frontend and an embedded static-HTTP/ConnectRPC player frontend, plus a new loopback MCP endpoint.
- **Performance Goals**:
  - Claude learns of a decision-needed event within 2 s in 95% of trials and within 5 s in all trials (SC-004), using a 1 s poll interval.
  - Reads of the demo session answer in under 200 ms.
  - A 500-change authoring step validates and saves within the existing autosave latency.
  - The listener starts in under 100 ms after enable.
- **Constraints**:
  - Loopback only, with the key on every request, no `Origin`, and the exact `Host`.
  - At most 4 listen streams, 32 requests in flight, and 4 MiB bodies.
  - Parity with Overseer operations.
  - Narrow Wails bindings: 52 methods and 9 events.
  - Server-authoritative state, JSON version 1 compatibility, and shutdown within the existing 5 s budget (agent first, at most 2 s).
- **Scale/Scope**:
  - Up to 4 concurrent agent connections.
  - Up to 4 096 long operations in the store, including finished ones within their retention.
  - Player-action history up to 10 000 entries per broadcast.
  - Sessions up to the existing domain caps (`MaxTerminals = 1000`, `MaxNodes = 100000`).
  - One Overseer process and one active broadcast.

## Constitution Check

*GATE: Must pass before Phase 0 research and be re-checked after Phase 1 design.*

The constitution was amended to **8.5.0** on 2026-11-30 as the first planning step (Clarification Q1, research «Constitution amendment»). The checks below use 8.5.0.

**Pre-research gate: PASS. Post-design re-check: PASS.**

- [x] **Runtime ownership stays within the governed boundaries.**
  - `internal/agent/` holds the core service, `internal/agent/mcp/` the protocol, `internal/agent/runcard/` the renderer, and `internal/agent/playbooks/` the skills. None of them imports Wails.
  - `domain.CheckSession` belongs to `internal/domain/`.
  - Path-based open and create belong to `internal/session/` and `internal/playerconfig/`.
  - Root composition owns the listener, the key, the preference, the desktop methods, and events. `frontend/overseer/` gets the panel and cards. `frontend/client/` is unchanged.
- [x] **Cross-boundary contracts are documented.** The MCP methods, admission checks, results, and errors are in [mcp-endpoint.md](contracts/mcp-endpoint.md). The 20 tools, each with its Overseer counterpart, confirmation rule, and guard, are in [agent-tools.md](contracts/agent-tools.md). The 6 new desktop methods, 2 events, and the changed `FacilityChange` and `SessionStateEvent` are in [desktop-bridge.md](contracts/desktop-bridge.md).
- [x] **Shared state stays server-authoritative.** Every agent change is an App call with the App's own revision check. Players converge through the existing streams. Agent confirmations never block players (FR-029).
- [x] **Privileged exposure stays narrow.** No generic dispatcher exists: the adapter dispatches 11 methods and 20 tools. Paths are validated again in Go (R10). CSP and player-origin checks are untouched. Public-access secrets are never exposed, and public access appears only as a redacted state. The endpoint never shares the player listener or the tunnel (Principle IV, Local Agent Access).
- [x] **Session and player-config compatibility holds.** No JSON shape change. The pack writes no session JSON of its own. The open session is saved only by the existing autosave at its own path, so unknown fields are kept (R13).
- [x] **Runtime-only state stays out of persistent JSON.** Confirmations, tasks, history, streams, the feed actor, and the authoring attribution are runtime-only.
- [x] **New dependencies have a documented need.** No new Go module. The conformance npm package is test-only, pinned exactly, and locked. New protobuf files are generated through the pinned `tools/protoc-gen-go`.
- [x] **Verification uses the configured gates.** The table below lists them. Conformance or a real client may be unavailable, and is then reported `NOT RUN`.
- [x] **Naming follows file conventions.** Go follows the Google Go Style Guide through `.claude/skills/go-code-quality-review/SKILL.md`. Protobuf follows Buf lint with `UNSPECIFIED` zero values. UI copy is Russian uppercase, as in the Overseer.
- [x] **Local Agent Access parity and Principle IV.** Every tool has an Overseer counterpart, and no agent-only domain rule or capability exists:
  - `check_session` and the overview's check results call `App.CheckSession`, which the Overseer's «ПРОВЕРИТЬ СЕССИЮ» also calls.
  - `write_handout_pack` checks the open session, confirms its autosave at its own path, and writes the run card that the File access clause permits. It never writes a session copy elsewhere.
  - `wait_for_game_event` and the player-action history are read-only projections of activity the Overseer already sees live and in its retained log. They add no authority.
- [x] **Principle II.** Tool arguments and results are `fallout.terminal.agent.v1` messages. MCP envelope structures are third-party schemas, kept as Go structs and not duplicated (R6).
- [x] **Principle III.** The only non-ConnectRPC RPC is the governed agent endpoint, with no player or Overseer UI traffic.
- [x] **Principle VIII and Local Agent Access observability.** `agent.*` records carry a correlation ID, safe IDs, and revisions, and reads are aggregated ([mcp-endpoint.md § Logging](contracts/mcp-endpoint.md#logging-fr-056-fr-057)). App operations keep their existing records. No names, text, paths, or keys are logged.
- [x] **Principle IX (demo).** No session-driven behavior is added, so the demo sessions need no new paths. They serve as baselines: zero check problems, run-card goldens, and playbook examples (FR-047, SC-005, SC-009, SC-010).
- [x] **Secret and Credential Governance.** The key is in the OS secure store only, and the runtime keeps a hash. It is returned once in `connection_command` and never read back. It appears in no event, log, status, or fixture. The panel discloses the client-side copy. Replacing the key revokes the old one at once (R4).

## Project Structure

### Documentation (this feature)

```text
specs/043-overseer-mcp-server/
├── spec.md
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
├── contracts/
│   ├── agent-v1.proto
│   ├── agent-tools.md
│   ├── mcp-endpoint.md
│   ├── desktop-bridge.md
│   ├── playbooks.md
│   └── run-card.md
├── checklists/requirements.md
└── tasks.md            # /speckit-tasks
```

### Source Code (repository root)

```text
proto/fallout/terminal/
├── agent/v1/agent.proto                 # NEW: tool payloads (from contracts/agent-v1.proto)
├── config/v1/agent_access.proto         # NEW: AgentAccessPreferences, AgentServerConfig
├── config/v1/config.proto               # + ApplicationConfig.agent_server
├── agentaccess/v1/agent_access.proto    # NEW: panel/card bridge messages (own package: agent.v1 imports private.v1)
├── private/v1/coordination.proto        # + FacilityChange.actor, FacilityChangeActor
└── private/v1/runtime.proto             # + SessionStateEvent.authoring_change
internal/
├── agent/                               # NEW: transport-independent agent service
│   ├── doc.go, imports_test.go          # ownership; import boundary (no Wails, no MCP SDK)
│   ├── service.go                       # handler registry, dispatch, outcomes, agent.* records
│   ├── catalogue.go                     # the 20 tools: descriptors, annotations, rules, guards
│   ├── overseer.go                      # Overseer port and Snapshot (implemented in root)
│   ├── status.go                        # get_status
│   ├── read.go                          # overview, terminal, facility, preview, dependencies
│   ├── authoring.go                     # AuthoringChange → candidate session, visible-now (live.ExplainSession), groups
│   ├── situation.go                     # get_situation
│   ├── history.go                       # player-action history, list_player_actions
│   ├── wait.go                          # wait_for_game_event
│   ├── live.go                          # live actions → App calls
│   ├── files.go                         # path rules, open/create, handout pack
│   ├── check.go                         # check_session over App.CheckSession
│   ├── characters.go                    # list_characters, change_character
│   ├── confirm.go                       # PendingConfirmation, paths, outcomes, withdrawal
│   ├── guard.go                         # DependencyGuard kinds
│   ├── operations.go                    # long-operation store (tasks)
│   ├── describe.go                      # Russian effect lines for confirmations
│   ├── mcp/                             # NEW: MCP 2026-07-28 adapter
│   │   ├── handler.go                   # admission, JSON-RPC, dispatch
│   │   ├── auth.go                      # key format, SHA-256 verifier, constant-time compare
│   │   ├── discover.go tools.go tasks.go skills.go listen.go
│   │   ├── schema.go                    # descriptor → JSON Schema 2020-12
│   │   ├── state.go                     # requestState HMAC
│   │   └── testdata/schemas/*.json      # golden schemas
│   ├── runcard/                         # NEW: run-card renderer + goldens
│   └── playbooks/                       # NEW: embedded skills + manifest
├── domain/check.go                      # NEW: CheckSession
├── domain/facility.go                   # + FacilityChange.Actor
├── control/feed.go, facility.go, scene.go   # actor through play builders
├── session/service.go                   # + CreateAt/OpenAt (dialog step factored out), WaitSaved
├── playerconfig/service.go              # + CreateAt/OpenAt
└── platform/keychain.go, paths.go       # + agent-access credential service/port, agent-access.json path
app.go, app_contract.go                  # path commands, CheckSession, actor params, observers, adapters
agent_access.go                          # NEW: access controller: key, listener, snapshot, events, card sink
agent_access_settings.go                 # NEW: agent-access.json preference store
agent_overseer.go                        # NEW: agent.Overseer port implementation over *App (research R7)
desktop_service.go                       # + 6 methods
approval_notifications.go                # + agent confirmation notifications
main.go, wails_host.go                   # compose agent; register events; shutdown order
frontend/overseer/src/
├── index.html, overseer.css             # «ПОМОЩНИК CLAUDE» section, confirmation cards, «ПРОВЕРИТЬ СЕССИЮ» report
├── desktop-api.js                       # 6 methods, 2 events, actor and attribution adapters
└── overseer.js                          # panel, cards, check report, «Claude» author, CLAUDE undo entries
scripts/wails-bindings-check.sh          # 52 methods / 9 events
scripts/secret-leak-check.sh             # agent key fixtures and agent outputs
tests/browser/agent-access.spec.mjs, agent-authoring.spec.mjs, agent-confirmation.spec.mjs, session-check.spec.mjs   # NEW
tests/agent-conformance/                 # NEW: package.json, lock, fixture/main.go, baseline.yml
Taskfile.yml                             # + agent:conformance
docs/agent-access.md, README.md, ARCHITECTURE.md, SECURITY.md, docs/runtime-logs.md   # user/dev docs
```

**Structure decision**:
- The agent core sits in `internal/agent/`, separate from root composition, so it stays testable with fakes and free of Wails (Local Agent Access, Dependency Rules).
- It reaches behavior only through the `agent.Overseer` port. The root `agentOverseer` in `agent_overseer.go` implements that port by calling `*App`, as `approvalNotificationService` already does.
- Domain analysis (`CheckSession`) and file-path flows live in their owning packages.

## Contract and State Design

### Persistent JSON

- **Unchanged**: session and player-configuration version 1. No field is added.
- **Pack output**: The pack writes no session JSON of its own. It confirms that the open session's autosave at its own path is complete and that its relative `playerConfig` link resolves, then writes the run card atomically (R13).
- **New file**: `agent-access.json`, version 1, with strict decode, quarantine, and atomic writes ([desktop-bridge.md § Persisted settings](contracts/desktop-bridge.md#persisted-settings)).

### Wails Bridge and Runtime Events

- **New methods**: `GetAgentAccess`, `EnableAgentAccess`, `DisableAgentAccess`, `ReplaceAgentAccessKey`, `DecideAgentConfirmation`, and `CheckSession`.
- **New events**: `agent-access-status` and `agent-confirmations`.
- **Changed payloads**: `SessionStateEvent.authoring_change`, which drives the «CLAUDE: …» undo entries, and `FacilityChange.actor`.
- **Binding check**: updated in steps — 50 and 8 after US1, 51 and 9 after US4, 52 and 9 after US7.
- **The one-time `connection_command`**: never evented or stored.

### Protobuf, MCP, and HTTP Assets

- **Protobuf**:
  - new `fallout.terminal.agent.v1`;
  - new `config.v1/agent_access.proto` and `agentaccess.v1/agent_access.proto`;
  - additive fields on `FacilityChange`, `SessionStateEvent`, and `ApplicationConfig`.
  - Buf lint, drift, and breaking checks apply.
- **MCP endpoint**: [mcp-endpoint.md](contracts/mcp-endpoint.md) covers:
  - admission order;
  - 11 methods;
  - tool results as `complete`, `input_required` (MRTR), or `task`;
  - the elicitation schema;
  - the `requestState` HMAC;
  - error codes `-32020`, `-32021`, `-32022`, `-32601`, and `-32602`.
- **Unchanged**: the player ConnectRPC and the static assets.

### Runtime-State Lifecycle

| State | Created | Cleared |
|---|---|---|
| Listener | Enable, or startup with the preference on | Disable, key replacement (restarts), shutdown |
| Listen streams | `subscriptions/listen` | Client close, disable, key replacement, shutdown |
| Pending confirmations | A confirmed tool call | Outcome, withdrawal triggers |
| Long operations | Task-returning calls | TTL, store cap without early eviction, disable, key replacement, shutdown |
| Player-action history | `broadcast.start` | `broadcast.end` |

The state observer is a fan-out from `App.publishSessionState` and `App.publishCoordinationState`, next to `coordinationStateObserver`. It drives withdrawal and waits.

### Platform, Tunnel, and Packaging

- **Secure store**: a new credential service name next to the public-access one, with the same backends (Keychain, Credential Manager, Secret Service). Development profiles use the `.dev` suffix.
- **Tunnel**: no change. The tunnel upstream stays `127.0.0.1:3690`, so 3691 is never forwarded.
- **Packaging**: The playbooks are embedded with `embed.FS`, so no new resource files are needed. `task package` and the five-target release are unchanged.

## Implementation Phases

### Phase 0: Research and Decisions (done)

[research.md](research.md) R1–R16 and the constitution amendment to 8.5.0.

### Phase 1: Contracts and Data Design (done)

The contracts and [data-model.md](data-model.md). The post-design Constitution Check passes.

### Phase 2: Foundations (no UI)

1. **Protobuf**: Add `agent/v1`, `config/v1/agent_access.proto`, `agentaccess/v1/agent_access.proto`, and the additive fields, then generate. Buf lint, drift, and breaking checks pass.
2. **`internal/domain`**: `CheckSession` with table tests, where the demo sessions give zero problems.
3. **`internal/agent` core**: the port and snapshot, the catalogue, the service with `agent.*` records, the long-operation store, the dependency guards, the confirmation engine (every path, outcome, and withdrawal trigger), and the description helpers. The confirmation engine is shared by US2, US4, US5, and US8, so it is built here.
4. **`internal/agent/mcp`**:
   - admission and key verification;
   - JSON-RPC;
   - `server/discover`, `tools/list`, and `tools/call` plumbing with a fake service;
   - the descriptor → JSON Schema converter and its goldens;
   - tasks, `requestState`, listen streams, and skills.
5. **`internal/agent/playbooks`**: the manifest, limits, and skeleton playbooks.
6. **Composition hooks**: the state-observer fan-out in `app.go`, and the snapshot part of `agent_overseer.go`.

Story-specific foundations move into their stories:
- the agent credential service and preference path go to US1;
- `FacilityChange.Actor` and the control feed actor go to US4;
- `CreateAt`/`OpenAt` and the run-card renderer go to US5.

### Phase 3: Agent Service and Composition (vertical slices by user story)

1. **US1, connect**:
   - the agent credential service and the `agent-access.json` path in `internal/platform`;
   - `agent_access_settings.go`: the preference store;
   - `agent_access.go`: key lifecycle, listener start and stop, the snapshot, and the 4 panel desktop methods and the status event;
   - `get_status`;
   - the panel UI;
   - J1 admission tests;
   - the Playwright `agent-access.spec.mjs`.
2. **US2, prepare**:
   - the read tools (2–6);
   - `apply_authoring_changes` (candidate builder, validation mapping);
   - `replace_terminal_groups`;
   - the `SessionStateEvent` attribution and the frontend «CLAUDE» undo entry;
   - the Playwright `agent-authoring.spec.mjs`.
3. **US3, watch**:
   - the history observer;
   - `get_situation`, `list_player_actions`, and `wait_for_game_event` as a task;
   - situation parity tests.
4. **US4, live control**:
   - `FacilityChange.Actor` and the control feed actor;
   - `perform_live_action` with every action and its guard;
   - the Overseer-card sink, `DecideAgentConfirmation`, and the `agent-confirmations` event;
   - cards with system notifications;
   - the «Claude» feed author;
   - the Playwright `agent-confirmation.spec.mjs`.
5. **US5, pack**: `CreateAt`/`OpenAt`, path rules, `open_session`, `create_session`, the player-config tools, the run-card renderer, and `write_handout_pack` over the open session.
6. **US7, check**: `App.CheckSession`, the `CheckSession` desktop method, the «ПРОВЕРИТЬ СЕССИЮ» report, `check_session` as a task, seeded-problem tests, and the Playwright `session-check.spec.mjs`.
7. **US6, playbooks**: final Russian content, and the example-execution tests against the demo sessions. These come after US7, because the examples call `check_session`.
8. **US8, characters**: `change_character` with the roster guard. During a broadcast every roster change is refused with `BROADCAST_RUNNING`, as in the Overseer (FR-033, FR-054).

### Phase 4: Integration and Packaging

1. **Race and shutdown**: Run `task test:race` on the endpoint, confirmations, tasks, and the observers. Test shutdown with open streams and tasks within 2 s.
2. **Conformance**: Add `tests/agent-conformance` and `task agent:conformance`. Record the baseline, and copy every entry with its reason into [Conformance Baseline](#conformance-baseline).
3. **Leak scan**: Add the agent key fixtures to `secret-leak:check`, and scan the responses, logs, events, and written files.
4. **Documentation**: `docs/agent-access.md` covers setup, the connection command, key replacement, privacy disclosure, and troubleshooting. Also update the README section, ARCHITECTURE (the agent boundary), and docs/runtime-logs (`agent.*` records).
5. **Release check**: Run `task package` on the host, then the quickstart J1–J7 with a real Claude Code.

## Verification Plan

| Surface | Automated check | Interactive/manual check | Expected result |
|---|---|---|---|
| Domain, control, session, playerconfig | `task test` | — | `CheckSession` matches the seeded findings, and the demo sessions give 0 problems. Path flows match the dialog flows. The feed actor is set. |
| Agent service | `task test` | — | Every tool matches its App counterpart, including refusals. Every guard kind, confirmation outcome, and withdrawal trigger is covered. History mapping and waits work. Playbook examples pass. |
| MCP adapter | `task test` (httptest loopback) | quickstart J1 step 4 | Admission refusals work: 401, 403, 421, 413, 415, 406, 400 with -32020 and -32022, 404 with -32601, 429, and 503. The discover, tools, skills, tasks, and listen shapes are correct. The `requestState` tamper check works. |
| Concurrency | `task test:race` | J4 steps 3–4 | Overseer and Claude decisions race without a double apply. Shutdown with open streams and tasks finishes within 2 s. |
| Go quality | `go fix ./...`, `task fmt:check`, `task vet`, `task lint` | — | Clean. |
| Contracts | `task proto:check`, `task proto:breaking`, `task bindings:check` | — | Additive changes only, with 52 methods and 9 events. |
| Secrets | `task secret-leak:check` | — | The key appears nowhere outside the one-time result and the secure store. |
| Overseer frontend | `task frontend:build`, `task browser:test` (`agent-access`, `agent-authoring`, `agent-confirmation`, `session-check`) | `task dev` + J1, J2, J4, J6 | The panel states, one-time command, cards, «ПРОВЕРИТЬ СЕССИЮ» report, «Claude» author, and «CLAUDE» undo all work. |
| Player browser | the existing `task browser:test` suite | J3, J4 | Unchanged with access off, and Claude's changes appear without a reconnect. |
| Protocol conformance | `task agent:conformance` | — | Passes the 2026-07-28 requirements except the entries listed in [Conformance Baseline](#conformance-baseline). `NOT RUN` if unavailable. |
| Package | `task package` | packaged double-click + J1 | Playbooks are embedded, and the endpoint starts after enable without a Terminal. |
| Real client | — | quickstart J1–J7 with Claude Code ≥ v2.1.331 | Pass, or `NOT RUN` per journey with the client limitation stated. |

## Conformance Baseline

Constitution 8.5.0 (Local Agent Access, Protocol) requires every unmet requirement of the pinned conformance suite to be listed here with its reason.

Run on 2026-12-01 with `task agent:conformance` (`@modelcontextprotocol/conformance` 0.2.0-alpha.12, `--requirements 2026-07-28`) against the fixture in `tests/agent-conformance/fixture`: 136 checks pass, 40 fail, 2 warn, and the run exits 0 with the baseline below. The fixture plays the suite's reference tools that fit the agent service (`greet`, `slow_compute`, `failing_job`, `protocol_error_job`, `confirm_delete`, and the single-round elicitation tools of the MRTR scenarios) with fixture-only handlers registered under catalogue tools, so the tasks and MRTR checks run through the agent's real argument decoding, long operations, tasks, confirmations, and `requestState` signing. Every row is copied from `tests/agent-conformance/baseline.yml` with its reason; each entry names one check, so the scenario's other checks stay enforced. No `wire-schema-valid` check fails, so every message the server sent matched the 2026-07-28 schema.

With `--requirements`, the suite checks the baseline only against the scenarios the revision scores: a scored check that fails without an entry, or passes with one, fails the run. The scenarios the revision does not score (the `tasks-*` extension scenarios and the pending `json-schema-2020-12` and `http-custom-header-server-validation`) still run and are reported. Their failing checks are listed in the second table, but the suite does not enforce those entries.

### Scored: enforced

| Conformance check | Reason it is unmet |
|---|---|
| `dns-rebinding-protection:localhost-host-valid-accepted` | Deliberate policy (research R4, contracts/mcp-endpoint.md check 2): the endpoint refuses every request that carries an Origin header, including localhost origins, because browsers always send Origin and a local agent client never does. This closes DNS rebinding without an origin allowlist. |
| `caching:sep-2549-prompts-list-caching-hints`<br>`input-required-result-non-tool-request:sep-2322-non-tool-incomplete`<br>`caching:sep-2549-resources-templates-list-caching-hints`<br>`completion-complete:completion-complete`<br>`prompts-get-embedded-resource:prompts-get-embedded-resource`<br>`prompts-get-simple:prompts-get-simple`<br>`prompts-get-with-args:prompts-get-with-args`<br>`prompts-get-with-image:prompts-get-with-image`<br>`prompts-list:prompts-list` | The server declares no prompts, completions, or resource templates (contracts/mcp-endpoint.md § Methods: 11 methods only), so -32601 Method not found is the correct answer for an undeclared capability. |
| `resources-read-binary:resources-read-binary`<br>`resources-read-text:resources-read-text`<br>`resources-templates-read:resources-templates-read`<br>`server-stateless:sep-2575-http-server-no-independent-requests-on-stream`<br>`server-stateless:sep-2575-missing-capability-http-400`<br>`server-stateless:sep-2575-server-no-log-without-loglevel`<br>`server-stateless:sep-2575-server-rejects-undeclared-capability`<br>`tools-call-audio:tools-call-audio`<br>`tools-call-embedded-resource:tools-call-embedded-resource`<br>`tools-call-error:tools-call-error`<br>`tools-call-image:tools-call-image`<br>`tools-call-mixed-content:tools-call-mixed-content`<br>`tools-call-simple-text:tools-call-simple-text`<br>`tools-call-with-progress:tools-call-with-progress` | The scenario drives a tool, resource, or diagnostic fixture of the suite's reference server that the agent service has no counterpart for (test_* content and diagnostic tools, test:// resources). The agent server exposes only its fixed 20-tool domain catalogue and its playbook resources, so the check cannot run or fails on the unknown name. The fixture plays only the reference tools that fit the agent service (fixture/main.go suiteTools). |
| `input-required-result-basic-elicitation:sep-2322-elicitation-incomplete`<br>`input-required-result-basic-list-roots:sep-2322-list-roots-incomplete`<br>`input-required-result-basic-sampling:sep-2322-sampling-incomplete`<br>`input-required-result-multi-round:sep-2322-multi-round-r2`<br>`input-required-result-multiple-input-requests:sep-2322-multiple-inputs-incomplete` | The agent's only input request is the GM's confirmation: one elicitation/create form keyed `confirm-<n>`, asked once per call (contracts/mcp-endpoint.md § Tool results). The checks need the reference fixture's own key (user_name), sampling or roots/list requests, or a second round, which the agent never asks for, so the fixture does not play test_input_required_result_sampling, _list_roots, or _multiple_inputs. |
| `input-required-result-capability-check:sep-2322-respect-client-capabilities` | A client with neither the tasks extension nor elicitation has no confirmation path (research R5), so the agent sends no elicitation/create and ends the call with CONFIRMATION_UNSUPPORTED as a tool error. The check expects a sampling-only InputRequiredResult, and the agent never asks for sampling. |
| `input-required-result-ignore-extra-params:sep-2322-ignore-unexpected-params` | SHOULD-level (warning): the agent reads inputResponses only on an MRTR retry, which carries the signed requestState (contracts/mcp-endpoint.md § requestState). The check sends them without requestState, so the call starts again and asks for a new confirmation instead of completing. |
| `server-stateless:sep-2575-server-sends-tools-list-changed-on-subscription` | SHOULD-level (warning): the catalogue and the playbooks are fixed for each application version, so the server never mutates its tool list during a run and never sends notifications/tools/list_changed (contracts/mcp-endpoint.md § Methods, subscriptions/listen). The check mutates the list through a reference-server fixture. |

### Not scored: recorded, not enforced

| Conformance check | Reason it is unmet |
|---|---|
| `json-schema-2020-12:json-schema-2020-12-tool-found` | Pending: the check drives the reference tool json_schema_2020_12_tool, which the agent service has no counterpart for. |
| `http-custom-header-server-validation:sep-2243-server-decode-base64`<br>`http-custom-header-server-validation:sep-2243-server-no-xmcp-tool`<br>`http-custom-header-server-validation:sep-2243-server-reject-invalid-param-chars`<br>`http-custom-header-server-validation:sep-2243-server-reject-param-mismatch`<br>`http-custom-header-server-validation:sep-2243-server-validate-param-match` | Pending: no agent tool declares x-mcp-header annotations, so the custom-header requirements of SEP-2243 are not testable against this server. |
| `tasks-mrtr-input:tasks-mrtr-partial-fulfillment` | Tasks extension: the agent asks for one confirmation at a time, so the fixture does not play multi_input, whose two inputs are pending at once. |
| `tasks-mrtr-composition:sep-2663-mrtr-synchronous-before-task-creation` | Tasks extension: a client with the tasks extension and elicitation is asked inside a task (research R5); the agent never escalates an MRTR round to a task, so the fixture does not play test_tool_with_task. |
| `tasks-required-task-error:sep-2663-server-returns-missing-capability-when-required` | Tasks extension, research R11: a long operation runs synchronously for a client without the extension, so no agent tool requires it and the endpoint never answers -32021 for it. The check calls failing_job without the extension and gets its tool error. |
| `tasks-request-headers:tasks-headers-tolerate-mcp-method-on-tools-call` | Tasks extension: the check expects greet's text to be the reference fixture's «Hello, sep-2243!». An agent tool result's text is the result's ProtoJSON (contracts/mcp-endpoint.md § Tool results), so the fixture plays greet with get_status, whose text differs. The routing header itself is tolerated: the call completes. |

## Project-Specific Complexity Factors

- A second privileged client running concurrently with the Overseer UI, which needs dependency guards and races with Overseer decisions.
- Three confirmation paths over one outcome model (dialog task, Overseer card, MRTR), plus withdrawal driven by published state.
- A stateless protocol with a stateful UX: connections are inferred from listen streams, and a client disconnect is inferred from polling gaps.
- A frontend-only undo history fed by a backend-originated change.
- Schema derivation from protobuf descriptors that has to match what Claude Code accepts (flattened root, property-name rules).
- Concurrent lifecycle and shutdown across the agent listener, streams, tasks, Wails, persistence workers, and the player server.

## Complexity Tracking

The deviation from Principle III that the feature requires is governed by the 8.5.0 amendment, «Local Agent Access», and is not an exception. One exception is recorded:

| Violation | Rationale | Owner | Duration | Rejected simpler alternative |
|---|---|---|---|---|
| Local Agent Access, Observability: a `tools/call` of a state-changing tool refused at check 4 (busy) writes no correlated `agent.request` and `agent.outcome` pair. It is counted per tool and minute as `agent.busy` with a `count`. | Busy refusals come when the endpoint is saturated. One pair per refusal lets an authenticated client grow the retained log without bound exactly while the server sheds load (second code review). The count keeps every attempt in the log, and the throttled `agent.auth.refused` (`in_flight`) keeps when it happened. | Project owner | Until a constitution amendment allows aggregating saturation refusals or the exception is reverted; reviewed at the next amendment. | Writing the pair for every busy refusal, as the constitution asks. Writing it only for the first busy refusal of a tool in a minute, which still leaves the rest uncorrelated and adds a second mechanism. |
