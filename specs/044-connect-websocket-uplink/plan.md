# Implementation Plan: Presentation Uplink over ConnectRPC WebSocket Streaming

**Branch**: `044-connect-websocket-uplink` | **Date**: 2026-12-11 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `/specs/044-connect-websocket-uplink/spec.md`

**Note**: This template is filled in by the `/speckit-plan` command.

## Summary

Move the optional `PlayerService.PresentationUplink` client stream from the handwritten Fetch
`duplex: 'half'` transport onto ConnectRPC's native browser WebSocket streaming
(connect-es 2.4.0, connect-go v2.2.0). Then the uplink works in Firefox, Safari, iOS and on
LAN `http://`, not only in Chromium over HTTPS/HTTP2.

The protobuf contract, the client uplink lifecycle, and the unary `SetPresentation` fallback stay
as they are. The work is in four places:
- **Player server** (`internal/player`): enable WebSocket on the mount. Refuse non-WebSocket
  uplinks, and refuse WebSocket on every other procedure. Move the idle and maximum lifetimes
  from a request-body wrapper to the request context. Bound handshakes with a boundary slot.
- **Public ingress and ngrok** (`internal/tunnel`): forward to the player server over HTTP/1.1,
  and drop the ngrok `http2` upstream option, which would make the ngrok edge reject WebSocket.
  Bind every forwarded request to the lifetime of its authenticating policy, so credential
  rotation and stop close upgraded connections.
- **Player client** (`frontend/client`): delete the custom transport and the capability gate,
  and use one standard transport.
- **Dependencies and governance**: raise the pins required by constitution v9.0.0 and update
  the version checks.

## Technical Context

**Language/Version**: Go 1.27 (toolchain 1.27.5 locally); browser JavaScript modules with Node.js
26.13.0+ build/test tooling

**Primary Dependencies**:
- Wails v3.0.0 (unchanged).
- `connectrpc.com/connect/v2` **v2.0.0 → v2.2.0**, in the root module and in
  `tools/protoc-gen-connect-go`.
- New transitive dependency `github.com/coder/websocket` v1.8.15, which was already v1.8.14
  indirectly via Wails.
- `google.golang.org/protobuf` v1.36.12 (unchanged).
- `@connectrpc/connect` and `@connectrpc/connect-web` **2.1.2 → 2.4.0**.
- `@bufbuild/protobuf` and `protoc-gen-es` 2.16.0 (unchanged).
- `golang.ngrok.com/ngrok/v2` v2.2.0 (unchanged).
- Playwright 1.64.0.

**Storage**: N/A. No persistent change. Uplink and ingress-policy state is process memory only.

**Testing**:
- Colocated Go tests in `internal/player` and `internal/tunnel`, with `testify`, `t.Cleanup`,
  and `t.Context()`.
- The three existing Playwright uplink specs, updated for WebSocket.
- `task lint`.

**Target Platform**: Wails desktop on the accepted five targets. Browser players on LAN `http://`
and on the authenticated public HTTPS endpoint (ngrok).

**Project Type**: Go modular desktop monolith with an embedded static-HTTP/ConnectRPC player
frontend

**Performance Goals**:
- The uplink is ready within the existing 2-second probe in Chromium, Firefox, desktop Safari
  and iOS Safari, on LAN and public paths (SC-001).
- Controller-to-observer convergence within 1 second after a 20-target sweep (SC-002).

**Constraints**:
- Same-host origin on every handshake.
- Empty WebSocket header allowlist.
- Unchanged per-message, rate, idle (30 s), maximum lifetime (5 min) and concurrency (32)
  limits.
- Unary fallback always available.
- No connection outlives server stop or its ingress policy (5-second bound).
- Known gap: Safari may not send Basic auth on the public-path handshake, so those players use
  unary (R6).

**Scale/Scope**: One Overseer process, one active broadcast, ≤ 32 concurrent uplinks; every
recognized player tab opens one (spec Clarifications), and only the controller's intents are
accepted.

## Constitution Check

*GATE: Must pass before Phase 0 research and be re-checked after Phase 1 design.*

Checked against constitution **v9.0.0** (2026-12-11).

- [x] Runtime ownership remains within the existing boundaries. Changes are confined to
  `internal/player/` (transport boundary), `internal/tunnel/` (ingress), and `frontend/client/`.
  Domain, control, persistence, Wails and Overseer code is untouched.
- [x] The cross-boundary contract is documented in
  [contracts/presentation-uplink-websocket.md](contracts/presentation-uplink-websocket.md):
  producer, consumer, carriage, validation, rejection table, ordering (unchanged, via
  `Subscribe`), and reconnect behaviour.
- [x] Server authority is unchanged. Intents are still validated, rate-limited and published by
  Go through the hub and subscription. The client converges on `Subscribe`.
- [x] Principle III client-stream conditions are met:
  - standard generated transport (R2);
  - player-mount-only WebSocket with an empty header allowlist (R1, R3);
  - host and origin checks on every handshake (contract, boundary step 3, plus connect-go);
  - end-to-end `ready` probe on LAN and public paths;
  - binary protobuf;
  - unary fallback for every failure;
  - Go authority;
  - bounded size, rate, idle, lifetime and concurrency (R3);
  - upgraded connections closed on shutdown (R7);
  - an optimization only.
- [x] Principle I public-access rule: closing, reconfiguring or rotating credentials closes the
  upgraded connections authenticated under the old policy (R7, data model "Ingress policy").
  Local and LAN access stay independent of public access.
- [x] Principle IV and CSP: the public and private separation is unchanged. CSP stays
  same-origin only (R6). Ingress basic auth applies to handshakes, and credential headers are
  still stripped.
- [x] Player-activity observability: recognized-player uplink outcomes keep today's correlated
  logging. Boundary refusals and lifetime closures before a player is identified are recorded
  as `player.boundary.presentation_uplink` audit events with no forbidden values (spec FR-020;
  tasks T021, T024, T025).
- [x] Demo coverage and narrative impact: N/A. No session-driven behaviour changes, so
  `sessions/` demo assets, the capability-to-path inventory and terminal-group semantics stay
  untouched.
- [x] Public-access gates (Development Workflow step 7): secret-leak scan
  (`task secret-leak:check`). The lifecycle-race, stale-completion, protected-endpoint
  publication and local-fallback suites in `internal/tunnel` run through `task test` and
  `task test:race`. The packaged double-click smoke runs through `task package`. Secure-store
  behaviour is not touched.
- [x] Session and player-configuration formats: N/A, unchanged.
- [x] Runtime-only state stays outside persistent JSON.
- [x] Dependencies are pinned exactly, with a documented need: connect-go v2.2.0 and connect-es
  2.4.0, as constitution Dependency Rules require. The version check in
  `internal/platform/startup_test.go` and `THIRD_PARTY_NOTICES.md` are updated together.
- [x] Verification uses `task vet`, `task lint`, `task test`, `task test:race`, the browser suite
  and `task package`. The manual browser matrix records unexecuted combinations as `NOT RUN`.
- [x] Naming and style follow the existing `internal/player` and `internal/tunnel` conventions,
  and the Google Go style skill applies.

**Known pre-existing deviation, resolved by this feature**: constitution v9.0.0 records that the
handwritten Fetch transport and the v2.0.0 / 2.1.2 pins deviate until 044 lands. This plan
removes both. No Complexity Tracking entry is needed.

## Project Structure

### Documentation (this feature)

```text
specs/044-connect-websocket-uplink/
├── spec.md
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
├── contracts/
│   └── presentation-uplink-websocket.md
├── checklists/
│   └── requirements.md
└── tasks.md             # /speckit-tasks
```

### Source Code (repository root)

```text
internal/player/
├── handler.go          # Mount: + WithWebSocket(); PresentationUplink: touch idle timer per frame
├── http.go             # Boundary: uplink upgrade-only, other procedures no upgrade, slot + lifetime ctx;
│                       #   presentationUplinkBody removed; CSP unchanged unless R6 says otherwise
├── limits.go           # Existing constants reused; lifetime type replaces the body wrapper
├── http_test.go        # Handshake origin/host/upgrade routing, POST uplink refused, 503 at slot limit
├── limits_test.go      # Idle/max lifetime on the context-based type (replaces body-wrapper tests)
├── handler_test.go     # Uplink over a real WebSocket client (connecthttp.NewTransport + WithWebSocket)
└── server_test.go      # Open uplink closed on Server.Stop within the bound
internal/tunnel/
├── public_ingress.go   # Upstream transport HTTP/1-only; per-policy context; forwarded request bound to it
├── public_ingress_test.go # Upgrade forwarded with auth, 401 without, closed on Deny/Close;
│                       #   flip both ingress-to-player h2c assertions (≈ lines 122, 162) to
│                       #   HTTP/1.1; keep the inbound h2c assertion (≈ line 161)
├── ngrok.go            # Drop WithUpstreamProtocol("http2") (R5)
├── ngrok_test.go       # The upstream protocol assertion (≈ line 50) expects no protocol
└── ngrok_integration_test.go # Opt-in real-tunnel test: player hop expects HTTP/1.1 (≈ line 335)
internal/platform/startup_test.go   # protoc-gen-connect-go parent pin v2.2.0
frontend/client/
├── package.json        # @connectrpc/connect, @connectrpc/connect-web 2.4.0
├── presentation-uplink.js # Keep LatestPresentationMailbox only
└── client.js           # One createConnectTransport; drop capability gate; lifecycle unchanged
frontend/package-lock.json
go.mod, go.sum, tools/protoc-gen-connect-go/go.{mod,sum}
internal/gen/…          # Regenerated; expected byte-identical unless the generator output changed
tests/browser/
├── connectrpc-player.spec.mjs
├── player-sessions-control.spec.mjs
├── public-access-fallback.spec.mjs
└── fixture-server/main.go  # Edge emulation forwards upgrades
THIRD_PARTY_NOTICES.md  # connect v2.2.0; coder/websocket if newly linked
.specify/templates/plan-template.md  # Primary Dependencies line (follow-up noted by v9.0.0)
```

**Structure Decision**:
- The transport boundary for player RPCs already lives in `internal/player/http.go`, so the
  handshake routing, slots and lifetime context go there.
- The ingress already owns authentication and forwarding in `internal/tunnel/public_ingress.go`,
  so the upgrade routing and policy lifetime go there.
- The browser transport belongs to `frontend/client/`.
- Nothing crosses into domain, control, persistence or Wails code.

## Contract and State Design

### Persistent JSON

N/A. Session and player-configuration formats are unchanged (FR-018).

### Wails Bridge and Runtime Events

N/A.

### Protobuf/ConnectRPC and HTTP Assets

See [contracts/presentation-uplink-websocket.md](contracts/presentation-uplink-websocket.md).
In summary:
- No schema change.
- `PresentationUplink` is carried over WebSocket only. A Fetch POST to it is refused with
  `unimplemented`.
- Upgrades to any other procedure are refused with 400.
- Host and origin checks run before any hijack, and connect-go repeats the origin check.
- The header allowlist is empty, and the encoding is binary protobuf.
- Results are still published through `Subscribe`.
- Static routes are unchanged.

### Runtime-State Lifecycle

See [data-model.md](data-model.md).
- An uplink connection holds a boundary slot from handshake to call end.
- Its context carries a 5-minute deadline and a 30-second idle cancel, which every received
  frame resets.
- It closes on any validation failure, hub invalidation, server stop (base-context cancel), or
  ingress policy change (policy-context cancel).
- No persistence.

### Platform, Tunnel, and Packaging

- **Ingress**: an HTTP/1-only upstream transport and per-policy contexts (R4, R7).
- **ngrok**: no upstream protocol option (R5). This supersedes spec 019 FR-029.
- **Packaging**: the raised pins add `coder/websocket` to the linked set, if it is not already
  linked through Wails. `task package` must still build all accepted targets.
- No secure-store, platform or release-identity change.

## Implementation Phases

### Phase 0: Research and Decisions

Done. See [research.md](research.md), R1–R8.

### Phase 1: Contracts and Data Design

Done: [contracts/presentation-uplink-websocket.md](contracts/presentation-uplink-websocket.md),
[data-model.md](data-model.md), and [quickstart.md](quickstart.md). The Constitution Check was
re-run after design and passes (see the end of this file).

### Phase 2: Dependencies and Server Foundations

1. Raise the pins in these places:
   - `go.mod`: `connectrpc.com/connect/v2 v2.2.0`;
   - `tools/protoc-gen-connect-go/go.mod`;
   - `internal/platform/startup_test.go`;
   - `frontend/client/package.json`: both connect-es packages at `2.4.0`;
   - the lockfile.

   Then run `task prepare` to regenerate and confirm there is no unexpected generation drift.
   Update `THIRD_PARTY_NOTICES.md`.
2. `internal/player`:
   - Replace `presentationUplinkBody` with a context-based uplink lifetime: deadline, idle timer,
     and a `Touch` hook in the request context.
   - Add a boundary slot semaphore sized `MaximumConcurrentPresentationUplinks`.
   - Route upgrades: uplink upgrade-only, other procedures upgrade-refused.
   - Add `WithWebSocket()` to the mount.
   - Make `PresentationUplink` call the touch hook after every successful `Receive`.
   - Pass the server's `BoundaryAudit` into `NewApplicationHandler`. The fixture server's call
     passes a no-op or a recorder. Emit `player.boundary.presentation_uplink` events with
     outcome `origin`, `host`, `limit`, `not_websocket`, `idle` or `lifetime` and mode
     `presentation_uplink` (spec FR-020). Lifetime closures are reported from the uplink
     lifetime type's cancel cause.
3. `internal/tunnel`:
   - Switch the ingress upstream transport to HTTP/1-only.
   - Give each policy its own context, canceled on `Deny` (called before every `Close`); a
     replacing `Activate` also cancels it, defensively.
   - Make `serve` forward with a context bound to the policy.
   - Remove `ngrok.WithUpstreamProtocol("http2")`.

### Phase 3: Player Client Integration

1. In `client.js`, use one `createConnectTransport` for all RPCs. Remove
   `presentationRequestStreamingSupported` and its guards in `startPresentationUplink` and
   `failPresentationUplink`.
2. Replace the fixed `RECONNECT_DELAY_MS` uplink retry in `failPresentationUplink` with capped
   backoff (spec FR-005a): 3 s doubling to at most 60 s after failures that never reached
   `ready`, reset to 3 s by `applyPresentationUplinkResult` on `ready`. Subscription reconnect
   keeps its own `RECONNECT_DELAY_MS`.
3. Reduce `presentation-uplink.js` to `LatestPresentationMailbox`, or move the mailbox into
   `client.js` if nothing else imports it.
4. CSP: no change. `'self'` covers same-origin `ws:`/`wss:` in current browsers (R6).

### Phase 4: Integration, Tests, and Packaging

1. Go tests, focused on changed behaviour only:
   - **Boundary**:
     - cross-origin handshake gives 403 with no hijack;
     - wrong host gives 403;
     - a POST uplink is refused;
     - an upgrade to `Navigate` gives 400;
     - the 33rd concurrent handshake gives 503;
     - each refusal, and each idle or lifetime closure, records exactly one audit event with
       the expected outcome and no header, credential or handle values.
   - **Uplink over a real WebSocket client** (connect-go client with `WithWebSocket()`):
     - `ready` is published;
     - an intent reaches the coordinator;
     - an oversized message closes only that uplink;
     - idle and max lifetime with short test durations.
   - **Server stop**: an open uplink is closed within 5 s.
   - **Ingress**:
     - an upgrade with valid basic auth is forwarded, and `Authorization` is stripped;
     - an upgrade without auth gives 401;
     - upgraded connections close on `Deny` and on `Close`.
2. `task test:race` for `internal/player` and `internal/tunnel`.
3. Playwright: update the three specs per R8, and make the fixture edge forward upgrades. One
   assertion for backoff: with the WebSocket refused, the second retry comes later than the
   first. Use a clock override or a short injected base delay, so no 60-second waits.
4. `task vet`, `task lint`, `task test`, `task secret-leak:check`, `task package`.
5. Manual matrix ([quickstart.md](quickstart.md)): Chromium, Firefox, desktop Safari and iOS
   Safari, on LAN `http://` and on the real ngrok tunnel. Record every combination as passed,
   failed or `NOT RUN`.
6. Docs:
   - In `ARCHITECTURE.md`, add short notes to "Player Server and Publication" and "Public Access
     Start and Stop": the optional WebSocket uplink with unary fallback, the HTTP/1.1
     ingress-to-player hop, and closing upgraded connections on policy change (constitution
     step 9).
   - README and RUNNING do not describe the transport.
   - Leave `docs/speckit-019-http2-presentation-streaming-input.md` as historical input.
   - Update the Primary Dependencies line in `.specify/templates/plan-template.md`, the
     follow-up noted by constitution v9.0.0.

## Verification Plan

| Surface | Automated check | Interactive/manual check | Expected result |
|---|---|---|---|
| Go player boundary and uplink | `task test` | — | Handshake routing, limits, lifetime and stop closure pass |
| Ingress | `task test` | Real ngrok tunnel, uplink ready | Upgrades forwarded with auth and closed on policy change |
| Concurrent runtime | `task test:race` | Rapid controller handoff while sweeping | No races; stale generations rejected; no leaked connections |
| Go quality | `task fmt:check`, `task vet`, `task lint`, reviewed `go fix ./...` | N/A | Clean |
| Public-access secrets | `task secret-leak:check` | N/A | Detector self-test and scan pass |
| Generated code | `task prepare` (generation drift), `buf breaking` | N/A | No schema change; drift only from the generator version, if any |
| Player browser | `npm test --prefix tests/browser` (Chromium) | Matrix in quickstart.md | Uplink ready on LAN and public paths; fallback on refusal |
| Package | `task package` | Packaged app opened by double-click, LAN uplink ready | Builds and runs |
| Public provider | — | Real ngrok with user credentials (opt-in) | Uplink ready in Chromium, Firefox, Safari and iOS, or recorded `NOT RUN` |

## Project-Specific Complexity Factors

- Hijacked connections are not covered by `http.Server.Shutdown`. Closure relies on context
  cancellation in both servers (R7), and a test pins it.
- The public path no longer claims HTTP/2 on the local hops. The ngrok agent was already
  reaching the ingress over HTTP/1.1 (R5), and the ingress → player hop moves to HTTP/1.1 (R4).
- Safari's Basic-auth handling on WebSocket handshakes is a known gap on the public path (R6).
- Browser coverage beyond Chromium is manual only.
- Stale tabs from before an update fall back to unary instead of streaming.

## Complexity Tracking

No Constitution Check violations.

## Post-Design Constitution Re-check

Re-evaluated after Phase 1 artifacts:
- The contract keeps protobuf as the source of truth and uses only the generated transports.
- The data model adds no persistent state.
- The ingress design satisfies the Principle I policy-lifetime rule without a new registry.
- The boundary keeps every Principle III condition.

**Gate: PASS.**
