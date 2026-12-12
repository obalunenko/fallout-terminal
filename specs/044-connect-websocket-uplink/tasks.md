---
description: "Task list for 044 — Presentation Uplink over ConnectRPC WebSocket Streaming"
---

# Tasks: Presentation Uplink over ConnectRPC WebSocket Streaming

**Input**: Design documents from `/specs/044-connect-websocket-uplink/`

**Prerequisites**: [plan.md](plan.md), [spec.md](spec.md), [research.md](research.md),
[data-model.md](data-model.md),
[contracts/presentation-uplink-websocket.md](contracts/presentation-uplink-websocket.md),
[quickstart.md](quickstart.md)

**Testing**: The spec's Verification Requirements ask for focused Go tests in `internal/player`
and `internal/tunnel`, race testing, and updates to the three existing Playwright uplink specs.
Keep tests lean: cover only behaviour this feature changes. Add no new browser projects or
suites. Firefox, Safari and iOS are verified manually through the quickstart matrix.

**Organization**: Tasks are grouped by user story. The shared server and client transport
switch is foundational, because every story depends on it.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Safe to execute in parallel because files do not overlap and prerequisites are complete
- **[Story]**: User-story traceability label (`[US1]`…`[US4]`)

---

## Phase 1: Setup (dependency pins and generation)

**Purpose**: Raise the pins required by constitution v9.0.0 Dependency Rules and spec FR-019,
and confirm there is no contract drift.

- [x] T001 Raise `connectrpc.com/connect/v2` to `v2.2.0` in `go.mod`/`go.sum`
  (`go get connectrpc.com/connect/v2@v2.2.0`, then `go mod tidy`). Confirm MVS moves
  `github.com/coder/websocket` to v1.8.15 (research R1). Then check whether
  `golang.ngrok.com/ngrok/v2` stays at v2.2.0.
- [x] T002 [P] Raise the generator module pin to `connectrpc.com/connect/v2 v2.2.0` in
  `tools/protoc-gen-connect-go/go.mod`/`go.sum`. Update the `protoc-gen-connect-go`
  `parentRequire` expectation to `connectrpc.com/connect/v2 v2.2.0` in
  `internal/platform/startup_test.go`.
- [x] T003 [P] Pin `@connectrpc/connect` and `@connectrpc/connect-web` exactly at `2.4.0` in
  `frontend/client/package.json`, and refresh `frontend/package-lock.json` with npm from the
  `.nvmrc` Node version. Then run `task deps:frontend` to confirm the locked install passes the
  `node:check` preflight. Leave `@bufbuild/protobuf` and `@bufbuild/protoc-gen-es` at `2.16.0`
  (research R2).
- [x] T004 Run `task prepare` and `task proto:drift:check`. Confirm `buf breaking`
  (`task proto:breaking`) reports nothing. Review any diff in `internal/gen/` and
  `frontend/client/gen/`: only generator-version changes are acceptable, never message changes
  (depends on T001–T003).
- [x] T005 Update `THIRD_PARTY_NOTICES.md`: change `connectrpc.com/connect/v2@v2.0.0` to
  `@v2.2.0`. Add `github.com/coder/websocket@v1.8.15` (ISC) if `go list -deps .` now shows it
  in the application binary (depends on T001).

**Checkpoint**: The repository builds with the new pins, and the generated contracts have not
changed meaning.

---

## Phase 2: Foundational (WebSocket carriage on server and client)

**Purpose**: Carry `PresentationUplink` over WebSocket end to end on direct HTTP, with
unchanged limits. Every user story builds on this.

**⚠️ CRITICAL**: No user-story work begins until this phase is complete.

- [x] T006 Replace `presentationUplinkBody` and `newPresentationUplinkBody` with a
  context-based uplink lifetime type in `internal/player/http.go` (or a new
  `internal/player/uplink_lifetime.go`). The type:
  - derives a cancelable context from the request context;
  - sets a deadline from `PresentationUplinkMaximumLifetime`;
  - runs an idle timer from `PresentationUplinkIdleLifetime`, reset by a `Touch` hook stored in
    the context;
  - cancels with the existing `errPresentationUplinkIdleTimeout` or
    `errPresentationUplinkMaxLifetime` cause.

  Durations must be injectable through an unexported constructor parameter for tests. Cites
  data-model.md: Presentation uplink connection.Idle lifetime, Presentation uplink
  connection.Maximum lifetime.
- [x] T007 Rework the procedure routing in `NewApplicationHandler` in `internal/player/http.go`,
  per contract "Server boundary" step 4, after the unchanged host and origin checks:
  - `PlayerServicePresentationUplinkProcedure` accepts only WebSocket upgrades, detected by
    case-insensitive token checks on `Connection` and `Upgrade` written with the standard
    library (no new direct `golang.org/x/net` dependency). A non-upgrade request is refused
    with Connect `unimplemented` through `writeConnectBoundaryError`, before the body is read.
  - An upgrade request to any other procedure gets HTTP 400.
  - Uplink upgrades are wrapped with the T006 lifetime context.
  - Non-upgrade requests to other procedures keep `bufferBoundedRequestBody`.

  Remove the POST-uplink exemption. Cites data-model.md: Presentation uplink
  connection.Handshake origin, for the existing `sameHostOrigin` check, which must run before
  any routing (depends on T006).
- [x] T008 Add `connecthttp.WithWebSocket()` to the `connecthttp.Mount` call in
  `NewConnectHandler` in `internal/player/handler.go`. Keep
  `WithReadMaxBytes(MaxUncompressedMessageBytes)`, and add no allowed-headers or
  allowed-origins options. Cites data-model.md: Presentation uplink connection.Request headers
  over WebSocket, Presentation uplink connection.Message size. In `PresentationUplink`, call the
  T006 `Touch` hook after every successful `stream.Receive()`, including the `open` frame.
  Leave the existing handling of data-model.md: Presentation uplink connection.Client instance
  ID, Presentation uplink connection.Uplink generation, Presentation uplink
  connection.Recognition handle and Presentation uplink connection.Rate unchanged. Rely on the
  library limit for data-model.md: Presentation uplink connection.First-message wait (depends
  on T006).
- [x] T009 [P] Rewrite the body-wrapper tests in `internal/player/limits_test.go` for the T006
  lifetime type, with short injected durations:
  - idle expiry cancels with the idle cause;
  - `Touch` postpones idle expiry;
  - maximum lifetime cancels even with constant touches.

  Keep the existing constant assertions (30 s and 5 min) (depends on T006).
- [x] T010 Add a WebSocket uplink test in `internal/player/handler_test.go`. Start an
  `httptest.Server` serving `NewApplicationHandler`, and call `PresentationUplink` through a
  connect-go client built with `connecthttp.NewTransport(..., connecthttp.WithWebSocket())` and
  a same-host `Origin`. Assert that `ready` is published on the bound subscription and that one
  intent reaches the coordinator. Use `t.Cleanup` for the server and stream (depends on
  T007, T008).
- [x] T011 Switch the player client to one standard transport in `frontend/client/client.js`:
  - build `createConnectTransport({ baseUrl: window.location.origin, useBinaryFormat: true })`;
  - pass it directly to `createClient(PlayerService, …)`;
  - remove `createPresentationUplinkTransport` and `supportsPresentationRequestStreaming` from
    the imports and calls;
  - remove `presentationRequestStreamingSupported` and its guards in `startPresentationUplink`
    and `failPresentationUplink`.

  The rest of the uplink lifecycle stays unchanged (spec FR-001, FR-002, FR-005; depends on
  T003).

**Checkpoint**: On direct `http://`, any browser opens the uplink as one WebSocket and gets
`ready`, with idle, lifetime, size and rate limits enforced.

---

## Phase 3: User Story 1 — Controller on any browser gets streamed presentation (Priority: P1) 🎯 MVP

**Goal**: Firefox, Safari, iOS and Chromium controllers stream presentation through the public
HTTPS tunnel, as Chromium does today.

**Independent Test**: Over the public tunnel, recognize a controller in Chromium, Firefox and
WebKit in turn and sweep across targets. Diagnostics show the uplink ready, and results arrive
through it rather than through unary `SetPresentation`.

### Implementation for User Story 1

- [x] T012 [US1] Switch the ingress upstream transport to HTTP/1-only in
  `internal/tunnel/public_ingress.go`: `http.Protocols` with only `SetHTTP1(true)` on
  `ingress.transport`. Keep the inbound `ingress.server` protocols (HTTP/1.1 + h2c), the host
  check, Basic-auth check and credential-header stripping unchanged (research R4, spec FR-010).
- [x] T013 [P] [US1] Remove `ngrok.WithUpstreamProtocol("http2")` from `sdkAgent.Forward` in
  `internal/tunnel/ngrok.go`, keeping `ngrok.WithUpstream(request.UpstreamURL)` (research R5,
  spec FR-012). Update the upstream-protocol assertion in `internal/tunnel/ngrok_test.go`
  (≈ line 50) to expect no protocol.

### Verification for User Story 1

- [x] T014 [US1] In `internal/tunnel/public_ingress_test.go`:
  - flip both ingress-to-player assertions to expect HTTP/1.1: ≈ line 122 ("must use h2c")
    and ≈ line 162 ("must remain h2c");
  - keep the inbound h2c assertion (≈ line 161);
  - in the opt-in `internal/tunnel/ngrok_integration_test.go`, change the player-protocol
    expectation (≈ line 335, `"HTTP/2.0"`) to `"HTTP/1.1"`. Leave the probe server's protocol
    setup (≈ lines 190–192) as is. `task test` compiles this file but skips the test unless
    `FALLOUT_NGROK_INTEGRATION=1`, `FALLOUT_NGROK_AUTHTOKEN` and
    `FALLOUT_PUBLIC_TEST_PASSWORD` are set. Run it once with them alongside T017, or record it
    as `NOT RUN`;
  - add a test that a WebSocket upgrade with valid Basic auth is forwarded (101 from a
    WebSocket-accepting upstream) and that `Authorization` does not reach the upstream.

  Depends on T012.
- [x] T015 [US1] In `tests/browser/connectrpc-player.spec.mjs`, observe the uplink with
  `page.on('websocket')` instead of request URLs. Assert exactly one WebSocket to
  `…/PlayerService/PresentationUplink` and that the uplink reports ready (depends on T011).
- [x] T016 [US1] Check the fixture's public TLS edge in `tests/browser/fixture-server/main.go`
  (`publicTLS`, ≈ line 7066). It must carry the WebSocket handshake to `mux` over HTTP/1.1, and
  Playwright's HTTP credentials must reach the handshake. If Chromium in Playwright does not
  send them on the handshake, make the public-path assertion in
  `tests/browser/public-access-fallback.spec.mjs` accept unary fallback. Explain why in a
  comment in that Playwright file. Do not weaken the Basic-auth check (depends on T012, T015).
- [x] T017 [US1] Run the public column of the manual matrix in [quickstart.md](quickstart.md)
  over the real ngrok tunnel: Chromium, Firefox, desktop Safari, iOS Safari. Record
  pass/fail/`NOT RUN`. Record Safari as "ready" or "fallback to unary" (spec SC-001, research
  R6).

**Checkpoint**: Public-path controllers stream in Chromium and Firefox. Safari either streams
or falls back without affecting play.

---

## Phase 4: User Story 2 — LAN players get the streamed uplink too (Priority: P1)

**Goal**: Players on the LAN `http://` address get the uplink, with no tunnel involved.

**Independent Test**: With public access off, open the player by LAN address in two browsers,
recognize a controller and sweep. Diagnostics show the uplink ready, and the observer
converges.

- [x] T018 [US2] In `tests/browser/public-access-fallback.spec.mjs`:
  - flip the direct-LAN expectation (≈ line 44, "no PresentationUplink on direct access") so
    a PresentationUplink WebSocket opens and reaches ready;
  - delete the "unsupported browser" case (≈ line 74), which no longer exists.

  Depends on T011.
- [x] T019 [US2] Run the LAN column of the manual matrix in [quickstart.md](quickstart.md):
  Chromium, Firefox, desktop Safari and iOS Safari. Also toggle public access on and off while
  a LAN uplink is open, and confirm it keeps working or recovers without operator action
  (spec US2 scenario 2). Record pass/fail/`NOT RUN`.

**Checkpoint**: LAN players stream presentation in every target browser.

---

## Phase 5: User Story 3 — Fallback and security stay intact (Priority: P1)

**Goal**: Refused or failed uplinks fall back to unary. Cross-origin and unauthenticated
handshakes are refused. No connection outlives server stop or its ingress policy. Refusals are
audited, and retries back off.

**Independent Test**: Force each failure mode:
- refused handshake;
- origin mismatch;
- missing credentials;
- slot limit;
- mid-stream drop;
- policy change;
- server stop.

In each case presentation converges through unary, nothing leaks, and one audit event is
recorded where FR-020 applies.

### Implementation for User Story 3

- [x] T020 [US3] Add a boundary slot to the uplink branch of
  `NewApplicationHandler` in `internal/player/http.go`. It is a semaphore sized
  `MaximumConcurrentPresentationUplinks`. It is acquired before handing the upgrade to
  connect-go and released when the call returns. When no slot is free, the handshake gets HTTP
  503 before the hijack. Cites data-model.md: Presentation uplink connection.Concurrency. The
  hub-bind limit stays (depends on T007).
- [x] T021 [US3] Add boundary audit events for the uplink path:
  - Change `NewApplicationHandler` in `internal/player/http.go` to accept a `BoundaryAudit`.
  - Pass the server's audit from `internal/player/server.go` (≈ line 161), and a no-op or
    recorder from `tests/browser/fixture-server/main.go` (≈ line 4755).
  - Emit `BoundaryAuditEvent{Name: "player.boundary.presentation_uplink", Outcome: <cause>,
    Mode: "presentation_uplink"}` once per refusal (`host`, `origin`, `not_websocket`,
    `limit`) and once per lifetime closure (`idle`, `lifetime`, from the T006 cancel cause).
  - Never include headers, credentials, recognition handles or payloads (spec FR-020).

  Depends on T006, T007, T020.
- [x] T022 [US3] Bind forwarded requests to their ingress policy in
  `internal/tunnel/public_ingress.go`:
  - add a cancelable context to `ingressAuthorization`;
  - `Deny` cancels the current one. This is the production closure path: the manager calls
    `Deny` before every `Close`, and `Reconfigure` replaces the whole ingress rather than
    calling `Activate` again (`internal/tunnel/manager.go`);
  - `Close` goes through `Deny`, as it does today;
  - `Activate` creates it, and also cancels any previous policy's context after storing the new
    one. That replacement is defensive only, since the manager activates each ingress once;
  - `serve` clones the forwarded request with a context that ends when either the inbound
    request or the policy context ends (`context.AfterFunc`).

  Cites data-model.md: Ingress policy.policy context. Leaves data-model.md: Ingress
  policy.host, username digest, password digest unchanged. Implements constitution Principle I
  and spec FR-013 (depends on T012).
- [x] T023 [US3] Replace the fixed uplink retry in `failPresentationUplink` in
  `frontend/client/client.js` with capped backoff:
  - 3 s, doubling to at most 60 s, after each failure that never reached `ready`;
  - reset to 3 s in `applyPresentationUplinkResult` on `ready`;
  - subscription reconnect keeps `RECONNECT_DELAY_MS`.

  Allow a test override of the base delay (spec FR-005a, data-model "Presentation uplink
  connection" client lifecycle). Depends on T011.

### Verification for User Story 3

- [x] T024 [P] [US3] Add boundary tests in `internal/player/http_test.go`:
  - a cross-origin upgrade gets 403 and no hijack;
  - a wrong `Host` gets 403;
  - a POST to the uplink procedure gets Connect `unimplemented` without reading the body;
  - an upgrade to `Navigate` gets 400;
  - with all slots held, the next uplink handshake gets 503;
  - each refusal records exactly one `player.boundary.presentation_uplink` event with the
    expected outcome and no header, credential or handle values.

  Depends on T020, T021.
- [x] T025 [P] [US3] Extend the WebSocket uplink test in `internal/player/handler_test.go`:
  - a message over `MaxUncompressedMessageBytes` closes only that uplink, while a second uplink
    keeps working;
  - with injected short durations, idle and maximum lifetime close the uplink and record
    `idle` / `lifetime` audit events.

  Depends on T010, T021.
- [x] T026 [US3] Add a stop test in `internal/player/server_test.go`: start `Server`, open a
  WebSocket uplink, call `Stop`, and assert the client stream ends within 5 s (spec FR-013,
  research R7). Use a cleanup context from `context.WithoutCancel(t.Context())` with a timeout
  (depends on T008).
- [x] T027 [P] [US3] Add ingress tests in `internal/tunnel/public_ingress_test.go`:
  - an upgrade without credentials gets 401 with `WWW-Authenticate`;
  - an upgraded connection forwarded under the active policy closes within 5 s after `Deny`;
  - the same holds after `Close`.

  No separate `Activate` replacement case: the manager never re-activates a live ingress.

  Depends on T022.
- [x] T028 [US3] Update the uplink fault journeys in
  `tests/browser/player-sessions-control.spec.mjs` (≈ lines 795–940) and
  `tests/browser/public-access-fallback.spec.mjs` (≈ lines 86–146):
  - replace `route.abort()` and request counting for the uplink with
    `page.routeWebSocket(...)` / closing the routed socket and `page.on('websocket')` counting;
  - keep the unary-convergence assertions;
  - add one backoff assertion: the gap before the second retry exceeds the first. Use
    `page.clock` or the T023 base-delay override, never real 60 s waits.

  Depends on T011, T023.
- [x] T029 [US3] Run the fallback and security spot checks in [quickstart.md](quickstart.md):
  cross-origin console handshake, credential rotation, stop public access, quit the app, iPhone
  lock and unlock. Record each result or `NOT RUN`.

**Checkpoint**: Every failure mode degrades to unary, and refusals are audited. No upgraded
connection outlives server stop or its ingress policy.

---

## Phase 6: User Story 4 — Maintainers drop the handwritten transport (Priority: P2)

**Goal**: The player client has no handwritten streaming transport and no imports of ConnectRPC
internal protocol modules.

**Independent Test**: Inspect `frontend/client/`. Nothing imports `@connectrpc/connect/protocol`
or `@connectrpc/connect/protocol-connect`, and there is no Fetch request-stream capability
probe. Every RPC goes through one standard transport.

- [x] T030 [US4] Reduce `frontend/client/presentation-uplink.js` to `LatestPresentationMailbox`.
  Delete `supportsPresentationRequestStreaming`, `createPresentationUplinkTransport`,
  `presentationStream` and `parseResponseBody`, and the `@connectrpc/connect`,
  `@connectrpc/connect/protocol`, `@connectrpc/connect/protocol-connect` and
  `@bufbuild/protobuf` imports they used. Keep the module only if `client.js` still imports the
  mailbox from it, otherwise move the mailbox into `frontend/client/client.js` and delete the
  file (spec FR-017; depends on T011).
- [x] T031 [US4] Verify SC-006 by search: `grep -rn "connect/protocol" frontend/client --include=*.js
  --exclude-dir=gen` and `grep -rn "duplex" frontend/client --include=*.js --exclude-dir=gen`
  return nothing. Then `task frontend:build` succeeds (depends on T030).
- [x] T032 [P] [US4] Update the Primary Dependencies line in `.specify/templates/plan-template.md`
  to `connectrpc.com/connect/v2` v2.2.0 and `@connectrpc/connect`/`@connectrpc/connect-web`
  2.4.0. This is the follow-up recorded in the constitution v9.0.0 Sync Impact Report. It is a
  project-local template, so check it again after the next `task speckit:install` or Spec Kit
  upgrade, which may overwrite it.

**Checkpoint**: The client relies only on the public ConnectRPC browser API.

---

## Final Phase: Cross-Cutting Verification and Polish

- [x] T033 Run reviewed `go fix ./...` from the repository root, then `task fmt:check`,
  `task vet`, `task lint` and `task test`. Fix every finding.
- [x] T034 Run `task test:race`, paying attention to `internal/player` and `internal/tunnel`
  (lifetime timers, boundary slot, policy contexts). This run, together with `task test` in
  T033, covers the constitution's public-access gates for lifecycle races, stale completion,
  protected-endpoint publication and local fallback through the existing `internal/tunnel`
  suites. Confirm those suites still pass unchanged apart from T014, T027 and T013.
- [x] T035 Run `task secret-leak:check`. This is the constitution Development Workflow step 7
  gate for public-access changes, because T012, T013 and T022 change `internal/tunnel`.
- [x] T036 Run `task browser:test`, which covers `deps:frontend`, `deps:browser` and Playwright on
  Chromium.
- [x] T037 Run `task package`. Open the packaged app by double-click, and confirm a LAN player's
  uplink reaches ready.
- [x] T038 Review the security surface in `internal/player/http.go`,
  `internal/player/handler.go` and `internal/tunnel/public_ingress.go`:
  - origin and host checks run before any hijack;
  - the WebSocket header allowlist is empty;
  - `Authorization` is stripped on upgrades;
  - CSP is unchanged;
  - audit events carry no forbidden values;
  - constitution v9.0.0 Principle III conditions hold.
- [x] T039 Update `ARCHITECTURE.md`, as constitution Development Workflow step 9 requires for a
  governed behaviour change:
  - In "Player Server and Publication" (≈ line 421), add one or two sentences: an optional
    client-streaming presentation uplink rides WebSocket through the standard ConnectRPC browser
    transport, with a unary fallback, while unary mutations and server streams stay on fetch.
  - In "Public Access Start and Stop" (≈ line 245), state that the ingress forwards to the
    player server over HTTP/1.1, and that stop, reconfiguration or credential change closes the
    upgraded connections it admitted.

  Keep both additions short. No diagram changes are required.
- [x] T040 Resolve the constitution's Sync Impact Report follow-up through
  `/speckit-constitution`: record in the report that feature 044 resolved the deviation, and
  keep the report in the file, as was done for 8.5.0. Do not edit
  `.specify/memory/constitution.md` directly from implementation work.
- [x] T041 Record every manual matrix row and spot check from [quickstart.md](quickstart.md) as
  passed, failed or `NOT RUN` in the feature's completion notes before commit.

---

## Dependencies and Execution Order

### Phase dependencies

- **Setup (T001–T005)**: no prerequisites. T004 needs T001–T003, and T005 needs T001.
- **Foundational (T006–T011)**: needs Setup. It blocks every story.
- **US1 (T012–T017)**: needs Foundational.
- **US2 (T018–T019)**: needs Foundational (T011). Independent of US1.
- **US3 (T020–T029)**: needs Foundational. T022 and T027 need T012 (US1), because they edit the
  same ingress file and transport.
- **US4 (T030–T032)**: needs T011. Independent of US1–US3.
- **Final (T033–T041)**: needs all selected stories.

### Within stories

- Server boundary: T006 → T007 → T020 → T021.
- Ingress: T012 → T022.
- Client: T011 → T023 → T030.
- Tests follow the code they cover: T009←T006, T010←T007/T008, T014←T012, T024←T020/T021,
  T025←T010/T021, T026←T008, T027←T022, T028←T023.

### Same-file sequencing (not parallel despite different stories)

- `internal/player/http.go`: T006, T007, T020, T021.
- `internal/tunnel/public_ingress.go`: T012, T022.
- `internal/tunnel/public_ingress_test.go`: T014, T027.
- `internal/player/handler_test.go`: T010, T025.
- `frontend/client/client.js`: T011, T023, and T030 if the mailbox moves.
- `tests/browser/public-access-fallback.spec.mjs`: T016, T018, T028.

## Parallel Opportunities

- Setup: T002 and T003 alongside T001, since they touch different files. T005 follows T001.
- After T006: T009 (`limits_test.go`) in parallel with T007/T008.
- After Foundational: US1 ingress work (T012–T014) in parallel with US2 (T018) and US4
  (T030–T032), since the files do not overlap.
- US3 verification: T024 (`http_test.go`), T025 (`handler_test.go`) and T027
  (`public_ingress_test.go`) in parallel once their code tasks are done.

### Parallel example: after Phase 2

```text
Agent A: T012 → T014 (internal/tunnel/public_ingress.go, public_ingress_test.go)
Agent B: T013 (internal/tunnel/ngrok.go, ngrok_test.go)
Agent C: T018 (tests/browser/public-access-fallback.spec.mjs)
Agent D: T030 → T031 (frontend/client/presentation-uplink.js)
```

## Implementation Strategy

### MVP

1. Phase 1 → Phase 2. After these, the uplink already works over WebSocket on direct `http://`
   in every browser.
2. Phase 3 (US1): public tunnel path. Validate with T015 and the T017 public matrix.
3. **Stop and validate**: Chromium and Firefox stream on both paths, and Safari streams or
   falls back.

### Incremental delivery

1. US2 (T018–T019) adds the LAN assertions and the LAN matrix. It is cheap once Phase 2 is
   done.
2. US3 (T020–T029) hardens the feature: slots, audit, policy lifetime, backoff, and failure
   journeys. Ship 044 only after this. Constitution Principle III requires bounded,
   fallback-safe carriage.
3. US4 (T030–T032) removes the dead transport code.
4. The final phase runs the full gates and the manual matrix.

## Notes

- Do not claim formatting, vet, test, race, browser or packaging success unless the command
  actually ran. Record unavailable browsers and devices, and ngrok credentials, as `NOT RUN`.
- Runtime-only uplink and policy state stays out of persistent JSON. Session,
  player-configuration and protobuf files do not change (spec FR-018).
- Go tests follow repository rules: `testify`, `t.Cleanup` right after acquisition, and cleanup
  contexts from `context.WithoutCancel(t.Context())` with a timeout.

## Phase 7: Convergence

- [x] T042 Make the uplink audit report the cause in effect when `PresentationUplink` returned: stop the idle expiry and capture the cause at handler return (`internal/player/uplink_lifetime.go`, `internal/player/handler.go`), so a timer firing during connect-go's close handshake never audits a normally closed uplink as `idle` or `lifetime`; cover it in `internal/player/limits_test.go` per FR-020 (partial)
