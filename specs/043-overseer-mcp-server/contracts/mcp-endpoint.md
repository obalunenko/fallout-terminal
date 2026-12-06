# Contract: Local MCP Endpoint

**Feature**: [043](../spec.md) | **Decisions**: [research.md](../research.md) R1–R5, R11, R15, R16

## Listener

| Property | Value |
|---|---|
| Address | `127.0.0.1:3691` (`ApplicationConfig.agent_server.address`); loopback only, validated at startup |
| Path | `/mcp`. Any other path returns 404 with no body. |
| Methods | `POST` is the only method. `GET` and `DELETE` return 405, as legacy compatibility requires. Admission checks 1–3 run before the method check, so a web page's `GET` or CORS preflight is refused and logged like its `POST`: with 403 when it carries `Origin`, and with 401 when it carries neither `Origin` nor the key. A `GET` or `DELETE` with the key returns 405. |
| Protocol | MCP `2026-07-28`, stateless Streamable HTTP. No `Mcp-Session-Id` is minted or echoed. |
| Lifetime | Started after `App.Start` readies the Overseer, when the preference is on and the key is readable: the startup restore runs on its own goroutine outside the lifecycle lock, so a secure-store prompt holds neither the Overseer nor quitting. Stopped by «Выключить», key replacement (it restarts with the new hash), and `App.Shutdown`. Shutdown runs first in `shutdownLocked` and has a 2 s budget, which holds even while «Включить», «Новый ключ», or the startup restore waits on the secure store's prompt: shutdown does not wait for that command, which then starts no listener. |

## Request admission

Checks run in this order, and the first failure ends the request. Checks 1–3 apply to every method, and the `POST`-only method check follows them (§ Listener). Refusal bodies are generic, so the key and its presence are never revealed.

| # | Check | Failure |
|---|---|---|
| 1 | `Host` equals the configured address | 421 |
| 2 | no `Origin` header | 403 with a JSON-RPC error body and no `id` |
| 3 | `Authorization: Bearer <key>`, where SHA-256 matches with a constant-time compare | 401 |
| 4 | fewer than 32 requests in flight | 503 |
| 5 | `Content-Type: application/json`, and the body is at most 4 MiB | 415, or 413 whose JSON-RPC message names the limit: `Request body exceeds 4 MiB (requestBody)` (FR-022) |
| 6 | `Accept` includes `application/json` and `text/event-stream` | 406 |
| 7 | `MCP-Protocol-Version: 2026-07-28` | 400 with `-32022` and `data.supported: ["2026-07-28"]` |
| 8 | `Mcp-Method`, and `Mcp-Name` for `tools/call`, `resources/read`, and `tasks/*`, match the body and `_meta` | 400 with `-32020` |
| 9 | the JSON-RPC 2.0 request is valid | 400 with `-32700` or `-32600` |

Refusals at checks 1–4 are logged once per category per minute as `agent.auth.refused` with a safe category (FR-056). A `tools/call` of a state-changing tool refused at checks 5–9, or for its `_meta` or params, also writes `agent.request` and `agent.outcome`; one refused at check 4 is counted per tool and minute as `agent.busy` (§ Logging).

## Methods

Only these methods are dispatched. Any other method returns 404 with `-32601`. A notification (no `id`) returns 202 with no body. `notifications/cancelled` cancels the in-flight requests with the named ID, except `subscriptions/listen` streams, which a client ends by closing its connection. Request IDs are global on this endpoint: it is stateless, every client presents the same key, and `clientInfo` is self-reported, so nothing identifies a notification's sender. Two clients that number their requests alike, such as two Claude Code sessions, can therefore cancel each other's in-flight request with the same ID, which then ends early as its own cancellation would end it. No client can end another's listen stream, so its connection (FR-010) stays open.

| Method | Result | Notes |
|---|---|---|
| `server/discover` | `{resultType:"complete", supportedVersions:["2026-07-28"], capabilities, instructions, ttlMs:3600000, cacheScope:"public", _meta:{"io.modelcontextprotocol/serverInfo":{name:"fallout-terminal", version:<app version>}}}` | `capabilities` are `{tools:{listChanged:true}, resources:{}, extensions:{"io.modelcontextprotocol/skills":{}, "io.modelcontextprotocol/tasks":{}}}`. `instructions` is a Russian text of at most 3 000 characters covering the tool areas, the confirmation rule, and the playbook names. |
| `tools/list` | `{resultType:"complete", tools:[…], ttlMs:3600000, cacheScope:"public"}` | The catalogue in [agent-tools.md](agent-tools.md). `inputSchema` and `outputSchema` are derived from the descriptors (R6). There is no `nextCursor`. |
| `tools/call` | `CallToolResult` (`resultType:"complete"`), `InputRequiredResult` (`resultType:"input_required"`), or `CreateTaskResult` (`resultType:"task"`) | See [Results](#tool-results). |
| `resources/list` | `{resultType:"complete", resources:[skill files], ttlMs, cacheScope}` | Lists only the playbook files. |
| `resources/read` | `{resultType:"complete", contents:[{uri, mimeType:"text/markdown", text}]}` | Only manifest URIs. Unknown URIs return `-32602`. |
| `skills/list` | `{resultType:"complete", skills:[{uri, frontmatter, resources:[{uri, digest:"sha256:…", size}]}], ttlMs:3600000, cacheScope:"public"}` | The four playbooks. |
| `skills/get` | `{resultType:"complete", skill:{…}, ttlMs, cacheScope}` | Unknown URIs return `-32602`. |
| `tasks/get` | `GetTaskResult`, a `DetailedTask` union with `resultType:"complete"` | Unknown or expired IDs return `-32602`. |
| `tasks/update` | `{resultType:"complete"}` | Accepts `inputResponses` only for an outstanding key. Other keys are ignored. Unknown or expired IDs return `-32602`. |
| `tasks/cancel` | `{resultType:"complete"}` | Cooperative. An event wait or check ends `cancelled`. A confirmation ends `WITHDRAWN` and its task `cancelled`, unless an answer already decides it: the task then completes with that answer's result (FR-036). Unknown or expired IDs return `-32602`. |
| `subscriptions/listen` | An SSE stream: `notifications/subscriptions/acknowledged`, then a comment line every 15 s | This counts as a connection. A fifth concurrent stream returns 429. The stream closes on disable, key replacement, or shutdown. No `list_changed` is ever sent, because the catalogue is fixed per version. |

Every result carries `_meta["io.modelcontextprotocol/serverInfo"]`. Ordinary requests answer with `application/json`; only `subscriptions/listen` uses SSE. A request whose client capabilities lack an extension never receives that extension's result types or methods. A `tasks/*` call from a client without `io.modelcontextprotocol/tasks`, and a `skills/*` call from a client without `io.modelcontextprotocol/skills`, returns HTTP 400 with `-32021` naming the missing extension. `resources/list` and `resources/read` are core methods and serve every client.

## Tool results

- **Complete**: `{resultType:"complete", content:[{type:"text", text:<ProtoJSON>}], structuredContent:<ProtoJSON object>, isError}`, with `isError` set as in [agent-tools.md](agent-tools.md#results-and-errors).
- **Task**: `{resultType:"task", taskId, status, statusMessage?, createdAt, lastUpdatedAt, ttlMs, pollIntervalMs}`. A task is returned only when the client declared `io.modelcontextprotocol/tasks`, and only for long-op tools (R11). Its `taskId` is `t_` followed by 26 base32 characters, and the task is created in the store before the response is written.
- **`tasks/get` by status**:
  - `working` carries `statusMessage`, for example «Ожидает подтверждения мастера в Overseer» or «Ждёт события в игре».
  - `input_required` carries `inputRequests` with exactly one `confirm-<n>` key.
  - `completed` carries `result`, the complete `CallToolResult`.
  - `failed` carries `error` `{code, message}` and is used for internal errors only.
  - `cancelled` carries `statusMessage`.
- **Input required (MRTR)**: `{resultType:"input_required", inputRequests:{"confirm-1":{method:"elicitation/create", params:{…}}}, requestState:<signed>}`. This form is used only when the client declared `elicitation.form` and not tasks.

### Confirmation elicitation

```json
{
  "method": "elicitation/create",
  "params": {
    "mode": "form",
    "message": "Claude просит подтвердить:\n• Одобрить запрос «Открыть гермодверь»\n• Гермодверь Убежища 76: Заперта → Открыта\nПодтверждение действует до 21:42.",
    "requestedSchema": {
      "type": "object",
      "properties": {
        "decision": {
          "type": "string",
          "title": "Решение",
          "oneOf": [
            { "const": "confirm", "title": "Подтвердить" },
            { "const": "decline", "title": "Отклонить" }
          ]
        }
      },
      "required": ["decision"]
    }
  }
}
```

The answer maps to an outcome as follows:
- `accept` with `decision = "confirm"` → apply, then `CONFIRMED` or `STALE`.
- `accept` with `"decline"`, `decline`, or `cancel` → `DECLINED`.

The form never asks for secrets (elicitation security rule).

### `requestState` (MRTR only)

`requestState` is `base64url(payload ‖ HMAC-SHA256(run_secret, payload))`, where `payload` is `{"c":<confirmation_id>,"t":<tool>,"a":<sha256 of canonical arguments>,"e":<expires unix>}`.

- **Expiry**: `e` is the end of the confirmation's retention, 70 minutes after it was asked, not its 10-minute expiry. A GM's answer that comes after the confirmation expired therefore reaches it and gets its stored `EXPIRED` outcome (US4/AC3).
- **Verification**: The HMAC, the expiry, and the matching tool and arguments are all verified. Any failure returns `-32602` with the same message.
- **Secret**: `run_secret` is 32 random bytes per run and is never logged.

## Client capabilities used

They are read from `params._meta["io.modelcontextprotocol/clientCapabilities"]` on each request:

- `extensions["io.modelcontextprotocol/tasks"]` enables task results for long-op tools.
- `elicitation.form` (or an empty `elicitation: {}`) enables confirmation dialogs.
- `elicitation.url` is never used.
- `_meta["io.modelcontextprotocol/clientInfo"]` `{name, version}` appears in the panel's last-activity line. It is self-reported and never used for security.

## Logging (FR-056, FR-057)

| Event | Fields (log-safe only) |
|---|---|
| `agent.access.enabled`, `agent.access.disabled`, `agent.access.key_replaced`, `agent.access.listen_failed` | `source` (`claude`), `category` |
| `agent.connection.opened`, `agent.connection.closed` | `source` (`claude`), `stream_id` (random), `open_streams` |
| `agent.auth.refused` | `source` (`claude`), `category`: `host`, `origin`, `key`, `in_flight`, or `stream_limit` |
| `agent.request` | `source` (`claude`), `correlation_id`, `tool`, `action`, `target_ids` (log-safe IDs), `revisions_before` |
| `agent.confirmation` | `source` (`claude`), `correlation_id`, `path` (`dialog_task`, `overseer_card`, or `dialog_mrtr`), `outcome` |
| `agent.outcome` | `source` (`claude`), `correlation_id`, `outcome` (`applied`, `not_applied`, or `partially_applied`), `applied_actions` (only with `partially_applied`), `failure`, `revisions_after` |
| `agent.busy` | `source` (`claude`), `tool`, `count`, `minute`: the calls of a state-changing tool refused at check 4 in that minute |

A state-changing call whose request ended before it applied anything writes `agent.outcome` (`not_applied`) with `failure` `cancelled` (FR-007). A `perform_live_action` batch that stopped after some of its actions applied writes `partially_applied`, with `applied_actions` counting them and a `failure`: the code of the action that stopped it, or `rejected` when that action no longer made the confirmed change or a stop or the end of its request reached it. Such a batch whose request ended answers with its result instead of ending `cancelled`, because its applied changes stay (SC-008). A refused confirmation retry also writes `agent.request` (action `confirmation_retry`) and `agent.outcome` (`not_applied`) under a new `correlation_id`, with `failure` `request_state_invalid`, `request_state_expired`, `request_state_mismatched`, `unknown_confirmation`, or `invalid_answer`; the client gets the same `-32602` answer for each. A `tools/call` of a state-changing tool that the endpoint refuses before it reaches the tool, after the key is verified, writes `agent.request` (no action) and `agent.outcome` (`not_applied`) under a new `correlation_id`, with `failure` `request_too_large` (check 5's size), `invalid_request` (the media type and checks 6–9), or `invalid_params` (`_meta` or params). A body the client stops sending, as when it cancels a call while uploading it, is answered 400 and logged as no refusal: the endpoint refused nothing. Such a call changed nothing, so one reading gives its revisions before and after. A call refused at check 4 comes when the endpoint is saturated, so it is counted per tool and minute as `agent.busy` instead (plan.md § Complexity Tracking). The tool is the body's, or `Mcp-Name`'s before the body is read. A refused read writes neither, because reads are aggregated. Reads are counted per tool and minute as `agent.reads` with a `count`. They are never logged one by one. No record contains display names, authored text, paths, the key, or `requestState`. A failing sink leaves every outcome unchanged (Principle VIII).
