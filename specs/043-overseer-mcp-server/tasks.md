---
description: "Task list for the Overseer MCP Server for Claude"
---

# Tasks: Overseer MCP Server for Claude

**Input**: Design documents from `/specs/043-overseer-mcp-server/`: `plan.md`, `spec.md`, `research.md`, `data-model.md`, `quickstart.md`, and `contracts/` (`agent-v1.proto`, `agent-tools.md`, `mcp-endpoint.md`, `desktop-bridge.md`, `playbooks.md`, `run-card.md`)

**Prerequisites**: Constitution 8.5.0 («Local Agent Access») is already amended in this branch. No task changes it.

**Testing**: The spec's Verification Requirements ask for colocated Go tests, race tests, Playwright journeys, MCP conformance, and real-client journeys, so every story includes verification tasks.
- Go work is test-first. Each verification task is written before its implementation task and fails until that task lands.
- When a check cannot run, record it as `NOT RUN` with the reason in `specs/043-overseer-mcp-server/validation.md`. Never claim it passed.

**Organization**:
- Phase 2 builds, with no UI:
  - the protocol adapter;
  - the agent service core;
  - the long-operation store;
  - the dependency guards;
  - the confirmation engine;
  - the shared `App.CheckSession`.

  Every story depends on them.
- Each story phase then adds its tools, App hooks, Overseer UI, and journeys.
- US7 comes before US6, because the playbook examples call `check_session`.

**Shared files**: The files below are edited in more than one phase. Tasks that touch them never carry `[P]` against each other, and story phases that edit them run in priority order:
- `internal/agent/overseer.go` (the port) and `agent_overseer.go` (its root implementation);
- `app.go`, `app_contract.go`, `desktop_service.go`, `wails_host.go`, `scripts/wails-bindings-check.sh`, and `frontend/overseer/bindings/`;
- `frontend/overseer/src/desktop-api.js`, `overseer.js`, `index.html`, and `overseer.css`;
- `tests/browser/fixture-server/main.go` and `tests/browser/fixtures/desktop-bindings.js`;
- `specs/043-overseer-mcp-server/validation.md`.

**Allowlists that silently drop unknown values**:
- The exact desktop counts in `scripts/wails-bindings-check.sh`: 46 methods and 7 events now; 50 and 8 after US1; 51 and 9 after US4; 52 and 9 after US7.
- The enum and field allowlists in `desktop-api.js`.
- The schema revision pin in `internal/platform/assets_test.go`.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Safe to execute in parallel because files do not overlap and prerequisites are complete
- **[Story]**: User-story traceability label such as `[US1]`
- Every task names exact repository paths
- Contract changes identify both producer and consumer tasks
- Verification tasks name the command or observable manual journey

---

## Phase 1: Setup and Contract Baseline

**Purpose**: Pin the boundaries and tooling before any code depends on them.

- [x] T001 Check every `App.X` named in `specs/043-overseer-mcp-server/contracts/agent-tools.md` (the catalogue and the live-action table) against the exported methods and payload types in `app.go`, and correct the contract where names differ:
  - The dialog flows are `App.NewSession` and `App.NewPlayerConfig`.
  - The new path methods keep the names `CreateSessionAt`, `OpenSessionAt`, `CreatePlayerConfigAt`, and `OpenPlayerConfigAt`.
  - Note the payload struct beside each live action, for example `CommandExecutionDecisionPayload`, `TerminalSwitchDecisionPayload`, or `FacilityDeviceForcePayload`.
- [x] T002 [P] Add package documentation for each package's ownership under constitution 8.5.0 Principle I and the Local Agent Access dependency rule in `internal/agent/doc.go`, `internal/agent/mcp/doc.go`, `internal/agent/runcard/doc.go`, and `internal/agent/playbooks/doc.go`.
- [x] T003 [P] Add an import-boundary test in `internal/agent/imports_test.go`. It parses every non-test Go file under `internal/agent/` with `go/parser`, and fails on any import of `github.com/wailsapp/`, `github.com/modelcontextprotocol/`, `github.com/mark3labs/`, or the root module package.
- [x] T004 [P] Create the test-only npm workspace in `tests/agent-conformance/package.json` and `tests/agent-conformance/package-lock.json`. Pin `@modelcontextprotocol/conformance` to an exact version that is at least two weeks old (research R15). Add `tests/agent-conformance/node_modules/` to `.gitignore` if it is not already ignored.

**Checkpoint**: The App names in the contracts match the code, and the agent packages cannot import Wails or an MCP SDK.

---

## Phase 2: Foundational Contracts, Agent Core, and Protocol Adapter

**Purpose**: Build the protobuf contracts, the shared session check, the transport-independent agent core, and the MCP 2026-07-28 adapter that every story uses.

### Protobuf

- [x] T005 Add `proto/fallout/terminal/agent/v1/agent.proto` from `specs/043-overseer-mcp-server/contracts/agent-v1.proto`, with the repository's `go_package` convention and Buf-lint `UNSPECIFIED` zero values. Give every message, field, and enum value a leading comment, because these comments become the JSON Schema descriptions (research R6).
- [x] T006 [P] Add new `proto/fallout/terminal/config/v1/agent_access.proto` with:
  - `AgentAccessPreferences` (`data-model.md` AgentAccessPreferences.version, AgentAccessPreferences.enabled_preference, AgentAccessPreferences.key_present_hint, AgentAccessPreferences.revision);
  - `AgentServerConfig {address, max_connections, max_in_flight, max_body_bytes}`.

  Add `AgentServerConfig agent_server` to `ApplicationConfig` in `proto/fallout/terminal/config/v1/config.proto`.
- [x] T007 [P] Add the additive runtime fields of `specs/043-overseer-mcp-server/contracts/desktop-bridge.md` § Changed existing contracts:
  - `FacilityChangeActor` and `FacilityChange.actor = 12` in `proto/fallout/terminal/private/v1/coordination.proto` (`data-model.md` domain.FacilityChange.Actor);
  - `AuthoringChangeAttribution` and an optional `SessionStateEvent.authoring_change` in `proto/fallout/terminal/private/v1/runtime.proto` (`data-model.md` App.SessionStateEvent.AuthoringChange).
- [x] T008 Add the panel, card, and session-check bridge messages of `specs/043-overseer-mcp-server/contracts/desktop-bridge.md` § Protobuf messages, including `RunSessionCheckRequest` and `RunSessionCheckResult`, in new `proto/fallout/terminal/private/v1/agent_access.proto`. The file imports `fallout/terminal/agent/v1/agent.proto`.
- [x] T009 Run `task proto:generate`, then:
  1. Review the generated code under `internal/gen/fallout/terminal/`.
  2. Update `proto/schema-revision.txt` and its pinned hash in `internal/platform/assets_test.go`.
  3. Pass `task proto:check` and `task proto:breaking`. Every change must be additive.

### Session check (domain and App)

- [x] T010 [P] Write table tests for `domain.CheckSession` in `internal/domain/check_test.go`:
  - one seeded session per finding kind of `data-model.md` SessionFinding.Kind and SessionFinding.Severity (§ Session check findings);
  - each finding reported exactly once with the IDs of its item;
  - deterministic ordering;
  - zero problems for `sessions/demo.json` with `sessions/demo-players.json` (SC-010).
- [x] T011 Implement the pure `domain.CheckSession(session, cfg, cfgResolved) []SessionFinding` in `internal/domain/check.go`. It reuses the existing session and facility validation for VALIDATION findings, and adds the facility-graph reachability, recovery-reference, group-membership, player-configuration, and roster analyses of research R14. Done when T010 passes.
- [x] T012 Add `App.CheckSession` in `app.go` (`data-model.md` Changed runtime types → App.CheckSession). It runs `domain.CheckSession` on the canonical session and player configuration and returns the findings with the checked session revision. This is the one check that both the Overseer's «ПРОВЕРИТЬ СЕССИЮ» and the agent call. Tests go in `app_test.go`: no open session, the demo baseline, and a seeded problem.

### Agent core (`internal/agent`)

- [x] T013 Define the agent's ports in `internal/agent/overseer.go`:
  - the `agent.Overseer` port, with its first method `CheckSession`;
  - the runtime `Snapshot`: the session, the authoring, facility, and coordination revisions, the broadcast ID, the active terminal, and the roster digest (SHA-256 of the sorted `{id, name, int, perk}` entries);
  - the `Clock` and `Random` ports.

  Each story extends `agent.Overseer` with the App calls it needs.
- [x] T014 Implement the static tool catalogue in `internal/agent/catalogue.go`, with these `data-model.md` fields: Tool catalogue.name, Tool catalogue.title, Tool catalogue.description, Tool catalogue.request, Tool catalogue.result descriptors, Tool catalogue.annotations, Tool catalogue.meta, Tool catalogue.confirmation rule, Tool catalogue.guard kind, and Tool catalogue.long-op.
  - All 20 tools appear in the order of `specs/043-overseer-mcp-server/contracts/agent-tools.md`.
  - Russian descriptions name each tool's confirmation rule.
  - `get_terminal` and `get_facility` declare `_meta["anthropic/maxResultSizeChars"]`.
  - Order, description-length, and Cyrillic checks go in `internal/agent/catalogue_test.go`.
- [x] T015 Implement `agent.Service` in `internal/agent/service.go`:
  - a handler registry keyed by catalogue name;
  - `ListTools`, which returns the registered tools in catalogue order;
  - `CallTool`, which decodes ProtoJSON strictly (`DiscardUnknown: false`), enforces `contracts/agent-tools.md` § Size limits, maps failures to `AgentErrorCode` with the § Results and errors `isError` rules, and assigns a correlation ID;
  - log-safe `agent.request`, `agent.outcome`, and per-tool-per-minute `agent.reads` records with `source: claude` (`contracts/mcp-endpoint.md` § Logging). A failing sink never changes an outcome (FR-056, FR-057).

  Tests with fake handlers and a failing sink go in `internal/agent/service_test.go`.
- [x] T016 [P] Implement the long-operation store in `internal/agent/operations.go`, with these `data-model.md` fields: LongOperation.task_id, LongOperation.kind, LongOperation.status, LongOperation.status_message, LongOperation.input_requests, LongOperation.result, LongOperation.error, LongOperation.created_at, LongOperation.last_updated_at, LongOperation.ttl_ms, LongOperation.poll_interval_ms, LongOperation.last_polled_at, and LongOperation.generation.
  - It follows the data-model store-cap and lifetime rules. On `ClearAll` for disable, key replacement, and shutdown, running entries end as cancelled before the store is cleared.
  - Cancellation is cooperative, and abandoned event waits are cancelled after the poll gap.
  - A synchronous helper serves clients without tasks (research R11).

  Tests with a fake clock go in `internal/agent/operations_test.go`.
- [x] T017 [P] Implement dependency guards in `internal/agent/guard.go` with `data-model.md` DependencyGuard.kind, DependencyGuard.expect, and the per-kind captured, check, and App-revision table. Add the retry helper for coordination-only staleness (research R7). Table tests in `internal/agent/guard_test.go` include that player navigation and hacking moves leave the AUTHORING, FACILITY, REQUEST, and ROSTER guards valid (FR-029).
- [x] T018 [P] Write confirmation-engine tests in `internal/agent/confirm_test.go`:
  - confirm applies exactly once;
  - elicitation `decline` and `cancel` give DECLINED;
  - expiry, including the MRTR path, which has no poll check;
  - the dialog-task poll gap;
  - a guard that fails on a published state gives WITHDRAWN;
  - a guard that fails at apply time gives STALE;
  - an App rejection after confirm gives CONFIRMED with `applied=false` and `REJECTED`;
  - a late answer returns the stored outcome;
  - racing confirm and withdraw apply at most once;
  - the Overseer-card path is refused with `CONFIRMATION_UNSUPPORTED` while no card sink is configured.
- [x] T019 Implement the confirmation engine in `internal/agent/confirm.go`, with these `data-model.md` fields: PendingConfirmation.id, PendingConfirmation.tool, PendingConfirmation.arguments_digest, PendingConfirmation.action, PendingConfirmation.description, PendingConfirmation.guard, PendingConfirmation.path, PendingConfirmation.task_id, PendingConfirmation.input_key, PendingConfirmation.created_at, PendingConfirmation.expires_at, PendingConfirmation.last_polled_at, PendingConfirmation.generation, and PendingConfirmation.outcome.
  - It follows the data-model state machine.
  - It chooses the path by client capabilities (research R5): a dialog task with one elicitation input request, MRTR, the Overseer card (only when a `CardSink` is configured), or a refusal.
  - It re-checks the guard before the App call.
  - It exposes `OnState(snapshot)` for withdrawal and `WithdrawAll`.
  - It writes `agent.confirmation` records with `source: claude`.

  Done when T018 passes.
- [x] T020 [P] Implement the Russian description helpers that every confirmed tool shares in `internal/agent/describe.go`, following `contracts/agent-tools.md` § Description format: the headline, the «до → после» effect lines, and the expiry line. Tests go in `internal/agent/describe_test.go`.

### MCP adapter (`internal/agent/mcp`)

- [x] T021 [P] Implement the descriptor → JSON Schema 2020-12 converter with the research R6 rules in `internal/agent/mcp/schema.go`. Golden tests for all 20 request and result messages go in `internal/agent/mcp/schema_test.go`, with the goldens in `internal/agent/mcp/testdata/schemas/`.
- [x] T022 [P] Implement key generation and verification in `internal/agent/mcp/auth.go` (`data-model.md` AgentAccessKey.Value, AgentAccessKey.Runtime copy, AgentAccessKey.Generation). Use a constant-time compare of SHA-256 digests and an atomic hash swap on replacement. Tests go in `internal/agent/mcp/auth_test.go`.
- [x] T023 Implement admission and JSON-RPC dispatch in `internal/agent/mcp/handler.go`, following `contracts/mcp-endpoint.md` § Listener, § Request admission, and § Methods:
  - admission checks 1–9 in order, with generic refusal bodies and throttled `agent.auth.refused` records;
  - `POST /mcp` only;
  - 202 for notifications, and `notifications/cancelled` support;
  - client capabilities and `clientInfo` read from `_meta`;
  - `serverInfo` on every result;
  - a last-request callback.

  Loopback `httptest` tests for every refusal status and JSON-RPC code go in `internal/agent/mcp/handler_test.go`.
- [x] T024 Implement the discovery and tool methods:
  - `server/discover`, with the Russian `instructions` and the `fallout-terminal` server info (FR-011), in `internal/agent/mcp/discover.go`;
  - `tools/list` and `tools/call`, with the complete, task, and input-required result shapes and `-32021` for clients without the tasks extension, in `internal/agent/mcp/tools.go`.

  Tests go in `internal/agent/mcp/discover_test.go` and `internal/agent/mcp/tools_test.go`.
- [x] T025 Implement `tasks/get`, `tasks/update`, and `tasks/cancel` over the operation store in `internal/agent/mcp/tasks.go`:
  - `tasks/get` returns the `DetailedTask` union by status and updates `last_polled_at`;
  - `tasks/update` accepts inputs only for the outstanding key;
  - unknown and cleared IDs get `-32602`.

  Tests go in `internal/agent/mcp/tasks_test.go`.
- [x] T026 [P] Implement `requestState` signing and verification for the MRTR path in `internal/agent/mcp/state.go`, following `contracts/mcp-endpoint.md` § `requestState`. Tamper, expiry, and tool-or-argument mismatch tests go in `internal/agent/mcp/state_test.go`.
- [x] T027 Implement `subscriptions/listen` in `internal/agent/mcp/listen.go` (`data-model.md` ListenStream.stream_id, ListenStream.opened_at, ListenStream.client_info, ListenStream.generation):
  - the acknowledged notification, then the keep-alive comment;
  - a refusal with `stream_limit` for streams beyond `max_connections`;
  - open and close callbacks for the connection count;
  - `CloseAll`;
  - `agent.connection.*` records.

  Tests go in `internal/agent/mcp/listen_test.go`.
- [x] T028 [P] Implement the playbook manifest in `internal/agent/playbooks/playbooks.go` (`data-model.md` Playbook manifest.name, Playbook manifest.uri, Playbook manifest.frontmatter, Playbook manifest.files) over `embed.FS`:
  - The manifest fills `metadata.application-version` from `internal/version` while it is built, so the digests change with the version (FR-052).
  - Add skeleton `SKILL.md` files with frontmatter and section headings for the four playbooks under `internal/agent/playbooks/skills/`.
  - Tests in `internal/agent/playbooks/playbooks_test.go` cover validation items 1–3 of `contracts/playbooks.md` and the digest change on a version change.
- [x] T029 Implement `skills/list`, `skills/get`, `resources/list`, and `resources/read` over the manifest in `internal/agent/mcp/skills.go`, following `contracts/mcp-endpoint.md` § Methods. Tests go in `internal/agent/mcp/skills_test.go`.

### Composition hooks

- [x] T030 [P] Add an `agentStateObserver` fan-out in `app.go`, next to `coordinationStateObserver`. It is called after `publishSessionState` and `publishCoordinationState` accept a state, outside App locks, and never blocks publication. Tests in `app_test.go` cover delivery order and an absent observer.
- [x] T031 Create the root `agentOverseer` in `agent_overseer.go`:
  - It implements the `agent.Overseer` snapshot methods and `CheckSession` (over `App.CheckSession`) by calling `*App`.
  - It forwards `agentStateObserver` calls to `Service.OnState`.

  Snapshot, roster-digest, and check tests go in `agent_overseer_test.go`.

**Checkpoint**: `go build ./...` and `task test` pass. Against fakes, the adapter serves `server/discover`, `tools/list` (registered tools only), skills, tasks, listen streams, and every admission refusal.

---

## Phase 3: User Story 1 - Connect Claude to the running application (Priority: P1) 🎯 MVP

**Goal**: The GM turns access on in «ПОМОЩНИК CLAUDE», pastes the one-time command into Claude Code, and Claude Code lists the tools and the four playbooks. Access is local-only, needs the key, and stops at once on «Выключить» or «Новый ключ».

**Independent Test** (quickstart J1):
1. Enable access with the demo copy open.
2. Connect Claude Code with the copied command and call `get_status`.
3. Check «Подключено: 1».
4. Disable access, and check that the next call is refused.
5. Check the 401, 403, and 421 refusals, and that neither the LAN address nor the public link serves `/mcp`.

### Verification for User Story 1

- [x] T032 [P] [US1] Write preference-store tests in `agent_access_settings_test.go`, mirroring `internal/tunnel/settings_test.go`:
  - a missing file gives disabled defaults;
  - an exact version-1 round trip;
  - malformed, unknown, and future documents are quarantined;
  - an atomic-write failure leaves no temporary file;
  - the file mode is `0600`.
- [x] T033 [P] [US1] Add tests in `internal/platform/keychain_test.go` for the agent credential service name (with `.dev` in development profiles) and for `AgentKeyStore` `Presence`, `Replace`, `Delete`, and `WithKey` with a fake backend. Include the mapping of locked, denied, and unavailable backends.
- [x] T034 [P] [US1] Write access-lifecycle tests in `agent_access_test.go` with a fake key store, settings, and listener:
  - The first enable returns `connection_command` once, and no later snapshot or event contains it.
  - A restart with the preference on restores the same key and address (`data-model.md` AgentAccess state.Startup).
  - Disable closes streams, withdraws confirmations, and cancels and clears operations, so their handles are unknown afterwards.
  - Key replacement makes the old key fail at once, and returns the `remove` and `add` lines.
  - A locked, denied, or unavailable store, and an address in use, each give FAILED with the right category while the player server keeps serving.
  - A stale `expected_revision` gives CONFLICT.
  - Shutdown with an open stream and a running task ends within 2 s.
- [x] T035 [P] [US1] Add end-to-end admission tests:
  - In `agent_access_http_test.go`, start the composed listener on an ephemeral loopback port with the real handler. Check: no key and a wrong key give 401, an `Origin` header gives 403, a foreign `Host` gives 421, a fifth listen stream gives 429, and the listener binds only `127.0.0.1`.
  - In `internal/player/server_test.go`, check that `/mcp` on the player server never returns an MCP response.
- [x] T036 [P] [US1] Add the panel journey:
  - In `tests/browser/fixture-server/main.go` and `tests/browser/fixtures/desktop-bindings.js`, add the `/__fixture/agent-access` page and fake `GetAgentAccess`, `EnableAgentAccess`, `DisableAgentAccess`, and `ReplaceAgentAccessKey` handlers.
  - In `tests/browser/agent-access.spec.mjs`, check:
    - «Выключен» with the disclosure;
    - «Включить» shows the one-time command with «Скопировать команду»;
    - after the panel closes, the command is absent from the DOM, `localStorage`, and `sessionStorage` (SC-006);
    - «Подключено: N» and the last request appear after an `agent-access-status` event;
    - «Новый ключ» asks first;
    - each error category shows one Russian sentence.

### Implementation for User Story 1

- [x] T037 [P] [US1] Add `AgentAccessCredentialServiceName(production)` and `AgentKeyStore` over the existing secure-store backends in `internal/platform/keychain.go` (`data-model.md` AgentAccessKey.Location, AgentAccessKey.Lifetime). Done when T033 passes.
- [x] T038 [P] [US1] Add `AgentAccessSettingsPath` for `agent-access.json` in `internal/platform/paths.go`, with a test in `internal/platform/paths_test.go`.
- [x] T039 [US1] Implement the preference store in `agent_access_settings.go` (`data-model.md` AgentAccessPreferences.version, AgentAccessPreferences.enabled_preference, AgentAccessPreferences.key_present_hint, AgentAccessPreferences.revision). Follow the decode, quarantine, and atomic-write rules of `contracts/desktop-bridge.md` § Persisted settings. Done when T032 passes.
- [x] T040 [US1] Implement `agentAccessController` in `agent_access.go`:
  - the state machine and snapshot revision (`data-model.md` AgentAccess state.Startup, AgentAccess state.Revision);
  - Enable, Disable, and ReplaceKey with `expected_revision`;
  - key creation and replacement (`data-model.md` AgentAccessKey.Generation), with the verifier filled through `WithKey`;
  - `key_present_hint` reconciliation;
  - loopback-only address validation;
  - listener start and stop within the 2 s shutdown share;
  - on disable and replacement: close streams, call `WithdrawAll`, and call `ClearAll`;
  - the connection count from the listen callbacks;
  - throttled last-request events;
  - the one-time connection command (research R4);
  - `agent.access.*` records.

  Done when T034 passes.
- [x] T041 [US1] Compose the agent in `main.go`:
  - `agent_server` defaults in `defaultApplicationConfig` (`contracts/desktop-bridge.md` § Changed existing contracts);
  - profile-dependent settings and key stores next to `publicAccessStoresForProfile`;
  - `agent.Service`, the MCP handler, and the controller.

  Tests for the defaults and the profile split go in `main_test.go`.
- [x] T042 [US1] Wire the controller in `app.go`:
  - restore in `App.Start` without ever failing startup (FR-009, FR-060);
  - stop first in `shutdownLocked`;
  - the `agent-access-status` event constant and its publication;
  - the App methods `GetAgentAccess`, `EnableAgentAccess`, `DisableAgentAccess`, and `ReplaceAgentAccessKey`.

  Tests go in `app_test.go`.
- [x] T043 [US1] Expose the four methods on the desktop bridge:
  1. Add the methods with native payload structs to `desktop_service.go`, and their `privatev1` adapters to `app_contract.go`.
  2. Register `agent-access-status` in `wails_host.go`.
  3. Regenerate `frontend/overseer/bindings/`.
  4. Set the exact counts to 50 methods and 8 events in `scripts/wails-bindings-check.sh`.

  Tests go in `desktop_service_test.go` and `app_contract_test.go`.
- [x] T044 [US1] Implement `get_status` in `internal/agent/status.go`, extending the port in `internal/agent/overseer.go` and `agent_overseer.go`. The result holds the fields of `StatusResult` in `contracts/agent-v1.proto`:
  - the app version;
  - the open session and player-configuration paths (FR-023);
  - the broadcast state;
  - public access as on or off with the redacted status only;
  - the playbook names;
  - `Revisions`.

  Tests in `internal/agent/status_test.go` check that no secret field appears (FR-013).
- [x] T045 [US1] Add the four methods, their enum allowlists, and the `agent-access-status` subscription to `frontend/overseer/src/desktop-api.js`. `connection_command` never enters shared state.
- [x] T046 [US1] Add the «ПОМОЩНИК CLAUDE» section below «ПУБЛИЧНЫЙ ДОСТУП» in `frontend/overseer/src/index.html` and `frontend/overseer/src/overseer.css`, following `contracts/desktop-bridge.md` § Overseer UI contract.
- [x] T047 [US1] Implement the panel behavior in `frontend/overseer/src/overseer.js`:
  - state rendering;
  - «Включить» and «Выключить»;
  - «Новый ключ» with confirmation;
  - clipboard copy;
  - clearing the command from the DOM and from memory when the panel closes;
  - one error sentence per category.

  Done when T036 passes.
- [x] T048 [US1] Add agent access key fixtures (`ftk_` values) to `scripts/secret-leak-check.sh`, so a key in logs, events, bindings, or fixtures fails the scan.
- [x] T049 [US1] Run quickstart J1 in `task dev` with a real Claude Code, or record `NOT RUN` with the reason. Record the SC-001 time from «Включить» to the first `get_status` answer and the number of Overseer actions, and put the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: Claude Code connects through the panel command, lists the tools and skeleton playbooks, reads `get_status`, and is refused after «Выключить» or «Новый ключ». Every existing journey passes with access off.

---

## Phase 4: User Story 2 - Prepare terminal content with Claude (Priority: P1)

**Goal**: Claude reads the session, applies many edits as one validated, revision-checked step, and the GM sees it at once and undoes it with one «Отменить».

**Independent Test** (quickstart J2):
1. With the demo copy open and no broadcast, have Claude add a terminal with at least ten menu items, a device with two transitions, and a command that runs a transition.
2. Check that the Overseer shows everything, that the check reports no problems (SC-002), and that `preview_terminal` matches «Предпросмотр».
3. Check that one «ОТМЕНИТЬ: CLAUDE: …» press removes it all.
4. Check that invalid and stale steps change nothing.

### Verification for User Story 2

- [x] T050 [P] [US2] Write read-tool tests in `internal/agent/read_test.go`:
  - the overview returns every identifier of FR-015, the session revision, and the current check results from the port's `CheckSession`;
  - `get_terminal` and `get_facility` match the canonical snapshot;
  - `preview_terminal` and `inspect_dependencies` equal the App results and change no state;
  - `NO_SESSION` when no session is open.
- [x] T051 [P] [US2] Write authoring tests in `internal/agent/authoring_test.go`:
  - Each `AuthoringChange` kind produces the payload the Overseer would save.
  - An invalid change saves nothing and returns `ValidationIssue`s with the Overseer's wording and targets.
  - A stale `based_on_authoring_revision` gives STALE with the current revision and the changed items (FR-019).
  - Exceeding the change-count or label limit gives LIMIT_EXCEEDED.
  - A step applied to a pre-feature session fixture from `internal/session/testdata/` saves only the changed items and keeps unknown fields (FR-059).
  - During a broadcast, visible-now detection (research R8) asks for confirmation only when the active terminal's player view changes.
  - Deletions always need confirmation.
  - `replace_terminal_groups` needs confirmation only during a broadcast, and retries on coordination-only staleness.
- [x] T052 [P] [US2] Add the authoring journey in `tests/browser/agent-authoring.spec.mjs`, with fixture support in `tests/browser/fixture-server/main.go`. A `session-state` event with `authoringChange.actor = AGENT`:
  - shows the new terminal without a reload;
  - labels the undo button «ОТМЕНИТЬ: CLAUDE: …», and one press removes the whole step;
  - loses no held Overseer edit.

### Implementation for User Story 2

- [x] T053 [US2] Implement `get_session_overview`, `get_terminal`, `get_facility`, `preview_terminal`, and `inspect_dependencies` in `internal/agent/read.go`. Extend the port in `internal/agent/overseer.go` with the presentation, facility-preview, and dependency calls. The overview takes its check results from the port's `CheckSession`. Done when T050 passes.
- [x] T054 [US2] Implement `apply_authoring_changes` in `internal/agent/authoring.go`:
  - build the candidate from the canonical session and apply the changes in order;
  - map domain issues to `ValidationIssue`;
  - detect visible-now changes with `live.ExplainSession` plus the intro text and hack level;
  - describe every change through `internal/agent/describe.go`;
  - save through the port with the AUTHORING guard.

  Done when the `apply_authoring_changes` part of T051 passes.
- [x] T055 [US2] Implement `replace_terminal_groups` with the GROUPS guard and confirmation rule B in `internal/agent/authoring.go`. Done when T051 passes.
- [x] T056 [US2] Add the internal `saveAuthoring(ctx, payload, actor, label)` helper behind `App.SaveAuthoring` in `app.go` (`data-model.md` Changed runtime types → App internal helpers). Set `SessionStateEvent.AuthoringChange` for agent saves only (`data-model.md` App.SessionStateEvent.AuthoringChange), and map it in `app_contract.go`. Tests in `app_test.go` and `app_contract_test.go` check that Overseer saves stay unchanged.
- [x] T057 [US2] Implement the authoring, group, preview, and dependency port methods in `agent_overseer.go`:
  - `saveAuthoring` with the agent actor and label;
  - `App.ReplaceTerminalGroups`;
  - `App.DescribePresentation`;
  - `App.PreviewFacility`;
  - `App.InspectFacilityDependencies`.

  Tests go in `agent_overseer_test.go`.
- [x] T058 [US2] Add the Claude undo entry on the frontend:
  - Parse `authoringChange` in `frontend/overseer/src/desktop-api.js`.
  - In `frontend/overseer/src/overseer.js`, push `{label: "CLAUDE: " + label, before: lastSaved, after: session}` onto the undo stack when `previous_authoring_revision` equals `authoring.revision` and no save is in flight. Otherwise keep the held-edit path.

  Done when T052 passes.
- [x] T059 [US2] Run quickstart J2, and check the SC-002 thresholds: at least ten menu items, one device with two transitions, a command that runs a transition, and zero check problems. Record the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: Claude prepares content outside a broadcast with no confirmation. Deletions and visible-now steps wait for the dialog confirmation from Phase 2.

---

## Phase 5: User Story 3 - Let Claude watch the game and advise the GM (Priority: P1)

**Goal**: Claude reads the game situation and the player-action history, and waits for game events without blocking the conversation. It learns of a player request within 2 s.

**Independent Test** (quickstart J3):
1. Start a broadcast with one controller.
2. Compare `get_situation` with the Overseer and the player screen.
3. Start `wait_for_game_event`, have the controller request a state-changing command, and check that the wait ends with the request, its confirmation text, and its effects.
4. Cancel a second wait, and check that it ends cancelled.

### Verification for User Story 3

- [x] T060 [P] [US3] Write history tests in `internal/agent/history_test.go`:
  - every audit event of the `data-model.md` audit-event mapping table gives the listed `PlayerActionKind` or no entry;
  - sequences start at 1 for each broadcast;
  - paged reads and `after_sequence` reads work;
  - the cap sets `truncated_before`;
  - the history clears on broadcast start and end;
  - entries hold safe IDs only, and names are resolved at read time.
- [x] T061 [P] [US3] Write situation and wait tests.
  - In `internal/agent/situation_test.go`, the situation:
    - matches a fixture coordination state;
    - holds the 50 latest actions;
    - contains no hacking answer or candidate;
    - returns NO_BROADCAST guidance when no broadcast runs.
  - In `internal/agent/wait_test.go`:
    - each `GameEventKind` ends a wait;
    - `after_sequence` with existing matches ends at once;
    - the time limit ends with «ничего не произошло»;
    - cancel ends the wait as cancelled;
    - 60 s without `tasks/get` ends it as cancelled;
    - disable cancels it, and its handle is unknown afterwards;
    - the broadcast end ends the wait;
    - clients without tasks wait at most 50 s, and a disconnect cancels the request.

### Implementation for User Story 3

- [x] T062 [US3] Implement the player-action history in `internal/agent/history.go`, with these `data-model.md` fields: PlayerActionHistory.broadcast_id, PlayerActionHistory.entries, PlayerActionHistory.next_sequence, PlayerActionHistory.truncated_before, HistoryEntry.sequence, HistoryEntry.occurred_at, HistoryEntry.kind, HistoryEntry.logical_session_id, HistoryEntry.terminal_id, HistoryEntry.node_id, HistoryEntry.request_id, HistoryEntry.outcome, HistoryEntry.reason, and HistoryEntry.puzzle_id.
  - Add waiter registration.
  - Add the `list_player_actions` tool.

  Done when T060 passes.
- [x] T063 [US3] Add an `activityObserver` fan-out from `recordAuditEvents` in `app.go`. In `agent_overseer.go`, convert `controlservice.AuditEvent` to `agent.ActivityEvent`, so `internal/agent` never imports control types. Tests go in `app_test.go`.
- [x] T064 [US3] Implement `get_situation` in `internal/agent/situation.go`, extending the port in `internal/agent/overseer.go` and `agent_overseer.go` with the runtime-status reads. The situation is built from:
  - the snapshot and the live navigation state;
  - the hacking stage;
  - the pending decisions with `DecisionEffects` (FR-032);
  - the facility states;
  - the history.

  Done when the `get_situation` part of T061 passes.
- [x] T065 [US3] Implement `wait_for_game_event` in `internal/agent/wait.go`:
  - `data-model.md` § GameEventKind matching, driven by history appends and `Service.OnState`;
  - runs as an `EVENT_WAIT` operation, with the poll-gap cancellation and the synchronous fallback.

  Done when T061 passes.
- [x] T066 [US3] Run quickstart J3. Measure SC-004 over at least 20 player requests, and record the latencies in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: Claude follows the game from the situation, the history, and the waits. Players never wait for Claude.

---

## Phase 6: User Story 4 - Run live play through Claude with the GM's confirmation (Priority: P1)

**Goal**: Every live action is available to Claude. During a broadcast each one applies only after «Подтвердить», either in Claude Code's dialog or on an Overseer card. Stale, declined, expired, and withdrawn actions change nothing.

**Independent Test** (quickstart J4):
- Run each live action with confirm and with decline.
- Make one action stale, and get one withdrawn by resolving the request in the Overseer.
- Repeat with a client without dialogs, and confirm on the Overseer card.

### Verification for User Story 4

- [x] T067 [P] [US4] Write live-action tests in `internal/agent/live_test.go`. For each of the 18 actions:
  - the App call and payload match the Overseer's;
  - rules C, D, and E decide the confirmation;
  - the guard of `contracts/agent-tools.md` § Live actions goes stale only on its own state.

  Also check that `activate_terminal` resolves `DECISION_REQUIRED` with `on_existing_progress`, and that actions App refuses outside a broadcast return NO_BROADCAST.
- [x] T068 [P] [US4] Add feed-actor tests in `internal/domain/facility_test.go` and `internal/control/feed_test.go`. Agent-originated transitions, forced states, fault switches, and resets carry the agent actor. Overseer and player changes are unchanged.
- [x] T069 [P] [US4] Add concurrency tests in `agent_overseer_test.go`, run under `task test:race`:
  - an Overseer decision and a Claude confirmation for the same request apply once, and the confirmation ends WITHDRAWN;
  - controller navigation during a pending device action leaves it valid.
- [x] T070 [P] [US4] Add the card journey in `tests/browser/agent-confirmation.spec.mjs`, with fixture support in `tests/browser/fixture-server/main.go` and `tests/browser/fixtures/desktop-bindings.js`:
  - an `agent-confirmations` event shows «Claude просит подтвердить» next to the waiting player requests, with effect lines and a countdown;
  - «Подтвердить» and «Отклонить» call `DecideAgentConfirmation`;
  - the card disappears on the next event;
  - the device feed shows «Claude» for `actor = AGENT`.
- [x] T071 [P] [US4] Add notification tests in `approval_notifications_test.go`, following `contracts/desktop-bridge.md` § New named events: one notification per card, with the specified ID, the body cap, and approve and reject actions mapped to `DecideAgentConfirmation`.

### Implementation for User Story 4

- [x] T072 [US4] Add `FacilityChangeActor` and `FacilityChange.Actor` in `internal/domain/facility.go` (`data-model.md` domain.FacilityChange.Actor). Thread the actor through the play builders in `internal/control/feed.go`, `internal/control/facility.go`, and `internal/control/scene.go`, defaulting to the Overseer. Done when T068 passes.
- [x] T073 [US4] Add the actor parameter to the facility-play helpers behind `ApplyFacilityDeviceTransition`, `ForceFacilityDeviceState`, `SetFacilityConditionActive`, and `ResetFacilityDevice` in `app.go` (`data-model.md` Changed runtime types → App internal helpers). `desktopService` keeps the Overseer actor. Map `actor` in `app_contract.go`. Tests go in `app_test.go` and `app_contract_test.go`.
- [x] T074 [US4] Implement `perform_live_action` in `internal/agent/live.go` with the 18 actions, their guards, and their Russian effects, including `DecisionEffects` for player requests. Extend the port in `internal/agent/overseer.go`. Done when T067 passes.
- [x] T075 [US4] Implement the live port methods in `agent_overseer.go`. Build `LiveTerminalPayload` and the failed-hack payload from the canonical terminal, and pass the agent actor to the facility calls.
- [x] T076 [US4] Wire the Overseer-card path:
  1. Add a `CardSink` in `agent_access.go` that publishes `agent-confirmations` and updates `waiting_confirmations`.
  2. Add `App.DecideAgentConfirmation` in `app.go`.
  3. Add `DecideAgentConfirmation` with native payloads to `desktop_service.go` and `app_contract.go`.
  4. Register `agent-confirmations` in `wails_host.go`.
  5. Regenerate `frontend/overseer/bindings/`.
  6. Set 51 methods and 9 events in `scripts/wails-bindings-check.sh`.

  Tests go in `desktop_service_test.go` and `agent_access_test.go`.
- [x] T077 [US4] Observe `agent-confirmations` in `approval_notifications.go`. Done when T071 passes.
- [x] T078 [US4] Add `DecideAgentConfirmation`, the `agent-confirmations` subscription, and the facility-change `actor` field to the allowlists in `frontend/overseer/src/desktop-api.js`.
- [x] T079 [US4] Render the confirmation cards next to the waiting player requests, and «Claude» as the feed author, in `frontend/overseer/src/overseer.js`, `frontend/overseer/src/index.html`, and `frontend/overseer/src/overseer.css`. Done when T070 passes.
- [x] T080 [US4] Run quickstart J4, including step 5 for a client without dialogs, and record the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: Claude co-pilots live play. The GM decides every player-visible change, and Overseer decisions withdraw Claude's pending ones.

---

## Phase 7: User Story 5 - Prepare a terminal handout pack (Priority: P2)

**Goal**: Claude opens or creates sessions and player configurations by path. The pack covers the open session at its own path: it checks the session with the player configuration, confirms the autosave, and writes a generated run card. Overwriting the run card needs confirmation.

**Independent Test** (quickstart J5):
1. Create the session at its target path in an empty folder, and link a sibling `players.json`.
2. Fill the session, and write the pack with a header and GM notes.
3. Reopen the session in the application.
4. Check the run card's coverage, and that the notes appear only in the card.
5. Repeat the pack to get the run-card overwrite confirmation.
6. Unlink the player configuration and check that the pack is refused. Use a different volume to get NO_RELATIVE_LINK.

### Verification for User Story 5

- [x] T081 [P] [US5] Write path-flow parity tests in `internal/session/service_test.go` and `internal/playerconfig/service_test.go`:
  - `CreateAt` and `OpenAt` match the dialog flows: writable target, bundled-demo refusal, contract verification, atomic write, and activation;
  - an invalid file leaves the current session open;
  - `session.Service.WaitSaved(ctx)` returns only after the pending command-state saves of the active session are written, and returns the context error when `ctx` ends first.
- [x] T082 [P] [US5] Write file-tool tests in `internal/agent/files_test.go`:
  - every path rule of research R10;
  - rule F asks to confirm the replacement, and the request is refused with BROADCAST_RUNNING during a broadcast;
  - rule G names an existing new-session, player-configuration, or run-card file, and a decline writes nothing;
  - `write_handout_pack` never writes the session to another path, and the session bytes after the pack equal `domain.EncodeSession` of the canonical session;
  - a reported problem, including a missing player configuration, writes nothing, while notes do not block (FR-041);
  - a non-relative link, or a player configuration on a different volume, gives NO_RELATIVE_LINK;
  - GM notes never reach the session file.
- [x] T083 [P] [US5] Write run-card golden tests in `internal/agent/runcard/render_test.go` for the demo session and for a seeded session with an unrecoverable block, with the goldens in `internal/agent/runcard/testdata/`. Check full coverage of decision commands, terminal transitions, device transitions, and faults (SC-005), and «нет — тупик» for the unrecoverable block.

### Implementation for User Story 5

- [x] T084 [US5] In `internal/session/service.go`:
  - factor the native-dialog step out of `Create` and `Open`;
  - add `CreateAt(ctx, path, name)` and `OpenAt(ctx, path)`;
  - add `WaitSaved(ctx)`, which waits until the ordered save worker holds no pending payload for the active session (research R13).

  Done when the session part of T081 passes.
- [x] T085 [P] [US5] Add `CreateAt` and `OpenAt` in `internal/playerconfig/service.go`. Done when the player-configuration part of T081 passes.
- [x] T086 [US5] Add the path commands to `app.go` (`data-model.md` Changed runtime types → App internal helpers):
  - `App.CreateSessionAt` and `App.OpenSessionAt`, which run the `NewSession` and `OpenSession` flows through `runSessionCommand`;
  - `App.CreatePlayerConfigAt` and `App.OpenPlayerConfigAt`.

  Tests in `app_test.go` check that the broadcast refusal and the facility and player-configuration resets are unchanged.
- [x] T087 [P] [US5] Implement the deterministic renderer of `specs/043-overseer-mcp-server/contracts/run-card.md` in `internal/agent/runcard/render.go`. Done when T083 passes.
- [x] T088 [US5] Implement the file tools in `internal/agent/files.go`, and add the file port methods to `internal/agent/overseer.go` and `agent_overseer.go`:
  - the path rules;
  - `open_session`, `create_session`, `open_player_config`, and `create_player_config`;
  - `write_handout_pack`, in the order of research R13:
    1. `CheckSession` through the port, where only problems block;
    2. the relative-link and volume check;
    3. the FILE guard and the overwrite confirmation for the run card;
    4. the session-saved verification through the port: `session.Service.WaitSaved` bounded to 2 s, then a byte comparison with `domain.EncodeSession` of the canonical session;
    5. the run card, written atomically through the port's file method.

  Done when T082 passes.
- [x] T089 [US5] Run quickstart J5, and record the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: The pack never writes outside the open session's own path and the run card. The demo session's pack reopens unchanged and covers every decision, transition, and fault.

---

## Phase 8: User Story 7 - Check a session before play (Priority: P2)

**Goal**: Claude starts the session check as a long operation, keeps talking meanwhile, and gets every problem and note once with its item and the checked revision. The GM gets the same report from «ПРОВЕРИТЬ СЕССИЮ» in the Overseer.

**Independent Test** (quickstart J6):
- The check reports zero problems on the demo copy.
- After you add a condition that blocks the only command and has no recovery, it reports exactly one `UNRECOVERABLE_BLOCK` problem.
- «ПРОВЕРИТЬ СЕССИЮ» in the Overseer shows the same report.

### Verification for User Story 7

- [x] T090 [P] [US7] Write tool tests in `internal/agent/check_test.go`:
  - `check_session` returns a task at once to a client with tasks, and runs synchronously without tasks;
  - it reports the checked revision when the session changes during the check;
  - it separates problems from notes;
  - it ends cancelled on cancel;
  - its report equals the port's `CheckSession` result.
- [x] T091 [P] [US7] Add the Overseer check journey in `tests/browser/session-check.spec.mjs`, with a fake `CheckSession` in `tests/browser/fixture-server/main.go` and `tests/browser/fixtures/desktop-bindings.js`. «ПРОВЕРИТЬ СЕССИЮ» shows:
  - the checked revision;
  - problems before notes;
  - Russian kind names and items.

  The report clears when another session opens.

### Implementation for User Story 7

- [x] T092 [US7] Implement `check_session` in `internal/agent/check.go` as a `SESSION_CHECK` operation over the port's `CheckSession`. Done when T090 passes.
- [x] T093 [US7] Expose `CheckSession` on the desktop bridge:
  1. Add it with a native result struct to `desktop_service.go`, and its `privatev1.RunSessionCheckResult` adapter to `app_contract.go`.
  2. Regenerate `frontend/overseer/bindings/`.
  3. Set 52 methods and 9 events in `scripts/wails-bindings-check.sh`.

  Tests go in `desktop_service_test.go` and `app_contract_test.go`.
- [x] T094 [US7] Add `CheckSession` and the finding-kind and severity allowlists to `frontend/overseer/src/desktop-api.js`.
- [x] T095 [US7] Add the «ПРОВЕРИТЬ СЕССИЮ» button and report, following `contracts/desktop-bridge.md` § Overseer UI contract, in `frontend/overseer/src/index.html`, `frontend/overseer/src/overseer.css`, and `frontend/overseer/src/overseer.js`. Done when T091 passes.
- [x] T096 [US7] Run quickstart J6, including the Overseer step 3, and record the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: Rehearsal works with and without playbook support (FR-053), and the Overseer and Claude share one check.

---

## Phase 9: User Story 6 - Playbooks that match the running version (Priority: P2)

**Goal**: The four Russian playbooks ship with the application, name only real tools, and every example in them passes the shipping version's validation.

**Independent Test**:
- List and load each playbook in Claude Code with `/fallout-terminal:`.
- `task test` runs every playbook example against the demo session with zero failures.

**Depends on**: US2, US5, and US7 tools for the example-execution test (T098).

### Verification for User Story 6

- [x] T097 [P] [US6] Extend `internal/agent/playbooks/playbooks_test.go` with validation items 4 and 6 of `specs/043-overseer-mcp-server/contracts/playbooks.md`. Also check that every playbook says session content reaches the players' browsers (FR-051).
- [x] T098 [P] [US6] Add the example-execution test, validation item 5, in `internal/agent/playbooks/examples_test.go` (package `playbooks_test`). It extracts every `` ```json tool=<name> `` block and runs it through `agent.Service` with fake ports over `sessions/demo.json`, honoring `expect=ok` and `expect=<code>`.

### Implementation for User Story 6

- [x] T099 [P] [US6] Write the `build-terminal-pack` playbook in `internal/agent/playbooks/skills/build-terminal-pack/SKILL.md`, `references/content-model.md`, `references/run-card.md`, and `references/examples.md`, following the required content in `contracts/playbooks.md`. It creates the session at the pack's target path before filling it.
- [x] T100 [P] [US6] Write the `run-live-game` playbook, with the verbatim FR-051 sentence, in `internal/agent/playbooks/skills/run-live-game/SKILL.md` and `references/decisions.md`.
- [x] T101 [P] [US6] Write the `design-facility-scenario` playbook in `internal/agent/playbooks/skills/design-facility-scenario/SKILL.md`, `references/facility-model.md`, and `references/examples.md`.
- [x] T102 [P] [US6] Write the `rehearse-session` playbook in `internal/agent/playbooks/skills/rehearse-session/SKILL.md` and `references/checklist.md`.
- [x] T103 [US6] Load all four playbooks in Claude Code, check that `/fallout-terminal:` completes to them, and record the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: The playbooks pass all six validation items and load in a real client.

---

## Phase 10: User Story 8 - Maintain player characters (Priority: P3)

**Goal**: Claude lists, adds, renames, updates, and deletes characters in the linked player configuration with stable identifiers. During a broadcast, a rename that players see and every delete wait for confirmation.

**Independent Test** (quickstart J7):
- Add a character, rename it, and update its Intelligence and «Хакер» perk.
- Delete an unassigned character.
- Check the Overseer and `players.json` after each step.
- During a broadcast, check which changes ask for confirmation.

### Verification for User Story 8

- [x] T104 [P] [US8] Write tests in `internal/agent/characters_test.go`:
  - `list_characters` matches the roster and the logical sessions;
  - add and update keep the stable ID under the App's rules (FR-055);
  - an out-of-range Intelligence changes nothing and returns the reason;
  - a stale `based_on_roster_digest` gives STALE;
  - delete always asks for confirmation (rule D);
  - during a broadcast, renaming a character assigned to a connected session asks for confirmation (rule H), and other updates apply at once;
  - coordination-only staleness is retried.

### Implementation for User Story 8

- [x] T105 [US8] Implement `list_characters` and `change_character` with the ROSTER guard in `internal/agent/characters.go`. Add the character port methods (`App.AddCharacter`, `App.UpdateCharacter`, and `App.DeleteCharacter`) to `internal/agent/overseer.go` and `agent_overseer.go`. Done when T104 passes.
- [x] T106 [US8] Run quickstart J7, and record the evidence in `specs/043-overseer-mcp-server/validation.md`.

**Checkpoint**: All 20 tools are registered.

---

## Final Phase: Cross-Cutting Verification and Polish

- [x] T107 [P] Add a completeness test in `internal/agent/service_test.go`: the service built with every handler lists all 20 tools in catalogue order, and `internal/agent/mcp/testdata/schemas/` holds one golden per request and result message.
- [x] T108 [P] Add MCP conformance:
  - the fixture binary in `tests/agent-conformance/fixture/main.go`, which composes `internal/agent/mcp` with fakes and a fixture-only authenticator that is never compiled into the application;
  - `tests/agent-conformance/baseline.yml`, with a reason for every entry;
  - the `agent:conformance` task in `Taskfile.yml`, following research R15.
- [x] T109 [P] Extend `scripts/secret-leak-check.sh` to scan the tool responses, the `agent.*` records, the events, and the run cards that the agent tests produce (SC-006).
- [x] T110 [P] Write `docs/agent-access.md`. It covers setup, the connection command, key replacement, the plain-text copy of the key in `~/.claude.json`, remote clients being unsupported, «ПРОВЕРИТЬ СЕССИЮ», and troubleshooting. Also update:
  - `README.md`;
  - `ARCHITECTURE.md`, for the agent boundary;
  - `SECURITY.md`, for the local endpoint;
  - `docs/runtime-logs.md`, for the `agent.*` records with `source: claude`.
- [x] T111 [P] Replace the outdated note about «amendment or a recorded Complexity Tracking exception» in `specs/043-overseer-mcp-server/checklists/requirements.md` with a reference to the 8.5.0 amendment.
- [x] T112 Run `go fix ./...` and review every generated edit, then run `task fmt:check`, `task vet`, `task lint`, and `task test`.
- [x] T113 Run `task test:race`. It covers the endpoint, confirmations, tasks, the history, the observers, and shutdown.
- [x] T114 Run `task proto:check`, `task proto:breaking`, `task bindings:check` (expecting 52 methods and 9 events), and `task secret-leak:check`.
- [x] T115 Run `task frontend:build`, then `task browser:test`. The run covers the full existing suite with access off (SC-011), plus `agent-access`, `agent-authoring`, `agent-confirmation`, and `session-check`.
- [x] T116 Run `task agent:conformance`, and record the report path, or `NOT RUN` with the reason. Copy every `tests/agent-conformance/baseline.yml` entry, with its reason, into `specs/043-overseer-mcp-server/plan.md` § Conformance Baseline (constitution 8.5.0, Local Agent Access, Protocol).
- [x] T117 Check that the CI workflows in `.github/workflows/` run the agent tests on macOS, Windows, and Linux (FR-061). Record the CI run, or `NOT RUN` with the reason.
- [x] T118 Run `task package`. Start the packaged application with a double-click, enable access, and connect Claude Code without a Terminal session.
- [x] T119 Complete `specs/043-overseer-mcp-server/validation.md` with:
  - every gate's command and exit code;
  - the J1–J7 results, with screenshots of the panel, a confirmation dialog, an Overseer card, the «ПРОВЕРИТЬ СЕССИЮ» report, and the «CLAUDE» undo label;
  - the Claude Code version and model;
  - every `NOT RUN` with its reason.

---

## Dependencies and Execution Order

### Phase dependencies

- **Setup (Phase 1)** has no dependencies.
- **Foundational (Phase 2)** depends on Setup and blocks every story. T009 (generated code) precedes T013–T015, T021, and every story.
- **US1 (Phase 3)** depends on Phase 2. It is the MVP and the security boundary, and US2–US8 need its listener for the real-client journeys.
- **US2 (Phase 4)** depends on Phase 2, including T012 and T031 for the overview's check results. Its Go tests run without US1, but J2 needs US1.
- **US3 (Phase 5)** depends on Phase 2 (T030 and T031).
- **US4 (Phase 6)** depends on Phase 2 and on US1, because T076 extends the bridge from 50 to 51 methods.
- **US5 (Phase 7)** depends on Phase 2 (T012, T017, and T031).
- **US7 (Phase 8)**:
  - its Go tool (T090, T092) depends on Phase 2;
  - its bridge method (T093) depends on US4, because it takes the count from 51 to 52.
- **US6 (Phase 9)**:
  - the playbook content (T099–T102) depends only on T028;
  - the example-execution test (T098) depends on US2, US5, and US7.
- **US8 (Phase 10)** depends on Phase 2 (T017 and T019).
- **The final phase** depends on every selected story.

### Story completion order

```text
Setup → Foundational → US1 (MVP) → US2 → US3 → US4 → US5 → US7 → US6 → US8 → Final
                         └── Go-only work of US3, US5, US7, US8 and US6 content may start after Foundational
```

### Within each story

- Verification tasks come before their implementation tasks.
- Port extensions in `internal/agent/overseer.go` come before their `agent_overseer.go` implementations.
- Producer changes (Go bridge, events) come before consumer changes (`desktop-api.js`, then `overseer.js`).
- The quickstart journey task closes the story.

## Parallel Opportunities

- **Phase 2**:
  - T006, T007, and T010 run alongside T005.
  - After T009: T016, T017, T018, T020, T021, T022, T026, T028, and T030 touch different files.
- **US1**: T032–T036 (tests and journey) and T037–T038 (platform) run together.
- **US2**: T050, T051, and T052 run together.
- **US3**: T060 and T061 run together.
- **US4**: T067–T071 run together.
- **US5**: T081, T082, and T083 run together. T085 and T087 run alongside T084.
- **US7**: T090 and T091 run together.
- **US6**: T097–T102 run together, each on its own playbook or test file.
- **US8**: T104 can run alongside other stories' Go work, because `characters.go` is a new file. Its port extensions still serialize on `internal/agent/overseer.go` and `agent_overseer.go`.
- **Final**: T107–T111 run together.

### Parallel examples

```text
# Phase 2 after T009
T016 internal/agent/operations.go     T017 internal/agent/guard.go
T018 internal/agent/confirm_test.go   T020 internal/agent/describe.go
T021 internal/agent/mcp/schema.go     T022 internal/agent/mcp/auth.go
T026 internal/agent/mcp/state.go      T028 internal/agent/playbooks/
T030 app.go observer hook

# US1 verification and platform
T032 agent_access_settings_test.go    T033 internal/platform/keychain_test.go
T034 agent_access_test.go             T035 agent_access_http_test.go, internal/player/server_test.go
T036 tests/browser/agent-access.spec.mjs
T037 internal/platform/keychain.go    T038 internal/platform/paths.go

# US2 verification
T050 internal/agent/read_test.go      T051 internal/agent/authoring_test.go
T052 tests/browser/agent-authoring.spec.mjs

# US3 verification
T060 internal/agent/history_test.go   T061 internal/agent/situation_test.go, wait_test.go

# US4 verification
T067 internal/agent/live_test.go      T068 internal/domain/facility_test.go, internal/control/feed_test.go
T069 agent_overseer_test.go           T070 tests/browser/agent-confirmation.spec.mjs
T071 approval_notifications_test.go

# US5
T081 internal/session|playerconfig/service_test.go
T082 internal/agent/files_test.go     T083 internal/agent/runcard/render_test.go
T085 internal/playerconfig/service.go T087 internal/agent/runcard/render.go

# US7
T090 internal/agent/check_test.go     T091 tests/browser/session-check.spec.mjs

# US6
T099 build-terminal-pack/             T100 run-live-game/
T101 design-facility-scenario/        T102 rehearse-session/

# US8
T104 internal/agent/characters_test.go
```

## Implementation Strategy

### MVP first (User Story 1)

1. Complete Phase 1 and Phase 2.
2. Complete US1: the panel, the key, the listener, and `get_status`.
3. **Stop and validate**: run J1, every admission refusal, and the existing browser suite with access off.

### Incremental delivery

1. US1 → connected and secure.
2. US2 → Claude prepares content. This is the first everyday value for the GM.
3. US3 → Claude follows the game and advises.
4. US4 → Claude runs live play under the GM's confirmation.
5. US5 → handout packs with run cards.
6. US7 → session rehearsal for Claude and the GM.
7. US6 → final playbooks, with examples validated against US2, US5, and US7.
8. US8 → character upkeep.
9. Final phase → conformance, race, leak scan, docs, packaging, and validation evidence.

Each step keeps the earlier journeys passing. With access off, every existing behavior stays unchanged (FR-060).

## Notes

- Do not claim that formatting, vet, tests, race, browser, conformance, CI, packaging, or a real-client journey passed unless the command or journey actually ran.
- The access key appears only in the one-time `connection_command`, in the secure store, and in the leak-scan fixtures. Never put it in logs, events, test goldens, or validation evidence.
- Confirmations, long operations, listen streams, and the player-action history are runtime-only. They never reach session JSON, `players.json`, or `agent-access.json`.
- Commit only when the user asks. Before any commit with Go changes, run `go fix ./...` (T112).

## Phase 11: Convergence

- [x] T120 CRITICAL: In `agent_access.go` `stop`, stop admitting agent requests (clear the verifier or close the listener) before `WithdrawAll` and `Operations().ClearAll()`, so no confirmation or task can be created after «Выключить», key replacement, or shutdown begins; cover the race with a test per Constitution: Local Agent Access (Enablement), US1/AC4, FR-007 (partial)
- [x] T121 Return the current game situation with STALE and WITHDRAWN live-action outcomes, and the changed items with stale confirmed authoring and group steps, in `internal/agent/confirm.go` and `internal/agent/live.go` per US4/AC4, FR-019 (partial)
- [x] T122 List the roster entries that changed since `based_on_roster_digest` in a stale `change_character` refusal, keeping recent rosters by digest in `internal/agent/characters.go` per FR-019 (partial)
- [x] T123 Show «Claude просит подтвердить» cards together with the waiting player-request dialogs so both are visible and usable while a request is open, in `frontend/overseer/src/index.html`, `overseer.css`, and `overseer.js`, with a Playwright journey in `tests/browser/agent-confirmation.spec.mjs` per FR-035, contracts/desktop-bridge.md § Overseer UI contract (partial)
- [x] T124 Tell Claude to read the situation again (`get_situation` or `get_status`) in the unknown-task error of `internal/agent/mcp/tasks.go` and in the `server/discover` instructions per Edge Cases (restart handles unknown) (partial)
- [x] T125 Log refused confirmation retries (tampered, expired, or mismatched `requestState`, and unknown continuations) as correlated `agent.request` and `agent.outcome` records with a safe failure category in `internal/agent/mcp/tools.go` and `internal/agent/confirm.go` per SC-008, FR-056 (partial)
- [x] T126 Refuse `skills/list` and `skills/get` with -32021 when the client does not declare `io.modelcontextprotocol/skills`, in `internal/agent/mcp/skills.go` and `handler.go` per contracts/mcp-endpoint.md § Methods (partial)
- [x] T127 Record the development-profile preference file `agent-access.dev.json` in `specs/043-overseer-mcp-server/contracts/desktop-bridge.md` § Persisted settings and `data-model.md` § AgentAccessPreferences per contracts/desktop-bridge.md § Persisted settings (unrequested)
- [x] T128 Show a safe problem category in the «ПОМОЩНИК CLAUDE» panel when a restored «on» preference cannot be honored because the key is missing from the secure store, in `agent_access.go` and `frontend/overseer/src/overseer.js` per FR-001, US1/AC7 (partial)
- [x] T129 Re-check FILE-guarded confirmation targets while they wait and withdraw the confirmation when the file changes on disk, in `internal/agent/confirm.go` and `internal/agent/files.go` per FR-037 (partial)

## Phase 12: Convergence

- [x] T130 Return the changed items (authoring steps and group replacements) and the current roster (character changes) when a waiting confirmation is withdrawn because its state changed, by giving those confirmations an `Unapplied` result in `internal/agent/authoring.go` and `internal/agent/characters.go`, tested through `Service.OnState` per US4/AC4, FR-019 (partial)
- [x] T131 Tell a dialog-only client to read the state again (`get_situation` or `get_status`) in the single `requestState` refusal message of `internal/agent/mcp/tools.go`, keeping one message for every failure, per Edge Cases (restart handles unknown) (partial)

## Phase 13: Convergence

- [x] T132 CRITICAL: In `internal/agent/files.go` `CreateSession`, bind the overwrite confirmation asked with no session open to the authoring revision (0) and the broadcast as well as the file, so a session the GM opens meanwhile withdraws it instead of being replaced without a description; test through `Service.OnState` per Constitution: Local Agent Access (Confirmation), FR-036, rule F (contradicts)
- [x] T133 Rebuild the STALE reason from the same snapshot as the result's payload and revisions when a confirmed action's App call returns STALE, in `internal/agent/confirm.go` `applyConfirmed`, per FR-019 (partial)
- [x] T134 Document that a WITHDRAWN result may carry `outcome.error` (code STALE) naming the change together with the current state, in `specs/043-overseer-mcp-server/contracts/agent-tools.md` § Results and errors, `data-model.md` § PendingConfirmation, and the `ActionOutcome.error` and `CONFIRMATION_OUTCOME_WITHDRAWN` comments of `proto/fallout/terminal/agent/v1/agent.proto` (regenerate) per contracts/agent-tools.md § Results and errors (unrequested)

## Phase 14: Convergence

- [x] T135 Show a terminal-group replacement Claude makes in the Overseer: attribute agent `replace_terminal_groups` saves on `SessionStateEvent` (or install the groups of every newer `session-state` session) in `app.go` and `frontend/overseer/src/overseer.js`, so the GM's next group edit is based on Claude's groups or refused as stale; add a Playwright journey where a Claude group replacement is followed by an Overseer group edit per FR-020, US2/AC2, Edge Cases (GM edits the same item; two clients act at once) (contradicts)
- [x] T136 Scope `wait_for_game_event`'s `after_sequence` to one broadcast so a cursor from an ended broadcast never hides the next broadcast's actions, in `internal/agent/wait.go`, `internal/agent/history.go`, and the request proto if a broadcast ID is added, and correct the run-live-game playbook's cursor rule after `BROADCAST_ENDED` per FR-031, FR-030a, Edge Case (Claude connects mid-broadcast) (partial)
- [x] T137 Remove the agent-only volume pre-check from `create_player_config` in `internal/agent/files.go`, so it links any file the Overseer's NewPlayerConfig would, leaving the cross-volume refusal to `write_handout_pack`, and update its catalogue description per Constitution: Local Agent Access (Parity), contracts/agent-tools.md #17 (unrequested)
- [x] T138 Treat removing a node's state-dependent name or text variant, and a command's transition assignment, as a deletion that always confirms (rule D) in `internal/agent/authoring_effects.go` per FR-033, FR-016 (partial)
- [x] T139 Answer `get_session_overview` and synchronous `check_session` without waiting on `coordinationCommandMu` while an Overseer file dialog holds it, in `app.go` `CheckSession` or `internal/agent/read.go`, per plan: Performance Goals (reads under 200 ms), research R10 (partial)
- [x] T140 Save the preference off when the first «Включить» fails after creating a key, so a later start reports the real failure instead of `KEY_MISSING`, in `agent_access.go` `Enable` per FR-008, FR-001 (partial)
- [x] T141 Add a Playwright journey in which a Claude authoring step reaches a connected player terminal without a reconnect per Verification Requirements (Browser tests), FR-020 (missing)

## Phase 15: Convergence

- [x] T142 Bind group, device, fault, and scene guards to the open document's identity as well as their revisions, so a confirmation or immediate action decided on one copy of a session is refused as stale on another copy opened meanwhile, in `internal/agent/overseer.go` (`Snapshot`), `internal/agent/guard.go`, and `agent_overseer.go` per FR-029, Edge Case (two clients act at once), Constitution: Local Agent Access (Confirmation) (contradicts)
- [x] T143 Refuse a GM's unapplied Overseer form edit as stale, keeping the entered data and showing the reason, when a Claude step changed the same item after the form was opened, in `frontend/overseer/src/overseer.js`, with a Playwright journey per Edge Case (GM edits the same item while Claude's edit arrives) (partial)
- [x] T144 Install Claude's step with its «CLAUDE: …» undo entry when its `session-state` event reaches the Overseer before the result of the GM's own earlier save, in `frontend/overseer/src/overseer.js`, with a Playwright journey per FR-018, FR-020, FR-058 (partial)
- [x] T145 Count removing a fault's effects, a command's entry-content change or terminal transition, and a visibility or availability rule as deletions that always confirm (rule D), in `internal/agent/authoring_effects.go` per FR-033 (partial)
- [x] T146 Delete a key the first «Включить» created when its listener fails to start, retrying the removal or keeping the failure visible until it succeeds, so no stored key exists whose connection command was never shown, in `agent_access.go` per FR-005, Secret and Credential Governance (partial)
- [x] T147 Keep player actions recorded after Claude's last cursor readable by the next `wait_for_game_event` or `list_player_actions` when the broadcast ends between waits, within FR-030a's clearing rule, or report the loss explicitly, in `internal/agent/history.go` and `internal/agent/wait.go` per FR-030a, FR-031 (partial)

## Phase 16: Convergence

- [x] T148 Bind `CommandStateGuard` to the open document and make App refuse a command-state reset decided on another document, in `internal/agent/guard.go`, `internal/agent/live.go`, `agent_overseer.go`, and `app.go`, per Constitution: Local Agent Access (Confirmation), FR-036, FR-029 (partial)
- [x] T149 Attribute a Claude step with its «CLAUDE: …» undo entry when the GM's stale save refusal or group result that already carries the step reaches the Overseer before Claude's `session-state`, in `frontend/overseer/src/overseer.js`, with a Playwright journey per FR-018, FR-058, US2/AC2 (partial)
- [x] T150 Keep unsaved character-editor input across roster re-renders and refuse it as stale, with the reason, when Claude changed that character, in `frontend/overseer/src/overseer.js`, with a Playwright journey per Edge Case (GM edits the same item), US8 (partial)
- [x] T151 Bind device, scene, and group requests to the document Claude read, or record in `contracts/agent-tools.md` that their based-on revisions do not identify the document, per FR-029, Edge Case (two clients act at once) (partial)
- [x] T152 Check the active terminal and its hack stage before asking for `reset_failed_hack` and `force_hack_success`, and describe only the state that holds, in `internal/agent/live.go` per contracts/agent-tools.md § Order of a confirmed call, FR-034 (partial)
- [x] T153 Save the preference off when the first «Включить» cannot read key presence and no key is known to exist, in `agent_access.go`, with a test, per T140, data-model.md § AgentAccess state (partial)
- [x] T154 Say in the «ПОМОЩНИК CLAUDE» disclosure and its contract text that GM secrets stored in the session or player configuration reach the Claude service, in `frontend/overseer/src/index.html` and `contracts/desktop-bridge.md`, per Security and Privacy Requirements (partial)
- [x] T155 Register fixture-only long-running and confirming tools in `tests/agent-conformance/fixture/main.go` so the tasks and MRTR conformance checks run, update `tests/agent-conformance/baseline.yml` and plan.md § Conformance Baseline, and correct research R15, per Constitution: Local Agent Access (Protocol) (partial)
- [x] T156 Add `source` to the `agent.access.*`, `agent.connection.*`, and `agent.auth.refused` records, or say in `docs/runtime-logs.md` which records carry it, per contracts/mcp-endpoint.md § Logging (contradicts)
- [x] T157 Add the `key_missing`, `conflict`, and `internal` rows and the one-time command after a failed key cleanup to `docs/agent-access.md` § Неполадки per FR-001 (missing)
- [x] T158 Align research R16 with the advertised skills capability per contracts/mcp-endpoint.md § Methods (contradicts)
- [x] T159 Bind `write_handout_pack` to the session Claude prepared and report its revisions, or record the narrowing in `contracts/agent-tools.md` #18, per FR-029 (partial)
- [x] T160 Decode and verify the target session file read-only before asking to replace the open session in `open_session`, in `internal/agent/files.go`, per contracts/agent-tools.md § Order of a confirmed call, FR-026 (partial)
- [x] T161 Describe the terminal groups a step creates, shrinks, or removes in its effect lines, in `internal/agent/authoring.go`, per FR-034 (partial)
- [x] T162 Reword the `wait_for_game_event` description so the end returns one page and reports the rest once as `undeliveredActions`, in `internal/agent/catalogue.go`, per data-model.md § PlayerActionHistory (contradicts)
- [x] T163 List ordinary commands that wait for the GM in the run card, or amend FR-043 and SC-005, in `internal/agent/runcard/render.go`, per FR-043, SC-005 (partial)
- [x] T164 Update `data-model.md` § Session check findings and `contracts/run-card.md` so a private Overseer recovery clears an unrecoverable block, matching `domain.CheckSession`, per data-model.md (contradicts)
- [x] T165 Serve `preview_terminal` and `inspect_dependencies` reads without waiting on `coordinationCommandMu` while an Overseer file dialog holds it, in `app.go`, per plan: Performance Goals, T139 (partial)
- [x] T166 Refuse a terminal-group rename as stale when Claude renamed the same group after the dialog opened, keeping the typed name, in `frontend/overseer/src/overseer.js`, per Edge Case (GM edits the same item) (partial)
- [x] T167 Say that an item Claude deleted while its Overseer dialog was open no longer exists, and never recreate it without an explicit choice, in `frontend/overseer/src/overseer.js`, per Edge Case (GM edits the same item) (partial)
- [x] T168 Rewrite quickstart J7 step 2 to expect `BROADCAST_RUNNING` for every roster change during a broadcast per contracts/agent-tools.md rule H (contradicts)
- [x] T169 Correct `docs/agent-access.md` on which clients get an Overseer card, and add `NO_PLAYER_CONFIG` to the `isError` codes in `contracts/agent-tools.md` § Results and errors (contradicts)

## Phase 17: Convergence

- [x] T170 Mark a confirmation task cancelled on `tasks/cancel` only when the withdrawal wins the claim; when a decision already claimed it, complete the task with that decision's stored result, and add `tasks/cancel` to the decision race test in `internal/agent/operations.go` and `internal/agent/confirm.go` per FR-036 (contradicts)
- [x] T171 Run the startup restore of agent access after `App.Start` returns and outside `lifecycleMu`, so a secure-store prompt at launch blocks neither the Overseer window nor quitting; cover it with an App test using a blocking key store in `app.go` per FR-060 (contradicts)
- [x] T172 Run App's cross-group terminal-transition check in `checkAuthoringCandidate` before asking, and target the source terminal and command in the issue, in `internal/agent/authoring.go` per FR-017 (partial)
- [x] T173 Set `AuthoringRevision` on every refused terminal-group replacement result in `app.go`, align `tests/browser/fixture-server/main.go` with App, and mark unapplied inputs stale when a result installs a Claude step in `frontend/overseer/src/overseer.js` per FR-018 (contradicts)
- [x] T174 Track the «КОМАНДА…» entry-block command dialog's draft against its block and owner command, and refuse its first stale or deleted save like the facility dialogs, in `frontend/overseer/src/overseer.js` per Edge Case «GM edits the same item» (partial)
- [x] T175 Add the hack stage (solved or locked out) to the HACK dependency guard, so a hack the GM resolves withdraws Claude's pending confirmation, in `internal/agent/guard.go` per FR-037 (partial)
- [x] T176 Report active terminal-scoped faults in `get_situation` in `internal/agent/situation.go` and `agent.proto` per US3/AC1 (partial)
- [x] T177 Answer every MRTR `invalid_answer` retry with the same `errInvalidState` message in `internal/agent/mcp/tools.go` per contracts/mcp-endpoint.md § Logging (contradicts)
- [x] T178 Declare `destructiveHint` for the file tools that overwrite or replace (`create_session`, `create_player_config`, `open_session`, `write_handout_pack`) in `internal/agent/catalogue.go` per contracts/agent-tools.md Catalogue #14–#18 (contradicts)
- [x] T179 Re-check a confirmation's guard on a fresh snapshot right after it is registered, and withdraw it when the check fails, in `internal/agent/confirm.go` per FR-037 (partial)
- [x] T180 Check the `name` of `create_session` and `create_player_config` against the domain cap before asking, and refuse with LIMIT_EXCEEDED naming the limit, in `internal/agent/files.go` per FR-022 (partial)
- [x] T181 Map ID-length and facility text-length errors to their own limit names and messages in `internal/agent/issues.go` per FR-022 (partial)
- [x] T182 Keep the inline terminal rename across re-renders and refuse it once as stale when the terminal changed, in `frontend/overseer/src/overseer.js` per Edge Case «GM edits the same item» (partial)
- [x] T183 Show the deleted-by-another-action reason when a group rename is saved after Claude deleted the group, in `frontend/overseer/src/overseer.js` per T166 (partial)
- [x] T184 Record the groups-only exception for «CLAUDE» undo entries in `contracts/desktop-bridge.md` § Undo history per desktop-bridge.md (contradicts)
- [x] T185 Attribute every Claude step a save result adopted, not only one, so each gets its «CLAUDE» undo entry, in `frontend/overseer/src/overseer.js` per FR-018 (partial)

## Phase 18: Convergence

- [x] T186 Check the coordinator's preconditions for `set_controller`, `assign_character`, `move_character` and `release_character` on the call snapshot before asking (target connected, has or lacks a character, character not claimed), and refuse invalid ones as INVALID_ARGUMENT naming the reason, in `internal/agent/live.go` per contracts/agent-tools.md § Order of a confirmed call, step 1 (contradicts)
- [x] T187 Treat long-operation entries past their retention as unknown in `Operations.Cancel` and `Operations.Respond`, so every `tasks/*` method answers an expired ID with -32602, in `internal/agent/operations.go` per research R11 (partial)
- [x] T188 Correct plan.md § Technical Context Scale/Scope to the 4 096 long-operation cap that research R11, data-model.md and `internal/agent/operations.go` apply per plan: scale decision (contradicts)
- [x] T189 When a stale inline terminal rename or group rename is refused and the GM had not changed the name, show the other action's current name in the input, so a second save cannot silently revert Claude's rename, in `frontend/overseer/src/overseer.js` per contracts/desktop-bridge.md § Edits another action overtakes (contradicts)
- [x] T190 Refuse the split-to-singleton group draft with the stale or deleted reason when its source group is gone or would be left empty, instead of throwing, in `frontend/overseer/src/overseer.js` `reviewTerminalGroupDraft` per Edge Case «GM edits the same item» (partial)
- [x] T191 Track the facility repair-and-delete dialog's device and references like the other facility dialogs, and refuse «ИСПРАВИТЬ И УДАЛИТЬ» or «УДАЛИТЬ» once with the stale reason when another action changed them after the review, in `frontend/overseer/src/overseer.js` per contracts/desktop-bridge.md § Edits another action overtakes (partial)
- [x] T192 Make the «ПОМОЩНИК CLAUDE» status and controls reachable on the Overseer start screen before a session is open, or record the open-session requirement in FR-001 and contracts/desktop-bridge.md, per FR-001 and US5/AC1 (partial)

## Phase 19: Convergence

- [x] T193 Notify the agent's state delivery when a player hacking move changes the puzzle stage (solved or locked out), so a waiting hack confirmation is withdrawn at once, and drop the manual `OnState` call from `TestAgentHackResolvedMeanwhileWithdrawsClaudesConfirmation`, in `app.go` per FR-037 and US4/AC4 (partial)
- [x] T194 Describe the waiting player request and the lost «НАЗАД» return route in the `activate_terminal`, `clear_terminal` and `stop_broadcast` effects, and include the waiting request in their guard, in `internal/agent/live.go` per FR-034 and US4/AC1 (partial)
- [x] T195 Check the 80-rune cap (LIMIT_EXCEEDED naming the limit) and fallback-name uniqueness for `rename_logical_session` on the call snapshot before asking, in `internal/agent/live.go` per contracts/agent-tools.md § Order of a confirmed call, step 1 (partial)
- [x] T196 Recover panics around handler dispatch and `runSync` in `CallTool`, ending the call INTERNAL with both `agent.request` and `agent.outcome` written, in `internal/agent/service.go` per FR-056 and SC-008 (partial)
- [x] T197 Stop one client's `notifications/cancelled` from ending another client's requests or listen streams with the same JSON-RPC ID, or record in contracts/mcp-endpoint.md that IDs are global on this endpoint, in `internal/agent/mcp/handler.go` per FR-010 (partial)
- [x] T198 Read the redacted public-access state for agent reads without waiting on `publicAccessCommandMu`, so `get_status` and `write_handout_pack` answer while a public-access start waits on the secure store or tunnel, in `agent_overseer.go` and `app.go` per plan.md Performance Goals (partial)
- [x] T199 Count an agent path command's authoring-revision step as a link in the adopted-step chain, so Claude's following step still gets its «CLAUDE: …» undo entry, in `frontend/overseer/src/overseer.js` per FR-018 and T185 (partial)
- [x] T200 Refresh the terminal move draft's destinations when another action changes the groups, and refuse «ПРОВЕРИТЬ» with the stale or deleted reason when the chosen destination was removed, in `frontend/overseer/src/overseer.js` per Edge Case «GM edits the same item» (partial)

## Phase 20: Convergence

- [x] T201 CRITICAL: Write correlated `agent.request` and `agent.outcome` records, with a safe failure category such as `request_too_large`, `invalid_request`, or `busy`, for every authenticated `tools/call` that names a state-changing tool and is refused before dispatch (413, 415, 406, -32022, the -32020 header mismatch, -32600/-32700, `_meta` and params refusals, and the 503 in-flight limit), taking the tool from `Mcp-Name` or the parsed body through a new `agent.Service` method, in `internal/agent/mcp/handler.go`, `internal/agent/mcp/tools.go`, and `internal/agent/service.go`, and drop the matching open concern from `validation.md` per Constitution: Local Agent Access (Observability), FR-056, SC-008 (partial)
- [x] T202 Add each reachable command's player-visible output text (as `internal/player/adapter.go` sends it) to the active terminal's player view in `internal/agent/authoring.go` (`viewNode`, `playerViewOf`), so a step that changes it during a broadcast waits for confirmation and its effect line names the before and after, and add command texts to research R8 in `research.md` per FR-033, Constitution: Local Agent Access (Confirmation) (contradicts)
- [x] T203 Let `perform_live_action` carry an ordered list of live actions under one confirmation (one description of every effect, every action's guard combined and re-checked before applying, applied in order with each outcome reported) in `proto/fallout/terminal/agent/v1/agent.proto` (regenerate and update the schema goldens), `internal/agent/live.go`, `internal/agent/catalogue.go`, and `internal/agent/playbooks/skills/run-live-game/SKILL.md`, so «Одобри дверь и переведи турель в режим тревоги» is one dialog per US4, FR-034, quickstart J4 step 1 (contradicts)
- [x] T204 Take the outcome of navigation, entry, and character-selection history entries from the matching `player.action.outcome` (same request ID) instead of `received`, and record fault-blocked entries and commands as FACILITY_REFUSED with reason `fault-blocked`, in `internal/agent/history.go` (and `agentActivityEvent` in `agent_overseer.go`), updating the audit-event table in `data-model.md` per FR-030a, research R9 (partial)
- [x] T205 Record a «НАЗАД» return request that waits for the GM as TERMINAL_NAVIGATION_REQUESTED with the waiting request's ID, and its decision as TERMINAL_NAVIGATION_DECIDED, so a `wait_for_game_event` with an `after_sequence` before it ends at once with DECISION_NEEDED, in `internal/control/service.go` (`terminalTransitionCommandAudit`) or `internal/agent/history.go`, with a case in `internal/agent/wait_test.go` per FR-031, Edge Case (Claude connects mid-broadcast) (partial)
- [x] T206 Refuse before asking any step that removes a terminal with a broadcast runtime (the active terminal or the pending switch's source), with the Overseer's wording «АКТИВНЫЙ ИЛИ СОХРАНЁННЫЙ ТЕРМИНАЛ НЕЛЬЗЯ УДАЛИТЬ» and that terminal as the target, in `internal/agent/authoring.go` (`ApplyAuthoringChanges`, `checkAuthoringCandidate`) per contracts/agent-tools.md § Order of a confirmed call step 1, FR-017 (partial)
- [x] T207 Add the active terminal's preview lines (`appendPreviewLines`) for every device and fault that `reset_device` or `reset_scene` returns to its initial value, in `internal/agent/live.go` (`resetDevice`, `resetScene`) per FR-034, Edge Case (a later confirmed action describes the new view) (partial)
- [x] T208 Amend `spec.md` through `/speckit-companion-amend` (the US8 narrative, its Independent Test, and FR-033's character-name clause) to say that every roster change is refused with `BROADCAST_RUNNING` during a broadcast, as in the Overseer, then remove rule H from `contracts/agent-tools.md` and the matching open concern from `validation.md` per US8, FR-033, Constitution: Local Agent Access (Parity) (contradicts)
- [x] T209 Name the device or terminal each capability block applies to in the run card's fault lines in `internal/agent/runcard/render.go` (`fault`), and update `contracts/run-card.md` and the goldens in `internal/agent/runcard/testdata/` per FR-043 (partial)
- [x] T210 Refuse any `/mcp` request that carries an `Origin` header with 403 and a throttled `agent.auth.refused` record before the method check, so a browser GET or CORS preflight is logged, in `internal/agent/mcp/handler.go`, and update `contracts/mcp-endpoint.md` § Listener and § Request admission per Edge Case (request from a web page is logged), FR-056 (partial)
- [x] T211 Withdraw an `activate_terminal` or `clear_terminal` confirmation asked with an `on_existing_progress` choice when an unfinished hack appears that its description did not name, in `internal/agent/live.go` (`terminalChangeGuard`) per FR-036, FR-034 (partial)
- [x] T212 Bind `start_broadcast` to the loaded player configuration (path and status) as well as the broadcast, so a session or player-configuration change while it waits withdraws it, in `internal/agent/live.go` and `internal/agent/guard.go` per contracts/agent-tools.md § Live actions, FR-037 (partial)

## Phase 21: Convergence

- [x] T213 Log a `perform_live_action` batch that applied without confirmation and whose request ended part way as `partially_applied` with `applied_actions`, and answer with its result instead of the context error, in `internal/agent/service.go` (`completeOnRequest`), with a test that cancels the request after the first action, per FR-056, SC-008, Constitution: Local Agent Access (Observability), contracts/agent-tools.md § Live actions (contradicts)
- [x] T214 Describe and compare each later action of a batch against the state its earlier actions leave, at least leaving out of a terminal change's or `stop_broadcast`'s effects a waiting request that an earlier `decide_player_request` of the same batch resolves, so «approve the request, then show the archive» is one consistent confirmation that applies in full, in `internal/agent/live.go` (`performLiveBatch`, `applyLiveBatch`, `waitingDecisionEffects` callers) per FR-034, US4 (partial)
- [x] T215 Map only fault-blocked entry and command outcomes to FACILITY_REFUSED, so a fault-blocked hack guess is one history entry, in `internal/agent/history.go` (`actionKind`), and say so in the audit-event table of `data-model.md` per FR-030a (unrequested)
- [x] T216 Run the key check (admission check 3) before the method check, so a web page's GET without `Origin` and without the key is refused with 401 and logged, in `internal/agent/mcp/handler.go`, updating `contracts/mcp-endpoint.md` § Listener and § Request admission, and re-run `task agent:conformance` per Edge Case (request from a web page or without a key is logged), FR-004 (partial)
- [x] T217 Name, in a device-scoped fault's run-card line, the terminals the coordinator applies its blocks to (content that refers to the device, including commands that run its transitions or a recovery program on it), in `internal/agent/runcard/render.go` (`faultScope`), updating `contracts/run-card.md` and the goldens in `internal/agent/runcard/testdata/` per FR-043 (partial)
- [x] T218 Update research R9 in `research.md` to say that «НАЗАД» return requests and their decisions reach the history from published states, since the coordinator does not audit them, per research R9 (contradicts)
- [x] T219 Remove the leftover references to rule H in `plan.md` (US8 phase), `internal/agent/catalogue.go` (`ConfirmationRule` comment), and `internal/agent/overseer.go` (`Broadcasting` comment), and note in `validation.md` § User Story 8 that T208 made the owed spec amendment, per spec FR-033, US8 (contradicts)

## Phase 22: Convergence

- [x] T220 Amend `spec.md` FR-036 (wording only, through `/speckit-companion-amend`) to state the ordered-batch rule the GM chose for T203: a confirmed request of several ordered actions applies them in order, and one that an action failing, made impossible or changed, or a stop interrupts ends confirmed with the applied actions reported and nothing after them applied; then note the amendment in `validation.md` § Phase 21 per FR-036, US4 (contradicts)
- [x] T221 Document the `partially_applied` outcome and the `applied_actions` field of `agent.outcome`, and the partial batch whose request ended, in `contracts/mcp-endpoint.md` § Logging (record table and the cancelled-call paragraph) and in `docs/runtime-logs.md` § agent records per Constitution: Local Agent Access (Observability), FR-056 (partial)
- [x] T222 Report `outcome.confirmation = NOT_REQUIRED` for a `perform_live_action` batch that applied part way without asking, in `internal/agent/service.go` (`finish`), asserting it in the T213 test in `internal/agent/live_test.go` per contracts/agent-tools.md § Confirmation rules (contradicts)

## Phase 23: Convergence

- [X] T223 CRITICAL: Bind what a no-ask decision rested on into the App call that applies it, so a change never becomes player-visible without the GM's confirmation. For an authoring step judged not visible now, that is the broadcast, the active terminal, and the facility state its player view was computed on. For a rule-C live action applied because no broadcast ran, it is "no broadcast". App checks this under `coordinationCommandMu`, and when it moved, the change is refused as STALE or asked again. Today `apply_authoring_changes` decides at `internal/agent/authoring.go:86` from the call's snapshot and then saves with only `ExpectedAuthoringRevision` (`app.go` `saveAuthoring`). So the GM showing the edited terminal, approving a navigation to it, or a device change in between lets the step apply unconfirmed. Change `internal/agent/authoring.go`, `internal/agent/live.go`, `internal/agent/guard.go`, `agent_overseer.go`, and `app.go`, with a real-App race test, per Constitution: Local Agent Access (Confirmation), FR-033, US4/AC8 (partial)
- [X] T224 Report a `CHARACTER_FIELD` problem for each character with a missing or out-of-range field when the session's referenced player configuration fails roster validation. Today `playerConfigForCheck` (`app.go`) rebuilds the roster from the coordinator, which only holds rosters that passed `domain.ValidatePlayerConfig`, so `checkRoster` never reports at runtime. An invalid `players.json` gives only `PLAYER_CONFIG_MISSING` with no character. Read the referenced file leniently for the check in `app.go` `CheckSession` (or keep the failed load's per-character issues), naming each character, and add an App-level seeded test per FR-047, US7/AC2, SC-010 (partial)
- [X] T225 Add the active terminal's «Игроки увидят» lines to the `reset_command_state` confirmation (`appendCandidateLines` with the command's state removed, as `reset_device` and `reset_scene` do since T207). Today its only effect is «выполнена → не выполнена», although the reset brings back the command's original menu name and the entry text it changed, and a batch cannot compare that action's view. Change `internal/agent/live.go` (`resetCommandState`) per FR-034, Edge Case (a later confirmed action describes the new view) (partial)
- [X] T226 Apply the Overseer's fault-recovery pruning (`pruneFacilityRecovery` in `frontend/overseer/src/overseer.js`) to `delete_recovery_program`, `put_recovery_program`, and `put_condition` changes: drop every fault recovery entry the edit stops resolving or clearing, describe each dropped path, and count it as a deletion (rule D). Today a program deletion the Overseer allows is refused with the validator's «recoveryProgramId references unknown recovery program». Change `internal/agent/authoring.go` and `internal/agent/authoring_effects.go` per FR-017, FR-016, US2/AC6 (contradicts)
- [X] T227 Report a diagnostic condition as `UNRECOVERABLE_BLOCK` and mark it «нет — тупик» only when it blocks a capability (`CapabilityBlockEffect`). Today `blocksPlayers` (`internal/domain/check.go`) also counts a `DiagnosticPathEffect`, which only exposes a diagnostic node, so such a fault with no recovery becomes a problem that refuses the pack. Update `internal/agent/runcard/render.go`, its goldens, and `data-model.md` § Session check findings, or amend FR-047 and `contracts/run-card.md` to cover diagnostic paths, per FR-047, contracts/run-card.md § Rules (contradicts)
- [X] T228 List the commands that run a transition through a recovery program in the run card's «запускают», for example «команда «X» на «T» (программа «Y»)». Today `runners` matches only commands whose `FacilityAction.Transitions` names the transition, so the demo's `purge` omits «Загрузить кассету очистки воздуха». Change `internal/agent/runcard/render.go` and regenerate `internal/agent/runcard/testdata/` per FR-043 (partial)
- [X] T229 Before asking, refuse deleting a terminal that terminal-transition commands target with the Overseer's «ТЕРМИНАЛ ИСПОЛЬЗУЕТСЯ КОМАНДАМИ ПЕРЕХОДА: <names>», targeting that terminal. Likewise refuse deleting a node that holds an entry block a command changes with «НЕЛЬЗЯ УДАЛИТЬ: БЛОК ИЗМЕНЯЕТСЯ КОМАНДОЙ: …», as T206 did for live terminals. Change `internal/agent/authoring.go` (`checkAuthoringCandidate`) per FR-017 (partial)
- [X] T230 Treat a state-dependent name or text variant whose device state changes in place as changed, not as a dropped variant plus a new one. Today `describeVariants` (`internal/agent/authoring_effects.go`) matches variants by device and state, so moving a variant to another state sets `step.deletes` and asks outside a broadcast, while the Overseer edits that «ПРАВИЛО» in place. Alternatively, record in `contracts/agent-tools.md` rule D that moving a variant to another state is a deletion, per FR-033, contracts/agent-tools.md rule D (contradicts)
- [X] T231 Keep a failed panel command's error sentence (a refused «Новый ключ», `INTERNAL` on «Выключить», `CONFLICT`) visible until the GM's next panel action. Today `renderAgentAccess` clears it on the next `agent-access-status` event unless the state is `FAILED`, and with Claude active that comes within about a second, while the old key still works. Change `frontend/overseer/src/overseer.js` and add a Playwright case in `tests/browser/agent-access.spec.mjs` per US1/AC5, FR-006, contracts/desktop-bridge.md § Overseer UI contract (partial)
- [X] T232 Tell a dialog-only (MRTR) client that its confirmation expired when the GM answers after the 10-minute expiry. Today `internal/agent/mcp/state.go` refuses the retry as `errRequestStateExpired`, and `internal/agent/mcp/tools.go` answers it with the generic `errInvalidState`, so Claude cannot tell expiry from tampering or a restart. Sign `requestState` with a validity beyond the confirmation's expiry so a late retry returns the stored EXPIRED outcome, and update `contracts/mcp-endpoint.md` § `requestState`. Alternatively, amend US4/AC3 to exempt the MRTR path, per US4/AC3, FR-036 (partial)
- [X] T233 Accept only an IPv4 loopback literal in `validateAgentAddress` (`ip.To4() != nil && ip.IsLoopback()`), and move `[::1]:3691` to the refused cases in `agent_access_test.go`. The shipped address is fixed at `127.0.0.1:3691`. Change `agent_access.go` per plan: Technical Context constraints (loopback only), contracts/mcp-endpoint.md § Listener (contradicts)

## Phase 24: Convergence

- [X] T234 CRITICAL: Bind "no broadcast" (`NoBroadcastBasis`) into `activate_terminal`, `clear_terminal`, `stop_broadcast` and `rename_logical_session` when rule C applies them without asking, and check it under `coordinationCommandMu` in their `agent_overseer.go` methods. For the first three, refusing at prepare when no broadcast runs is enough, since the coordinator refuses them then anyway. Today they reach `agentLiveCommand` with no basis (`internal/agent/live.go` no-ask branch; `agent_overseer.go` `EndBroadcast`, `RequestTerminalActivation`, `RequestTerminalClear`, `RenameLogicalSession`). So when the GM starts a broadcast in between, Claude shows a terminal, clears it, ends the new broadcast, or renames a player during it, all unconfirmed. Per Constitution: Local Agent Access (Confirmation), FR-033, contracts/agent-tools.md rule C (partial)
- [X] T235 CRITICAL: Bind "no broadcast" into a `replace_terminal_groups` applied without asking (rule B), and check it under `coordinationCommandMu` in `app.go` `replaceTerminalGroups`. Today `internal/agent/authoring.go` decides from the call's snapshot, and `GroupsGuard` (`internal/agent/guard.go`) checks only the document and session revision. So when a broadcast starts in between, the groups change during it unconfirmed. Per Constitution: Local Agent Access (Confirmation), FR-033, contracts/agent-tools.md rule B (partial)
- [X] T236 CRITICAL: Serialize the GM's terminal show, clear and hack-switch resolution with `coordinationCommandMu`, as `StartBroadcast` does, so `saveAuthoring`'s `ViewBasis` check holds until the save commits. These are `App.RequestTerminalActivation`, `RequestTerminalClear` and `ResolveTerminalSwitch`, reached from `desktop_service.go`. Today the GM can show the edited terminal between the check (`app.go` `saveAuthoring`) and the coordinator commit, and the commit then refreshes broadcast terminals with Claude's unconfirmed edit. Keep the agent's own calls, which already hold the lock through `agentLiveCommand`, from locking twice. Per Constitution: Local Agent Access (Confirmation), FR-033, US4/AC8 (partial)
- [X] T237 When a `put_device` edit stops a transition from clearing or resolving a fault, drop that fault's recovery entries for it, using `pruneRecovery` as `put_recovery_program` and `delete_recovery_program` do, and describe each dropped path as a deletion (rule D). Today `putDevice` (`internal/agent/authoring.go`) does not prune. So removing a transition's clearing effect keeps a recovery path that no longer clears the fault: the run card lists it, and the session check counts it as recovery, hiding `UNRECOVERABLE_BLOCK`. The Overseer's fault dialog prunes such entries (`pruneFacilityRecovery` in `frontend/overseer/src/overseer.js`). Per FR-016, FR-017 (partial)
- [X] T238 Match the Overseer's entry-block refusal in `referencedRemovalIssues` (`internal/agent/authoring.go`) in three ways:
  - Look up the commands that change a removed block in the current terminal, as `targetingCommandsWithinNode` does, so deleting a folder that holds both the entry and its command is refused.
  - Name commands by their effective name (`effectiveNodeName`).
  - Report one issue, with the commands listed once, aimed at the removed node instead of one per entry.

  Per FR-017 (partial)
- [X] T239 Refuse `delete_recovery_program` for a program that a command runs, before validation, with the Overseer's «Программа «X» используется: …. Сначала измените связанные команды.». Today it gets the validator's «…recoveryProgramId references unknown recovery program». Change `internal/agent/authoring.go` per FR-017 (partial)
- [X] T240 Report the roster limits `domain.ValidatePlayerConfig` enforces, a character ID over 256 bytes and a name over 80 runes, as `CHARACTER_FIELD` problems in `checkRoster` (`internal/domain/check.go`). Then an invalid `players.json` names its character there too. Per FR-047, SC-010 (partial)

## Phase 25: Convergence

- [X] T241 Stop counting a command that the same step deletes on its own as a user of a block or recovery program. Today `blockRemovalIssues` and `programRemovalIssues` (`internal/agent/authoring.go`) keep every current command the step does not point elsewhere, including one it deletes. So a step that deletes command C and the entry E whose block C changes, in different folders, is refused with «НЕЛЬЗЯ УДАЛИТЬ: БЛОК ИЗМЕНЯЕТСЯ КОМАНДОЙ: C…». Likewise, deleting C and the recovery program P it runs is refused with «Программа «P» используется: C…». The Overseer allows deleting C and then E or P. A block's deleted command should count only when it lies inside the removed node's subtree, as `targetingCommandsWithinNode` sees it. A program's deleted command should not count at all. Per FR-017 (contradicts)
