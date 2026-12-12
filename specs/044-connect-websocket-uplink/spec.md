# Feature Specification: Presentation Uplink over ConnectRPC WebSocket Streaming

**Feature Branch**: `044-connect-websocket-uplink`

**Created**: 2026-12-11

**Status**: Draft

**Input**: User description: "Move the player browser client's PresentationUplink client-streaming RPC onto ConnectRPC's native browser WebSocket streaming (released December 10, 2026: connect-es v2.4.0 for @connectrpc/connect and @connectrpc/connect-web, connect-go v2.2.0). Today the uplink uses a hand-written transport in frontend/client/presentation-uplink.js. It sends fetch requests with duplex:'half' and depends on internal @connectrpc/connect/protocol and protocol-connect APIs. That works only in Chromium over HTTPS with HTTP/2. supportsPresentationRequestStreaming turns the uplink off in Firefox, in Safari, and on LAN over plain http, because browsers do not speak h2c. Those players fall back to the unary SetPresentation RPC. Goals: the presentation uplink works in all supported browsers and on LAN http as well as the public HTTPS tunnel; the custom transport and the feature-detection gate are removed in favour of the standard createConnectTransport; the server opts in to WebSocket with connecthttp.WithWebSocket and an explicit (likely empty) header allowlist, since the recognition handle travels in the first 'open' message rather than a header; the unary SetPresentation fallback, the uplink retry and generation logic, and today's behaviour stay intact. Constraints to cover: the public ingress reverse proxy in internal/tunnel/public_ingress.go reaches the player server over h2c only, so a WebSocket upgrade (HTTP/1.1) must be allowed through it; the ngrok tunnel uses WithUpstreamProtocol("http2") in internal/tunnel/ngrok.go and must pass WebSocket traffic; the public ingress basic-auth must still apply to the WebSocket handshake; the WebSocket handshake must be protected against cross-site WebSocket hijacking with an Origin check, because CORS does not apply. Out of scope, as a possible follow-up: merging Subscribe (server-streaming) and PresentationUplink (whose results come back through Subscribe's presentationUplinkResult) into one bidi RPC. Unary and server-streaming RPCs stay on fetch."

## Context

Feature 019 (`specs/019-http2-presentation-streaming/`) added the optional `PresentationUplink`
client stream so the active controller's pointer presentation reaches the server without one unary
round trip per intent. Browsers at that time could only stream a request body through Fetch with
`duplex: 'half'`, which only Chromium ships and only over HTTP/2. As a result:

- Firefox, desktop Safari and every iOS browser (all WebKit) never use the uplink.
- Direct LAN access (`http://`, where the player server speaks HTTP/1.1 or h2c, and browsers
  never speak h2c) never uses the uplink, even in Chromium.
- The browser client carries a ~170-line handwritten transport built on ConnectRPC's internal
  `protocol` and `protocol-connect` modules, which are not a stable public API.

On 2026-12-10 ConnectRPC released browser client-streaming and bidirectional streaming over
WebSocket (connect-es 2.4.0, connect-go 2.2.0). The standard browser transport now picks fetch for
unary and server-streaming calls and WebSocket for client-streaming and bidi calls. The server must
opt in per mount and must allowlist any request headers it accepts. This feature moves the existing
uplink onto that supported transport without changing its protobuf contract or its role as an
optional optimization.

## Clarifications

### Session 2026-12-11

- Q: Which browser tabs should open the presentation uplink WebSocket? → A: Every recognized
  player tab, as today. Each opens its uplink once its subscription is up, whether or not it
  holds controller authority.
- Q: When a tab's uplink keeps failing before it ever becomes ready, how should the client
  retry? → A: With capped exponential backoff: 3, 6, 12, 24, 48 s, then at most 60 s between
  attempts. The delay resets to 3 s once an uplink reaches ready.
- Q: Should the player server log uplink WebSocket refusals and closures at the boundary,
  before any player is identified? → A: Yes. Each is recorded through the existing player
  boundary audit with a cause name, and never with headers, credentials or payloads.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Controller on any browser gets streamed presentation (Priority: P1)

A player who holds controller authority sweeps the pointer across hacking targets from Firefox,
desktop Safari, an iPhone, or Chromium. Their presentation intents stream to the server just as
they do in Chromium over the public tunnel today. On the public tunnel, Safari may instead use
the unary path, because of a known WebKit Basic-auth gap (plan research R6). Observers see the
shared highlight follow the controller, whatever browser the controller uses.

**Why this priority**: This is the reason for the change. Today a large share of real player
devices (every iPhone and every non-Chromium desktop) is limited to the one-in-flight unary path.

**Independent Test**: Open a broadcast over the public HTTPS tunnel. Recognize a controller in
each of Chromium, Firefox and WebKit, one at a time, and sweep across targets. In Chromium and
Firefox, player diagnostics must report the uplink as ready, and presentation results must
arrive through the uplink rather than through unary `SetPresentation`. In WebKit, the uplink
either reports ready or falls back to unary with play unaffected, and the result is recorded.

**Acceptance Scenarios**:

1. **Given** a recognized controller in Firefox on the public HTTPS path, **When** the session
   becomes ready, **Then** the uplink reports ready within the existing 2-second probe window
   and later presentation intents travel over it.
2. **Given** a recognized controller in desktop or iOS Safari on the public HTTPS path, **When**
   the session becomes ready, **Then** either the uplink reports ready, or the handshake is
   refused and presentation continues through unary `SetPresentation` with backoff retries
   (FR-005a). Play is unaffected either way.
3. **Given** a controller on an iPhone, **When** they sweep across at least 20 targets, **Then**
   the controller and every observer converge on the final target, and no superseded highlight or
   audio replays.
4. **Given** a controller in Chromium, **When** the session becomes ready, **Then** behaviour is
   unchanged from today from the player's point of view.

---

### User Story 2 - LAN players get the streamed uplink too (Priority: P1)

A group plays in the same room. The players open the terminal by its LAN address over plain
`http://`, with no public tunnel. The controller's presentation now streams just as it does on
the public path, instead of always falling back to unary requests.

**Why this priority**: LAN is the primary local deployment, and the constitution requires it to
work independently of public access. Today it never gets the optimization.

**Independent Test**: With public access off, open the player client by its LAN address in two
browsers, recognize a controller and sweep. Diagnostics report the uplink as ready, and an
observer converges on the final target.

**Acceptance Scenarios**:

1. **Given** public access is off and a controller opens the player by LAN `http://` address,
   **When** the session becomes ready, **Then** the uplink reports ready and carries presentation
   intents.
2. **Given** a LAN controller with an active uplink, **When** the Overseer turns public access on
   or off, **Then** the LAN uplink keeps working, or recovers through the backoff retry (FR-005a),
   without operator action.

---

### User Story 3 - Fallback and security stay intact when the stream cannot be used (Priority: P1)

Some players will not be able to open the uplink: a hostile intermediary strips the upgrade, a
browser setting blocks it, the per-server uplink limit is reached, or the connection drops. Those
players keep full presentation behaviour through the unary path, as they do today. A page from
another origin cannot open an uplink on the player's behalf, and a public-path uplink cannot be
opened without valid public credentials.

**Why this priority**: The constitution makes the uplink an optimization that basic play must
never depend on, and requires public access to fail closed. A transport change that weakens
either is not acceptable.

**Independent Test**: Force the uplink to fail in each of these ways: rejected handshake, origin
mismatch, public credentials missing from the WebSocket handshake while the page's other
requests carry them, concurrency limit reached, and connection dropped mid-stream. In each case presentation keeps converging through unary `SetPresentation`, and the
pending intent is not lost. A cross-origin page's attempt to open the uplink is refused before
any message is processed.

**Acceptance Scenarios**:

1. **Given** the uplink handshake is refused for any reason, **When** the 2-second probe window
   expires, **Then** the client marks the uplink failed and sends the pending and desired
   presentation through unary `SetPresentation`. It retries the uplink with capped backoff
   (FR-005a).
2. **Given** a page served from a different origin, **When** it tries to open the uplink to the
   player server, **Then** the server rejects the handshake and processes no uplink message.
3. **Given** the public tunnel is active, **When** a client opens the uplink without valid public
   credentials, **Then** the ingress rejects it exactly as it rejects any other unauthenticated
   public request.
4. **Given** open uplinks exist, **When** public access is stopped, reconfigured or given new
   credentials, or the player server stops, **Then** every uplink opened under the previous state
   is closed within 5 seconds.

---

### User Story 4 - Maintainers drop the handwritten transport (Priority: P2)

A maintainer upgrading ConnectRPC no longer has to keep a private copy of the Connect
client-streaming wire handling working against internal library modules. The player client uses
the standard ConnectRPC browser transport for every RPC.

**Why this priority**: This removes a maintenance risk that blocks routine dependency upgrades.
It follows naturally from Stories 1–3, but it is not visible to players.

**Independent Test**: The player client contains no handwritten streaming transport, no Fetch
request-streaming capability probe, and no import of ConnectRPC's internal `protocol` or
`protocol-connect` modules. Every player RPC goes through one standard ConnectRPC transport.

**Acceptance Scenarios**:

1. **Given** the upgraded player client, **When** the source is inspected, **Then**
   `frontend/client/presentation-uplink.js` no longer contains a custom transport or
   `supportsPresentationRequestStreaming`. The latest-value mailbox may remain if it is still
   used.
2. **Given** the upgraded dependencies, **When** the generated ECMAScript and Go code is
   regenerated, **Then** the protobuf packages and RPC cardinalities are unchanged.

### Edge Cases

- **No session or no recognition**: no uplink is opened, as today. Every recognized player tab
  opens one after its subscription is up, whether or not it holds controller authority. The
  server still accepts presentation intents only from the current controller. Concurrent
  uplinks are therefore bounded by recognized tabs, up to the limit of 32.
- **Several tabs**: each tab keeps its own client instance identity and uplink generation. A newer
  generation from the same tab supersedes an older one, and the server rejects stale-generation
  intents as it does today.
- **Reconnect mid-action**: when the subscription drops, the uplink is invalidated and any pending
  or desired presentation is dropped, as today. The snapshot after resubscription restores the
  authoritative presentation, and the controller's next pointer move sends a new intent.
- **Mobile background suspension**: iOS and Android browsers may freeze a WebSocket while the tab
  is in the background. The client treats a frozen or closed uplink as failed, falls back to
  unary, and retries. Waking the tab never replays superseded presentation.
- **Idle and maximum lifetime**: an uplink idle for 30 seconds or open for 5 minutes is closed by
  the server, as today. The client opens a new generation after 3 s, because the uplink had
  reached ready (FR-005a).
- **Uplink that never becomes ready**: for example, Safari on the public path gets 401 on every
  handshake. The tab keeps playing through unary, and its retries back off to one attempt per
  60 s (FR-005a). There is no retry storm against the ingress.
- **Concurrency limit**: when 32 uplinks are already open, the 33rd is rejected and that client
  uses unary. No existing uplink is evicted. One LAN device holds at most 4 of the 32, so an
  unauthenticated device on the LAN cannot push every other tab onto unary.
- **Malformed, oversized or excessive-rate frames**: a frame over the per-message limit, a frame
  that does not decode, or a frame beyond the rate limit (120/s, burst 32) closes only the
  offending uplink. It does not mutate canonical state or affect other clients.
- **Intermediary that strips WebSocket upgrades**: the handshake fails, and the client falls back
  to unary within the probe window.
- **Stale tab after an application update**: a tab loaded before the update may still run the
  old Fetch request-stream client. The upgraded server refuses that form before reading its
  body, and the tab falls back to unary through its existing failure path. Basic play is never
  broken (plan research R3).
- **Public-access lifecycle**: if the ingress stops, fails, is reconfigured, or its credentials
  change while uplinks are open through it, those uplinks are closed and their clients fall back.
  Local and LAN uplinks are unaffected.
- **Player-server stop or restart**: all open uplinks are closed, and clients recover through the
  existing subscription reconnect.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The player client MUST send `PresentationUplink` through the standard ConnectRPC
  browser transport, which uses WebSocket for client-streaming calls. It MUST work over direct
  LAN `http://` and over the public HTTPS tunnel.
- **FR-002**: The player client MUST no longer require Fetch request-body streaming support for
  the uplink. The browser capability gate that disables the uplink for non-HTTPS origins and
  non-Chromium browsers MUST be removed. Whether the uplink is usable MUST be decided by the
  existing end-to-end readiness probe: the `ready` result through the subscription within
  2 seconds.
- **FR-003**: Unary, server-streaming and all non-uplink RPCs MUST keep their current transport
  (fetch) and their current behaviour.
- **FR-004**: The unary `SetPresentation` fallback MUST remain available. It MUST preserve the
  one-in-flight, one-latest behaviour from BUG-010 and spec 019 FR-019. It MUST be used whenever
  the uplink is not ready, fails, is refused or is invalidated.
- **FR-005**: The client's uplink lifecycle MUST behave as today: every recognized tab opens an
  uplink after its subscription is up, regardless of controller authority. Generations, the
  2-second readiness probe, invalidation on controller, broadcast, terminal, presentation-context
  or recognition change, and moving pending intents to the unary path on failure all stay as
  they are. One thing changes: retries.
- **FR-005a**: After an uplink attempt that fails before reaching ready, the client MUST wait
  before the next attempt with capped exponential backoff: 3 s, then 6, 12, 24, 48 s, and at
  most 60 s. The delay MUST reset to 3 s once an uplink reaches ready, so a failure after a
  ready uplink (for example lifetime rotation) retries after 3 s. Unary presentation MUST keep
  working throughout.
- **FR-006**: The player server MUST accept WebSocket streaming for the player service. Its
  allowlist of RPC request headers on that transport MUST be empty unless the plan shows a header
  is required. The recognition handle MUST continue to travel inside the protobuf `open` message,
  not in a header.
- **FR-007**: The WebSocket handshake for any player RPC MUST pass the same host validation and
  same-host origin check as every other player RPC. A handshake carrying an `Origin` that does
  not match the request host MUST be refused before any RPC message is read.
- **FR-008**: The per-message decoded size limit, the per-uplink rate limit (120 intents/s,
  burst 32), the idle lifetime (30 s), the maximum lifetime (5 min) and the concurrency limit
  (32 uplinks) MUST apply to uplinks carried over WebSocket. Size, rate, idle and lifetime
  violations close the offending uplink, as today. When 32 uplinks are already open, the 33rd
  handshake MUST be refused before its connection is taken over (HTTP 503), and that client
  uses unary. One direct LAN address MUST hold at most 4 of those uplinks, so one device cannot
  take every slot; its 5th handshake MUST be refused the same way. Loopback peers, which include
  the authenticated public ingress and the host's own browser, count only toward the total.
- **FR-009**: Violations of FR-007 and FR-008, and malformed or stale input, MUST close only the
  offending uplink. They MUST NOT mutate canonical state and MUST NOT disrupt other clients'
  subscriptions or uplinks.
- **FR-010**: The authenticated public ingress MUST forward WebSocket upgrade requests for player
  RPCs to the player server. It MUST keep its existing host check, basic-auth check and
  credential-header stripping for every request. The ingress-to-player hop MAY move from h2c to
  HTTP/1.1, because the connect-go handshake requires HTTP/1.1 and the h2c hop served only the
  removed Fetch request-stream carriage (plan research R4).
- **FR-011**: The ingress MUST apply its basic-auth check to the WebSocket handshake. A
  handshake without valid credentials MUST be refused with the same response as any other
  unauthenticated request.
- **FR-012**: The ngrok public endpoint MUST carry the uplink end to end between the browser and
  the authenticated ingress. The `http2` upstream option (spec 019 FR-029) MUST be removed: with
  it, current ngrok-go releases reject WebSocket at the edge (plan research R5). Static, unary
  and server-streaming public traffic MUST keep working.
- **FR-013**: Stopping, reconfiguring, failing or changing the credentials of public access MUST
  close every uplink connection opened through the previous ingress policy within 5 seconds.
  Stopping the player server MUST close every uplink connection within 5 seconds. Upgraded
  connections are not closed by ordinary graceful HTTP shutdown, so they MUST be tracked and
  closed explicitly.
- **FR-014**: The player page's Content Security Policy MUST let the player client open a
  same-origin WebSocket in every browser that FR-001 targets. It MUST NOT allow any other origin.
- **FR-015**: Uplink messages MUST keep the binary protobuf encoding the player client uses
  today.
- **FR-016**: The uplink MUST remain an optimization. With WebSocket blocked everywhere, every
  player journey MUST still work through unary RPCs.
- **FR-017**: The handwritten browser streaming transport and its use of ConnectRPC internal
  modules MUST be removed.
- **FR-018**: Session files, player-configuration files and the protobuf schemas MUST remain
  unchanged.
- **FR-019**: Pinned dependencies MUST be raised exactly to the versions accepted by the
  constitution's Dependency Rules (v9.0.0): `connectrpc.com/connect/v2` `v2.2.0` in the root
  module and the generator module, and `@connectrpc/connect` and `@connectrpc/connect-web`
  `2.4.0`. These are the first releases with browser WebSocket streaming.
- **FR-020**: The player server MUST record one boundary audit event for each uplink handshake
  it refuses and each uplink it closes for a lifetime limit. Each event has the cause
  (`origin`, `host`, `limit`, `not_websocket`, `handshake`, `idle`, `lifetime`) as its outcome
  and `presentation_uplink` as its mode. `handshake` is a handshake that connect-go refuses as
  invalid before it takes the connection over. A handshake that arrives while the server stops is
  closed by net/http without a response before the boundary sees it, so it has no event. Events MUST NOT include request headers, credentials,
  recognition handles or message payloads. Recognized-player uplink outcomes keep today's
  correlated logging.

### Impacted Application Surfaces *(mandatory)*

- **Composition and Wails bridge (`main.go`, `app.go`)**: Not affected. No bound method, event
  or lifecycle changes.
- **Domain and canonical state (`internal/domain/`, `internal/nav/`, `internal/hack/`,
  `internal/live/`, `internal/control/`)**: Not affected. Presentation validation, authority,
  revisions and publication are unchanged.
- **Persistence (`internal/session/`, `internal/playerconfig/`, `sessions/`)**: Not affected.
- **Player transport (`internal/player/`)**: Affected. The WebSocket mount option and header
  allowlist, the WebSocket handshake through the host and origin checks, the uplink limits that
  today are enforced by wrapping the request body, CSP, and tracking upgraded connections for
  shutdown.
- **Platform and public access (`internal/platform/`, `internal/tunnel/`)**: Affected. The
  ingress forwards upgrades and authenticates them, the ingress closes upgraded connections on
  policy change or stop, and the ngrok `http2` upstream option is removed.
- **Application update and release identity (`internal/update/`, `internal/version/`,
  `wails_updater*.go`)**: Not affected.
- **Overseer UI (`frontend/overseer/src/`)**: Not affected.
- **Player UI (`frontend/client/`)**: Affected. The custom transport and capability gate are
  removed, the standard transport is used for every RPC, and the uplink lifecycle in `client.js`
  is kept.
- **Tests and fixtures (`internal/**/*_test.go`, `tests/browser/`, `internal/testutil/`)**:
  Affected. Uplink tests over WebSocket, ingress upgrade and auth tests, and the browser fixture
  server serving WebSocket.
- **Build and packaging (`go.mod`, `frontend/`, `build/`, `scripts/`)**: Affected. Dependency
  pins rise, and generated code is regenerated if the generator output changes.
  `THIRD_PARTY_NOTICES.md` is updated if a new transitive dependency appears.

### State and Contract Requirements

- **Session/player-config compatibility**: N/A. No format change.
- **Wails bridge and event contract**: N/A.
- **Protobuf/ConnectRPC contract**: `PlayerService.PresentationUplink` stays client-streaming
  (`stream PresentationUplinkRequest` → `PresentationUplinkResponse`), with the same messages,
  validation, rejection reasons and generation semantics. Results keep arriving through
  `Subscribe` as `presentationUplinkResult`. Only the browser carriage changes: WebSocket instead
  of a Fetch request stream. Every other method keeps its cardinality and carriage.
- **Reconnect and multi-tab behavior**: Unchanged. Each tab has its own client instance identity
  and generation counter. A reconnected subscription invalidates the uplink, and a new generation
  is opened after readiness.
- **HTTP/static contract**: The RPC route for the player service also accepts a WebSocket upgrade
  (`GET` with `Upgrade: websocket`), under the same host and origin policy. Static routes are
  unchanged. CSP is updated only as far as FR-014 requires.
- **Runtime-state lifecycle**: Upgraded uplink connections are owned by the player server, and by
  the ingress on the public path. They are closed on stop, on policy change, and when lifetime
  limits are reached. They hold no persistent state.

### Security and Privacy Requirements

- WebSocket is not covered by CORS, so the existing same-host `Origin` check MUST run on every
  handshake (FR-007). The check currently accepts requests without `Origin` for non-browser
  clients. Every browser sends `Origin` on a WebSocket handshake, so that rule stays.
- The public ingress MUST authenticate the handshake (FR-011) and MUST still strip
  `Authorization` and `Proxy-Authorization` before forwarding.
- Upgraded connections MUST NOT outlive the ingress policy they were authenticated under
  (FR-013). Withdrawing or rotating public credentials must leave no open stream behind.
- The header allowlist MUST stay empty unless the plan justifies an entry, so that no
  browser-controlled header reaches handlers through the WebSocket metadata frame by accident.
- Uplink payloads stay public-projection-safe, as required by spec 019 FR-027. No private
  Overseer capability, credential, secret word or hacking answer travels on the uplink.

### Verification Requirements *(mandatory)*

- **Go tests**: `internal/player`: WebSocket uplink accepted, cross-origin handshake refused,
  limits enforced (size, rate, idle, max lifetime, concurrency), and uplinks closed on server
  stop, and one audit event per refusal or lifetime closure with no forbidden values
  (FR-020). `internal/tunnel`: upgrade forwarded with valid basic auth, refused without it, and
  upgraded connections closed on stop and on credential change. Keep the tests lean: only
  behaviour this feature changes.
- **Race testing**: `task test:race` for `internal/player` and `internal/tunnel`, because
  tracking and closing upgraded connections is concurrent.
- **Browser tests**: Update the existing Playwright uplink coverage
  (`tests/browser/connectrpc-player.spec.mjs`, `player-sessions-control.spec.mjs`,
  `public-access-fallback.spec.mjs`) for the WebSocket transport, LAN `http://` uplink readiness,
  and unary fallback when the handshake is refused. Do not add new browser projects or suites.
- **Interactive verification**: `task dev`. Over LAN `http://` and over the real ngrok tunnel,
  confirm controller-to-observer convergence in Chromium, Firefox, desktop Safari and one iOS
  device. Confirm uplink readiness in every LAN combination and for Chromium and Firefox on the
  tunnel. For Safari on the tunnel, record "ready" or "fallback to unary" (SC-001). Check every
  combination by hand, and record any that cannot be run as unexecuted rather than passing.
- **Packaging/release verification**: `task package` builds with the raised pins. No signing or
  distribution change.

### Key Entities

- **Presentation uplink**: one browser tab's client-streaming connection that carries the latest
  presentation intent. It is identified by client instance ID and generation, and bounded by
  size, rate, idle, lifetime and concurrency limits. Its carriage moves from a Fetch request
  stream to a WebSocket. Its meaning is unchanged.
- **Ingress policy**: the active public host and credential digests. Upgraded connections are
  bound to the policy they were authenticated under and end when it changes.
- **Live/coordination state**: unchanged. The server stays authoritative for presentation
  revisions and publication.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A recognized controller's uplink reports ready within 2 seconds of session
  readiness in Chromium, Firefox, desktop Safari and iOS Safari over LAN `http://`, and in
  Chromium and Firefox over the public HTTPS tunnel (6 combinations). On the public tunnel,
  desktop and iOS Safari either report ready or fall back to unary with play unaffected. The
  manual matrix records which one happened (known WebKit Basic-auth gap, plan research R6).
- **SC-002**: In each SC-001 combination, after a sweep across at least 20 targets stops, the
  controller and at least one observer converge on the final target within 1 second. No
  superseded highlight or audio replays.
- **SC-003**: With the uplink forced to fail in each Story 3 way (refused handshake, origin
  mismatch, missing credentials, concurrency limit, mid-stream drop), presentation converges
  through unary in 100% of runs, and no final target is lost.
- **SC-004**: 100% of cross-origin handshake attempts and unauthenticated public handshake
  attempts are refused before any uplink message is processed.
- **SC-005**: After public access stops or its credentials change, and after player-server stop,
  zero uplink connections remain open 5 seconds later.
- **SC-006**: The player client source contains zero imports of ConnectRPC internal protocol
  modules and zero Fetch request-stream capability checks.
- **SC-007**: Navigation, guessing, pattern activation, character selection and every other
  player journey behave as before. `task vet`, `task lint`, `task test`, `task test:race` and the
  browser suite pass.

## Assumptions

- ConnectRPC's browser WebSocket transport (connect-es 2.4.0) and server support (connect-go
  2.2.0) work as announced on 2026-12-10, including binary protobuf encoding. Planning research
  confirms the exact API and how the server enforces the read limit on WebSocket frames. A
  stale tab's Connect client stream over `POST` is refused with `unimplemented` before its body
  is read, and that tab falls back to unary (plan research R3).
- Chrome and Firefox send cached HTTP basic-auth credentials on a same-origin WebSocket
  handshake. Safari on macOS and iOS may not (WebKit bug 80362, reopened). Its public-path
  uplink then falls back to unary. That is acceptable and recorded as a known gap.
- CSP `connect-src 'self'` covers same-origin `ws:` and `wss:` in current Chrome, Firefox and
  Safari (CSP Level 3; confirmed in plan research R6).
- The ngrok agent carries WebSocket to the ingress when no upstream protocol option is set
  (plan research R5).
- The connected-player count stays within today's limits: at most 32 concurrent uplinks.
- "Supported browsers" means current stable Chromium, Firefox and Safari on desktop, plus iOS
  Safari. The project defines no formal browser matrix, and automated browser tests remain
  Chromium-only.

## Dependencies

- **Constitution amendment (satisfied)**: Principle III used to allow the optional
  client-streaming transport only over proven end-to-end HTTP/2 and excluded direct LAN access.
  Constitution v9.0.0 (2026-12-11) replaced that wording: it allows the ConnectRPC-native
  WebSocket carriage, makes LAN eligible, and keeps every other condition (protobuf-defined,
  unary fallback, server authority, bounded latest-wins input, optimization only).
  Bidirectional streaming still needs its own spec and amendment; this feature does not use
  it.
- **Supersedes in spec 019**: FR-015 (HTTP/2 on every public hop), FR-017 (browser capability
  detection for request streaming), FR-018 (as far as it names direct LAN HTTP as a mandatory
  fallback case), FR-029 (the ngrok `http2` upstream option is removed) and FR-030 (Fetch
  `ReadableStream` transport). All other 019 requirements stay in force.

## Out of Scope

- Merging `Subscribe` and `PresentationUplink` into one bidirectional RPC, which is a possible
  follow-up now that browser bidi is available.
- Moving any unary mutation (navigation, guessing, pattern activation, character selection) onto
  a stream.
- Moving `Subscribe` off fetch server-streaming.
- WebTransport or HTTP/3.
- Adding Firefox or WebKit projects to the Playwright suite.
- Working around Safari's Basic-auth gap on public-path handshakes, for example with an ingress
  session cookie. That would be a new public authentication mechanism needing its own spec.
- JSON encoding on the WebSocket transport.
