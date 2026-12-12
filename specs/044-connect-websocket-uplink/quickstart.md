# Quickstart: Verify the Presentation Uplink over WebSocket

The contract is in [contracts/presentation-uplink-websocket.md](contracts/presentation-uplink-websocket.md)
and the lifecycle in [data-model.md](data-model.md).

## Prerequisites

- `nvm use` (Node.js from `.nvmrc`). On macOS, use the Task targets so the deployment-target
  flags apply.
- For the public path: ngrok credentials configured in the Overseer, on an opt-in basis.
- Devices: a desktop with Chromium, Firefox and Safari; one iPhone on the same LAN.

## Automated checks

```sh
task prepare          # regenerate; expect no schema drift
task fmt:check
task vet
task lint
task test
task test:race        # internal/player and internal/tunnel are the focus
task secret-leak:check  # public-access gate (constitution workflow step 7)
npm test --prefix tests/browser
task package
```

Expected results: everything passes. `buf breaking` reports nothing. The browser suite shows the
uplink as a WebSocket on direct `http://`, and shows unary fallback when the WebSocket is
refused.

## Manual matrix

Run `task dev`, open the demo session, and start a broadcast with a hacking terminal. For each
row, recognize a controller in the browser under test and an observer in another browser.

1. Open player diagnostics in the controller browser's devtools. Look at the `uplink-*`
   diagnostics and the WebSocket in the Network panel.
2. Within 2 s of session readiness, check that one WebSocket to
   `…/fallout.terminal.player.v1.PlayerService/PresentationUplink` is open (status 101) and no
   `uplink-failed` diagnostic appears.
3. Sweep across at least 20 hacking targets, then stop.
4. Within 1 s, check that the controller and observer both show the final target, with no
   replayed highlight or audio.

| Browser | LAN `http://<lan-ip>:<port>` | Public `https://<ngrok-domain>` |
|---|---|---|
| Chromium (desktop) | ☐ pass / fail / NOT RUN | ☐ pass / fail / NOT RUN |
| Firefox (desktop) | ☐ | ☐ |
| Safari (desktop) | ☐ | ☐ |
| Safari (iOS) | ☐ | ☐ |

A public row also passes these checks: in devtools, the WebSocket handshake to the ngrok domain
gets 101, not 401. If a browser does not send the cached basic-auth credentials on the
handshake (research R6), record the row as "fallback to unary". That is acceptable, but it is a
known gap.

## Fallback and security spot checks

- **Cross-origin**: from any other origin, run
  `new WebSocket('ws://<lan-ip>:<port>/fallout.terminal.player.v1.PlayerService/PresentationUplink', ['connectrpc.1+proto'])`
  in the console. The handshake fails (403) and nothing appears in player activity.
- **Credential rotation**: while a public controller has an open uplink, change the public
  password in the Overseer. Within 5 s the WebSocket closes. The controller then has to
  re-authenticate in the browser prompt, and play continues.
- **Stop public access**: the public uplink closes within 5 s. LAN uplinks are unaffected.
- **Stop the player server** (quit the app): every uplink closes within 5 s.
- **Mobile background**: lock the iPhone for 30 s and unlock it. The uplink either recovers
  through a new generation or falls back to unary. No superseded presentation replays.

Record any combination that cannot be run as `NOT RUN`, never as passing.

## Completion notes (implement, 2026-12-11)

Manual rows were not executed in this run. Only Chromium is installed for Playwright, and no
Firefox, Safari or iOS device was driven. Automated evidence stands beside each row.

| Browser | LAN `http://` | Public `https://` |
|---|---|---|
| Chromium (desktop) | NOT RUN by hand. Playwright direct-LAN spec: one `ws://` uplink, streamed presentation, no unary | NOT RUN by hand. Playwright protected-edge spec: one `wss://` uplink, credentials carried, no unary. Real ngrok with a Go Connect client: uplink ready and an action result |
| Firefox (desktop) | NOT RUN | NOT RUN |
| Safari (desktop) | NOT RUN | NOT RUN (ready or fallback not recorded) |
| Safari (iOS) | NOT RUN | NOT RUN (ready or fallback not recorded) |

| Spot check | Result | Automated evidence |
|---|---|---|
| Cross-origin console handshake | NOT RUN | `TestPresentationUplinkBoundaryRefusesAndAuditsBeforeConnectGo`: 403 before connect-go, one `origin` audit event |
| Credential rotation | NOT RUN | `TestPublicIngressClosesUpgradedConnectionsWhenItsPolicyEnds/deny` |
| Stop public access | NOT RUN | `TestPublicIngressClosesUpgradedConnectionsWhenItsPolicyEnds/close` |
| Quit the app (player server stop) | NOT RUN | `TestServerStopClosesOpenWebSocketUplink`, `TestServerStopClosesUnansweringWebSocketUplinkWithinFiveSeconds` |
| iPhone lock and unlock | NOT RUN | None |
| LAN uplink while public access toggles (US2 scenario 2) | NOT RUN | None |
