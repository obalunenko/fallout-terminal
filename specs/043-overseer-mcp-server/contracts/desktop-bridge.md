# Contract: Desktop Bridge, Events, and Persisted Settings

**Feature**: [043](../spec.md) | **Decisions**: [research.md](../research.md) R3, R4, R5, R12

The Wails bridge stays one narrow `desktopService` (Principle I). Each new structured payload has a protobuf message and an explicit adapter in `app_contract.go`, just as the public-access payloads do. Native Go structs with JSON tags cross Wails, and protobuf bytes and ProtoJSON never do.

`scripts/wails-bindings-check.sh` changes in two places:
- the exact method count goes from **46 to 52**: 50 after US1, 51 after US4, and 52 after US7;
- the exact event count goes from **7 to 9**: 8 after US1, and 9 after US4.

Its forbidden-name list is unchanged.

## New desktop methods

| Method | Payload → Result | Bridge proto (`fallout.terminal.agentaccess.v1`, new file `agentaccess/v1/agent_access.proto`) | Behavior |
|---|---|---|---|
| `GetAgentAccess()` | none → `AgentAccessSnapshot` | `GetAgentAccessRequest` → `AgentAccessSnapshot` | Read-only status. |
| `EnableAgentAccess(payload)` | `AgentAccessCommandPayload{ExpectedRevision}` → `AgentAccessCommandResult` | `AgentAccessCommandRequest` → `AgentAccessCommandResult` | Saves the preference. On first enable it generates and stores the key, and returns `connection_command` **once**. Then it starts the listener. A secure-store or bind failure leaves access off with a safe `error_category`. When the first enable fails, it deletes the new key and saves the preference off again, so a restart shows access off instead of `KEY_MISSING`; a failed save gives `INTERNAL`. When the store refuses the deletion, the failed result carries the stored key's `connection_command` once and the preference stays on, so no stored key's command goes unshown. |
| `DisableAgentAccess(payload)` | same → same | same | Saves the preference off, stops the listener, closes streams, withdraws confirmations, and clears the long-operation store. The key stays stored. |
| `ReplaceAgentAccessKey(payload)` | same → same | same | The frontend asks for confirmation first. It replaces the key in the secure store, swaps the in-memory hash at once, closes streams, clears tasks and confirmations, and returns the new `connection_command` once, preceded by the `remove` line. |
| `DecideAgentConfirmation(payload)` | `AgentConfirmationDecisionPayload{ConfirmationID, Decision confirm\|decline}` → `AgentConfirmationDecisionResult` | `DecideAgentConfirmationRequest` → `DecideAgentConfirmationResult` | Resolves an Overseer-card confirmation. An unknown or already-ended ID returns `ok:false` with the existing outcome. |
| `CheckSession()` | none → `SessionCheckResult` | `RunSessionCheckRequest` → `RunSessionCheckResult` | Runs `App.CheckSession` for «ПРОВЕРИТЬ СЕССИЮ». It returns the same report as the agent's `check_session`, or `ok:false` when no session is open. Read-only. |

## Protobuf messages (`agent_access.proto`)

These messages live in their own package, `fallout.terminal.agentaccess.v1`. `agent.v1` imports `private.v1`, so a `private.v1` file that imported `agent.v1` would form a package cycle, which Buf (`PACKAGE_NO_IMPORT_CYCLE`) and Go both refuse. The separate package also keeps the secret-bearing `connection_command` out of the tool contract.

```proto
message GetAgentAccessRequest {}

enum AgentAccessState {
  AGENT_ACCESS_STATE_UNSPECIFIED = 0;
  AGENT_ACCESS_STATE_OFF = 1;
  AGENT_ACCESS_STATE_WAITING = 2;    // «Ожидает подключения»
  AGENT_ACCESS_STATE_CONNECTED = 3;  // «Подключено: N»
  AGENT_ACCESS_STATE_FAILED = 4;     // off because of error_category
}

enum AgentAccessErrorCategory {
  AGENT_ACCESS_ERROR_CATEGORY_UNSPECIFIED = 0;
  AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE = 1;
  AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED = 2;
  AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED = 3;
  AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_UNAVAILABLE = 4;
  AGENT_ACCESS_ERROR_CATEGORY_CONFLICT = 5;        // stale expected_revision
  AGENT_ACCESS_ERROR_CATEGORY_INTERNAL = 6;
  AGENT_ACCESS_ERROR_CATEGORY_KEY_MISSING = 7;     // a restored «on» found no stored key
}

message AgentAccessSnapshot {
  AgentAccessState state = 1;
  AgentAccessErrorCategory error_category = 2;
  string address = 3;                  // http://127.0.0.1:3691/mcp
  bool key_present = 4;
  uint32 open_connections = 5;
  optional int64 last_request_unix_ms = 6;
  optional string last_client = 7;     // self-reported clientInfo name and version
  uint64 revision = 8;
  uint32 waiting_confirmations = 9;
}

message AgentAccessCommandRequest { uint64 expected_revision = 1; }

message AgentAccessCommandResult {
  bool ok = 1;
  AgentAccessErrorCategory error_category = 2;
  AgentAccessSnapshot snapshot = 3;
  // Present exactly once: on first enable and after key replacement.
  optional string connection_command = 4;
}

message AgentConfirmationCard {
  string confirmation_id = 1;
  fallout.terminal.agent.v1.ConfirmationDescription description = 2;
  int64 created_unix_ms = 3;
}

message AgentConfirmationsEvent {
  repeated AgentConfirmationCard cards = 1;   // Overseer-card path only
  uint64 revision = 2;
}

enum AgentConfirmationDecision {
  AGENT_CONFIRMATION_DECISION_UNSPECIFIED = 0;
  AGENT_CONFIRMATION_DECISION_CONFIRM = 1;
  AGENT_CONFIRMATION_DECISION_DECLINE = 2;
}

message DecideAgentConfirmationRequest {
  string confirmation_id = 1;
  AgentConfirmationDecision decision = 2;
}

message DecideAgentConfirmationResult {
  bool ok = 1;
  fallout.terminal.agent.v1.ConfirmationOutcome outcome = 2;
}

// Named Run… so they do not collide with fallout.terminal.agent.v1.CheckSessionRequest
// in adapters that import both packages.
message RunSessionCheckRequest {}

message RunSessionCheckResult {
  bool ok = 1;                                        // false when no session is open
  fallout.terminal.agent.v1.SessionCheckReport report = 2;
}
```

`connection_command` is the one secret-bearing field. It follows the one-time-result rule of Secret and Credential Governance:
- it is never emitted in an event or stored in frontend state;
- it is shown in a read-only field with «Скопировать команду»;
- it is cleared when the panel closes;
- it is covered by `task secret-leak:check` fixtures.

## New named events

| Event | Payload | Emitted when |
|---|---|---|
| `agent-access-status` | `AgentAccessSnapshot` | the state, connection count, last request (throttled to once per second), or waiting-confirmation count changes |
| `agent-confirmations` | `AgentConfirmationsEvent` | an Overseer-card confirmation is created or ends |

`approvalNotificationService` also observes `agent-confirmations`. It shows one system notification per card, with the ID `fallout-terminal.agent-confirmation:<launchID>:<confirmationID>`, the body capped at 512 runes, and APPROVE/REJECT actions mapped to `DecideAgentConfirmation`. That is the feature 028 behavior for player requests.

## Changed existing contracts

| Contract | Change | Compatibility |
|---|---|---|
| `fallout.terminal.private.v1.FacilityChange` | adds `FacilityChangeActor actor = 12` (`UNSPECIFIED`, `OVERSEER`, `AGENT`) | Additive. `UNSPECIFIED` reads as the Overseer. Breaking check passes. |
| `fallout.terminal.private.v1.SessionStateEvent` (runtime.proto) | adds `optional AuthoringChangeAttribution authoring_change = N` with `{FacilityChangeActor actor; string label; uint64 previous_authoring_revision; uint64 authoring_revision}` | Additive. It is absent for Overseer saves and live changes. |
| `fallout.terminal.private.v1.SessionStateEvent` (runtime.proto) | adds `optional SessionDocumentChange document_change = 4` with `{bool opened; string file_path; uint64 authoring_revision}` | Additive. Set only after an agent path command (`open_session`, `create_session`, `open_player_config`, `create_player_config`) succeeds, so the Overseer window installs the new document as after its own open (FR-026). Absent for dialog flows. |
| `fallout.terminal.config.v1.ApplicationConfig` | adds `AgentServerConfig agent_server = N` with `{string address; uint32 max_connections; uint32 max_in_flight; uint32 max_body_bytes}` | Additive. Defaults are `127.0.0.1:3691`, 4, 32, and 4 MiB. |
| `fallout.terminal.config.v1` | new `AgentAccessPreferences {uint32 version; bool enabled_preference; bool key_present_hint; uint64 revision}` | New Application Support document. |

## Persisted settings

- **Preferences file**: `<Application Support>/agent-access.json`, version 1. Development profiles use `agent-access.dev.json`, so a development run never changes a packaged installation's preference (as the `.dev` credential service keeps their keys apart). It mirrors `public-access.json`:
  - strict decode with `DisallowUnknownFields`;
  - a corrupt file is quarantined to `agent-access.corrupt-<ts>.json`;
  - atomic writes: temp file, `0600`, fsync, rename, directory fsync.
- **Contents**: `enabled_preference` and `key_present_hint` only. `key_present_hint` is reconciled with secure-store presence at startup.
- **Key**: `<platform secure store>` service `com.vaulttec.fallout-terminal.agent-access` (`.dev` in development profiles), account `agent-access-key`. It is accessed only through a new `agentKeyStore` port with `Presence`, `Replace`, `Delete`, and `WithKey(func(key []byte) error)`, implemented by `internal/platform` next to `SecureCredentialStore`.
- **Failures**: a locked, denied, or unavailable store maps to the `SECRET_STORE_*` categories. A restored `enabled_preference` whose key is missing from the store saves the preference off and leaves the snapshot `FAILED` with `KEY_MISSING` (native `"failed"` and `"key_missing"`), so the panel names the problem instead of a plain «Выключен»; the next «Включить» creates a key and shows its command.

## Overseer UI contract (`frontend/overseer/src/`)

- **«ПОМОЩНИК CLAUDE» section**: Until a session opens, it sits on the start screen below the start actions, so the GM can turn access on before Claude opens or creates a session (FR-001, User Story 5 scenario 1), and a failure restoring access at launch shows there. Once the GM or Claude opens a session, the same section, with its state and focus, moves to the side panel below «ПУБЛИЧНЫЙ ДОСТУП». The access bindings and `agent-access-status` never need an open session.
  - **Status line**: «Выключен», «Ожидает подключения», or «Подключено: N», plus «Последний запрос: HH:MM:SS · <client>» and the address.
  - **Actions**: «Включить» or «Выключить», and «Новый ключ», which confirms first. Focus stays in the section after an action pressed from the keyboard: the one-time command dialog returns it when it closes; otherwise it returns to the pressed control or, when the action hid that control, to the one that took its place («Включить» and «Выключить» replace each other).
  - **Disclosure**: «Claude получит содержимое открытой сессии, player-config и ход игры. Секреты Смотрителя, записанные там, тоже попадут в сервис Claude. Команда подключения содержит ключ: Claude Code сохранит его в своих настройках.»
  - **One-time command field**: shown with «Скопировать команду».
  - **Error text**: one sentence per `error_category`.
- **«Claude просит подтвердить» cards**: They are listed next to the waiting player requests. Each card shows the title, the effect lines, a countdown to `expires_at`, «Подтвердить», and «Отклонить». A decision calls `DecideAgentConfirmation`, and the card disappears when the next `agent-confirmations` event arrives.
- **«ПРОВЕРИТЬ СЕССИЮ»**: a button in the session area. It calls `CheckSession` and shows the report:
  - the checked revision;
  - problems first, then notes;
  - each finding with its Russian kind name and its item, linked to the matching editor where one exists.

  The report is replaced on the next check and cleared when another session opens.
- **Device change feed**: For `actor = AGENT`, entries render «Claude» where the Overseer renders «Смотритель».
- **Agent-opened document**: On `session-state` with `document_change.opened`, the Overseer installs the new session as after its own open: it closes open document dialogs, clears undo, redo and held edits, clears the «ПРОВЕРИТЬ СЕССИЮ» report, and updates the player-config hint. Without `opened`, it applies the linked player configuration as its own player-config result. A newly opened document continues the authoring revision of the previous one (runtime-only), so a save sent for the old document is refused as stale.
- **Undo history**: On `session-state` with `authoring_change.actor = AGENT` and `previous_authoring_revision == authoring.revision`, the Overseer pushes `{label: "CLAUDE: " + label, before: lastSaved, after: session}` and adopts the new authoring revision, even while its own save is in flight: that save was sent against the same revision, so the server refuses it as stale and its edits go to the existing held-edit path («ПРИМЕНИТЬ СНОВА»). When the result of the Overseer's own change, a stale save refusal or a refused group change, installed Claude's steps before their events arrived, the Overseer remembers the revision and the session it held before that result, and the ones the result installed. It keeps the events whose `previous_authoring_revision` and `authoring_revision` lie between those revisions, and once they lead from one to the other it adds one entry per step in revision order: the first with the held session as `before`, each next with the previous step's session, the last with the installed session as `after`, so one «ОТМЕНИТЬ» removes only Claude's last step. Such a range waits for its events also after the Overseer's own later saves, or a later refusal that installs further steps with a range of its own, have moved the authoring revision on. Undo entries stay in the order of the authoring revisions their steps brought: Claude's entries go below the entry of a save the Overseer made before their events arrived, so «ОТМЕНИТЬ» takes back that newer save first, then Claude's steps one at a time. The steps drop only the redo entries the Overseer held when the result installed them; a redo entry the Overseer's own later undo left stays. Claude's player-configuration link, which a path command announces with `document_change` and no `authoring_change`, counts as a step from `document_change.authoring_revision` − 1 to that revision when both lie in the range and no kept event already follows that revision: it forms no entry, as the Overseer's own link does not, and its session is the `before` of the step after it. The Overseer's saves and group changes take turns, so such a range never holds the Overseer's own change, and the result of its own save never marks its own unapplied input stale: a group change is sent once the saves queued or in flight before it have their results, and a save made while a group change is on its way waits for that change's result, then goes against the revision it brought, or to the held-edit path when that result brought another action's step. Otherwise, when the revisions differ, the Overseer installs the step with no undo entry. A step that changes only terminal groups (Claude's group replacement) forms no entry either, and shows at once, also while a save is in flight: the Overseer's own group changes form none, because «ОТМЕНИТЬ» saves authored content and a save keeps the server's groups, so such an entry would undo nothing.
- **Edits another action overtakes** (Edge Case: the GM edits the same item while Claude's edit arrives): a form, a facility dialog, the «КОМАНДА ДЛЯ ТЕКСТОВОГО БЛОКА» dialog (its block and the command that changes the block), a character-editor row, the group rename dialog, or the inline terminal rename whose item another action changed after the GM started editing it refuses the next save before any request, keeps what the GM entered, shows the other action's values in the fields the GM did not change, and says «СЕССИЯ ИЗМЕНИЛАСЬ ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА» («ПРОФИЛЬ ИГРОКА ИЗМЕНИЛСЯ ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА» in the character editor); the following save applies the input. That holds whether the change arrives in Claude's event or in the result of the Overseer's own save or group change that already carries Claude's step. Character-editor input and the inline terminal rename survive list re-renders until they are saved or their item goes away. A facility dialog or the «КОМАНДА ДЛЯ ТЕКСТОВОГО БЛОКА» dialog whose item another action deleted refuses every save with «ЭЛЕМЕНТ УДАЛЁН ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА; ЧТОБЫ ВЕРНУТЬ ЕГО, ЗАКРОЙТЕ ОКНО И ОТМЕНИТЕ УДАЛЕНИЕ» and never recreates the item. The group rename dialog of a group another action removed refuses every save, and an inline rename of a terminal another action deleted ends, with «ЭЛЕМЕНТ УДАЛЁН ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА» alone: the rename has no window to close, and a group change forms no undo entry. A rename the GM left unchanged shows the other action's name after the refusal, so the next save keeps it. The «ПЕРЕМЕСТИТЬ В ДРУГУЮ ГРУППУ» draft refuses «ПРОСМОТРЕТЬ ИЗМЕНЕНИЯ» the same way: every time with that reason alone while another action has removed its terminal or the group it moves out of, and once when another action moved the terminal, after which the draft offers the destinations the groups allow now. While the terminal stays in that group, the draft's destinations follow the groups as another action changes them: the GM's choice stays while it is offered, under the new name of a destination another action renamed; when another action removed the chosen group, or left the terminal alone in that group under «НОВАЯ ОДИНОЧНАЯ ГРУППА», the choice empties, and a «ПРОСМОТРЕТЬ ИЗМЕНЕНИЯ» pressed before the GM picks again is refused once, with «ЭЛЕМЕНТ УДАЛЁН ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА» alone for a removed group and the stale reason otherwise, so the GM picks again from the destinations offered. A destination the GM picks from them is reviewed at once, as the GM chose it from the groups as they are now. The «ИСПРАВЛЕНИЕ ССЫЛОК» dialog, whose review counts the references «ИСПРАВИТЬ И УДАЛИТЬ» re-points, refuses «ИСПРАВИТЬ И УДАЛИТЬ» or «УДАЛИТЬ» once when another action changed the device, its references, or the chosen replacement after the review, and reviews the deletion again, so the next press applies the newer review; while the device stays deleted, every press is refused as in the other facility dialogs. Its first review covers the authoring revision the window holds: a dependency report requested before the window's authoring revision moved, as when Claude's step reaches the window before the report, is requested again before the dialog opens.
