# Validation: Overseer MCP Server for Claude

**Feature**: [spec.md](spec.md) | **Journeys**: [quickstart.md](quickstart.md)

This file records the evidence for the quickstart journeys and success criteria. A check that was not run is marked `NOT RUN` with its reason, and is never claimed as passed. Automated evidence is named by test and command so it can be re-run.

## J1 — Connect

**Scope**: User Story 1, SC-001, SC-006, SC-007 ([quickstart.md](quickstart.md) § J1).

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J1 steps 1–6 in `task dev` with a real Claude Code | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which writes the user's `~/.claude.json`; the implementing agent was not permitted to do either. |
| SC-001: time from «Включить» to the first `get_status` answer, and the number of Overseer actions | NOT RUN | Same reason: it is measured only in the real-client journey above. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS, Go 1.27.4, Node.js 26.13.0).

- **Composed listener admission (T035)**: `TestAgentAccessComposedListenerAdmitsOnlyKeyedLoopbackRequests` in `agent_access_http_test.go`. It starts the production composition (`net.Listen` on the configured loopback address, the real `mcp.Handler`, `agent.Service`, and the access controller), enables access, and takes the key from the one-time connection command. Over real TCP it proves:
  - `server/discover` with the key answers and names the server `fallout-terminal` (FR-011);
  - a request without a key and one with a wrong key get 401, a request with an `Origin` header gets 403, and a foreign `Host` gets 421 (FR-004, SC-007);
  - four listen streams open, a fifth gets 429, and the four stay open (FR-010);
  - the listener's address is loopback, and the port does not accept a connection on this computer's non-loopback address (FR-003).
- **Player server (T035)**: `TestServerNeverAnswersTheAgentEndpoint` in `internal/player/server_test.go` proves that `POST` and `GET /mcp` on the player server (the LAN address and, through the tunnel, the public link) never return an MCP response (FR-003, SC-007).
- **Access lifecycle (T034)**, `agent_access_test.go`, run with `-race`:
  - `TestAgentAccessFirstEnableReturnsTheConnectionCommandOnce`: the command appears once, the stored key works, and no event, snapshot, record, or preference holds the key (FR-005, SC-006).
  - `TestAgentAccessRestartWithThePreferenceOnRestoresTheSameKeyAndAddress` and `TestAgentAccessStartupReconcilesTheKeyPresentHint` (acceptance scenario 7, FR-008).
  - `TestAgentAccessDisableClosesStreamsWithdrawsConfirmationsAndClearsOperations`: streams close, a waiting confirmation is withdrawn, and old task handles are unknown after re-enabling (acceptance scenario 4, FR-007).
  - `TestAgentAccessReplaceKeyRefusesTheOldKeyAtOnce`: the old key gets 401 at once, and the command has the `remove` and `add` lines (acceptance scenario 5, FR-006).
  - `TestAgentAccessFailuresLeaveAccessOffWithTheirCategory`: locked, denied, cancelled, and unavailable stores and an address in use each give FAILED with their category (acceptance scenario 6, FR-009).
  - `TestAgentAccessShutdownWithAnOpenStreamAndARunningTaskEndsWithinTwoSeconds` (FR-007).
- **App wiring (T042)**: `TestAgentAccessFailureNeverFailsStartupAndKeepsThePlayerServerServing` in `app_test.go` proves a failed restore and a failed enable leave startup and the player server untouched (FR-009, FR-060).
- **Panel journey (T036)**: `tests/browser/agent-access.spec.mjs` proves «Выключен» with the disclosure, the one-time command with «Скопировать команду», its absence from the DOM, `localStorage`, and `sessionStorage` after the dialog closes (SC-006), «Подключено: N» with the last request, the confirmation before «Новый ключ», and one Russian sentence per error category.
- **Leak scan (T048)**: `task secret-leak:check` fails on any key-shaped `ftk_` value in the repository, including logs, events, bindings, and fixtures.

## J2 — Prepare content

**Scope**: User Story 2, SC-002, FR-015–FR-022, FR-034, FR-058, FR-059 ([quickstart.md](quickstart.md) § J2).

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J2 steps 1–3 in `task dev` with a real Claude Code | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which writes the user's `~/.claude.json`; the implementing agent was not permitted to do either. The automated journey below drives the same server-side path. |
| SC-002 measured with a real Claude Code request | NOT RUN | Same reason. The thresholds are checked by the automated journey below. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS, Go 1.27.4, Node.js 26.13.0).

- **J2 journey (T059)**: `TestAgentJ2PreparesContentInOneStep` in `agent_overseer_test.go`. It drives the real `agent.Service` with the tools `registerAgentTools` registers, the `agentOverseer` port, and an `*App` over production session, player configuration, live, and coordination services, on a copy of `sessions/demo.json` with no broadcast. It proves:
  - `get_session_overview` gives the revision a step is based on;
  - one `apply_authoring_changes` step adds «Терминал медотсека» with 12 menu items (a log folder with three entries, a folder of five patient cards, and two commands), the device «Аптечный шкаф» with two transitions («Заперт» ↔ «Открыт»), and commands that run them; it applies with confirmation `NOT_REQUIRED` and advances the authoring revision once (SC-002 thresholds, FR-018);
  - `App.CheckSession` then reports zero problems (SC-002);
  - the App publishes one `session-state` event attributed to the agent with the step label, which the Overseer records as one undo step (FR-058);
  - `preview_terminal` returns exactly the terminal `App.DescribePresentation` returns, the Overseer's «Предпросмотр» (FR-021);
  - a transition to a state that does not exist is refused as `REJECTED` with the Overseer's validation wording, and nothing is saved (J2 step 2, FR-017);
  - after the GM edits a node, a step from the older reading is refused as `STALE` with the current revision and exactly that node listed (J2 step 3, FR-019).
- **Pre-feature session (FR-059)**: `TestAgentStepOnAPreFeatureSessionSavesOnlyTheChangedItem` in `agent_overseer_test.go` applies a step to `internal/session/testdata/pre-agent-session.json` through the same composition and proves the written file differs from the original only in the edited entry and keeps every unknown field.
- **One «ОТМЕНИТЬ» removes the step (T052, T058)**: `tests/browser/agent-authoring.spec.mjs` proves the Overseer shows Claude's terminal and device without a reload, labels the undo button «ОТМЕНИТЬ: CLAUDE: Медотсек», removes the whole step with one press, holds a concurrent Overseer edit for «ПРИМЕНИТЬ СНОВА» instead of losing it, and shows a step it cannot attribute without an undo entry.
- **Tool behavior (T050, T051)**: `internal/agent/read_test.go` and `internal/agent/authoring_test.go`, run with `-race`, cover every `AuthoringChange` kind against the payload the Overseer would save, REJECTED and STALE refusals, the size limits, visible-now detection during a broadcast (rule A), confirmation of every deletion (rule D), and `replace_terminal_groups` with rule B and coordination-only retries.
- **Parity of the save (T056)**: `TestAgentAuthoringSaveIsTheOverseerSaveWithAnAttributedEvent` and `TestSaveAuthoringFromTheOverseerPublishesNoAttribution` in `app_test.go` prove an agent save makes the same coordinator request, result, and event order as an Overseer save, and that Overseer events carry no attribution.

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -race -run 'TestAgentJ2PreparesContentInOneStep|TestAgentStepOnAPreFeatureSessionSavesOnlyTheChangedItem' .
go test -race ./internal/agent/...
nvm use && npm test --prefix tests/browser -- agent-authoring.spec.mjs
```

Result: all pass.

## J3 — Watch the game

**Scope**: User Story 3, SC-004, FR-012, FR-030, FR-030a, FR-031, FR-032, FR-039 ([quickstart.md](quickstart.md) § J3).

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J3 steps 1–3 in `task dev` with a real Claude Code and a player browser | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which writes the user's `~/.claude.json`; the implementing agent was not permitted to do either. The automated journey below drives the same server-side path. |
| SC-004 measured end to end with a real Claude Code client | NOT RUN | Same reason. The automated measurement below covers the server side. A real client also waits up to one task poll interval (`pollIntervalMs` = 1000) before it reads the finished wait. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS, Go 1.27.4).

- **J3 journey and SC-004 (T066)**: `TestAgentJ3WatchesTheGame` in `agent_overseer_test.go`. It drives the real `agent.Service` with the tools `registerAgentTools` registers, bound to the `agentOverseer` as main binds it (published states through `OnState`, the audit trail through `OnActivity`), and an `*App` over production session, player configuration, live, and coordination services with `sessions/demo.json`. It proves:
  - after `StartBroadcast`, one player taking the first character, the activation of «Терминал смотрителя — Убежище 76», and the player entering «ПРОТОКОЛ ВЫХОДА», `get_situation` reports the active terminal and name, the menu path `["ПРОТОКОЛ ВЫХОДА"]` the player sees, the controller's session and character name from the Overseer's coordination state, no hacking stage, every device, and the player's actions in the history (J3 step 2);
  - 25 times, a `wait_for_game_event(DECISION_NEEDED)` task is started, the controller requests «Открыть выход и подать сигнал», and the wait ends with the pending request the GM sees, its confirmation text «Открыть гермодверь и включить сигнал последней эвакуации?», and its effects, including «Гермодверь Убежища 76: Заперта → Открыта» on approval and «Устройства не изменятся» on rejection; the GM then rejects it through `App.ResolveCommandExecution` (J3 step 3, FR-032);
  - a second wait cancelled with `tasks/cancel` ends cancelled, and no revision changes (J3 step 4);
  - `list_player_actions` holds all 25 requests and 25 decisions, named by the authored command.
- **SC-004 measurement**: the delay from the player's request (`DispatchPlayerAction`) to the moment the wait task reads `completed`, polled every millisecond, over 25 requests per run:

  | Run | p50 | p95 | max | SC-004 (p95 ≤ 2 s, max ≤ 5 s) |
  |---|---|---|---|---|
  | `go test`, run 1 | 1.27 ms | 1.56 ms | 1.68 ms | pass |
  | `go test`, run 2 | 1.23 ms | 1.45 ms | 1.50 ms | pass |
  | `go test`, run 3 | 1.24 ms | 1.61 ms | 1.64 ms | pass |
  | `go test -race`, run 1 | 1.55 ms | 1.81 ms | 1.91 ms | pass |
  | `go test -race`, run 2 | 1.55 ms | 1.91 ms | 1.92 ms | pass |
  | `go test -race`, run 3 | 1.55 ms | 1.87 ms | 2.56 ms | pass |

  The measured delay is the server side: the coordinator's commit, the state delivery to `OnState`, the match, and the situation with its effects. A real Claude Code client also waits up to one poll interval (1 s) before it reads the result; that client-side part is not measured here. The test asserts the SC-004 thresholds, so a server-side regression fails it.
- **What the players see, without the answer**: `TestAgentSituationShowsWhatThePlayersSeeWithoutTheHackingAnswer` in `agent_overseer_test.go` activates the hacking terminal «t_demo_hack_1» on the same composition and proves that `agentOverseer.PlayView` keeps only the hacking counters, that `get_situation` reports the stage IN_PROGRESS with the puzzle's ID, and that none of the candidate words the players see appears in the result (FR-012, FR-030).
- **Audit-trail feed (T063)**: `TestRecordAuditEventsPassesEveryEventToTheActivityObserver` and `TestActivityObserverSeesTheCoordinatorTrailInCommitOrder` in `app_test.go` prove the App passes every audit event with its commit revision, with or without a logger, never under `app.mu`, and in commit order through the production coordinator and router. `TestAgentActivityEventKeepsTheSafeIdentifiers` and `TestAgentOverseerForwardsActivityOnlyWhileBound` in `agent_overseer_test.go` cover the conversion to `agent.ActivityEvent` and delivery only between `bind` and `stop`. `TestNavigationRequestAuditNamesOnlyAnAuthoredNode` in `internal/control/service_test.go` proves a navigation names its folder or entry only when the active menu holds it.
- **Tool behavior (T060, T061)**, `internal/agent`, run with `-race` and driven by the fake clock with no real waits:
  - `history_test.go`: every row of the data-model audit-event table, sequences from 1 per broadcast, pages and `after_sequence`, the 10 000 cap with `truncated_before_sequence`, clearing on broadcast end and on the next broadcast's first event, an older state never ending a newer broadcast, and names resolved at read time;
  - `situation_test.go`: the situation against a fixture coordination state, the 50 latest actions, the hacking situation's fields, the start hint without a broadcast, and `DecisionEffects` for state-changing, ordinary, terminal-navigation, and terminal-switch decisions;
  - `wait_test.go`: each `GameEventKind` ends a wait, `after_sequence` with matches ends at once, the limit ends with «ничего не произошло» and the situation, `tasks/cancel`, 60 s without `tasks/get`, and disabling access each end it cancelled (the handle is unknown afterwards), the broadcast's end ends every wait, and a client without tasks waits at most 50 s and is cancelled by a disconnect.

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -count=1 -run TestAgentJ3WatchesTheGame -v .
go test -race -count=1 -run TestAgentJ3WatchesTheGame -v .
go test -race -run 'TestAgent|TestRecordAuditEvents|TestActivityObserver|TestRegisterAgentTools' .
go test -race ./internal/agent/... ./internal/control/
```

Result: all pass.

## J4 — Live play

**Scope**: User Story 4, SC-003, FR-028, FR-029, FR-033–FR-038, FR-058 ([quickstart.md](quickstart.md) § J4).

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J4 steps 1–4 and 6 in `task dev` with a real Claude Code dialog | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which writes the user's `~/.claude.json`; the implementing agent was not permitted to do either. The automated evidence below drives the same server-side paths. |
| J4 step 5 with a client without dialogs (`CLAUDE_CODE_DISABLE_MCP_TASK_BACKGROUND=1` and a declining Elicitation hook) and the system notification | NOT RUN | Same reason; it also needs a change to the user's Claude Code configuration (the hook). The card path, its event, the notification, and `DecideAgentConfirmation` are covered below. |
| SC-003 measured with a real Claude Code client | NOT RUN | Same reason. Every live action and every always-confirmed action is checked below against confirm, decline, expiry, withdrawal, and a stale state. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS 27.0.1, Go 1.27.4, Node.js 26.13.0).

- **J4 step 5 on the server (T080)**: `TestAgentJ4ConfirmsADeviceActionOnTheOverseerCard` in `agent_overseer_test.go`. It drives the real `agent.Service` with the tools `registerAgentTools` registers, the `agentOverseer` port, the root `agentCardSink`, and an `*App` over production session, player configuration, live, and coordination services with `sessions/demo.json`, during a broadcast with a controller on «Терминал смотрителя — Убежище 76». A client with long operations and no dialogs asks `perform_live_action run_device_transition` for «Сигнал эвакуации». It proves:
  - the call returns a task in status `working` with «Ожидает подтверждения мастера в Overseer», and nothing applies yet;
  - the App emits `agent-confirmations` with one card titled «Claude просит подтвердить» whose lines are «Выполнить переход «Подать сигнал эвакуации» устройства «Сигнал эвакуации»» and «Сигнал эвакуации: Тишина → Эвакуация», and the panel's waiting count goes 1 → 0;
  - `App.DecideAgentConfirmation(confirm)` returns `{ok: true, outcome: "confirmed"}`, the facility revision advances exactly once, the device is in «Эвакуация», the newest feed entry carries `actor = agent`, the card ends in the next event, and the task completes applied with `CONFIRMED`;
  - a second «Подтвердить» returns `ok: false` with the stored outcome and changes nothing.
- **Overseer decisions withdraw Claude's (T069)**, `agent_overseer_test.go`, run with `-race` (also `-count=15`):
  - `TestAgentLiveOverseerDecisionWithdrawsClaudesConfirmation`: the GM approves the controller's «Открыть выход и подать сигнал» in the Overseer while Claude's approval of the same request waits on a card; the request applies once, the card disappears, and a late «Подтвердить» reports `WITHDRAWN` (Scenario 4.4, FR-037, J4 step 4);
  - `TestAgentLiveOverseerAndClaudeRacingOnOneRequestApplyOnce`: 20 rounds of the Overseer's rejection racing Claude's confirmed rejection of the same request on separate goroutines; in every round exactly one decision applies, Claude's ends `WITHDRAWN`, `STALE`, or `CONFIRMED` without applying when the Overseer won, and the feed gets exactly one declined entry per device;
  - `TestAgentLiveDeviceActionSurvivesControllerNavigation`: the controller navigates four times while Claude's device action waits; the card stays, «Подтвердить» applies it once, and the feed names the agent (FR-029, J4 step 3).
- **Every live action (T067)**, `internal/agent/live_test.go`, run with `-race`, over all 18 actions of contracts/agent-tools.md § Live actions:
  - `TestPerformLiveActionCallsTheOverseerMethodAfterConfirm`: after «Подтвердить» each action makes exactly the port call of the Overseer's App method with the Overseer's payload, and reports `CONFIRMED`, applied, and the situation after the call (FR-028, SC-003);
  - `TestPerformLiveActionDeclinedOrExpiredAppliesNothing`: «Отклонить» ends `DECLINED` without an error and the 10-minute expiry ends `EXPIRED`; nothing reaches App (SC-003, J4 step 2);
  - `TestPerformLiveActionConfirmationRules`: during a broadcast every action asks (rule C); without one the device, roster, broadcast, and terminal actions apply at once with `NOT_REQUIRED`, the resets ask (rule D), starting the broadcast asks (rule E), and deciding a request or resetting a failed hack is refused with `NO_BROADCAST`;
  - `TestPerformLiveActionGuardsGoStaleOnlyOnTheirOwnState`: each guard has the kind of the contract table, holds after navigation, hacking moves, and unrelated changes, and goes stale only on its own state (FR-029);
  - `TestPerformLiveActionNavigationKeepsAPendingDeviceActionValid` and `TestPerformLiveActionStaleOrWithdrawnChangesNothing`: navigation leaves a device action valid, a facility change withdraws it, an Overseer decision withdraws a request decision, a state changed before «Подтвердить» ends `STALE`, an App stale refusal ends `STALE`, and an App rejection after the GM confirmed ends `CONFIRMED` with `applied = false` and the Overseer's message;
  - `TestPerformLiveActionActivateTerminalResolvesTheProgressDecision`: on `DECISION_REQUIRED` the switch is resolved with `on_existing_progress` (preserve or discard), and without one it is cancelled and refused;
  - `TestPerformLiveActionRefusedByAppOutsideABroadcastIsNoBroadcast`: App stays authoritative, and an action it refuses for want of a broadcast reports `NO_BROADCAST` with App's reason;
  - `TestPerformLiveActionDescribesEveryEffectInRussian`: one confirmation per request, with display names and «до → после» lines, and the request's `DecisionEffects` for player requests (FR-034);
  - `TestPerformLiveActionRefusesInvalidInputWithoutAsking` and `TestPerformLiveActionLogsSafeTargets`.
- **Claude as the feed author (T068, T072, T073)**: `TestCloneFacilityChangesKeepsTheActor` and `TestFacilityChangeJSONUsesContractVariantKeys` in `internal/domain/facility_test.go`; `TestFacilityChangeBuildersRecordTheActor` in `internal/control/feed_test.go`, `TestFacilityPlayChangeRecordsItsActor` in `internal/control/facility_test.go`, and `TestResetSceneRecordsItsActor` in `internal/control/scene_test.go`; `TestAppFacilityPlayHelpersPassTheirActor` and `TestResetSceneHelperPassesItsActor` in `app_test.go` (the agent's request differs from the Overseer's only in its actor, with the same result, calls, and events); `TestCoordinationStateRoundTripKeepsEveryFacilityChangeVariantAndReason` in `app_contract_test.go` (FR-058).
- **The card path (T070, T071, T076, T077, T078)**:
  - `TestAgentCardSinkPublishesTheCardsAndTheWaitingCount` and `TestAgentAccessDisableEndsTheOverseerCards` in `agent_access_test.go`; `TestDesktopServiceDecideAgentConfirmationForwardsToTheAgent` in `desktop_service_test.go`; `TestAgentConfirmationContractsRouteThroughTheBridgeProtos` and `TestDesktopServiceInventoryAndNativeEventsAreExactlyAllowlisted` (51 methods, 9 events) in `app_contract_test.go`;
  - `TestAgentConfirmationNotificationsFollowTheCards`, `TestAgentConfirmationNotificationBodyIsCappedAt512Runes`, `TestAgentConfirmationNotificationActionsDecideTheCard`, `TestAgentConfirmationNotificationIgnoresUnknownAndForeignResponses`, `TestAgentConfirmationNotificationsLiveBesidePlayerRequests`, and `TestAgentConfirmationNotificationsWaitForAuthorizationAndEndAtShutdown` in `approval_notifications_test.go` (also `-count=30`): one notification per card with the ID `fallout-terminal.agent-confirmation:<launchID>:<confirmationID>`, a body of at most 512 runes, and APPROVE/REJECT mapped to `DecideAgentConfirmation`;
  - `tests/browser/agent-confirmation.spec.mjs`: the «Claude просит подтвердить» card with its lines and a running countdown, «Подтвердить» and «Отклонить» calling `DecideAgentConfirmation`, the card leaving on the next event, an expired card without a decision, and «Claude» as the device feed author for `actor = agent`; `tests/browser/desktop-api.spec.mjs` covers the facade's card normalization, revision order, decision allowlist, and feed actor.
- **Bindings**: `task bindings:check` reports 51 desktop methods and nine named events.

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -race ./internal/agent/... ./internal/control/... ./internal/domain/...
go test -race -count=1 .
go test -race -count=15 -run 'TestAgentLive|TestAgentJ4' .
go test -race -count=30 -run 'TestAgentConfirmationNotification|TestApprovalNotification' .
go test -count=1 .
task bindings:check
nvm use && task frontend:build
nvm use && npm test --prefix tests/browser -- agent-confirmation.spec.mjs desktop-api.spec.mjs \
  facility-play-feed.spec.mjs facility-play-transitions.spec.mjs facility-play-force.spec.mjs \
  facility-play-faults.spec.mjs facility-player-state.spec.mjs agent-access.spec.mjs agent-authoring.spec.mjs
```

Result: all pass (Playwright: 71 passed).

## J5 — Handout pack

**Scope**: User Story 5, SC-005, FR-014, FR-023–FR-027, FR-033, FR-040–FR-045 ([quickstart.md](quickstart.md) § J5).

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J5 steps 1–3 in `task dev` with a real Claude Code client | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which changes the user's Claude Code configuration (`~/.claude.json`); the implementing agent was not permitted to do either. The automated evidence below drives the same server-side paths on the real file system. |
| J5 step 4 with the player configuration on a real second volume (a USB drive or a `/Volumes` disk image) | NOT RUN | It needs a second mounted volume. The cross-volume `NO_RELATIVE_LINK` refusal is covered by unit tests with a faked device ID (below). |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS 27.0.1, Go 1.27.4).

- **J5 on the server (T089)**: `TestAgentJ5WritesTheHandoutPack` in `agent_overseer_test.go`. It drives the real `agent.Service` with the tools `registerAgentTools` registers, the `agentOverseer` port, and an `*App` over production session, player-configuration, live, and coordination services on the real file system in a temporary folder laid out as quickstart J5 (`campaign/groups/g1/characters/players.json`, `preparation/session-07/handouts/`), with the bundle and Application Support folders protected. It proves:
  - `create_session` at `…/handouts/terminal-medbay.json` with no session open applies at once (`NOT_REQUIRED`), and `open_player_config` links `../../../characters/players.json` with its four characters;
  - after the J2 content, a jamming fault, merged terminal groups, and a pair of terminal transitions, `write_handout_pack` with a front-matter header and two notes applies at once and reports exactly the session (kind `SESSION`, not rewritten) and the run card (kind `RUN_CARD`);
  - the session file bytes equal `domain.EncodeSession` of the canonical session, `players.json` is unchanged, and the folder holds only `players.json`, the session, and the run card: no session copy, no `players.json` copy, and no leftover temporary file;
  - the run card equals `runcard.Render` of the canonical session and lists every decision command, both terminal transitions with their way back, both device transitions, and the fault; the header and notes appear in the card and never in the session file;
  - `open_session` on the same file asks to replace the open session (rule F); after «Подтвердить» the session reopens unchanged, its file is untouched, the player configuration resolves from the session's folder, and `App.CheckSession` reports no problem;
  - repeating the pack asks to overwrite the run card and names it (rule G); «Отклонить» leaves the card byte for byte, and «Подтвердить» reports `overwritten`;
  - a session without a linked player configuration is refused with `REJECTED`, the `PLAYER_CONFIG_MISSING` problem is returned, and no run card is written.
- **Path flows (T081, T084, T085)**: in `internal/session/service_test.go`, `TestCreateAtMatchesTheNewSessionDialogFlow` and `TestOpenAtMatchesTheOpenSessionDialogFlow` give the same destination to the dialog flow and to `CreateAt`/`OpenAt` and compare the result, the activation, the written files, and the write calls (new and existing files, unclean, relative, and root paths, the bundled demo, other versions, malformed JSON, contract violations, missing files); invalid files leave the open session open. `TestCreateAtNamesTheSessionAndActivatesItAfterTheWrite`, `TestCreateAtWriteFailureLeavesTheOpenSessionOpen`, and `TestPathFlowsRefuseAfterCancellationAndShutdown` cover the rest. `TestWaitSavedReturnsOnceThePendingCommandStateSavesAreWritten` and `TestWaitSavedReturnsTheContextErrorWhenItEndsFirst` (both in `testing/synctest` bubbles) show `WaitSaved` returning only after a held command-state save reaches the file, and returning the context error at the deadline. In `internal/playerconfig/service_test.go`, `TestCreateAtMatchesTheNewPlayerConfigDialogFlow`, `TestOpenAtMatchesTheOpenPlayerConfigDialogFlow`, `TestCreateAtNamesTheEmptyPlayerConfig`, and `TestPlayerConfigPathFlowsRefuseACanceledContext` do the same for player configurations.
- **App path commands (T086)**, `app_test.go`: `TestAppPathCommandsMatchTheDialogCommands` runs each Overseer command and its path command on two Apps over production services and compares the result, the active session, the coordination state (facility and player configuration), the published events, and the files; `TestAppPathSessionCommandsResetTheFacilityAndPlayerConfig`; `TestAppPathCommandsKeepTheBroadcastRefusal` (during a broadcast no path command changes the session, the roster, or a file, and the player-configuration refusal equals the Overseer's); `TestAppPathCommandsWithoutPathServicesAreUnavailable`.
- **File tools (T082, T088)**, `internal/agent/files_test.go`:
  - `TestFileToolsRefusePathsOutsideTheRules`: every rule of research R10 (relative, unclean, wrong or upper-case extension, no file name, missing folder, a file as folder, a folder as file, the bundle, Application Support, a symlinked folder or file into them, a protected folder spelled in another case, over 4096 bytes, NUL) refuses with `PATH_NOT_ALLOWED` and a Russian reason before any App call;
  - `TestSessionFileToolsAskBeforeReplacingTheOpenSession`, `TestSessionReplacementIsWithdrawnWhenTheSessionOrBroadcastChanges`, `TestFileToolsAreRefusedDuringABroadcast`, `TestOpenSessionWithoutAnOpenSessionAppliesAtOnce`, and `TestCreateSessionOverAFileWhileASessionIsOpenNamesBoth` (rule F, `BROADCAST_RUNNING`);
  - `TestCreateFileToolsNameAnExistingFileAndADeclineWritesNothing` and `TestWriteHandoutPackOverAnExistingRunCardNamesItAndADeclineWritesNothing` (rule G: the confirmation names the file, a decline writes nothing, a file changed while asking ends `STALE`);
  - `TestWriteHandoutPackWritesOnlyTheRunCard`, `TestWriteHandoutPackWithoutARunCardOnlyChecksTheSession`, `TestWriteHandoutPackRefusesReportedProblemsAndWritesNothing` (a missing player configuration, an unrecoverable block, a validation problem; notes never block), `TestWriteHandoutPackVerifiesTheSessionIsSavedAtItsOwnPath` (a file that differs from the canonical session, an autosave that misses the 2 s bound, another session opened meanwhile, a failed card write), `TestWriteHandoutPackChecksAgainAfterTheGMConfirms`, and `TestWriteHandoutPackConfirmedAfterTheSessionClosedIsRefused`;
  - `TestSessionFileToolsReportAppRefusalsAsTheOverseerDoes`, `TestPlayerConfigToolsLinkTheFileToTheOpenSession`, and `TestFileErrorMessagesMatchTheOverseer` (the session and player-configuration messages equal the Overseer's `OVERSEER_ERROR_MESSAGES`);
  - root port tests in `agent_overseer_test.go`: `TestAgentOverseerFileMethodsBeforeBind`, `TestAgentOverseerFileCommandsReportTheBroadcastRefusal`, `TestAgentOverseerSavedSessionReadsTheSessionFileAfterItsSaves`, and `TestAgentOverseerWriteRunCardIsAtomic`; `TestAgentFileRulesProtectTheBundleAndApplicationSupport` and `TestRegisterAgentToolsServesTheImplementedTools` in `main_test.go`.
- **Cross-volume `NO_RELATIVE_LINK`**: `TestWriteHandoutPackNeedsARelativeLinkOnOneVolume` (an absolute reference, a reference to another file, the player configuration on another volume, and a deleted player configuration) and `TestCreatePlayerConfigOnAnotherVolumeHasNoRelativeLink` fake the device ID through `PathRules`. The application compares the device IDs `os.Stat` reports (`internal/agent/volume_unix.go`), or the volume names off Unix.
- **Run card (T083, T087)**, `internal/agent/runcard/render_test.go` (98.9% statement coverage): `TestRenderMatchesTheGoldens` against `testdata/demo.md` (`sessions/demo.json` with a header and notes) and `testdata/unrecoverable.md` (the demo with a fault that blocks the ATLAS-76 commands and has no recovery); `TestRenderCoversEveryDecisionTransitionAndFault` (SC-005: 100% of decision commands, terminal transitions, device transitions, and faults, each in its own section); `TestRenderMarksExactlyTheUnrecoverableBlocksAsDeadEnds` (a fault is «нет — тупик» exactly when `domain.CheckSession` reports it as `UNRECOVERABLE_BLOCK`); `TestRenderIsDeterministic`, `TestRenderKeepsTheHeaderAndNotesVerbatimAndInOrder`, `TestRenderEscapesGeneratedNames`, `TestCharactersUseRussianPlurals`, and `TestRenderNamesDanglingReferencesByID`.
- **The window follows a session Claude opens or creates (FR-026)**: the defect was that every opened document restarted at authoring revision 1, so an Overseer window still holding the replaced session (also at revision 1) could save into the new file, and no event told the window about the new document. `TestAgentReplacedSessionRefusesTheOldWindowsSave` (`agent_overseer_test.go`, `open_session` and `create_session` through the `agentOverseer` port) failed before the fix and now proves a save based on the replaced session is refused `STALE_REVISION` and the new file stays byte for byte; `TestSaveAuthoringNeverLandsInAnotherDocument` and the reopen steps of `TestSaveAuthoringRevisionAdvancesOnlyOnAuthoredChange` (`internal/session/authoring_test.go`) prove a new document continues the authoring revisions of the one it replaces. `TestAgentFileCommandsAnnounceTheDocumentToTheOverseer` proves each path command publishes one `session-state` event with `documentChange` (`opened`, `filePath`, `authoringRevision`; a player-configuration link carries the session's new reference and revision) and the Overseer's dialog open publishes none; `TestSessionStateEventRoutesTheDocumentChange` and the descriptor coverage test cover the additive `SessionStateEvent.document_change` field; `TestAppPathCommandsMatchTheDialogCommands` now expects that one extra event. `tests/browser/agent-session-open.spec.mjs` (failing before the frontend change) proves an announced session replaces the window's document, file label, and terminals, closes a dialog working on the old document, clears «ОТМЕНИТЬ» and held edits, and that the GM's next edit saves into the new session; and that an Overseer save in flight when Claude opens a session never reaches it.

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -race -count=1 ./internal/agent/... ./internal/session/... ./internal/playerconfig/...
go test -race -count=1 .
go test -count=1 .
go vet ./...
go fix -diff ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/agent/ ./internal/agent/runcard/
task lint
```

Result: all pass; `go fix -diff` reports nothing, and golangci-lint reports 0 issues.

## J6 — Session check

**Scope**: User Story 7, SC-010, FR-046–FR-048 ([quickstart.md](quickstart.md) § J6). The `rehearse-session` playbook in step 1 belongs to User Story 6.

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J6 steps 1–3 in `task dev` with a real Claude Code client (`/fallout-terminal:rehearse-session` on the demo copy, again after seeding the blocking fault, then «ПРОВЕРИТЬ СЕССИЮ») | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which changes the user's Claude Code configuration (`~/.claude.json`); the implementing agent was not permitted to do either. The automated evidence below drives the same check through the real agent service and the desktop method. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS 27.0.1, Go 1.27.4, Node.js 26.13.0).

- **J6 on the server (T096)**: `TestAgentJ6ChecksTheSessionBeforePlay` in `agent_overseer_test.go`. It drives `check_session` through the real `agent.Service` with the tools `registerAgentTools` registers, the `agentOverseer` port, and an `*App` over production session, player-configuration, live, and coordination services, with the demo roster loaded. It proves:
  - on an unmodified copy of the demo the check reports zero problems (SC-010);
  - on the copy with a fault «Пульт заблокирован» that blocks the commands of `t_demo1` and has no recovery it reports exactly one problem: `UNRECOVERABLE_BLOCK` on `console-locked` and `t_demo1`;
  - the report names the session and authoring revisions of the open session, and a client with tasks gets a `SESSION_CHECK` task whose result equals the synchronous report;
  - the desktop `CheckSession` behind «ПРОВЕРИТЬ СЕССИЮ» returns the same report for the same revision.
- **Tool (T090, T092)**, `internal/agent/check_test.go`: a task for a client with tasks (2 s poll interval, 1 h TTL) and a synchronous call otherwise; the report names the revision the check read even when the session changes during the check; problems and notes stay separate; a cancel ends the task cancelled and drops a result that arrives later; the report equals the port's check; no open session is refused with `NO_SESSION`. `TestRegisterAgentToolsServesTheImplementedTools` (`main_test.go`) lists `check_session` among the served tools.
- **Bridge (T093, T094)**: `TestDesktopServiceCheckSessionIsTheAppCheck` (`desktop_service_test.go`); `TestSessionCheckResultRoutesThroughTheBridgeProto` (`app_contract_test.go`: the native result routes through `agentaccess.v1.RunSessionCheckResult` and carries the agent's report of the same check); the method inventories in `app_contract_test.go` and `tests/browser/desktop-api.spec.mjs` and `task bindings:check` report 52 methods and 9 events; `desktop-api.spec.mjs` › «the session check facade passes only allowlisted finding kinds and severities».
- **Overseer (T091, T095)**: `tests/browser/session-check.spec.mjs`, against the fixture's real `domain.CheckSession` with the demo roster loaded. On the demo with the J6 fault «ПРОВЕРИТЬ СЕССИЮ» shows «ПРОВЕРЕНА РЕВИЗИЯ СЕССИИ N», one problem «БЛОКИРОВКА БЕЗ ВОССТАНОВЛЕНИЯ» with the item «Неисправность «Пульт заблокирован» · терминал «Терминал смотрителя — Убежище 76»» before the fifteen notes («НЕДОСТИЖИМОЕ СОСТОЯНИЕ», «НЕИСПОЛЬЗУЕМЫЙ ПЕРЕХОД»), and the item opens the fault's editor. The next check replaces the report (no problems after the fault is removed, at the new revision). Another session opening clears the report, and a check that was still running when it opened is dropped.

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -race -count=1 ./internal/agent/... ./internal/session/...
go test -race -count=1 . -run 'TestAgentJ6|TestAgentReplacedSession|TestAgentFileCommandsAnnounce|TestSessionCheckResult|TestSessionStateEventRoutes|TestDesktopService|TestAppPathCommands|TestAppCheckSession|TestAgentOverseer|TestRegisterAgentTools'
go test -count=1 .
go vet ./...
go fix -diff ./...
task lint
task proto:check
task proto:breaking
task bindings:check
task frontend:build
npm test --prefix tests/browser
```

Result: all pass; `go fix -diff` reports nothing, golangci-lint reports 0 issues, and the bindings check reports 52 methods and nine named events. The full browser suite ran 467 passed, 2 skipped (the real-ngrok journeys in `connectrpc-player.spec.mjs`, which need environment credentials), and 1 failed: `facility-p0-visible-fields.spec.mjs` pinned the authoring bar's buttons before «ПРОВЕРИТЬ СЕССИЮ» joined it. With that inventory updated, it passed together with `session-check.spec.mjs`, `agent-session-open.spec.mjs`, `desktop-api.spec.mjs`, `agent-authoring.spec.mjs`, `demo-session.spec.mjs`, and `facility-unified-save.spec.mjs` (55 tests).

## US6 — Playbooks

**Scope**: User Story 6, SC-009, FR-049–FR-053 ([contracts/playbooks.md](contracts/playbooks.md), research R16).

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| T103: load all four playbooks in a real Claude Code (`skills/list`, `skills/get`, «Allow this version») | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which changes the user's Claude Code configuration (`~/.claude.json`); the implementing agent was not permitted to do either. The automated evidence below serves the same skills over the real MCP handler. |
| T103: `/fallout-terminal:` completes to `build-terminal-pack`, `design-facility-scenario`, `rehearse-session`, and `run-live-game` | NOT RUN | Same reason: slash-command completion exists only in a connected Claude Code. |
| SC-009 «All four playbooks load in Claude Code» | NOT RUN | Same reason. The second half of SC-009, every example passing the shipping validation, is proved below. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS 27.0.1, Go 1.27.4).

- **Served over MCP**, `internal/agent/mcp/skills_test.go`: `TestListSkills` lists the four playbooks in name order with their frontmatter, and every file of each — `SKILL.md` and its `references/*.md` — with a `sha256:` digest and a size that match the bytes `resources/read` serves (`ttlMs` 3600000, `cacheScope` public); `TestGetSkill`, `TestListResources` (each `SKILL.md` and reference as `text/markdown` with its size), and `TestReadResource`.
- **Validation items 1–3**, `internal/agent/playbooks/playbooks_test.go`: `TestManifestIsDeterministicAndMatchesServedBytes`; `TestPlaybookSizesStayWithinClaudeCodeLimits` (largest file `build-terminal-pack/SKILL.md`, about 20.6 KB of 100 KB; largest skill `build-terminal-pack`, about 53.6 KB of 400 KB); `TestPlaybookFrontmatter`; `TestDigestsChangeWithApplicationVersion` (FR-052).
- **Validation item 4 (T097)**: `TestPlaybooksNameOnlyCatalogueTools` — every `snake_case` word in an inline code span that starts with a catalogue verb (`get`, `apply`, `perform`, …) is one of the 20 catalogue tools; `TestToolLikeNames` covers the matcher, including a misspelled `get_situations` and an invented `create_terminal`.
- **FR-051 (T097)**: `TestPlaybooksSaySessionContentReachesThePlayers` — every `SKILL.md` carries «Всё содержимое сессии видно в браузерах игроков, поэтому секреты ведущего пиши только в заметки карточки ведущего».
- **Validation item 6 (T097)**: `TestRunLiveGameForbidsWritingForPlayerCharacters` — `run-live-game/SKILL.md` carries «Никогда не пиши реплики, мысли, чувства, решения или действия персонажей игроков» verbatim.
- **Validation item 5, format (T098)**: `TestPlaybookExamplesParseAsToolRequests` in `internal/agent/playbooks/examples_test.go` — every ```` ```json ```` fence of every playbook file reads ```` ```json tool=<tool> expect=<ok|CODE> ````, names a catalogue tool, expects `ok` or a real `AgentErrorCode`, uses only the defined placeholders, and parses under strict protojson as that tool's request; each playbook has at least one example. `TestExamplesOf` covers the extractor.
- **Validation item 5, execution (T098, SC-009)**: `TestPlaybookExamplesPassTheShippingValidation` in `agent_playbooks_test.go` runs all **60** examples — 44 `expect=ok` and 16 expected errors (`REJECTED` 6, `LIMIT_EXCEEDED` 3, `NOT_FOUND` 3, `PATH_NOT_ALLOWED` 2, `INVALID_ARGUMENT` 1, `STALE` 1); by playbook `build-terminal-pack` 25, `design-facility-scenario` 14, `run-live-game` 13, `rehearse-session` 8 — with zero failures. It drives the real `agent.Service` with the tools `registerAgentTools` registers, the `agentOverseer` port, and an `*App` over production session, player-configuration, live, and coordination services on the real file system. Each playbook file is one flow over a fresh copy of `sessions/demo.json` with the roster of `sessions/demo-players.json`; `run-live-game` files start in a live broadcast with a controller's pending request. Placeholders are filled from live state the way the playbooks tell Claude (`{{dir}}`, the revisions from `get_status`, `{{lastSequence}}` and `{{requestId}}` from `get_situation`); a confirmation is answered as the GM would confirm it; `expect=ok` requires no error, an applied outcome, and no validation issue, facility issue, or check problem. Mutation check: changing one `expect=STALE` to `expect=ok` and misspelling one backticked tool name each made the tests fail.

The test lives in the root package rather than in `internal/agent/playbooks` with fake ports, as T098 first planned: SC-009 asks for the shipping version's validation, which only the real `agentOverseer` and `*App` run, and the playbooks package cannot import the root package. The package keeps the pure part of item 5 (format and strict parsing).

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -race -count=1 ./internal/agent/...
go test -race -count=1 . -run 'TestPlaybookExamples|TestAgentJ5WritesTheHandoutPack|TestAgentJ2PreparesContentInOneStep|TestRegisterAgentTools'
go test -count=1 .
go vet ./...
go fix -diff ./...
task lint
```

Result: all pass; `go fix -diff` reports nothing, and golangci-lint reports 0 issues.

## J7 — Characters

**Scope**: User Story 8, FR-033 (rule H and character deletion), FR-054, FR-055 ([quickstart.md](quickstart.md) § J7). After this phase all 20 catalogue tools are registered.

### Real-client journey

| Check | Result | Reason |
|---|---|---|
| J7 steps 1–2 in `task dev` with a real Claude Code client («У Спока Интеллект 8 и перк Хакер», checked in the Overseer and in `players.json`; then, during a broadcast, a rename of a character assigned to a connected player and of an unassigned one) | NOT RUN | Running it needs the GUI application launched and `claude mcp add` executed, which changes the user's Claude Code configuration (`~/.claude.json`); the implementing agent was not permitted to do either. The automated evidence below drives the same steps through the real agent service, port, and App. |

### Automated evidence

These checks ran and passed on 2026-11-30 (macOS 27.0.1, Go 1.27.4).

- **J7 on the server (T106)**: `TestAgentJ7MaintainsTheCharacters` in `agent_characters_test.go`. It drives `open_session`, `open_player_config`, `list_characters`, and `change_character` through the real `agent.Service` with the tools `registerAgentTools` registers, the `agentOverseer` port, and an `*App` over production session, player-configuration, live, and coordination services on the real file system, on a copy of `sessions/demo.json` linked to a `players.json` copy of `sessions/demo-players.json`. After every step the coordinator's roster and the saved `players.json` hold the same characters in the same order. It proves:
  - `list_characters` reports the linked `players.json` path, the roster, and the roster digest that `change_character` takes;
  - adding «Спок» applies at once and App gives it a stable ID that `players.json` saves;
  - J7 step 1, Intelligence 8 and «Хакер», applies at once under the same ID, with the effects «Интеллект персонажа «Спок»: 7 → 8» and «Перк «Хакер» персонажа «Спок»: нет → есть»; a rename keeps the ID too (FR-055);
  - Intelligence 11 is refused with `REJECTED` and the Overseer's wording «Интеллект должен быть целым числом от 1 до 10», and `players.json` stays unchanged;
  - deleting the unassigned «Престон Гарви» asks, and once the GM confirms it is gone from the roster and `players.json` (rule D);
  - J7 step 2, during a broadcast with «Пайпер Райт» held by a connected player and «Ник Валентайн» by one who disconnected: every roster change (the rename of «Пайпер Райт», renaming the unassigned «Спок Второй», renaming «Ник Валентайн», changing the Intelligence of «Пайпер Райт», and a deletion) is refused with `BROADCAST_RUNNING` without asking the GM; `players.json` stays unchanged.
- **Finding — App refuses roster changes during a broadcast**: the coordinator refuses every `AddCharacter`, `UpdateCharacter`, and `DeleteCharacter` while a broadcast runs («player roster cannot change during a broadcast», `internal/control/service.go`), and the Overseer's character editor disables those controls then. App stays the only validator (research R7), so during a broadcast the changes that do not ask reach App at once and come back `BROADCAST_RUNNING` with App's reason, and the rename that asks ends `CONFIRMED` with `applied: false` and `BROADCAST_RUNNING`. **Resolution (implement step):** asking the GM to confirm a change App must refuse helps nobody, and the contract's call order refuses known preconditions before asking. So `change_character` now refuses every roster change during a broadcast with `BROADCAST_RUNNING` before asking, and rule H never applies. FR-033 (rule H), User Story 8's broadcast sentence, and quickstart J7 step 2 still describe the old rule and need a spec amendment. Acceptance Scenario 8.3's «rules for characters assigned to connected players» are App's: between broadcasts no character is assigned, and during one App refuses the deletion.
- **Tools (T104, T105)**, `internal/agent/characters_test.go` with the fake port: `list_characters` equals the roster and the logical sessions with their claims, connection, and role, and reports the player configuration's path and digest; no session gives `NO_SESSION`. `change_character`: add and update send App the trimmed complete profile with the current coordination revision and keep the ID App gives; Intelligence 0 or 11, a blank name, and a name over 80 characters are refused with `REJECTED`, the Overseer's wording, and a `ValidationIssue` naming the character, before anything reaches App; a stale or missing `based_on_roster_digest` gives `STALE` or `INVALID_ARGUMENT` without asking; a deletion always asks, applies on confirm, and changes nothing when declined; during a broadcast every change is refused with `BROADCAST_RUNNING` before asking, and a deletion confirmed after a broadcast started reports App's refusal; two coordination-only refusals are retried with the current revision (40, 41, 42), four in a row give `STALE`, and a roster change meanwhile stops the retries with `STALE`; no player configuration gives `NO_PLAYER_CONFIG`, an unknown character `NOT_FOUND`, and App's refusal `REJECTED` with «Не удалось изменить список игроков» and its reason. The `agent.request` records carry `add_character`, `update_character`, or `delete_character` and the character ID, never a name (FR-057).
- **Port**, `agent_characters_test.go`: `TestAgentOverseerCharacterMethodsAreTheAppCommands` — a moved coordination revision is reported as `agent.ErrCoordinationStale` for add, update, and delete; an unknown character and the broadcast refusal are App's refusals; add, update, and delete change the coordinator's roster with the ID App gives. `TestAgentOverseerCharacterMethodsBeforeBind`.
- **Completeness**: `TestRegisterAgentToolsServesTheImplementedTools` in `main_test.go` lists all 20 tools in catalogue order and equal to `agent.Catalogue()`.
- **Mutation check**: dropping the port's coordination-staleness detection failed `TestAgentOverseerCharacterMethodsAreTheAppCommands`.

Commands:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
  CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
go test -race -count=1 ./internal/agent/...
go test -race -count=1 . -run 'TestAgent|TestRegisterAgentTools|TestPlaybookExamples'
go test -count=1 .
go vet ./...
go fix -diff ./...
task lint
```

Result: all pass; `go fix -diff` reports nothing, and golangci-lint reports 0 issues.

## Repository gates (T112–T118)

These ran on 2026-11-30 on macOS (Darwin 27.0, arm64), Go 1.27, Node.js 26.13.0, after every story phase and fix had landed.

| Task | Command | Exit | Result |
|---|---|---|---|
| T112 | `go fix -diff ./...` | 0 | No suggested change. |
| T112 | `task fmt:check` | 0 | Clean. |
| T112 | `task vet` | 0 | Clean. |
| T112 | `task lint` | 0 | 0 issues. |
| T112 | `task test` | 0 | Every package passes. |
| T113 | `task test:race` | 0 | Every package passes; no data race. |
| T114 | `task proto:check` | 0 | Formatting, lint, drift (including `internal/agent/mcp/agent_descriptors.binpb`), and generated clients pass. |
| T114 | `task proto:breaking` | 0 | Additive only; every negative fixture still rejected. |
| T114 | `task bindings:check` | 0 | Exactly 52 desktop methods and 9 named events. It first failed on a stale doc comment of `SessionDocumentChange` in `frontend/overseer/bindings/…/models.js`; the bindings were regenerated and the check passed. |
| T114 | `task secret-leak:check` | 0 | Self-test and tree scan pass, including the new agent output journey (`TestAgentOutputsCarryNoAccessKey`, T109). |
| T115 | `task frontend:build` | 0 | Both interfaces build. |
| T115 | `task browser:test` | 0 | 468 passed, 2 skipped (the real-ngrok journeys in `connectrpc-player.spec.mjs`, which need provider credentials). The run includes the existing suite with access off (SC-011) and `agent-access`, `agent-authoring`, `agent-confirmation`, `agent-session-open`, and `session-check`. |
| T116 | `task agent:conformance` | 0 | `@modelcontextprotocol/conformance` 0.2.0-alpha.12, `--requirements 2026-07-28`: 106 checks pass; 66 failing checks and 3 SHOULD-level warnings are in `tests/agent-conformance/baseline.yml`, copied with reasons into [plan.md § Conformance Baseline](plan.md#conformance-baseline). No `wire-schema-valid` check fails. The report is written to a fresh temporary directory that the task prints (`…/fallout-agent-conformance.*/results`). |
| T118 | `task package` | 0 | Builds and signs `build/bin/Fallout Terminal.app` (darwin/arm64). The binary embeds all four playbooks: `name: build-terminal-pack`, `name: run-live-game`, `name: design-facility-scenario`, `name: rehearse-session`, and the FR-051 sentence are each found in `Contents/MacOS/Fallout Terminal`. |

### Conformance fix found by the run

The suite warned that a `resources/read` refusal for an unknown URI should name it (SEP-2164). `internal/agent/mcp/skills.go` now returns `data: {"uri": …}` with `-32602`, covered in `skills_test.go`.

## CI on every platform (T117, FR-061)

| Check | Result | Reason |
|---|---|---|
| Agent tests in CI on Linux | Covered, CI run NOT RUN | `.github/workflows/wails-cross-platform.yml` runs `task ci:quality`, which runs `task test` (every agent package and the root agent tests) on `ubuntu-24.04`. No CI run was triggered, because nothing was pushed. |
| Agent tests in CI on macOS and Windows | NOT RUN | No workflow runs Go tests on macOS or Windows. The quality workflow is single-runner by contract (`TestQualityWorkflowIsReadOnlyAndSeparatedFromReleaseAutomation` forbids `strategy:`/`matrix:` and other-OS targets), and `wails-portable.yml` runs only on tags and only packages. Adding a cross-OS test job is a CI policy decision left to the maintainer. |
| Agent tests on macOS | Run locally | `task test` and `task test:race` above ran on macOS arm64. |
| Agent code on Windows and Linux | Compile-checked locally | `GOOS=windows|linux GOARCH=amd64|arm64 CGO_ENABLED=0 go vet ./internal/agent/...` passes, and `go test -c` builds the test binaries of `internal/agent`, `internal/agent/mcp`, `internal/agent/playbooks`, and `internal/agent/runcard` for all four targets. The platform-specific volume check (`volume_unix.go`, `volume_other.go`) compiles on each. The tests were not executed on Windows or Linux hosts. |

## Packaged application (T118)

| Check | Result | Reason |
|---|---|---|
| `task package` with embedded playbooks | Pass | See Repository gates. |
| Double-click start, enable access, and connect Claude Code without a Terminal | NOT RUN | It needs the GUI application launched and `claude mcp add` run, which writes the user's `~/.claude.json`; the implementing agent was not permitted to do either. |

## Summary of NOT RUN items

Every real-client journey (J1–J7, the US6 playbook load and `/fallout-terminal:` completion, and the packaged double-click start) is NOT RUN for one reason: it needs the GUI application launched and the user's Claude Code configuration changed with `claude mcp add`. That means no screenshots exist of the panel, a confirmation dialog, an Overseer card, the «ПРОВЕРИТЬ СЕССИЮ» report, or the «CLAUDE» undo label, and no Claude Code version or model was exercised against the endpoint. The automated evidence above stands in for each journey at the server level, and the Playwright journeys cover the Overseer UI with fixtures. Also NOT RUN:

- SC-001 timing (needs the real client);
- the client-side half of SC-004 (the up-to-1 s poll of a real client; the server-side latency is measured in J3);
- agent tests executed on Windows and Linux hosts, and any CI run (T117);
- J5 step 4 on a real second volume (covered with a faked device ID).

## Independent requirements check (implement step 6a)

A reviewer given only the Functional Requirements, the diff, and `CLAUDE.md` judged FR-001–FR-061: 44 met, 18 at risk, none missing. Each `at risk` was closed by a test written first and seen failing, or is listed below as an open concern with its reason.

| FR | Finding | Closed by |
|---|---|---|
| FR-033 | Removing a terminal group outside a broadcast, or dropping a recovery path, a program step, or an entry block, applied without confirmation. | Code change; `TestReplaceTerminalGroupsRemovingAGroupAlwaysAsks`, `TestApplyAuthoringChangesDroppingPartOfAnItemIsADeletion`. |
| FR-034 | Effect lines such as «запись «X» изменена» named no before and after. | Code change (`internal/agent/authoring_effects.go`, `textEffectLine`); `TestApplyAuthoringChangesDescribesEveryChangeBeforeAndAfter`, `TestTextEffectLine`. |
| FR-041 | The pack refused a valid session file in non-canonical formatting right after opening it. | Code change (semantic saved-session proof); `TestWriteHandoutPackAcceptsTheOpenSessionInAnyFormatting`, `TestAgentPackRightAfterOpeningAPreFeatureSession` (real App). |
| FR-030a | Past history entries showed the character the session holds now. | Code change (`AuditEvent.CharacterID` stamped at commit); `TestPlayerActionsKeepTheCharacterWhoActed`, `TestAuditEventsNameTheCharacterTheirSessionHeld`. |
| FR-039 | The 256-entry cap evicted finished results inside their one-hour retention. | Code change (no eviction before retention ends, cap 4096); `TestOperationsKeepAnHourOfABusyEventLoop`. |
| FR-019 | A stale group replacement listed no changed items. | Code change; `TestReplaceTerminalGroupsRefusesAStaleReplacementWithTheChangedGroups`. |
| FR-022 | An oversized body got a generic 413. | Code change (message names the limit); `TestOversizedBodyNamesTheLimit`. |
| FR-029 | The four file and player-config tools carried no revision. | Proto and code change (`based_on_authoring_revision`); `TestFileToolsRefuseAStaleAuthoringRevision`. |
| FR-018, FR-058 | No «CLAUDE: …» undo entry when the GM's own save was in flight. | Frontend change; Playwright «a Claude step during an Overseer save is one «ОТМЕНИТЬ: CLAUDE: …» step and keeps the held edit». |
| FR-036 (found earlier) | A decision race could report Claude's confirmation as applied when the GM's decision won. | Code change (`decisionNotApplied`); `TestPerformLiveActionRequestDecidedMeanwhileIsStale`, `TestAgentLiveOverseerAndClaudeRacingOnOneRequestApplyOnce` (100 runs). |
| FR-026 (found earlier) | The Overseer window did not follow a session Claude opened, and could save into it. | Code change (`document_change`, revision continuation); `TestAgentReplacedSessionRefusesTheOldWindowsSave`, `agent-session-open.spec.mjs`. |

### Open concerns (not changed, with reasons)

- **FR-001, FR-010, FR-056 — connections are listen streams.** A client that never opens `subscriptions/listen` shows as «Ожидает подключения», is not counted against the limit of four, and logs no connect record. Research R3 chose streams because a stateless protocol has no other observable connection; Claude Code opens one stream per server.
- **FR-031 — waits without tasks stop at 50 s.** Research R11 caps synchronous waits below Claude Code's 60 s per-request timer; clients with tasks get the full limit up to 60 minutes.
- **FR-029 — live actions bind their guard when the call arrives.** `perform_live_action` actions other than device, fault, and scene actions take no client revision; their guard captures the broadcast, sessions, request, command state, or hack at call time (research R7: the coordination revision moves on every player step). During a broadcast they wait for the GM, whose confirmation shows the current state.
- **FR-017, FR-047 — one validation problem at a time.** `domain.ValidateSession` stops at its first error; the Overseer and Claude share it, so both report the first problem only, in the validator's text behind «Смотритель отклонит сессию: ».
- **FR-033 — rule B asks for any group change during a broadcast** without comparing player views, as the contract decided (groups shape the navigation the controller can request).
- **FR-030a — the history keeps the latest 10 000 actions** per broadcast and reports `truncated_before_sequence` beyond that.
- **FR-019 — changed items need the based-on session in memory** (the last 16 authoring revisions); older bases and stale character changes are refused with the current revision only.
- **FR-037 — a FILE guard is re-checked on state publications and at apply time**, so a run card changed on disk while its confirmation waits ends `STALE` at apply rather than `WITHDRAWN` at once.
- **FR-033, User Story 8 — rule H can never apply.** App refuses every roster change during a broadcast, so `change_character` refuses before asking; FR-033, User Story 8, and quickstart J7 step 2 need a spec amendment.
- **FR-035 — the cards sit in a fixed corner panel**, because the waiting player requests are modal dialogs; they are visible in every workspace.
- **Pre-existing, outside this feature:** `installPlayerConfig` in `app.go` never sets `AuthoringRevision` in its result, so after the GM's own player-config change the window's revision lags until the next stale refusal.

## Convergence pass (Phase 11, T120–T129)

Converge found 16 gaps after the first implement pass: 0 missing, 0 HIGH, 1 constitution MUST race (rated CRITICAL), 3 MEDIUM, 12 LOW. T120–T129 implement the actionable ones; each closing test was written first and seen failing.

| Task | Closing test |
|---|---|
| T120 stop admits nothing once it withdraws | `TestAgentAccessStopAdmitsNothingOnceItWithdraws`, `TestCallAdmittedBeforeAStopRegistersNothingAfterIt`, `TestAccessVerifierRevokeRefusesTheKeyUntilTheNextSetKey` |
| T121 STALE/WITHDRAWN carry the situation or changed items | `TestPerformLiveActionStaleOrWithdrawnReturnsTheCurrentSituation`, `TestConfirmedStepsGoneStaleListTheChangedItems` |
| T122 stale roster lists changed characters | `TestChangeCharacterStaleRefusalListsTheChangedCharacters`, `TestRosterHistoryKeepsTheRostersSeenLast` |
| T123 cards usable beside a waiting player request | Playwright «a card is readable and decidable beside a waiting … request, which the GM still decides» |
| T124 unknown handles tell Claude to read again | `TestTasksUnknownIDs`, `TestDiscoverInstructions` |
| T125 refused retries are logged | `TestCallToolMRTRRefusedRetriesAreLogged` |
| T126 skills need the skills extension | `TestSkillsRequireTheExtension`; conformance unchanged (106 pass, baseline holds) |
| T127 dev preference file recorded | contract and data-model text |
| T128 missing key at restore shows a category | `TestAgentAccessStartupReconcilesTheKeyPresentHint` («preference on but key missing»), Playwright «a restored «on» preference without its key says so …» |
| T129 file-guarded confirmations re-check the file | `TestFileGuardedConfirmationIsWithdrawnWhenTheFileChangesOnDisk` |

A second independent check of the changed files found three more defects, each fixed with a test that failed first:

| FR | Defect | Closing test |
|---|---|---|
| FR-035, FR-036 | Escape or the arrow keys on a card hosted in a player-request dialog rejected or reached the player's request. | Playwright «Escape on a card leaves the waiting … request open …», «the arrows on a card beside a waiting … request stay on the card …» |
| FR-007 | After «Выключить» or «Новый ключ», an old confirmation answered WITHDRAWN instead of being unknown. | `TestAgentAccessStopMakesEveryEarlierConfirmationUnknown` (real controller and handler) |
| FR-057 | Free-text IDs Claude supplied reached `target_ids` in `agent.request`. | `TestApplyAuthoringChangesLogsOnlySafeTargetIDs` |

### Further open concerns

- **FR-035 — no initial card read.** After the Overseer webview reloads, waiting cards appear only with the next `agent-confirmations` event; no bridge method lists them (the method count is fixed at 52).
- **FR-035 — keyboard guard untested in WKWebView.** The Escape guard is proven in Chromium; the macOS webview was not run.
- **FR-056 — some refusals are not logged one by one.** A late duplicate answer, and a `tools/call` refused by the protocol layer before dispatch, write no `agent.request`/`agent.outcome`; `agent.auth.refused` keeps one record per category per minute without a suppressed count (the contract's throttle).

## Convergence pass (Phase 12, T130–T131)

| Task | Closing test |
|---|---|
| T130 a confirmation withdrawn by a state change carries the current state | `TestConfirmationsWithdrawnByAStateChangeCarryTheCurrentState` (authoring step: the changed items; group replacement: the current groups), `TestChangeCharacterWithdrawnByARosterChangeReturnsTheCurrentRoster`, both driven through `Service.OnState` and seen failing first |
| T131 a refused `requestState` tells Claude to read the state again | `TestCallToolMRTRRefusesInvalidState` (one message for every failure, naming `get_situation` and `get_status`), seen failing first |

An independent check of T130–T131 found that results of outcomes that applied nothing paired a payload from one snapshot with revisions from a later one, and that a withdrawn authoring step reported the changed items as `validation`. The engine now builds every STALE or WITHDRAWN result from one snapshot (`Service.unappliedFor`), and a withdrawal caused by a state change carries the STALE refusal (current revision and changed items) in `outcome.error` while `isError` stays false. The file tools' confirmations now name the current revision and the changed items too. Tests: `TestUnappliedResultsDescribeOneMoment`, `TestConfirmationsWithdrawnByAStateChangeCarryTheCurrentState`, `TestChangeCharacterWithdrawnByARosterChangeReturnsTheCurrentRoster`, `TestSessionReplacementGoneStaleNamesWhatChanged`, each seen failing first.

## Convergence pass (Phase 13, T132–T134)

| Task | Closing test or change |
|---|---|
| T132 (constitution Local Agent Access, Confirmation) an overwrite asked with no session open is withdrawn when the GM opens a session meanwhile | `TestCreateSessionOverAFileIsWithdrawnWhenASessionOpensMeanwhile`, seen failing first (the GM's session was replaced) |
| T133 an App-time STALE describes one moment | `TestAppStaleAtConfirmDescribesOneMoment`, seen failing first |
| T134 WITHDRAWN may carry the STALE reason | `contracts/agent-tools.md` § Results and errors, `data-model.md` § PendingConfirmation, and the `ActionOutcome.error` and `CONFIRMATION_OUTCOME_WITHDRAWN` comments in `agent.proto` (regenerated; schema goldens refreshed) |

An independent check of T132–T133 found two more defects, fixed with failing-first tests:

- **FR-025, FR-033 rule F, FR-036 — the file tools could land on a session the GM opened while they waited for App's lock** (the Overseer's own open dialog holds it). App's path commands now take the authoring revision the agent decided on and refuse, as the first step under `coordinationCommandMu`, when it moved on: `TestAppCreateSessionAtRefusesTheSessionTheGMOpenedMeanwhile`, `TestAppPathCommandsRefuseAnAuthoringRevisionThatMovedOn` (real App), `TestAgentOverseerFileCommandsReportAStaleRevision`, `TestFileToolsReportAppsStaleRefusal`.
- **FR-036 — T133 replaced an App STALE reason the guard does not watch** (for example the pack's «Открытая сессия сменилась») with the guard's refusal. The guard's refusal now replaces the App's only when the guard itself fails on the fresh snapshot: `TestAppStaleAtConfirmKeepsItsOwnReasonWhileTheGuardHolds`.

Open concern: App's path commands do not bind the target file's stamp, so the GM's own «Новая сессия» to the very path Claude's confirmed `create_session` targets, in the same instant, is not detected at App.

## Convergence pass (Phase 14, T135–T141)

A full-scope converge found 7 gaps the focused passes missed. Each task is closed by a test written first and seen failing:

| Task | Closing test |
|---|---|
| T135 Claude's group replacement reaches the Overseer and the GM's next group edit keeps it | `TestTerminalGroupReplacementByClaudeIsAttributedToClaude` (real App); Playwright «a Claude group replacement shows at once and the next Overseer group edit keeps it», «… during an Overseer save shows at once and keeps the held edit» |
| T136 a wait cursor never hides another broadcast's actions | `TestWaitForGameEventCursorOfAnEndedBroadcastHidesNothing`, `TestListPlayerActionsCursorOfAnotherBroadcastStartsAtTheFirstEntry`, `TestCursorWithoutItsBroadcastIsRefused`, `TestWaitForGameEventBroadcastEndReturnsEveryRemainingAction`, `TestWaitForGameEventDeliveredResultWinsOverItsLimit` |
| T137 no agent-only volume rule on `create_player_config` | `TestCreatePlayerConfigOnAnotherVolumeLinksItAsTheOverseerDoes` |
| T138 removing a variant or a transition assignment confirms | `TestApplyAuthoringChangesDroppingPartOfAnItemIsADeletion` (7 new cases) |
| T139 reads answer while an Overseer file dialog is open | `TestAppCheckSessionAnswersWhileAFileDialogIsOpen`, `TestAppCheckSessionWaitsForACommandBetweenItsSessionAndCoordinatorSteps` (real App) |
| T140 a failed first «Включить» never restarts as `key_missing` | `TestAgentAccessFailedFirstEnableNeverRestartsAsKeyMissing` |
| T141 a Claude step reaches a connected player terminal without a reconnect | Playwright «a Claude step reaches a connected player terminal without a reconnect» |

An independent check of this pass found a regression (a late result of a replaced document could install its groups into the newly opened one) and three cursor gaps; all fixed with failing-first tests (Playwright «a late live result of the replaced session leaves the opened session and its next event alone», and the cursor tests above).

**Record:** the Companion state reads `completed`, so it refuses task-finish records; T135–T141 are done in code but their boxes in `tasks.md` are unchecked.

### Further open concerns from this pass's review

- **FR-029, two clients:** group and device guards compare the session and facility revisions, which repeat across documents, so a confirmation asked on one copy of a session can apply to another copy opened meanwhile.
- **Edge case «GM edits the same item»:** a GM's unapplied form edit made before Claude's step lands is accepted against Claude's revision instead of being refused as stale.
- **FR-020/FR-018:** Claude's event can overtake the GM's own save result, so Claude's step is shown only after the next stale refusal, without a «CLAUDE:» entry.
- **FR-033:** removing a fault's effects, a command's entry-content change or terminal transition, or a visibility or availability rule does not count as a deletion; rule B asks for any group change during a broadcast.
- **Access:** when the store refuses to delete a key the first «Включить» created, that key stays stored without its command having been shown.
- **FR-030a:** actions recorded between Claude's last read and the broadcast's end are lost when no wait is running, because the history must be cleared at the end; a `BROADCAST_ENDED` result can carry up to 10 000 actions, which may exceed the client's result budget.

## Convergence pass (Phase 15, T142–T147)

The spec was reopened by hand at the user's request (`status` completed → implemented in `.spec-context.json`, nothing else changed). Each task is closed by a test written first and seen failing.

| Task | Closing tests |
|---|---|
| T142 guards tell two copies of a session apart | `TestActivationChangesOnlyWhenADocumentBecomesActive`, `TestPerformLiveActionDeviceAndSceneActionsStayOnTheirDocument`, `TestReplaceTerminalGroupsStaysOnItsDocument`, `TestAgentDeviceConfirmationStaysOnItsDocument`, `TestAgentAppRefusesChangesDecidedOnAnotherDocument` (real App) |
| T143 a GM's unapplied form edit after Claude changed the same item is refused as stale | Playwright «a GM form edit of an item a Claude step changed meanwhile is refused as stale and keeps the input» |
| T144 Claude's event overtaking the GM's save result | Playwright «a Claude step whose event overtakes the GM's save result shows with its «ОТМЕНИТЬ: CLAUDE: …» entry above the save» |
| T145 more removals confirm | `TestApplyAuthoringChangesDroppingPartOfAnItemIsADeletion` (14 new cases) |
| T146 no stored key without its shown command | `TestAgentAccessFirstEnableNeverKeepsAKeyWithoutItsCommand`, `TestAgentAccessFailedFirstEnableReportsAPreferenceItCannotSaveOff` |
| T147 an end between waits is reported | see the follow-up below |

An independent check of Phase 15 found that T147's first design kept an ended broadcast's unread actions in memory, contradicting FR-030a. Follow-up fixes, each with a failing-first test:

- **FR-030a, FR-031:** the history is cleared at the broadcast's end. Waits running then receive their own actions. Otherwise the next wait reports the end once, with `undelivered_actions`: `TestWaitForGameEventReportsAnEndBetweenWaitsOnceWithTheUndeliveredCount`, `TestWaitForGameEventBroadcastEndGivesEachRunningWaitItsOwnActions`, `TestPlayerActionHistoryKeepsNothingOfAnEndedBroadcast`, `TestListPlayerActionsNamingAnEndedBroadcastSaysItEnded`.
- **FR-033:** removing a transition's precondition or fault effect confirms: 7 new cases in `TestApplyAuthoringChangesDroppingPartOfAnItemIsADeletion`.
- **FR-036:** a character change stays on the player configuration it was decided on: `TestChangeCharacterStaysOnTheDecidedPlayerConfig`, `TestAgentCharacterDeletionStaysOnTheDecidedPlayerConfig` (real App).
- **Edge case «GM edits the same item»:** the device, fault, recovery-program, display-rule, and command-action dialogs refuse a stale save once, keep the draft, and merge Claude's other changes. The node form keeps only the fields the GM edited: Playwright «a device dialog save after a Claude step changed the device is refused, keeps the draft, and then keeps Claude's transition» and four sibling journeys, plus «a refused GM form edit keeps the GM's field and Claude's other changes to that menu item».
- **FR-018, FR-020, FR-058:** an older save or group-change result no longer rolls the window back past a newer Claude step: Playwright «a stale save result that arrives after a newer Claude step keeps that step …», «a Claude step whose event overtakes the GM's group change result …», «a refused group change result that arrives after a newer Claude step …».
- **CI contract:** `scripts/wails-v3-contract-check.sh` pinned the pre-feature `runtime.proto` and schema-revision digests, so `task wails:pins:check` (part of `task ci:quality`) failed after this feature's additive changes; the pins were updated after review.

Remaining open: a GM's click already in flight on the old play card can land on a session copy opened by Claude meanwhile (the Overseer's own play buttons carry no document identity); a `list_characters` read on file A followed by the GM opening an identical file B before `change_character` binds to B without naming the file.

## Convergence pass (Phase 16, T148–T169)

All 22 tasks are implemented and checked off. Behaviour changes are closed by tests written first and seen failing:
- **Document binding:** `reset_command_state`, device, scene, group, and pack requests bind to the document (T148, T151, T159).
- **Pre-checks before asking:** hack actions check the hack stage (T152); `open_session` verifies the file (T160).
- **Descriptions:** group effect lines (T161).
- **Reads during an Overseer file dialog:** reads answer without waiting (T165).
- **Overseer stale edits:** the adopted-step undo entry (T149), character drafts (T150), group rename (T166), and deleted items (T167).
- **Access, logging, conformance, run card:** the presence failure at first enable (T153), `source` on every record (T156), ordinary commands in the run card (T163), and conformance with fixture tools (T155: 136 checks pass, baseline split into scored and unscored).
- **Doc and contract alignment:** T154, T157, T158, T162, T164, T168, T169.

An independent check of Phase 16 found seven more defects, fixed with failing-first tests:

- **FR-012 (security):** `preview_terminal` carried the hacking board, candidates, likeness log, patterns, and solved answer; every result is now redacted centrally in `Service.finish` to the counters the Overseer shows: `TestAgentPreviewTerminalCarriesNoHackingContent` (real App).
- **FR-028 (regression from T152):** the hack pre-check read the stage only through a player's view; it now uses App's runtime hack state as the Overseer's buttons do: `TestAgentForcesTheHackOfATerminalActivatedBeforeAnyCharacter`, `TestAgentPlaysTheHackAfterEveryCharacterIsReleased` (real App).
- **FR-041, FR-036:** the pack renders exactly the revision it checked, and its overwrite confirmation binds to that session: `TestWriteHandoutPackRendersTheSessionItChecked`, `TestWriteHandoutPackOverwriteBindsToTheCheckedSession`.
- **FR-034:** group reorders are described: `TestReplaceTerminalGroupsDescribesAReorder`.
- **Revisions describe the read; `PreviewFacility` bracketed against a document switch:** `TestPreviewTerminalReportsTheRevisionsOfItsRead`, `TestInspectDependenciesReportsTheRevisionsOfItsRead`, `TestAppPreviewFacilityWaitsForACommandBetweenItsSessionAndCoordinatorSteps` (real App).
- **FR-007:** shutdown ends within its budget while a secure-store prompt holds a command: `TestAgentAccessShutdownEndsWithinItsBudgetWhileTheSecureStoreWaits`.
- **FR-026, edge case:** the player-delete confirmation closes when Claude opens another player configuration or session, and refuses once when Claude changed the character: Playwright journeys in `player-management.spec.mjs`.

Still open: rule B asks for any group change during a broadcast (FR-033, contract decision); the run card's ordinary-command text duplicates control's unexported constant, so a drift would go unnoticed by tests.

## Convergence pass (Phase 17, T170–T185)

All 16 tasks are implemented and checked off. Each behaviour change is closed by a test written first and seen failing.

**Confirmations and their tasks**
- **T170, FR-036:** a `tasks/cancel` that loses the claim to a running decision now completes the task with that decision's result, so the task no longer reads cancelled. Tests: `TestConfirmationTaskCancelLosesToADecisionInProgress`, and `tasks/cancel` added to `TestConfirmationRacingAnswersApplyAtMostOnce`.
- **T175, FR-037:** the HACK guard now includes the hack stage, so when the GM resolves the hack or the players lock it out, Claude's confirmation is withdrawn. Test: `TestAgentHackResolvedMeanwhileWithdrawsClaudesConfirmation` (real App).
- **T179, FR-037:** the guard is checked again right after registration. Test: `TestConfirmationWithdrawnWhenTheStateChangesWhileItRegisters` (dialog task, card and MRTR).

**Access and startup**
- **T171, FR-060:** the startup restore runs after `Start` returns, outside `lifecycleMu`. Test: `TestAppStartupRestoreWaitingOnTheSecureStoreBlocksNeitherStartNorQuit`.

**Checks before asking, and refusals**
- **T172, FR-017:** a transition across groups is refused before asking, and the issue names the terminal and the command. Test: `TestApplyAuthoringChangesRefusesANewTransitionAcrossGroupsBeforeAsking`.
- **T180, T181, FR-022:** file names are checked before asking. Each validation error now names its own limit (`id`, `intro`, `name`, `body`, `facility`). Tests: `TestCreateFileToolsRefuseATooLongNameBeforeAsking` and `TestDomainLimitNamesTheCapOfEachValidationError`.
- **T173, FR-018:** every refused group replacement carries the authoring revision, which App and the fixture now agree on. A result that installs a Claude step marks overtaken inputs stale. Tests: `TestTerminalGroupReplacementRefusalsReportTheAuthoringRevision` (real App), `TestFixtureGroupReplacementRefusalsCarryAuthoringRevision`, and a `terminal-grouping` journey.

**Situation and protocol**
- **T176, US3/AC1:** `get_situation` reports active terminal-scoped faults in the new `terminal_faults` field. Test: `TestGetSituationReportsTheActiveTerminalFaults`.
- **T177:** every `invalid_answer` retry gets `errInvalidState`. Test: `TestCallToolMRTRNeedsTheAnswer`.
- **T178:** `open_session`, `create_session`, `create_player_config` and `write_handout_pack` are declared destructive. Test: `TestCatalogueContractColumns`.

**Overseer edits that another action overtakes**
- **T174:** the «КОМАНДА ДЛЯ ТЕКСТОВОГО БЛОКА» dialog refuses a stale or deleted save (three `agent-authoring` journeys).
- **T182:** an inline terminal rename survives re-renders and refuses a stale or deleted save (three `terminal-grouping` journeys).
- **T183:** a rename of a deleted group shows the deleted reason (journey).
- **T185:** each adopted Claude step gets its own «CLAUDE» undo entry (journey).
- **T184:** the groups-only exception is recorded in `contracts/desktop-bridge.md`.

An independent check of Phase 17 found no `missing` items. It rated FR-019 and FR-060 `at risk` and raised six findings. Each finding fixed here has a test that was written first and seen failing:

- **FR-036, confirmation stuck after a panic.** A panicking Apply now ends CONFIRMED, applied=false, INTERNAL. Test: `TestConfirmationWhoseApplyPanicsStillEnds`, on the dialog task, card and MRTR paths.
- **FR-036, hacking actions not bound to a puzzle.**
  - The coordinator now refuses STALE, under its commit lock, a hacking action whose terminal, puzzle or stage changed since the action was decided.
  - Test: `TestAgentHackActionNeverActsOnAnotherPuzzle` (real App).
- **FR-034, hack descriptions.**
  - The `force_hack_success` line no longer carries an attempts count that a guess could make stale. Test: `TestAgentHackConfirmationStaysTrueAfterAGuess` (real App).
  - A terminal switch away from a solved or locked-out puzzle no longer describes an unfinished hack. Test: `TestActivateTerminalNamesNoUnfinishedHackOnceThePuzzleEnded`.
- **FR-022, limit names.**
  - Limit names are now checked against real `ValidateSession` and `ValidatePlayerConfig` errors (34 inputs). This exposed `roster` being misnamed as `facility`.
  - Test: `TestDomainLimitNamesTheCapOfRealValidationErrors`.
- **FR-060, FR-009, restore during quit.** A restore cut short by quitting ends quietly, nothing is published after Shutdown, and a restore after a GM command changes nothing. Tests:
  - `TestAgentAccessRestoreCutShortByQuittingEndsQuietly`
  - `TestAgentAccessPublishesNothingOnceShutdownReturns`
  - `TestAgentAccessRestoreAfterAGMCommandChangesNothing`
- **FR-018, FR-058, the GM's own save in flight.**
  - The Overseer's saves and group changes now take turns. The window never takes its own save for another action's change. A save queued behind a group change is held, not sent over a Claude step.
  - Tests: four `terminal-grouping` journeys.

Still open:
- FR-019 lists changed items only while the base revision is within the 16-revision history (the bounded-history concern already recorded).
- Player-configuration commands are not serialized with saves. Their native file dialog makes the race practically unreachable.

## Convergence pass (Phase 18, T186–T192)

All 7 tasks are implemented and checked off. Each behaviour change has a closing test that was written first and seen failing.

- **T186:** before asking, `set_controller`, `assign_character`, `move_character` and `release_character` check the coordinator's own preconditions. The check is the side-effect-free one shared with the commands, in `internal/control/claims.go`. Without a broadcast the action is refused NO_BROADCAST; otherwise it is refused INVALID_ARGUMENT with the player or character named. Tests:
  - `TestPerformLiveActionChecksClaimsBeforeAsking` (11 cases)
  - `TestAgentRefusesAClaimChangeAppRefusesWithoutAsking` (real App, 6 cases)
  - `TestClaimChecksAreTheCommandsPreconditions`
- **T187:** an expired ID gets -32602 from every `tasks/*` method. Test: `TestTasksExpiredIDs`.
- **T188:** plan.md Scale/Scope now states the 4 096 long-operation cap.
- **T189:** when a stale rename is refused and the GM had not changed the name, the field shows Claude's name. Two `terminal-grouping` journeys.
- **T190:** a singleton split or move whose source changed is refused with a stale or deleted reason; before this it threw. Three `terminal-grouping` journeys.
- **T191:** the repair-and-delete dialog refuses once after another action changes what it reviewed, then reviews again. Three `agent-authoring` journeys.
- **T192:** «ПОМОЩНИК CLAUDE» is on the start screen until a session opens, then moves below «ПУБЛИЧНЫЙ ДОСТУП» keeping its state and focus. This was the user's decision. Covered by 18 `agent-access` journeys (start screen, narrow widths, restore failures) and by `agent-session-open`.

An independent check of Phase 18 found no `missing` items. It marked FR-034, FR-036 and the two-clients edge case `at risk`. Each fix below has a test that was written first and seen failing.

- **FR-036, two clients:**
  - `assign_character` and `move_character` now guard the character's holder (`ClaimGuard`), and session fingerprints include the player's name.
  - If another player takes the character while the GM decides, Claude's confirmation is withdrawn and nothing is applied.
  - Tests: `TestAgentClaimTakenMeanwhileWithdrawsClaudesConfirmation` (real App), `TestPerformLiveActionClaimTakenMeanwhileIsWithdrawn`.
- **FR-034:**
  - Claim confirmations now describe their control side effects: «Управляющий: «X» → нет», «Управляющий: нет → «Гость»», and ««Гость» станет наблюдателем».
  - Tests: `TestAgentClaimConfirmationNamesTheControlChange` (real App), `TestPerformLiveActionDescribesControlChanges`.
- **Refusal order and no-ops:**
  - Without a broadcast, the four claim actions report NO_BROADCAST whatever the IDs.
  - `set_controller` to the current controller is refused before asking, because the coordinator commits nothing for it. Device no-ops still ask, with a «ничего не изменится» line.
- **«ПОМОЩНИК CLAUDE» keyboard focus:** after a keyboard «Выключить» or «Включить», focus stays on the pressed button or the one that replaced it, on the start screen and in the side panel. Covered by two `agent-access` journeys.
- **First repair review:** a dependency report requested before Claude's step is requested again before the dialog opens. Covered by an `agent-authoring` journey.

## Convergence pass (Phase 19, T193–T200)

All 8 tasks are implemented and checked off. Each behaviour change has a closing test that was written first and seen failing.

- **T193:** App notifies the agent when a player's guess changes the puzzle stage, so the players' own solve or lockout withdraws Claude's hack confirmation. The real-App tests now wait for App's own delivery instead of calling `OnState` by hand. `TestAgentStateObserverFollowsHackStageChanges` covers it.
- **T194:** activate, clear and stop name what they drop for the players: the waiting request, the «НАЗАД» return route, and the GM's own switch that is waiting on the hack decision. Real-App tests cover it.
- **T195:** `rename_logical_session` checks the 80-rune cap and that the name is free before asking. The shared check lives in `internal/control/rename.go`. Real-App test: `TestAgentRefusesARenameAppRefusesWithoutAsking`.
- **T196:** a panic during a call ends as INTERNAL, and both records are still written. Test: `TestServicePanickingCallEndsInternalWithBothRecords`.
- **T197:** listen streams are exempt from `notifications/cancelled`. Request IDs are global on this stateless endpoint (recorded in the contract). Test: `TestCancelledNotificationNeverEndsAListenStream`.
- **T198:** agent reads use the public-access state App keeps, without waiting on a start. Real-App test: `TestAgentStatusAnswersWhilePublicAccessStarts`.
- **T199:** a player-config link counts as a link in the adopted-step chain. An `agent-authoring` journey covers it, against a fixture that mirrors App.
- **T200:** a move draft's destinations follow the groups. Two `terminal-grouping` journeys cover it.

### Real-App tests now wait for App's own delivery

Six real-App tests used to call `OnState` by hand. They now wait for App's own delivery.

- None of these calls hid a production bug.
- With `notifyAgentState` disabled, all six tests fail.
- The navigation test now triggers a delivery after each move, so its "not withdrawn" assertion means something.

### Independent check of Phase 19

The independent check of Phase 19 found no `missing` items. It rated FR-028, FR-029, FR-034, FR-036 and FR-037 `at risk`. These are fixed, each with tests written first:

- **Activate or clear with no progress choice:** when the hack is unfinished and Claude gives no progress choice, the action is refused before asking. Previously the coordinator dropped the player's request, then the switch was refused. Real-App test: `TestAgentTerminalChangeWithoutAProgressChoiceIsRefusedBeforeAsking`.
- **FR-029:**
  - A waiting player request no longer withdraws terminal changes.
  - The card names the request that is waiting when Claude asks.
  - It also always says that a request still waiting at confirmation is cancelled.
  - Real-App test: `TestAgentRequestArrivingLeavesClaudesTerminalChangeWaiting`.
- **FR-034:**
  - A return request is named by its terminal, never «».
  - `decide_player_request` names returns the same way.
  - Real-App test: `TestAgentTerminalChangeNamesAReturnByItsTerminal`.
- **FR-037:**
  - Renames guard whether the new name is free.
  - A rename to the player's current name is refused before asking.
  - Real-App test: `TestAgentRenameWithdrawnWhenTheNameIsTaken`.
- **FR-036:**
  - Confirmation settling is panic-safe from the moment the claim is won.
  - Guards that panic count as failed.
  - Background goroutines and state deliveries recover.
  - Tests: `TestConfirmationSettlingSurvivesAPanic` (11 cases) and `TestAgentOverseerDeliverySurvivesAPanic`.
- **FR-018, FR-058 (Overseer):** the adopted ranges are now a list.
  - Claude's entries stay in revision order below a save the GM made before Claude's events arrived.
  - The GM's later redo entries are kept.
  - Three `agent-authoring` journeys cover it.
- **Move draft:** when the GM picks a new destination from the fresh list, it is reviewed at once. A `terminal-grouping` journey covers it.

Still open:

- Authentication refusals are throttled to one record per category per minute, as the contract says.
- No test measures the 200 ms read-latency goal. The test only proves a read does not wait on the public-access command lock.
- Two public-access snapshots of the same generation could in theory be accepted out of order. The agent's view would then lag until the next publication.
