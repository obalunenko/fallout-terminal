# Research: Presentation Uplink over ConnectRPC WebSocket Streaming

Sources:
- Library sources were read locally: `connectrpc.com/connect/v2@v2.2.0`, downloaded with
  `go mod download`, and `@connectrpc/connect` / `@connectrpc/connect-web@2.4.0`, unpacked with
  `npm pack`.
- Go standard-library behaviour was checked in the local Go 1.27.5 `GOROOT`.
- External behaviour (ngrok, browsers) comes from web research. It is cited inline and marked
  where unconfirmed.

## R1. connect-go v2.2.0 server API

**Decision**: Add `connecthttp.WithWebSocket()` to the existing
`connecthttp.Mount(mux, server, connecthttp.WithReadMaxBytes(MaxUncompressedMessageBytes))` in
`internal/player/handler.go`. Do not pass `WithWebSocketAllowedHeaders` (the list stays empty) or
`WithWebSocketAllowedOrigins` (same-host only).

**Rationale** (from `connecthttp/websocket.go` and `websocket_server.go`):
- With `Mount`, every procedure accepts a WebSocket upgrade on its own procedure path, in
  addition to HTTP. Unary and server-streaming procedures accept the handshake and then fail the
  RPC with `unimplemented`. Our boundary therefore refuses upgrades for those procedures first
  (R3).
- Request headers over WebSocket travel in the first metadata frame, and only allowlisted names
  are accepted. The list is empty by default, and reserved names (`Cookie`, `Connect-*`) are
  never accepted. The player client sends no request headers. The recognition handle is in the
  `open` message.
- connect-go has its own same-host `Origin` check: the host must match `request.Host`, otherwise
  403, and a missing `Origin` is accepted as a non-browser client. That matches our
  `sameHostOrigin`, so the check runs twice.
- The handshake is HTTP/1.1 only ("An HTTP/2-only client can't connect").
- `WithReadMaxBytes` becomes the WebSocket message read limit (+1 byte for the marker). The
  existing decoded-message limit therefore carries over (FR-008).
- The stream context derives from `request.Context()`, and the hijacked connection is closed
  when the RPC ends. A deadline set on the request context in HTTP middleware bounds the RPC. A
  deadline set in an interceptor does not interrupt a blocked `Receive`.
- `http.Server` `ReadTimeout` and `WriteTimeout` stop applying after the upgrade. The server
  waits up to 10 s for the first message and pings an idle peer on a heartbeat.
- New transitive dependency: `github.com/coder/websocket v1.8.15`. Wails already pulls in
  v1.8.14 indirectly, so MVS moves it to v1.8.15.

**Alternatives considered**: a second mount just for the uplink was rejected, because the R3
boundary filter already keeps the other procedures off WebSocket with one mount. Listing
`authorization` in the header allowlist was rejected, because no header is needed and an empty
list is the safer default.

## R2. connect-es 2.4.0 browser transport

**Decision**: Raise `@connectrpc/connect` and `@connectrpc/connect-web` to exactly `2.4.0`. Build
one `createConnectTransport({ baseUrl: window.location.origin, useBinaryFormat: true })` and use
it for every player RPC. Delete `createPresentationUplinkTransport`,
`supportsPresentationRequestStreaming`, and the custom `presentationStream` and
`parseResponseBody` from `frontend/client/presentation-uplink.js`. Keep
`LatestPresentationMailbox`, which is still the uplink input. Leave `@bufbuild/protobuf` at
`2.16.0`, which satisfies the `^2.7.0` peer range.

**Rationale** (from `connect-transport.d.ts` and `connect-websocket.js`):
- Unary and server-streaming calls use fetch. Client and bidi streaming use WebSocket, one
  connection per call.
- The URL is built from `baseUrl` with `http:`→`ws:` and `https:`→`wss:`.
- `useBinaryFormat` selects the protobuf subprotocol.
- Aborting the signal closes the socket with a normal closure.
- A failed connection rejects with `ConnectError(Code.Unavailable)`: "WebSocket connection
  failed: check that the server supports WebSocket for Connect and allows this origin".
- Close codes map to `ResourceExhausted` (message too big), `Internal`, or `Unavailable`.

The existing `client.js` already treats every settlement of `playerRPC.presentationUplink(...)`
as `failPresentationUplink(generation)`, so no per-error handling is needed.

The transport has a TODO about backpressure on `bufferedAmount`. That is harmless here: the
client sends from a capacity-one latest-value mailbox, and the server rate limit is 120/s.

**Alternatives considered**: keeping the handwritten transport behind a flag was rejected.
Constitution v9.0.0 prohibits handwritten stream transports and Fetch request-body streaming.

## R3. Server boundary for the uplink, and the fate of the Fetch POST carriage

**Decision**: In `NewApplicationHandler`, after the unchanged host and origin checks:
- `PresentationUplink` accepts **only** WebSocket upgrades. A non-upgrade request, such as a
  stale tab's Fetch `POST` request stream, is refused with Connect `unimplemented` before its
  body is read.
- An upgrade request to any other procedure is refused with HTTP 400 before connect-go, so no
  unary or server-streaming procedure ever hijacks a connection.
- Before an uplink upgrade is forwarded, it takes one of `MaximumConcurrentPresentationUplinks`
  boundary slots, or is refused with 503. It also gets a lifetime context: a
  `PresentationUplinkMaximumLifetime` deadline plus an idle cancel of
  `PresentationUplinkIdleLifetime`. The slot is released when the call returns.
- The `presentationUplinkBody` wrapper and the whole-request-buffer exemption for POST uplinks
  are deleted.

**Rationale**:
- The idle and maximum lifetimes are enforced today by wrapping the HTTP request body. After the
  upgrade the body is not used. connect-go documents that a request-context deadline set in
  middleware is the supported way to bound a WebSocket RPC, so lifetime moves to the context.
  The handler resets the idle timer after every successful `Receive`, through a small activity
  hook carried in the request context.
- Refusing the POST form removes a second code path that constitution v9.0.0 prohibits on the
  client side (development workflow step 8: remove superseded transports).
- A stale tab, still running the old client after an app update, gets an error on its uplink
  attempt and uses its own unary fallback, which the spec edge case allows.
- The boundary slot bounds hijacked connections between handshake and `open` frame. Without
  it, those connections are bounded only by connect-go's 10-second first-message wait. The hub
  bind limit stays as a second check.

**Alternatives considered**:
- Keeping both carriages on the server, with the body wrapper for POST and context timers for
  WebSocket, was rejected: two limit implementations for one prohibited path.
- A `connect.ServerInterceptor` for lifetime was rejected, because connect-go documents that an
  interceptor deadline does not interrupt a blocked `Receive`.

## R4. Public ingress: forwarding upgrades to the player server

**Decision**: Switch the ingress proxy's upstream transport from h2c-only to **HTTP/1-only**.
That is one `http.Transport` with `Protocols` set to HTTP1, used for every forwarded request,
upgrades included. The inbound side of the ingress server keeps HTTP/1.1 + h2c and is not
changed. The player server keeps HTTP/1.1 + h2c and is not changed either.

**Rationale**:
- connect-go's handshake needs HTTP/1.1. The Go HTTP/2 client rejects any `Upgrade` header
  (`httpcommon.checkConnHeaders`: "invalid Upgrade request header"). A reproduction on Go 1.27.5
  got 502 through an h2c-only `ReverseProxy` transport and 101 through an HTTP/1 transport. RFC
  8441 extended CONNECT is off by default in Go 1.24–1.27 (`GODEBUG=http2xconnect=1`, env-only;
  golang/go#71128), and coder's `websocket.Accept` does not use it.
- `net/http.Transport` uses h2c for `http://` only when `Protocols` has `UnencryptedHTTP2`
  **and not** `HTTP1`. Keeping h2c for normal traffic while upgrades use HTTP/1.1 would need two
  transports and an upgrade-aware round tripper.
- That split buys nothing. h2c on the loopback hop existed only for spec 019's Fetch
  request-stream carriage, which constitution v9.0.0 now prohibits. And the ngrok agent already
  reaches the ingress over HTTP/1.1 (R5), so the public path has no end-to-end HTTP/2 to
  preserve. Browser ↔ ngrok edge stays HTTPS with HTTP/2, whatever the upstream does.
- `httputil.ReverseProxy` handles `101 Switching Protocols` with the HTTP/1 backend body as an
  `io.ReadWriteCloser`. It closes the backend connection when the inbound request context ends
  (checked in local Go 1.27.5 `handleUpgradeResponse`), which R7 relies on.

**Alternatives considered**:
- An upgrade-aware round tripper with HTTP/1 for upgrades and h2c for everything else was
  rejected: more code and tests to keep an h2c hop that no longer serves a purpose.
- Enabling `GODEBUG=http2xconnect` was rejected: it is process-wide, env-only, and the WebSocket
  library does not support it.

## R5. ngrok endpoint and WebSocket

**Decision**: Remove `ngrok.WithUpstreamProtocol("http2")` from `internal/tunnel/ngrok.go` and
keep `ngrok.WithUpstream(request.UpstreamURL)` without a protocol option. This supersedes spec
019 FR-029.

**Rationale** (web research, 2026-12-11):
- ngrok's docs say WebSockets work out of the box and that `Connection: upgrade` is forwarded
  (https://ngrok.com/docs/universal-gateway/http.md). They do not cover WebSockets combined with
  http2 forwarding.
- The ngrok-go `main` branch now documents on `WithUpstreamProtocol`: "WebSocket upgrades are
  rejected at the edge (ERR_NGROK_3004) on http2 endpoints; leave the protocol unset for
  upstreams that serve WebSockets". This is commit 8a27910 (2026-11-20), not yet tagged.
- ngrok-go PR #293 (merged 2026-11-23) tested the live edge: with protocol `http2`, a WebSocket
  gets 503 `ERR_NGROK_3004` after the fix, and the ngrok CLI 3.39.5 behaves the same. With the
  protocol unset, WebSocket works
  (https://github.com/ngrok/ngrok-go/pull/293).
- Released ngrok-go v2.1.2–v2.6.0, which includes our pinned v2.2.0, never sends the protocol
  hint to the edge (https://github.com/ngrok/ngrok-go/pull/291). The SDK's `ForceAttemptHTTP2`
  applies only to TLS upstreams. So with our `http://` upstream, the "http2" option has no effect
  today: the agent already reaches the ingress over HTTP/1.1, and WebSockets would pass. The
  next ngrok-go release would break them if the option stayed.
- Leaving the protocol unset makes today's real behaviour explicit and keeps WebSockets working
  after future ngrok-go upgrades.

**Alternatives considered**: keeping `http2` and pinning ngrok-go below the fix was rejected. It
turns a no-op into a trap for the next upgrade.

## R6. Browser behaviour: Basic auth on the handshake, and CSP `connect-src 'self'`

**Decision**:
- **CSP**: keep `connect-src 'self'` unchanged.
- **Basic auth**: keep the ingress Basic-auth check on handshakes unchanged (FR-011). Accept a
  known gap: on the public path, Safari on macOS and iOS (and every iOS browser, since they use
  WebKit) may not send the cached Basic-auth credentials on the WebSocket handshake. Those
  players get 401 on the handshake and use the unary fallback, so play is unaffected. LAN is
  unaffected, because it has no Basic auth. Record the result in the manual matrix.

**Rationale**:
- **CSP Level 3**: `'self'` matches same-host `wss:` from an `https:` page, and `ws:`/`wss:` from
  an `http:` page (https://w3c.github.io/webappsec-csp/#match-url-to-source-expression).
  Chrome has implemented this since 71 and Firefox since 55. WebKit landed it in April 2022
  (bug 235873); the first stable Safari is likely 16.0, but that is unconfirmed. The
  web-platform-tests test `connect-src-websocket-self.sub.html` passes on current Chrome,
  Firefox and Safari 27.2 (wpt.fyi, 2026-12-10/11). MDN's warning cites a CSP issue closed in
  2019.
- **Basic auth**: the WHATWG WebSockets standard uses credentials mode "include", so stored
  credentials should be sent. Chrome and Firefox send them (Chrome engineer in whatwg/fetch#565;
  a reproduction in WebKit bug 80362 comment 24, 2026-12-08). Safari is unreliable: WebKit bug
  80362 was reopened with rdar://171761514 after reports on macOS 26 and iOS 26. That is
  low-medium confidence, so treat Safari as not sending them.

**Alternatives considered**:
- An ingress session cookie after Basic-auth success, accepted on upgrades, was rejected for
  this feature. It is a new public authentication mechanism and would need its own spec and
  security review. It is recorded as a possible follow-up.
- Credentials in the WebSocket URL were rejected: the client would have to hold the password.

## R7. Closing upgraded connections (shutdown and ingress policy change)

**Decision**:
- **Player server**: no new tracking structure. Stop already cancels the server base context
  (`server.cancel(errPlayerServerStopped)`) before `http.Server.Shutdown`. Every request
  context, including the context of a hijacked uplink, derives from it. connect-go ends the
  WebSocket RPC and calls `CloseNow` when that context ends. A test pins this behaviour.
- **Ingress**: each `ingressAuthorization` gets its own cancelable context, and `Deny` cancels
  it. That is the production path: the public-access manager calls `Deny` before every
  `Close`, on stop, failure and late-start disposal, and `Reconfigure` stops the old ingress and
  starts a new one instead of calling `Activate` again. `Activate` still cancels a previous
  policy's context when it stores a new one, as a defensive measure only. `Deny` also ends
  in-flight subscription streams, so the following `Shutdown` returns promptly. `serve` clones the forwarded request with a context that ends when either the inbound
  request or the policy context ends (`context.AfterFunc`). `httputil.ReverseProxy`'s upgrade
  path closes the backend connection when the request context is done, and that tears down the
  client side too. `Close` also cancels the ingress lifetime context after `Shutdown`, as
  today. That cancellation now also closes hijacked connections, which `Shutdown` does not wait
  for.

**Rationale**: `http.Server.Shutdown` "does not attempt to close nor wait for hijacked
connections such as WebSockets". Context cancellation is the one mechanism that both connect-go
and `ReverseProxy` already honour for upgraded connections, so no connection registry is
needed.

**Alternatives considered**: an explicit registry of `net.Conn` objects in both servers was
rejected, because it duplicates what context cancellation already gives, and it needs access to
connections that connect-go and `ReverseProxy` hijack internally.

## R8. Browser test strategy

**Decision**: Keep Chromium-only Playwright, as the spec requires. Update the three existing
specs:
- Observe uplinks with `page.on('websocket')` instead of request URLs.
- Block or fail them with `page.routeWebSocket(...)` / `ws.close()` instead of
  `route.abort()`.
- Flip the direct-LAN assertion from "no uplink" to "uplink ready".
- Remove the "unsupported browser" (no `duplex`) case, which no longer exists.

The fixture server already serves `NewApplicationHandler` over HTTP/1.1 and h2c, so WebSocket
works there. Its edge emulation must forward upgrades over HTTP/1.1, the way R4 describes.

**Rationale**: `page.route` does not intercept WebSocket. Playwright 1.64 provides
`routeWebSocket` and the `websocket` event. No new browser projects or suites, per the
lean-verification preference.

**Alternatives considered**: Firefox and WebKit Playwright projects were rejected as out of
scope (spec). Firefox, desktop Safari and iOS are covered by the manual matrix in
`quickstart.md`.
