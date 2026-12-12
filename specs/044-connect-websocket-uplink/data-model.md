# Data Model: Presentation Uplink over ConnectRPC WebSocket Streaming

No persistent model changes. Session files, player-configuration files, and protobuf messages are
unchanged. This feature changes only the ephemeral, process-local runtime entities below.

## Presentation uplink connection (changed carriage, unchanged meaning)

One browser tab's `PlayerService.PresentationUplink` call, now carried as one WebSocket
connection: one connection per call, as connect-es opens it.

| Attribute | Source | Rule |
|---|---|---|
| Client instance ID | first `open` frame | Unchanged. Ephemeral per tab. |
| Uplink generation | first `open` frame | Unchanged. Older generations are rejected as stale. |
| Recognition handle | first `open` frame | Unchanged. Travels in the protobuf message, never in a header. |
| Handshake origin | `Origin` request header | Must equal the request host (FR-007). Checked by the player boundary, then again by connect-go. |
| Request headers over WebSocket | Connect metadata frame | Allowlist empty (FR-006). Any header that is sent fails the RPC. |
| Message size | each WebSocket message | ≤ `MaxUncompressedMessageBytes` (connect-go read limit, +1 marker byte). |
| Rate | intents | 120/s, burst 32 (`PresentationRateLimiter`, unchanged). |
| Idle lifetime | time since the last received frame | 30 s (`PresentationUplinkIdleLifetime`). Expiry cancels the call. |
| Maximum lifetime | time since the handshake | 5 min (`PresentationUplinkMaximumLifetime`). Expiry cancels the call. |
| Concurrency | open uplink connections | ≤ 32 (`MaximumConcurrentPresentationUplinks`). Enforced at the boundary from handshake to call end, and still checked at hub bind. |
| First-message wait | connect-go | ≤ 10 s before the metadata frame (library constant). |

### State transitions

```text
handshake ──(host/origin/upgrade/limit refused)──▶ refused (HTTP 4xx, 501 for a non-WebSocket uplink, 503 at the limit; nothing hijacked)
    │
    ▼ 101 Switching Protocols (connection hijacked, lifetime timers start)
awaiting open ──(no open within the first-message window / bad frame)──▶ closed
    │
    ▼ open frame accepted, hub bind succeeds, `ready` published on Subscribe
active ──(intent: touch idle timer, validate, rate-limit, offer to mailbox)──▶ active
    │
    ├─(client ends request side)──────────────────────────▶ completed
    ├─(idle 30 s / max 5 min)─────────────────────────────▶ closed (cancel cause = timeout)
    ├─(invalid/stale/oversized/excessive-rate frame)──────▶ closed (offending uplink only)
    ├─(controller/broadcast/terminal/context/generation change)─▶ closed (hub invalidation)
    ├─(player-server stop: base context canceled)─────────▶ closed
    └─(public path: ingress policy replaced, denied, or closed)─▶ closed
```

The client lifecycle in `frontend/client/client.js` is unchanged except for the retry delay.
Every recognized tab opens an uplink. Generations, the 2-second `ready` probe,
`failPresentationUplink`, and moving pending intents to the unary path stay as they are.

The retry delay becomes a per-tab backoff (spec FR-005a): 3 s → 6 → 12 → 24 → 48 → 60 s cap
after failures that never reached `ready`, reset to 3 s on `ready`. The only client change is that every failure now
arrives as a `ConnectError` from the standard transport (`Unavailable` when the handshake fails).

## Ingress policy (extended lifetime)

`ingressAuthorization` in `internal/tunnel/public_ingress.go` gains its own cancelable lifetime.

| Attribute | Rule |
|---|---|
| host, username digest, password digest | Unchanged. |
| policy context | New. Created by `Activate`. Canceled on `Deny`, which the manager calls before every `Close` and when reconfiguration replaces the ingress. A later `Activate` also cancels it, defensively; the manager does not re-activate a live ingress. |

Every request the ingress forwards carries a context that ends when either the inbound request
ends or the policy that authenticated it is canceled. `httputil.ReverseProxy` closes the backend
side of an upgraded connection when that context ends, which also tears down the client side.
So no upgraded connection outlives the policy that admitted it (constitution Principle I,
FR-013).

## Player-server lifetime (unchanged, now load-bearing)

`internal/player.Server` already derives every request context from a server context. Stop
cancels that context before it calls `http.Server.Shutdown`. connect-go derives the WebSocket
stream context from the request context and closes the hijacked connection when that context
ends. That makes base-context cancellation the mechanism that closes upgraded uplinks on stop.
`Shutdown` alone would not close them.
