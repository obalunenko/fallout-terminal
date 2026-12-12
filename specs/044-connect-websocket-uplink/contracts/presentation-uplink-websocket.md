# Contract: PresentationUplink over WebSocket

## RPC (unchanged)

```proto
service PlayerService {
  rpc Subscribe(SubscribeRequest) returns (stream SubscriptionMessage);           // fetch, unchanged
  rpc PresentationUplink(stream PresentationUplinkRequest) returns (PresentationUplinkResponse);
  // all unary methods: fetch, unchanged
}
```

There are no schema edits and no regenerated message changes. `buf breaking` must report
nothing. The cardinality stays client-streaming. Results keep arriving on `Subscribe` as
`SubscriptionMessage.presentation_uplink_result`: first `ready`, then `action` results.

## Carriage

| Item | Value |
|---|---|
| Browser transport | `createConnectTransport({ baseUrl: window.location.origin, useBinaryFormat: true })` from `@connectrpc/connect-web` 2.4.0. One transport for every player RPC. |
| URL | `ws://<host>/fallout.terminal.player.v1.PlayerService/PresentationUplink` on LAN, `wss://<public-host>/…` on the public path, plus an optional `connect-timeout-ms` query parameter when the client sets a timeout (it does not today). |
| Handshake | `GET`, `Connection: Upgrade`, `Upgrade: websocket`, HTTP/1.1, subprotocol `connectrpc.1+proto`. |
| Encoding | Binary protobuf. Message frames are marker byte + payload. Metadata and end-of-stream frames follow the Connect WebSocket protocol. |
| Request headers | None sent by the player client. The server allowlist is empty. |
| Connections | One WebSocket per uplink call. The client opens a new one for each generation. |

## Server boundary (`internal/player/http.go`, `NewApplicationHandler`)

These checks run in order for any request on a supported player procedure path:

1. `X-Content-Type-Options` and CSP headers, as today.
2. `validRequestHost(request.Host)`, otherwise 403. Unchanged.
3. `sameHostOrigin(request)`, otherwise 403. Unchanged. Browsers always send `Origin` on a
   WebSocket handshake, so a cross-origin page is refused here before any hijack.
4. Procedure-specific routing:
   - **PresentationUplink**:
     - not a WebSocket upgrade (for example a stale tab's Fetch `POST` request stream):
       refused with Connect `unimplemented` before the body is read;
     - no boundary slot is available, in total (32) or for the peer's address (4 per non-loopback
       address): refused with HTTP 503 before the hijack;
     - otherwise the request context gets the uplink lifetime: a 5-minute deadline and a
       30-second idle cancel that the handler resets on every received frame. The request then
       goes to connect-go.
   - **Any other procedure with a WebSocket upgrade**: refused with HTTP 400 before connect-go,
     so unary and server-streaming procedures never hijack a connection.
   - **Any other procedure without an upgrade**: buffered within `MaxEncodedBodyBytes`, as today.
Each refusal in steps 2–4 that concerns the uplink path, and each idle or lifetime closure,
records one `player.boundary.presentation_uplink` audit event. The outcome is `host`, `origin`,
`not_websocket`, `limit`, `idle` or `lifetime`, and the mode is `presentation_uplink`. An uplink
handshake that connect-go refuses in step 5 before the hijack records `handshake`. No
headers, credentials, handles or payloads are recorded (spec FR-020).

5. connect-go (`connecthttp.Mount(..., WithReadMaxBytes(MaxUncompressedMessageBytes),
   WithWebSocket())`):
   - repeats the same-host origin check (403);
   - negotiates the subprotocol;
   - hijacks;
   - reads metadata within 10 s;
   - enforces the per-message read limit.

Mount options deliberately left out: `WithWebSocketAllowedHeaders` (empty list) and
`WithWebSocketAllowedOrigins` (same-host only).

## Rejections seen by the client

| Cause | Where | Client sees | Client action |
|---|---|---|---|
| Wrong host or cross origin | boundary | handshake fails, `ConnectError(Unavailable)` | `failPresentationUplink` → unary, retry |
| No boundary slot available | boundary | handshake fails, `Unavailable` | same |
| Public credentials missing or wrong | ingress | handshake 401, `Unavailable` | same |
| Intermediary drops the upgrade | network | `Unavailable` | same |
| Bad first frame, stale generation, invalid intent | handler | `InvalidArgument` / `FailedPrecondition` | same |
| Rate limit | handler | `ResourceExhausted` | same |
| Oversized message | connect-go | close code 1009 → `ResourceExhausted` | same |
| Idle or maximum lifetime reached | boundary context | the stream ends with an error | same, new generation after 3 s (the uplink had reached ready) |
| Server stop or ingress policy change | context cancel | stream ends | same, after the subscription reconnects |

"Retry" in this table means capped backoff (spec FR-005a): 3 s doubling to at most 60 s while
attempts keep failing before `ready`, reset to 3 s on `ready`.

The client does nothing different per cause. Every rejection or failure of `presentationUplink`
runs the existing `failPresentationUplink(generation)`.

## Public ingress (`internal/tunnel/public_ingress.go`)

- Host and basic-auth checks are unchanged and run before forwarding, including for upgrades. A
  handshake without valid credentials gets the same 401 and `WWW-Authenticate` response as any
  other request.
- `Authorization` and `Proxy-Authorization` are stripped before forwarding, as today.
- Every forwarded request, upgrades included, reaches the player server over HTTP/1.1: the
  upstream transport becomes HTTP/1-only (research R4). The connect-go handshake requires
  HTTP/1.1, and the h2c hop existed only for the Fetch request-stream carriage that this feature
  removes.
- ngrok forwards to the ingress with no upstream protocol option (research R5). With `http2`,
  current ngrok-go rejects WebSocket at the edge with `ERR_NGROK_3004`.
- The forwarded request context ends when the authenticating policy is replaced, denied, or
  closed (see data-model "Ingress policy").

## Content Security Policy

Unchanged. Under CSP Level 3, `connect-src 'self'` already covers same-host `ws:` and `wss:` from
an `http:` page and `wss:` from an `https:` page, in current Chrome, Firefox and Safari (research
R6).

## Known gap: Safari and Basic auth on the public path

Safari on macOS and iOS may not send the cached Basic-auth credentials on the WebSocket
handshake (WebKit bug 80362, reopened). Those players get 401 on the uplink handshake and keep
playing through unary `SetPresentation`. LAN players are unaffected. See research R6.
