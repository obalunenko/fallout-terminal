# Data Model: Overseer MCP Server for Claude

**Feature**: [spec.md](spec.md) | **Plan**: [plan.md](plan.md) | **Contracts**: [contracts/](contracts/)

The session JSON and player-configuration JSON stay version 1, with no field changes (FR-059). Everything below is either runtime-only, a new Application Support document, or a secure-store entry.

## Persistent

### AgentAccessPreferences (`<Application Support>/agent-access.json`; `agent-access.dev.json` in development profiles)

| Field | Type | Rule |
|---|---|---|
| `version` | uint32 | Exactly `1`. Any other value quarantines the file and starts with the defaults. |
| `enabled_preference` | bool | Defaults to `false` (FR-002). |
| `key_present_hint` | bool | Not authoritative. It is reconciled with secure-store `Presence` at startup. |
| `revision` | uint64 | Advances on every accepted change. A command whose `expected_revision` does not match is refused with `CONFLICT`. |

The proto is `fallout.terminal.config.v1.AgentAccessPreferences`. The file mirrors `public-access.json`: strict decode, atomic `0600` write, and quarantine of a corrupt file.

### AgentAccessKey (OS secure store)

- **Location**: service `com.vaulttec.fallout-terminal[.dev].agent-access`, account `agent-access-key`.
- **Value**: `ftk_` + base64url(32 random bytes), 47 ASCII characters.
- **Lifetime**: created on first enable and replaced on «Новый ключ». Disabling access does not delete it.
- **Runtime copy**: none in plaintext. `AccessVerifier{hash [32]byte, generation uint64}` is filled through the `WithKey` callback.
- **Generation**: advances on every replacement. Tasks and confirmations record the generation they were created under and die with it.

## Runtime: access and connections

### AgentAccess state

```text
            Enable ok                       first listen stream
   OFF ───────────────────▶ WAITING ─────────────────────────────▶ CONNECTED(N)
    ▲  ▲                      │  ▲                last stream closes │
    │  │ Disable              │  └────────────────────────────────────┘
    │  └──────────────────────┤
    │        Enable fails     │ bind error / secure-store error
    └──────── FAILED ◀────────┘   (state FAILED, error_category set; access is off)
```

- **Startup**: After `App.Start` readies the Overseer, a background restore, outside the lifecycle lock, restores `enabled_preference=true` as Enable; `App.Start` and `App.Shutdown` never wait for it. Quitting ends the restore's context and then closes access, and a restore it cuts short starts no listener and ends quietly: a secure-store call that returns the ended context's error, or a start refused because access closed, is not a failure, so it publishes no status and writes no `agent.access.listen_failed` record. Nothing is published once `Shutdown` closed access. A restore that runs after the GM's «Включить», «Выключить», or «Новый ключ», or while access runs, does nothing: the GM's choice is newer than the stored one. A failure gives `FAILED` and never fails startup (FR-009, FR-060). A restore of access left off publishes the stored revision and key hint even when the secure store cannot say whether the key exists, so the panel shows «Новый ключ» and the GM's first command is not refused as stale. A key missing from the secure store gives `FAILED` with `KEY_MISSING` and saves the preference off. A first enable that fails deletes the key it created and saves the preference off again, because a restart cannot honor «on» without a key; when that save fails, the result reports `INTERNAL`. When the secure store refuses the deletion (locked again, or a prompt denied), the key stays stored, so the failed result shows its connection command once, as «Новый ключ» does when its restart fails, and the preference stays on: no stored key is one whose command was never shown, and a restart or the next «Включить» uses the key the GM was given. When the first «Включить» cannot even read whether a key exists (the store is locked) and no key is known to exist, the preference is saved off too, so a restart with a readable store does not report `KEY_MISSING`.
- **Revision**: `AgentAccessSnapshot.revision` advances on each state, connection-count, or confirmation-count change. Events are throttled to one per second for last-request updates only.

### ListenStream (a «connection»)

| Field | Meaning |
|---|---|
| `stream_id` | A random 64-bit value, logged as hex. |
| `opened_at` | The open time. |
| `client_info` | The self-reported `{name, version}` from `_meta`, used for display only. |
| `generation` | The key generation it authenticated under. |

At most `max_connections` (4) streams exist at once. All are closed on disable, key replacement, and shutdown.

## Runtime: confirmations

### PendingConfirmation

| Field | Type | Rule |
|---|---|---|
| `id` | string | `c_` + 26 base32 characters. |
| `tool`, `arguments_digest` | string | SHA-256 of the canonical ProtoJSON arguments. |
| `action` | prepared closure | Calls App under the guard. It is never serialized. |
| `description` | `agent.v1.ConfirmationDescription` | Russian effect lines (FR-034). |
| `guard` | DependencyGuard | Defined below. |
| `path` | enum | `dialog_task`, `overseer_card`, or `dialog_mrtr` (research R5). |
| `task_id` | string | Set on the task paths. |
| `input_key` | string | `confirm-<n>`. It is unique for the task's lifetime and never reused. |
| `created_at`, `expires_at` | time | `expires_at = created_at + 10 min`. |
| `last_polled_at` | time | For `dialog_task` only. A gap of 60 s means withdrawal (FR-037). |
| `generation` | uint64 | The key generation. |
| `outcome` | `ConfirmationOutcome` | Starts unset. It is terminal once set. |

```text
PENDING ──GM confirm──▶ APPLYING ──guard ok + App ok──────▶ CONFIRMED (applied=true)
   │                        ├──guard fails / App stale──▶ STALE (applied=false)
   │                        ├──App validation rejects──▶ CONFIRMED (applied=false, error REJECTED)
   │                        └──App call fails or panics──▶ CONFIRMED (applied=false, error INTERNAL)
   ├──GM decline / dialog decline|cancel──▶ DECLINED
   ├──10 min──▶ EXPIRED
   └──guard fails on a state change │ disable │ key replaced │ shutdown │ 60 s without a poll (dialog_task)
        └──▶ WITHDRAWN
```

- Exactly one terminal outcome exists. Answers after it are ignored, and the stored outcome is returned (FR-036).
- An App validation rejection after a confirm is reported as `applied=false` with `error.code = REJECTED` and `confirmation = CONFIRMED`. The GM approved, and the application refused.
- An App call that fails internally after a confirm, even by panicking, is reported as `applied=false` with `error.code = INTERNAL` and `confirmation = CONFIRMED`; the failure's text reaches neither Claude nor the log. The confirmation still ends, so its task completes and later answers get that outcome.
- Settling is just as safe from the moment an answer, the expiry, a poll gap, a withdrawal, or a published state wins the confirmation. A panic before its outcome is recorded, in the guard, the result of an outcome that applied nothing, or another part of the result, ends it with the outcome known so far (`CONFIRMED` or `STALE` for a confirm, otherwise `DECLINED`, `EXPIRED`, or `WITHDRAWN`), `applied` as known, and `error.code = INTERNAL` without the panic's text. A guard that panics on a published state or a file re-check counts as failed, so it withdraws the confirmation that way. A panic after the outcome is recorded, such as a failing card refresh, loses only that step. A panic that still reaches the state delivery, an expiry or re-check timer, or a poll gap is logged as an internal failure (`failure: internal`) and never ends the application.
- `overseer_card` confirmations appear in `AgentConfirmationsEvent` and as a system notification (feature 028).
- A `STALE` or `WITHDRAWN` result is built from one snapshot, so its payload and revisions describe one moment. A withdrawal caused by a guard failure carries the `STALE` refusal (current revision and changed items) in `outcome.error`; the call is still not an error.

### DependencyGuard

```text
DependencyGuard {
  kind:        AUTHORING | GROUPS | FACILITY | SCENE | REQUEST | BROADCAST | ROSTER | SESSIONS | COMMAND_STATE | HACK | FILE
  expect:      captured values (see table)
  check(snapshot) -> ok | stale
  appRevision(snapshot) -> the revision argument the App call needs at apply time
}
```

| Kind | Captured | Check | App revision at apply |
|---|---|---|---|
| AUTHORING | `authoring_revision` | equal | `expected_authoring_revision` = captured |
| GROUPS | the open document, `session_revision` | both equal | document and session = captured; coordination = current (≤3 retries on coordination-only staleness) |
| FACILITY | the open document, `facility_revision` | both equal | document and `expected_facility_revision` = captured |
| SCENE | the open document, `session_revision`, `facility_revision` | all equal | all captured |
| REQUEST | `request_id`, `broadcast_id` | the request is still pending | — |
| BROADCAST | `broadcast_id` or none, `active_terminal_id`; for `start_broadcast` also the session's document and the player configuration's file and load status; for `activate_terminal` and `clear_terminal` also the players' «НАЗАД» return route, which they drop, and, when the confirmation names no unfinished hack (with or without `on_existing_progress`), whether the change leaves the active terminal's hack unfinished (it does not when asked) | equal | — |
| SESSIONS | the logical session IDs involved, their `connected`, `character_id`, and `fallback_name`, and the controller; for `assign_character` and `move_character` also the character's holder (none when free), from either side of the claim; for `rename_logical_session` also whether another logical session goes by the new name (none when asked) | equal | — |
| ROSTER | the loaded player configuration's file and `roster_digest` (SHA-256 of sorted `{id, name, int, perk}`) | both equal | coordination = current (≤3 retries) |
| COMMAND_STATE | the open document, `terminal_id`, `command_id`, and the presence of its state | all equal | document = captured |
| HACK | `active_terminal_id`, `puzzle_id`, the puzzle's stage (in progress, solved, or locked out) | equal | terminal, puzzle, and stage = captured |
| FILE | the target file's existence and size+mtime | equal | — |

The open document is the session service's activation of it (`ActiveSession.Activation`, runtime-only): it changes whenever a document becomes active, even the same file again, and never on an edit, a save, or play. GROUPS, FACILITY, SCENE, and COMMAND_STATE compare it because their state repeats across documents: the session revision restarts with every opened document, and the facility revision and the command states are stored in the file, so two copies of one session share them. An authored edit or a player action on the same document leaves a FACILITY or COMMAND_STATE guard valid (FR-029). Results report the open document as `revisions.document`. The device, fault, scene, and group requests and `write_handout_pack` take it back as an optional `based_on_document`, and the pack also takes an optional `based_on_authoring_revision`: when given and the open session is another, the call is refused as `STALE` before asking, so the guard captures the document Claude read, not merely the one open when the call arrives. Without them, the pack's AUTHORING guard captures the open document with the authoring revision its session check covered, so the GM confirms an overwrite for the session the pack renders.

Guards are evaluated:
- on a fresh snapshot right after the confirmation is registered, where a failure withdraws it: a state published between the check before asking and the registration found no waiting confirmation;
- on every published `session-state` and `coordination-state`, and on every `hack-state` that changes the puzzle's stage, which a player's guess publishes without a `coordination-state` (state observer, research R9), where a failure withdraws the confirmation;
- once more right before the App call, where a failure gives `STALE`;
- for GROUPS, FACILITY, SCENE, and COMMAND_STATE, by App itself under the lock every document opens under: the App call carries the captured document, and App refuses it as stale when another document opened after the last check, for example from an Overseer file dialog that held the lock meanwhile;
- for HACK, by the coordinator under its commit lock: the App call carries the active terminal, the puzzle, and its stage the last check passed on, and the coordinator refuses the call when the GM showed another terminal or the puzzle was replaced, solved, or locked out after that check;
- for ROSTER, by the coordinator under its commit lock: the App call carries the coordination revision of the snapshot the last check passed on, and opening or clearing a player configuration commits a new revision, so the coordinator refuses the call when another configuration opened after that check.

ROSTER compares the configuration's file as well as the digest because two configurations can hold the same roster: a deletion confirmed for one must never apply to another the GM opened meanwhile (FR-036).

The BROADCAST guard of `stop_broadcast`, `activate_terminal`, and `clear_terminal` does not hold the player request waiting for the GM. Each of them cancels whatever request waits when the GM confirms, and a request the controller sends or the GM decides changes neither the broadcast nor the terminal the players see, so it leaves the confirmation valid (FR-029). Their confirmations name the request waiting when Claude asks and say that a request still waiting when the GM confirms is cancelled (FR-034).

## Runtime: long operations

### LongOperation (MCP task)

| Field | Type | Rule |
|---|---|---|
| `task_id` | string | `t_` + 26 base32 characters (128-bit). |
| `kind` | enum | `EVENT_WAIT`, `CONFIRMATION`, or `SESSION_CHECK`. |
| `status` | enum | `working`, `input_required`, `completed`, `failed`, or `cancelled`. |
| `status_message` | string | Russian. |
| `input_requests` | map | At most one key, for confirmations on the dialog path. |
| `result` | `CallToolResult` | Set when completed. |
| `error` | `{code, message}` | Set when failed (internal errors only). |
| `created_at`, `last_updated_at` | time | RFC 3339 on the wire. |
| `ttl_ms` | int64 | See research R11. |
| `poll_interval_ms` | int64 | 1000 or 2000. |
| `last_polled_at` | time | For `EVENT_WAIT` only. 60 s without `tasks/get` ends the wait as cancelled (FR-039). |
| `generation` | uint64 | The key generation. |

```text
working ──▶ input_required ──tasks/update──▶ working ──▶ completed
   │              │                                      ▲
   │              └──────── outcome (declined/expired/withdrawn) ──┘
   ├──tasks/cancel──▶ cancelled
   ├──60 s without tasks/get (EVENT_WAIT only)──▶ cancelled
   ├──disable │ key replaced │ shutdown──▶ cancelled, then cleared
   └──internal error──▶ failed
```

- **Terminal states**: `completed`, `failed`, and `cancelled`. Results are kept until `created_at + ttl_ms`.
- **Store cap**: 4 096 entries, enough for a live game that waits for events every few seconds for an hour. A finished entry is never evicted before its retention ends: entries leave the store only when they expire. A store full of entries that are running or still within their retention refuses a new one with `OPERATION_LIMIT`.
- **Lifetime**: On disable, key replacement, and shutdown, running entries end as cancelled, and then the whole store is cleared. Any later `tasks/get` gets `-32602` (FR-007).

### PlayerActionHistory (one broadcast)

| Field | Type | Source |
|---|---|---|
| `broadcast_id` | string | From the coordination snapshot at `broadcast.start`. |
| `entries` | ring of `HistoryEntry`, cap 10 000 | `App.recordAuditEvents` fan-out. |
| `next_sequence` | uint64 | Starts at 1 for each broadcast. |
| `truncated_before` | uint64 | Set after the first eviction. |

A history cursor is a broadcast and a sequence: sequences restart at 1 in each broadcast, so `after_sequence` counts only in the broadcast `broadcast_id` names. `wait_for_game_event` continues a cursor read in another broadcast, or a wait's cursor given while none runs, from the first entry, and `list_player_actions` answers a cursor of another broadcast with an empty page whose cursor starts there, so a cursor of an ended broadcast never hides the next broadcast's actions. An `after_sequence` above 0 without `broadcast_id` is refused with `INVALID_ARGUMENT`: the server cannot tell which broadcast such a sequence belongs to, and counting it in the running broadcast would hide that broadcast's first actions, while ignoring it would return the same page forever. Sequence 0, the first entry, needs no broadcast. `PlayerActionPage` and `GameEventResult` return the cursor to pass next as `broadcast_id` and `next_after_sequence`; after `BROADCAST_ENDED` it names the ended broadcast. Every wait result carries at most one page of 200 entries and sets `more` when further entries already follow it, so the next wait with the returned cursor ends at once with them; a `BROADCAST_ENDED` result is paged the same way, which keeps it within the client's result budget however long the broadcast ran, but what its `more` leaves is gone with the history (see below). A wait whose event and limit arrive together returns the event.

**Ending a broadcast (FR-030a).** The history clears completely when the broadcast ends, and nothing of it is ever saved. Every wait running at that moment ends first with `BROADCAST_ENDED` and the ended broadcast's entries after its own cursor, in one page of at most 200 with `more` as for any event; each wait reads by its own cursor, so two waits never take one another's entries. Then the entries go, and `get_situation`, `list_player_actions`, and the next broadcast see none of them.

Only a one-time, content-free end notice stays in memory: the ended broadcast's ID (the history keeps it anyway to drop that broadcast's late events), its newest sequence, and the newest sequence a result had handed to Claude (the end of a page or of a wait's actions, or the cursor a wait counts after). It is kept when Claude has not been told about the end in full: no wait ran at the end, or a wait's page left `more`.
- The next `wait_for_game_event` that names the ended broadcast in `broadcast_id` (with an `after_sequence`) ends at once with `BROADCAST_ENDED`, no actions, `more` false, and `undelivered_actions`: how many actions follow both the newest sequence handed to Claude and its own `after_sequence`. Those actions are lost; the count only tells Claude so. The notice then goes, so the end is reported once, and a cursor of the ended broadcast counts in the running one from its first entry, as before.
- `list_player_actions` naming a broadcast that is not running returns no actions and says in `message` that it ended; its `broadcast_id` and `next_after_sequence` point at the first entry of the running broadcast. It leaves the notice to the next wait.
- The end of the next broadcast replaces the notice, so at most one is held.

Claude's readers share the notice and the newest handed-out sequence: actions one client was given count as delivered to Claude.

`HistoryEntry` holds `sequence`, `occurred_at`, `kind`, `logical_session_id`, `character_id`, `terminal_id`, `node_id` (command or entry), `request_id`, `outcome`, `reason`, and `puzzle_id`. It holds safe identifiers only. `character_id` is the character the logical session held when the coordinator committed the event (`controlservice.AuditEvent.CharacterID`, stamped in the commit: the holder after the commit or, for a release, before it), so a later release, move, or reassignment never changes who an entry names. Display names, including the character's, are resolved from the current snapshot when `PlayerAction` is built, and never at append time.

Audit events map to `PlayerActionKind` as follows:

| Audit event (`controlservice.AuditEvent.Name`, `Mode`) | `PlayerActionKind` |
|---|---|
| `player.connected` | CONNECTED |
| `player.disconnected` | DISCONNECTED |
| `player.role_changed` | ROLE_CHANGED |
| `player.action.outcome`, mode `navigation-enter` or `navigation-back` | NAVIGATED, with the action's committed outcome |
| `player.action.outcome`, mode `navigation-entry` | ENTRY_OPENED, with the action's committed outcome |
| `player.action.outcome` with outcome `fault-blocked`, mode `navigation-entry` or `navigation-command` (an entry or command a fault's capability block refuses) | FACILITY_REFUSED, reason `fault-blocked`. The same request's `command.request_outcome` (`invalid`) that follows it is not recorded. A blocked hack guess or pattern (mode `hack-guess` or `hack-pattern`) is not recorded from this event: its `hack.guess` or `hack.pattern` event (outcome `rejected`) is its one entry. |
| `command.request_received` and `command.request_outcome` for a non-transition mode | COMMAND_REQUESTED |
| `command.decision` for a non-transition mode | COMMAND_DECIDED |
| `command.*`, mode `terminal-transition` | TERMINAL_NAVIGATION_REQUESTED or TERMINAL_NAVIGATION_DECIDED |
| A published state that gains a «НАЗАД» return request (`PendingTerminalNavigation` with direction `return`), which the coordinator does not audit as `command.*` | TERMINAL_NAVIGATION_REQUESTED under the request ID the GM decides, for the controller at the terminal it leaves. When a later state no longer holds it: TERMINAL_NAVIGATION_DECIDED with outcome `succeeded` (the players are on its target, the «НАЗАД» route lost only its last point, and the facility revision is the same), `failed` with the navigation notice's reason (still on its source, with a notice for it), `declined` (still on its source, without a notice, with the same «НАЗАД» route and facility revision, as a GM rejection leaves them), or `superseded` (any other end, such as a facility replacement, the GM showing the source again, or the GM showing the target by hand on a longer route). |
| `hack.started` | HACK_STARTED |
| `hack.guess` and `hack.pattern` | HACK_GUESS |
| `hack.succeeded` | HACK_SOLVED |
| `hack.failed` | HACK_LOCKED_OUT |
| `facility.request_received` | FACILITY_REQUEST |
| `facility.failure`, and `facility.decision` with a decline outcome | FACILITY_REFUSED |
| `player.action.outcome` with modes `presentation-*` or `select-character`, `hack.interrupted`, `hack.reset` | OTHER (select-character, hack) or not recorded (`presentation-*`, which is non-semantic telemetry). `player.action.request` is never recorded: its outcome is always `received`. |
| `facility.overseer_transition`, `facility.force`, `facility.fault`, `facility.reset` | not recorded. These are Overseer or Claude actions, and they reach `wait_for_game_event` as FACILITY_CHANGED through the state observer. |

`GameEventKind` matching:
- **DECISION_NEEDED**: a published coordination state gains a pending command execution, a terminal navigation, or a switch that was not present before.
- **PLAYER_ACTION**: any history append.
- **CONTROLLER_CHANGED**: `active_controller_session_id` differs.
- **PLAYER_CONNECTION**: CONNECTED or DISCONNECTED.
- **FACILITY_CHANGED**: the facility revision advanced.
- **BROADCAST_ENDED**: the broadcast ID was cleared.

## Changed runtime types

| Type | Change |
|---|---|
| `domain.FacilityChange` | `Actor FacilityChangeActor` (`overseer` or `agent`), runtime-only. The `control` feed builders take the actor. |
| `App.SessionStateEvent` | `AuthoringChange *AuthoringChangeAttribution {Actor, Label, PreviousAuthoringRevision, AuthoringRevision}`. It is set only for agent saves. |
| `App` internal helpers | `saveAuthoring(ctx, payload, actor, label)`, `playFacility(…, actor)`, and the path-based session and player-configuration commands (research R10). `desktopService` passes the Overseer actor, so its behavior is unchanged. |
| `App.CheckSession` | New exported method. It runs `domain.CheckSession` on the canonical session and player configuration, and returns the report with the checked revision. The desktop method «ПРОВЕРИТЬ СЕССИЮ» and the agent's `check_session` both call it (research R14). |

## Session check findings

`domain.CheckSession(session domain.Session, cfg *domain.PlayerConfig, cfgResolved bool) []SessionFinding` is pure. Only `App.CheckSession` calls it. It sorts findings by kind, then terminal, node, device, condition, and character IDs. It reports each finding once (FR-047).

| Kind | Severity | Definition |
|---|---|---|
| VALIDATION | problem | Each issue the existing session and facility validation reports for the canonical session. |
| UNRECOVERABLE_BLOCK | problem | A diagnostic condition with a `CapabilityBlockEffect` (a `DiagnosticPathEffect` only shows a node and blocks nothing) and no `DiagnosticRecoveryReference` that resolves: one that names an existing recovery transition or recovery program, or the Overseer's private action (`privateOverseerAction: true`), which the Overseer always offers. |
| GROUP_MEMBERSHIP | problem | A terminal in no group or in more than one group. |
| PLAYER_CONFIG_MISSING | problem | `playerConfig` is empty or did not resolve when it was loaded. |
| CHARACTER_FIELD | problem | A roster entry with an empty name, intelligence outside `1..10`, or a duplicate ID. |
| UNREACHED_STATE | note | A device state other than the initial one that no chain of authored transitions reaches from the initial state. |
| UNUSED_TRANSITION | note | A transition that no command `FacilityActionConfig`, recovery program, or recovery reference runs. |
| EMPTY_CONTENT | note | A folder without children (other than the root), an entry whose blocks are all empty, or a command with empty result text and no other action. |

The unmodified demo sessions produce zero problems (SC-010). Notes are allowed.

## Embedded catalogues

- **Playbook manifest**: `[]Skill{name, uri, frontmatter, files []{uri, digest, size}}`, computed once from `embed.FS`. See [contracts/playbooks.md](contracts/playbooks.md).
- **Tool catalogue**: `[]Tool{name, title, description, request, result descriptors, annotations, meta, confirmation rule, guard kind, long-op}`. It is static per version, and its derived JSON Schemas are pinned by golden files. See [contracts/agent-tools.md](contracts/agent-tools.md).
