# Contract: Agent Tool Catalogue

**Feature**: [043](../spec.md) | **Payloads**: [agent-v1.proto](agent-v1.proto) | **Transport**: [mcp-endpoint.md](mcp-endpoint.md)

This catalogue is the closed set of tools the server lists. `tools/list` returns them in this order, which is deterministic. It is the same for every client and never changes during a run.

Tool descriptions are Russian and at most 1 500 characters each, well under Claude Code's 4 096-character cap. Every description names the confirmation rule that applies.

`App.X` means the existing `*App` method that the desktop service forwards to (research R7). The agent calls App directly, so it uses the same locks, validation, publication, persistence, and logging as the Overseer. «New App» marks the only App additions; R10 and R12 describe them.

## Catalogue

| # | Tool | Arguments → result | Overseer counterpart | Annotations | Confirmation | Dependency guard | Long op |
|---|---|---|---|---|---|---|---|
| 1 | `get_status` | `GetStatusRequest` → `StatusResult` | `App.GetRuntimeStatus`, and the redacted public-access state `GetPublicAccess` returns, read without waiting for a public-access command that holds its lock across the secure store or the tunnel connect | readOnly, idempotent | never | — | no |
| 2 | `get_session_overview` | `GetSessionOverviewRequest` → `SessionOverview` | the canonical session snapshot plus validation, as the Overseer tree shows it, with every identifier later calls address (FR-015: menu nodes, blocks, devices, states, transitions, bindings, conditions, recovery paths, programs) but no authored texts; the coordination roster for the characters; and `App.CheckSession` for the check results | readOnly, idempotent | never | — | no |
| 3 | `get_terminal` | `GetTerminalRequest` → `TerminalDetail` | the same snapshot, one terminal | readOnly, idempotent | never | — | no |
| 4 | `get_facility` | `GetFacilityRequest` → `FacilityDetail` | the same snapshot, the facility | readOnly, idempotent | never | — | no |
| 5 | `preview_terminal` | `PreviewTerminalRequest` → `PreviewTerminalResult` | `App.DescribePresentation`, `App.PreviewFacility` | readOnly, idempotent | never | the authoring and facility revisions are passed through; a variant without them reads those of the current view, so both views and the reported `revisions` describe one read (`STALE` when the session kept changing during it) | no |
| 6 | `inspect_dependencies` | `InspectDependenciesRequest` → `InspectDependenciesResult` | `App.InspectFacilityDependencies` | readOnly, idempotent | never | the current revisions are passed, and the result reports them (`STALE` when another document opened during the read) | no |
| 7 | `get_situation` | `GetSituationRequest` → `GameSituation` | `App.GetRuntimeStatus` (coordination and hacking state), the live navigation state, and the history | readOnly | never | — | no |
| 8 | `list_player_actions` | `ListPlayerActionsRequest` → `PlayerActionPage` | the player activity the Overseer sees live (coordination state, device change feed) and in its retained log (`OpenLogLocation`). It is read-only, comes from the same `App.recordAuditEvents` trail, and adds no authority | readOnly, idempotent | never | — | no |
| 9 | `list_characters` | `ListCharactersRequest` → `CharacterList` | the coordination roster and logical sessions | readOnly, idempotent | never | — | no |
| 10 | `wait_for_game_event` | `WaitForGameEventRequest` → `GameEventResult` | the Overseer's live `coordination-state` and `session-state` events and its waiting-decision list. It delivers the same published state to Claude, is read-only, and adds no authority | readOnly | never | — | **yes**; without tasks, synchronous for ≤50 s |
| 11 | `check_session` | `CheckSessionRequest` → `SessionCheckReport` | new `App.CheckSession`, shared with the Overseer's «ПРОВЕРИТЬ СЕССИЮ» (desktop method `CheckSession`) | readOnly, idempotent | never | it reports the revision it checked | **yes**; without tasks, synchronous |
| 12 | `apply_authoring_changes` | `ApplyAuthoringChangesRequest` → `AuthoringChangeResult` | `App.SaveAuthoring` on a candidate built from the canonical session | destructive | rules A, D | `expected_authoring_revision = based_on_authoring_revision` | when confirmed |
| 13 | `replace_terminal_groups` | `ReplaceTerminalGroupsRequest` → `TerminalGroupsResult` | `App.ReplaceTerminalGroups` | destructive | rules B, D | the open document (`based_on_document`, when given, must name it, else `STALE` before asking) and the session revision are passed; the coordination revision is taken at apply time, with retry (R7) | when confirmed |
| 14 | `open_session` | `OpenSessionRequest` → `SessionFileResult` | new `App.OpenSessionAt` (the `OpenSession` flow without the dialog), which loads the player configuration the session links in the same locked command, so no Overseer command runs while the session is open without its roster; before asking, new `App.ReadSessionAt` decodes and verifies the file read-only as that flow does, so an invalid file is refused at once with the Overseer's message and never asked about (FR-026). When the coordinator refuses the opened session's facility, the opening is undone and the call is refused with `REJECTED`: the session that was open stays open with its facility and roster, and the Overseer window is told of no other document | destructive | rule F | `based_on_authoring_revision` must equal the current authoring revision (0 with no session open), else `STALE` with the current revision before asking; refused while a broadcast runs | when confirmed |
| 15 | `create_session` | `CreateSessionRequest` → `SessionFileResult` | new `App.CreateSessionAt` (the `NewSession` flow without the dialog) | destructive | rules F, G | `based_on_authoring_revision` as for `open_session`; refused while a broadcast runs | when confirmed |
| 16 | `open_player_config` | `OpenPlayerConfigRequest` → `PlayerConfigFileResult` | new `App.OpenPlayerConfigAt` (opens and links, like `OpenPlayerConfig`) | — | never (refused during a broadcast, as in the Overseer) | `based_on_authoring_revision` must equal the current authoring revision, else `STALE` with the current revision | no |
| 17 | `create_player_config` | `CreatePlayerConfigRequest` → `PlayerConfigFileResult` | new `App.CreatePlayerConfigAt` (the `NewPlayerConfig` flow without the dialog; it links a file on any volume, as the Overseer does, and only `write_handout_pack` needs the session's volume, FR-042) | destructive | rule G | `based_on_authoring_revision` must equal the current authoring revision, else `STALE` with the current revision before asking | when confirmed |
| 18 | `write_handout_pack` | `WriteHandoutPackRequest` → `HandoutPackResult` | `App.CheckSession`, then the Overseer's autosave of the open session at its own path, verified saved; then `runcard.Render` and an atomic run-card write (the Overseer-only document the File access clause permits). It never writes a session copy elsewhere. | destructive | rule G | the pack renders exactly the session revision `App.CheckSession` covered: the open document and its authoring revision must still be that session's while the GM decides (an AUTHORING guard on both joins the FILE guard, with or without `based_on_*`) and after the session's saves, else `STALE` with nothing written; `based_on_authoring_revision` and `based_on_document`, when given, must name that session too, also before asking; the result reports `revisions`; FILE guard on the run card | when confirmed |
| 19 | `perform_live_action` | `PerformLiveActionRequest` → `LiveActionResult` | see [Live actions](#live-actions) | destructive | rules C, D, E | per action | when confirmed |
| 20 | `change_character` | `ChangeCharacterRequest` → `ChangeCharacterResult` | `App.AddCharacter(CharacterCreatePayload)`, `App.UpdateCharacter(CharacterUpdatePayload)`, `App.DeleteCharacter(CharacterDeletePayload)` | destructive for delete | rule D (refused during a broadcast) | the loaded player configuration's file and the roster digest; the coordination revision is taken at apply time, with retry | when confirmed |

## Live actions

| `PerformLiveActionRequest.action` | App call and payload (in order) | Guard (FR-029) | Rule |
|---|---|---|---|
| `start_broadcast` | `StartBroadcast()` | no broadcast running, and a player configuration is loaded | E |
| `stop_broadcast` | `EndBroadcast()` | the same `broadcast_id` | C |
| `activate_terminal` | `RequestTerminalActivation(LiveTerminalPayload)` with the payload built from the canonical terminal; on `DECISION_REQUIRED`, `ResolveTerminalSwitch(TerminalSwitchDecisionPayload)` with `on_existing_progress` | the same `broadcast_id` and the same active terminal, and the same «НАЗАД» return route; without `on_existing_progress`, also no unfinished hack left behind | C |
| `clear_terminal` | `RequestTerminalClear()`, then `ResolveTerminalSwitch(TerminalSwitchDecisionPayload)` when asked | the same as above | C |
| `decide_player_request` | `ResolveCommandExecution(CommandExecutionDecisionPayload)` or `ResolveTerminalNavigation(TerminalNavigationDecisionPayload)`, by `request_id` | the request is still pending with that ID | C |
| `run_device_transition` | `ApplyFacilityDeviceTransition(FacilityDeviceTransitionPayload)` (actor agent) | the same open document, and `expected_facility_revision = based_on_facility_revision` | C |
| `force_device_state` | `ForceFacilityDeviceState(FacilityDeviceForcePayload)` (actor agent) | the same | C |
| `set_fault_active` | `SetFacilityConditionActive(FacilityConditionActivePayload)` (actor agent) | the same | C |
| `reset_device` | `ResetFacilityDevice(FacilityDeviceResetPayload)` (actor agent) | the same | D (always) |
| `reset_scene` | `ResetScene(SceneResetPayload)` | the same open document and its session and facility revisions | D (always) |
| `reset_command_state` | `ResetCommandState(ResetCommandStatePayload)` | the same open document, and the command's state is unchanged | D (always) |
| `reset_failed_hack` | `ResetFailedHack(LiveTerminalPayload)` with the payload built from the canonical terminal, bound to the captured active terminal, `PuzzleID`, and stage | the active terminal, `PuzzleID`, and the puzzle's stage | D (always) |
| `force_hack_success` | `ForceHackSuccess()`, bound to the captured active terminal, `PuzzleID`, and stage | the active terminal, `PuzzleID`, and the puzzle's stage | C |
| `set_controller` | `SetActiveController(sessionID string)` | the same controller, and the controller and the target session keep their connection, character, and name | C |
| `assign_character` | `AssignCharacter(AssignmentPayload)` | the same controller, the session keeps its connection, character, and name, and the character its holder (none) | C |
| `release_character` | `ReleaseCharacter(sessionID string)` | the same controller, and the session keeps its connection, character, and name | C |
| `move_character` | `MoveCharacter(MoveCharacterPayload)` | the same controller, the destination and the character's holder keep their connection, character, and name, and the character its holder | C |
| `rename_logical_session` | `RenameLogicalSession(LogicalSessionRenamePayload)` | the same controller, the session keeps its connection, character, and name, and no other session goes by the new name | C |

An action that the App does not accept outside a broadcast is refused with `NO_BROADCAST`, so the App's own preconditions stay authoritative.

Showing or clearing a terminal cancels the player request waiting for the GM when the GM confirms and drops the route the players' «НАЗАД» returns along, as the coordinator does even when it then asks about an unfinished hack; ending the broadcast cancels the request too. Their confirmations name the request waiting when Claude asks, a command request by its command and a «НАЗАД» return by the terminal it returns to, for example «Запрос игрока „Открыть гермодверь“: ждёт решения → отменён» or «Возврат «НАЗАД» к терминалу „Пульт“: ждёт решения → отменён», and the GM's own terminal change waiting for the decision about an unfinished hack, for example «Смена терминала на „Пульт“: ждёт решения о взломе → отменена». They always add «Запрос игрока, который будет ждать решения в момент подтверждения: отменится». Their guards do not hold the request: a request the controller sends, or one the GM decides, while the confirmation waits changes neither the broadcast nor the terminal the players see, so it leaves the confirmation valid (FR-029), and confirming cancels whatever request then waits, as the confirmation says. `decide_player_request` names a return the same way, for example «Одобрить возврат «НАЗАД» к терминалу „Пульт“». The terminal changes also name the route, for example «Возврат «НАЗАД»: к терминалу „Пульт“ → нет», and their guards hold it.

While the active terminal's hack is unfinished, an activation of another terminal or a clear without `on_existing_progress` is refused at once with `REJECTED`, asking to repeat it with `PROGRESS_CHOICE_PRESERVE` or `PROGRESS_CHOICE_DISCARD`: nothing is asked and nothing changes, because the coordinator would cancel the waiting request and drop the route in the commit that asks about the hack, which such a call can only cancel. One asked without a choice holds, in its guard, that it leaves no unfinished hack behind, so a new puzzle on the active terminal withdraws it. Should App still ask about the hack, the switch is cancelled and the refusal reports what the change dropped rather than that nothing changed.

The hacking actions check the stage `get_situation` reports before asking (step 1 of the order below), which is the active terminal's hacking state the Overseer's «ВЗЛОМ УСПЕШЕН» and «НОВАЯ ГОЛОВОЛОМКА» follow, also when no player holds a character: `reset_failed_hack` needs the named terminal to be the one the players see, with a locked-out hack, and `force_hack_success` an active terminal whose hack is in progress. Otherwise the call is refused at once, with `NO_BROADCAST` when no broadcast runs and `INVALID_ARGUMENT` naming the stage that holds, and the confirmation describes only that stage, for example «Взлом терминала „Пульт“: идёт → успешен». It names no attempt count: a player's guess spends an attempt without withdrawing the confirmation, so a count could be untrue by the time the GM confirms. When the GM confirms, the App call carries the active terminal, the puzzle, and its stage the action was decided on, and the coordinator refuses it as `STALE`, in the commit that would act, once the players see another terminal or puzzle or the puzzle reached another stage, so a hacking action never reaches a puzzle other than the one the GM confirmed.

The player and character actions apply the coordinator's own preconditions to the call's snapshot before asking (step 1 of the order below), through the same side-effect-free checks the coordinator applies when it commits the change, in its order: `set_controller` needs a player who holds a character and is connected, `assign_character` a player without a character and a character nobody holds, `release_character` a player who holds a character, and `move_character` a destination player without a character. Otherwise the call is refused at once, with `NO_BROADCAST` when no broadcast runs, whatever the IDs, and `INVALID_ARGUMENT` naming the player or character, so the GM is never asked to confirm a change App then refuses. `rename_logical_session` applies the coordinator's rename check the same way: a `fallback_name` over the player-name limit is refused with `LIMIT_EXCEEDED` naming it, and one another player goes by with `INVALID_ARGUMENT` naming that player. A `set_controller` for the player who already controls changes nothing, so it is refused at once too, with `INVALID_ARGUMENT` naming that player as the controller, and so is a `rename_logical_session` to the name the player already goes by, naming the player as already having it. The guard of `rename_logical_session` holds that no other player goes by the new name, so a player who joins with it as the next fallback name, or another client's rename to it, withdraws the confirmation, while a rename of a third player to another name leaves it valid.

Their confirmations name, besides the character, every change of control the coordinator makes with it, in the words of `set_controller`: releasing or moving the controller's character ends control without handing it to anyone («Управляющий: „Нора“ → нет»); the first character of a connected player becomes control when nobody controls («Управляющий: нет → „Гость“»); and a player who gets a character without control becomes an observer («„Гость“ станет наблюдателем»). The guards of `assign_character` and `move_character` hold the character's holder as well, so a player who picks the character, or another client's confirmed change that gives it to someone, withdraws the confirmation: a move never takes the character from a player the GM did not see.

The device, fault, scene, and command-state guards, like the guard of `replace_terminal_groups`, also hold the open document (data-model.md § DependencyGuard): two copies of one session share the facility revision and the command states, and their session revisions restart alike, so an action decided on one copy is withdrawn, or refused as `STALE`, once the other is open. App checks the document again under its own lock.

Every result's `revisions.document` names the open document. The device, fault, and scene actions and `replace_terminal_groups` take it back as an optional `based_on_document`: when given and another document is open, the call is refused as `STALE` at once, before asking, so an action is bound to the document Claude read rather than to the one open when the call arrives. Without it, the action binds to the document open when the call arrives.

## Confirmation rules

Rules A–H implement FR-033. A call needs confirmation when any applicable rule is true. Otherwise it applies at once and `outcome.confirmation = NOT_REQUIRED`.

| Rule | Applies to | When it needs confirmation |
|---|---|---|
| A | `apply_authoring_changes` | A broadcast is running, and the step changes the active terminal's player view (R8). |
| B | `replace_terminal_groups` | A broadcast is running. Groups shape the same-group navigation the controller can request. |
| C | live actions marked C | A broadcast is running. Device actions with no broadcast running apply at once, as on the play card. |
| D | any deletion: `delete_*` changes; a `put_*` change that drops part of an item (device states or transitions, a fault's effects or recovery paths, a recovery program's steps, an entry's text blocks, a node's state-dependent name or text variants, a node's visibility or availability rule, a command's transition assignments, recovery program, terminal transition, or entry-content change, a folder's children with `replace_children`; a part that names another target, block, or setting is dropped and replaced, while a rule that names another device state is changed, not dropped); a `replace_terminal_groups` set that leaves out a current group; `change_character.delete`; `reset_*` | Always. |
| E | `start_broadcast` | Always. |
| F | `open_session`, `create_session` | A session is open and would be replaced. These are refused outright while a broadcast runs. |
| G | `create_session`, `create_player_config`, `write_handout_pack` | A target file exists: the new session or player configuration, or the run card. The confirmation names the existing file. |
| H | `change_character.update` | Never asks. App refuses every roster change while a broadcast runs, and the Overseer disables its character editor then, so `change_character` refuses with `BROADCAST_RUNNING` before asking (parity, found in US8). The rule is kept here so FR-033's text can be amended. |

**Order of a confirmed call**:
1. Validate the arguments and dependencies. Invalid input is refused at once and never asks.
2. Build the effects, as Russian lines with display names and «до → после» states.
3. Create the pending confirmation and choose its path (research R5).
4. When `CONFIRMED`, re-check the guard. On failure the outcome is `STALE`.
5. Call App, and record the outcome.

**Description format**: The first line is the action headline, for example «Одобрить запрос „Открыть гермодверь“». Each effect follows on its own line, for example «Гермодверь Убежища 76: Заперта → Открыта». A trailing line says «Подтверждение действует до 21:42».

## Results and errors

- Every result carries `ActionOutcome` (when the tool changes state) and `Revisions`.
- `isError` is `true` only when nothing was applied because of an error:
  - `STALE`;
  - `REJECTED`, which is App validation;
  - `INVALID_ARGUMENT`, `NOT_FOUND`, `NO_SESSION`, `NO_BROADCAST`, or `BROADCAST_RUNNING`;
  - `PATH_NOT_ALLOWED` or `NO_RELATIVE_LINK`;
  - `LIMIT_EXCEEDED`, `OPERATION_LIMIT`, or `PERSISTENCE_FAILED`;
  - `NO_PLAYER_CONFIG`;
  - `CONFIRMATION_UNSUPPORTED` or `INTERNAL`.
- `DECLINED`, `EXPIRED`, and `WITHDRAWN` are GM outcomes. They come with `isError: false` and `applied: false`. A change the GM confirmed whose App call has not applied when access stops («Выключить», key replacement, or shutdown) ends `WITHDRAWN`: the App refuses it once it holds the Overseer's command lock (FR-007).
- A state-changing call that waits for the Overseer's command lock applies nothing once its request ends, whether the client cancels it or access stops: the App refuses it once it holds the lock, and the call gets no tool result, as a synchronous event wait whose request ends gets none (FR-007).
- A result that applied nothing, `STALE` or `WITHDRAWN`, is built from one snapshot: its payload (the situation, the current groups or roster) and its `revisions` describe the same moment. A `WITHDRAWN` caused by a change of the state the action depends on also carries that change in `outcome.error` (code `STALE`, the current revision, and the changed items in `issues`), while `isError` stays `false`.
- Validation issues keep the Overseer's wording and targets (FR-017). They come from the same `domain.FacilityIssue` and validation messages, mapped to `ValidationIssue`.

## Size limits (FR-022)

| Limit | Value |
|---|---|
| Request body | 4 MiB |
| Changes per step | at most 500 |
| Step label | at most 80 runes |
| Player name (`rename_logical_session` `fallback_name`, limit `fallbackName`) | at most 80 runes |
| Run card header | at most 16 KiB |
| Run card notes | at most 64 KiB in total |
| `page_size` | at most 200 |
| `timeout_seconds` | at most 3 600 |

Domain caps apply unchanged: `MaxTerminals`, `MaxNodes`, `MaxNodeDepth`, the facility's item counts (`facility`), and the ID (`id`), name, intro, and body byte limits. A step that exceeds any of them is refused whole with `LIMIT_EXCEEDED` and `error.limit` naming it. So is a `create_session` or `create_player_config` whose `name` exceeds the name limit, and a `rename_logical_session` whose `fallback_name` exceeds the player-name limit, before the GM is asked.

Results stay under Claude Code's default 25 000-token budget for typical sessions. `get_terminal` and `get_facility` declare `_meta["anthropic/maxResultSizeChars"] = 200000` for large terminals.
