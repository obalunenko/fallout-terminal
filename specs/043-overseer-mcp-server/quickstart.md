# Quickstart: Validating the Overseer MCP Server

**Feature**: [spec.md](spec.md) | **Plan**: [plan.md](plan.md) | **Contracts**: [contracts/](contracts/)

This guide proves the feature end to end. Automated gates come first, then interactive journeys with a real Claude Code client. When a check cannot run, record it as `NOT RUN` with the reason.

## Prerequisites

- macOS 13+ on Apple Silicon. Linux and Windows run the automated gates only.
- Go 1.27.x, plus Node.js 26.13.0+ through `nvm use`.
- Run `make tools` once.
- For the interactive journeys:
  - Claude Code v2.1.331 or later, logged in with Pro, Max, or Ultra;
  - a model that supports MCP skills;
  - no custom `ANTHROPIC_BASE_URL`.
- No other process on `127.0.0.1:3691`.

## Automated gates

```bash
go fix ./...                      # review every generated edit
task fmt:check && task vet && task lint
task proto:check && task proto:breaking && task bindings:check
task test
task test:race                    # agent endpoint, confirmations, tasks, history, shutdown
task secret-leak:check            # includes the agent access key fixtures
task frontend:build
task browser:test -- agent- session-check   # agent-access, agent-authoring, agent-confirmation, session-check
task agent:conformance            # MCP 2026-07-28 conformance (R15); NOT RUN if npm registry unavailable
task package                      # packaged app embeds playbooks
```

Expected results:
- `bindings:check` reports 52 methods and 9 events.
- `proto:breaking` passes, because the changes are additive only.
- Conformance fails only on the entries of `tests/agent-conformance/baseline.yml`, each with its reason.

## Interactive journeys (`task dev`, demo session)

### J1: Connect and refuse (User Story 1, SC-001, SC-007)

1. Open `sessions/demo.json` through a copy (`CopyDemo`).
2. In «ПОМОЩНИК CLAUDE», press «Включить». The panel is on the start screen until a session opens, and then in the side panel below «ПУБЛИЧНЫЙ ДОСТУП».
   - Expected: the disclosure text and a one-time command appear.
3. Press «Скопировать команду», paste it into a terminal, and run `claude`. Ask for «Покажи статус Fallout Terminal».
   - Expected: `get_status` returns the demo session. The panel shows «Подключено: 1».
   - Expected: `/fallout-terminal:` completes to four playbooks.
   - Record for SC-001: the time from «Включить» to the first `get_status` answer (under 2 minutes), and the number of Overseer actions (at most three).
4. Each of these requests must be refused:
   - `curl -s -o /dev/null -w '%{http_code}' -X POST http://127.0.0.1:3691/mcp` → `401`.
   - The same with `-H 'Origin: http://evil.test'` and a valid key → `403`.
   - The same with `-H 'Host: localhost.evil:3691'` → `421`.
   - From another LAN device: `http://<lan-ip>:3691/mcp` fails to connect.
   - `http://<lan-ip>:3690/mcp` and the public link `/mcp` reach only the player server and never return an MCP response.
5. Press «Выключить».
   - Expected: Claude's next call fails, and the panel shows «Выключен».
6. Enable again, then press «Новый ключ» and confirm.
   - Expected: the old configuration gets `401`, and the new command (`remove` plus `add`) works.

### J2: Prepare content (User Story 2, SC-002)

1. With no broadcast, ask: «Добавь терминал медотсека: журнал главврача из трёх записей, папку с пятью картами пациентов, команду разблокировки и команду блокировки аптечного шкафа. Новое устройство „Аптечный шкаф“ переходит из „Заперт“ в „Открыт“ и обратно».
   - Expected: one `apply_authoring_changes` step, and the Overseer shows the terminal and device without a reload.
   - Expected for SC-002: at least ten menu items, one device with two transitions, and a command that runs a transition. `check_session` reports zero problems.
   - Expected: «ОТМЕНИТЬ: CLAUDE: …» removes everything in one press.
2. Ask for a transition to a non-existent state.
   - Expected: nothing changes, and Claude reports the Overseer's validation text.
3. Edit a node in the Overseer, then ask Claude to edit it from its older reading.
   - Expected: `STALE`, with the current revision.

### J3: Watch and advise (User Story 3, SC-004)

1. Start a broadcast. Claude asks for confirmation, and you confirm. Open the player page in a browser, select a character, and become the controller.
2. Ask: «Следи за игрой и подсказывай».
   - Expected: `get_situation` matches the Overseer and the player screen, and the hacking answer is absent.
3. As the controller, request «Открыть гермодверь».
   - Expected: within 2 s Claude reports the request, its confirmation text, and the approve and reject effects. Claude does not narrate the player character's actions.

### J4: Live control with confirmation (User Story 4, SC-003)

1. Ask: «Одобри дверь и переведи турель в режим тревоги».
   - Expected: a Claude Code dialog lists both effects, and «Подтвердить» applies them. The player screen updates.
2. Repeat, but decline in the dialog.
   - Expected: nothing changes, and the outcome is `DECLINED`.
3. Start a confirmation, then let the controller navigate menus.
   - Expected: the confirmation stays valid.
4. Start a confirmation, then approve the same request in the Overseer.
   - Expected: the outcome is `WITHDRAWN`.
5. Run `CLAUDE_CODE_DISABLE_MCP_TASK_BACKGROUND=1` with an Elicitation hook that declines (simulating no dialog support), or use a fixture client without elicitation.
   - Expected: the «Claude просит подтвердить» card appears in the Overseer, along with a system notification. The decision there completes the task.
6. While the controller keeps playing, Claude prepares a non-active terminal.
   - Expected: no confirmation.

### J5: Handout pack (User Story 5, SC-005)

1. Start with no session open: turn access on in «ПОМОЩНИК CLAUDE» on the start screen. In an empty temporary folder `…/campaign/groups/g1/` with `characters/players.json`, ask Claude to create the session at `…/preparation/session-07/handouts/terminal-medbay.json`, link `../../../characters/players.json`, fill it, and write the pack with a run card at `…/preparation/session-07/terminal-medbay-run-card.md`. Include a front-matter header and GM notes.
   - Expected:
     - The Overseer leaves the start screen for the created session, and «ПОМОЩНИК CLAUDE» moves below «ПУБЛИЧНЫЙ ДОСТУП» still showing «Подключено: 1».
     - The pack writes only the run card. The session is the open one, saved at its own path.
     - The session reopens with the player configuration resolved, and `players.json` is not copied.
     - The run card lists every decision command and device transition.
     - The GM notes appear only in the run card.
2. Repeat the pack write.
   - Expected: an overwrite confirmation names the run card.
3. Unlink the player configuration, and request the pack.
   - Expected: the missing player configuration is reported as a problem, and nothing is written.
4. Point the player configuration to another volume, such as a USB drive or a `/Volumes` disk image.
   - Expected: `NO_RELATIVE_LINK`, and nothing is written.

### J6: Rehearsal and playbooks (User Stories 7 and 6, SC-009, SC-010)

1. Run `/fallout-terminal:rehearse-session` on the demo copy.
   - Expected: zero problems, possibly some notes, and Claude's narrative review.
2. Add a condition that blocks the only command to an entry and has no recovery, then rehearse again.
   - Expected: exactly one `UNRECOVERABLE_BLOCK` problem.
3. Press «ПРОВЕРИТЬ СЕССИЮ» in the Overseer.
   - Expected: the same report and revision as Claude's check, with the same `UNRECOVERABLE_BLOCK` problem.

### J7: Characters (User Story 8)

1. Ask: «У Спока Интеллект 8 и перк Хакер».
   - Expected: the update applies with the same ID, both in the Overseer and in `players.json`.
2. During a broadcast, ask Claude to rename a character, or to change or delete one.
   - Expected: `change_character` is refused at once with `BROADCAST_RUNNING`, without asking the GM, because the application changes the roster only between broadcasts (the Overseer disables its character editor then). Nothing changes in the Overseer or in `players.json`.

## Evidence to record

- **Automated gates**: the command outputs.
- **Conformance**: the report path, or `NOT RUN` with the reason.
- **J1–J7**: pass or fail, with screenshots of the panel, a confirmation dialog, an Overseer card, and the «CLAUDE» undo label.
- **Client environment**: the Claude Code version and model. When skills or tasks are unavailable on that client, record `NOT RUN` for J6 or J4.5.
