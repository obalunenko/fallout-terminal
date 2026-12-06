# Feature Specification: Overseer MCP Server for Claude

**Feature Branch**: `043-overseer-mcp-server`

**Created**: 2026-11-30

**Status**: Draft

**Input**: User description: "реализуй mcp чтобы можно было управлять терминалами, помогать гейм мастеру и готовить раздатки https://claude.com/resources/articles/skills-over-mcp-tasks-and-more. Если что-то непонятно - задавай вопросы"

## Clarifications

### Session 2026-11-30

- Q: What should Claude be able to do through MCP in the first version? → A: All four areas. It prepares content (terminals, groups, menus, entries, commands, facility devices, bindings, faults, checks, and preview), runs live play (activation, approvals, device states, controller handover, scene reset), assists the GM during play (what players see, pending decisions, recent activity, suggested consequences), and maintains the player characters in the player configuration.
- Q: What are «раздатки» in this feature? → A: Only the terminal handout pack: session JSON linked to `players.json`, and a GM run card, as the campaign skill `build-fallout-player-terminal` produces today, always matching the running application version. Printable in-world documents and player knowledge sheets are out of scope.
- Q: How does Claude connect? → A: Through a server built into the running application. The Overseer turns it on. It accepts only programs on the same computer that present an access key, like the existing `fallout-tracker` server, and it reaches both the open session and the live game.
- Q: How freely may Claude act? → A: Reading and preparation need no confirmation. An action that players see, or that is hard to undo (approving a command, changing a device state, resetting the scene, deleting), runs only after the GM confirms it.
- Q: Who writes the handout pack files? → A: The application. Claude names the target paths, and the application checks the files and writes them atomically. It overwrites an existing file only after the GM confirms.
- Q: Where does the GM confirm Claude's actions? → A: In a dialog in Claude's client. When the client cannot show one, the request appears in the Overseer window.
- Q: Which sessions may Claude work with? → A: Any session or player configuration at an explicit path. Claude may open or create one. Replacing the session open in the application needs the GM's confirmation, and it is refused while a broadcast is running.
- Q: Which playbooks (skills) does the application ship? → A: Four: building a terminal handout pack, running a live game, designing a facility scenario, and checking a session before play.
- Q: How does the MCP server become permitted under the project constitution? → A: By an amendment made in this feature's branch during planning. It is a MINOR version (8.4.0 → 8.5.0) with a new section on local agent access. A time-bounded Complexity Tracking exception is not used, because the server is permanent.
- Q: Which of Claude's changes during a broadcast wait for the GM's confirmation? → A: Only changes that are visible now. That means live actions, and edits that change what players can see or open on the active terminal at this moment. The application decides by comparing the active terminal's player view before and after the edit. Edits to other terminals apply without confirmation. Deleting and resets are confirmed at any time.
- Q: Can players keep playing while a Claude action waits for confirmation, and what makes the action stale? → A: Players are not blocked. An action goes stale only when the state it depends on changes, such as the facility for device actions, the session for edits, the player request itself for approvals, and the controller and connections for handover. Player navigation and hacking moves alone do not make it stale.
- Q: Does the handout pack copy `players.json` into its folder or only link to the existing file? → A: It only links. The pack writes the session JSON and the run card. The player configuration stays where it is open and autosaved, and the written session links to it by a relative path. When no relative path exists, the pack is refused.
- Q: What history of player actions does Claude receive with the game situation? → A: The current broadcast with a cursor. The situation includes the 50 latest player actions of the current broadcast. The full history of that broadcast can be read in pages and from «after action N», so Claude misses nothing between waits. The history is cleared when the broadcast ends, and Claude never reads the log files.
- Q: The constitution forbids agent capabilities that the Overseer lacks. Who gets the session check? → A: Both. The Overseer gains «ПРОВЕРИТЬ СЕССИЮ» with the same report, and Claude's check calls the same application check.
- Q: May the pack write a copy of the session to another path? → A: No. The pack covers the open session at its own path. Claude first creates or opens the session at the target path. The pack checks it, confirms it is saved, and writes the run card.
- Q: May the pack be written when the session links no player configuration? → A: No. A missing player configuration is a problem, and the pack is refused.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Connect Claude to the running application (Priority: P1)

Before a session the GM opens «ПОМОЩНИК CLAUDE» in the Overseer and presses «Включить». The panel shows a one-line connection command with a freshly generated access key and a «Скопировать команду» button. The GM pastes the command into Claude Code on the same computer. Claude Code then lists the Fallout Terminal tools and the four playbooks. The panel shows «Подключено: 1» and the time of the last request. Pressing «Выключить» cuts every Claude connection at once, and the players' game is not affected.

**Why this priority**: Nothing else in this feature works until Claude can connect. Connecting is also the main security boundary: only this computer, only with the key, and only while the GM allows it.

**Independent Test**: Start the application with the demo session, enable access, connect Claude Code with the copied command, and ask for the status. Then disable access and check that the next request is refused. Use a wrong key and check that the request is refused. Request the access address from another device on the LAN and through the public link, and check that it is not served there.

**Acceptance Scenarios**:

1. **Given** access for Claude has never been enabled, **When** the GM opens «ПОМОЩНИК CLAUDE», **Then** the panel says «Выключен» and explains in one sentence that Claude will receive the content of the open session and player configuration.
2. **Given** the GM presses «Включить», **When** the key is created and stored, **Then** the panel shows the connection command with the key once and offers «Скопировать команду». After the panel closes, it shows only that a key exists.
3. **Given** access is on and Claude Code is configured with the command, **When** Claude Code starts, **Then** it lists the application's tools and playbooks, and the panel shows the connection count and the time of the last request.
4. **Given** a connected Claude, **When** the GM presses «Выключить», **Then** open connections are closed, waiting confirmations are cancelled, long operations end as cancelled, and later requests are refused until access is enabled again. After access is enabled again, the old long-operation handles are unknown.
5. **Given** a key that may have leaked, **When** the GM presses «Новый ключ» and confirms, **Then** the old key stops working at once and the panel shows the new command once.
6. **Given** the operating system's secure credential store is locked or unavailable, **When** the GM presses «Включить», **Then** access stays off, the panel names the problem without technical detail, and local and public play keep working.
7. **Given** the GM restarts the application with access left on, **When** the application starts, **Then** access is on again with the same key and address, and Claude Code reconnects without a new command.

---

### User Story 2 - Prepare terminal content with Claude (Priority: P1)

The GM asks Claude: «Сделай терминал медотсека Убежища 76: журнал главврача из трёх записей, папку с картами пациентов и команду разблокировки аптечного шкафа, которая переводит шкаф из „Заперт“ в „Открыт“». Claude reads the session, plans the changes, and applies them as one step. The new terminal, its menu, the device, and the command appear in the Overseer at once. The GM can undo the whole step with one «Отменить». When Claude asks for something invalid, such as a transition to a state that does not exist, nothing changes. Claude receives the same reason the Overseer form would show and fixes its request.

**Why this priority**: Preparation is the most frequent and the safest use of an assistant. It gives value even with no players connected.

**Independent Test**: With the demo session open and no broadcast, ask Claude to add a terminal with entries, a folder, a device, and a state-changing command that runs a device transition. Check that the Overseer shows everything, that the session passes the Overseer's checks, that «Предпросмотр» shows the expected player view, and that one «Отменить» removes all of it.

**Acceptance Scenarios**:

1. **Given** an open session, **When** Claude asks for the session overview, **Then** it receives terminals and groups, each terminal's menu tree with node types and command modes, facility devices with states, transitions, bindings, faults, and recovery paths, the player configuration link, and the current check results, each with the identifiers it needs for later edits.
2. **Given** Claude sends a set of edits as one step and every edit is valid, **When** the application applies it, **Then** all edits are saved together, the Overseer shows them without a reload, and the undo history gets one step labelled as Claude's.
3. **Given** one edit in the set is invalid, **When** the application checks the set, **Then** nothing is saved and Claude receives each problem with the same wording and target the Overseer would show.
4. **Given** the GM changed the same session after Claude last read it, **When** Claude sends edits based on the older reading, **Then** nothing is saved and Claude receives the current state with a note that the session changed meanwhile.
5. **Given** a terminal and a device state, **When** Claude asks for a preview, **Then** it receives what players would see on that terminal in the current state and in the chosen state, with the differences listed, and the players' screens do not change.
6. **Given** Claude wants to delete a device that commands and bindings refer to, **When** it asks for dependencies, **Then** it receives every reference. Deleting the device needs the GM's confirmation (User Story 4) and follows the Overseer's rules for those references.

---

### User Story 3 - Let Claude watch the game and advise the GM (Priority: P1)

During play the GM asks Claude: «Следи за игрой и подсказывай». Claude reads the situation: the active terminal, what is on the players' screen, who controls it, which players are connected, the device states and active faults, and the most recent player actions. It then waits without blocking the conversation. When the controller asks to run «Открыть гермодверь», Claude learns of it within seconds. It tells the GM what approval would change and suggests a consequence in the world. It never decides what the player characters do.

**Why this priority**: This is the help the GM cannot get from the Overseer window alone while running a table: one place that tells them what is happening and what each decision would do.

**Independent Test**: Start a broadcast of the demo session with one controller. Ask Claude for the situation and check it against the Overseer and the player screen. Start a wait, have the controller request a state-changing command, and check that the wait ends with that request, its confirmation text, and its effects. Cancel a second wait and check that it ends as cancelled.

**Acceptance Scenarios**:

1. **Given** a running broadcast, **When** Claude asks for the situation, **Then** it receives the active terminal and group, the current menu path and open entry, the hacking stage without the answer, the controller and observers by character name, the waiting decisions with their texts and effects, the device states and active faults, and the 50 latest player actions of the current broadcast, each with its sequence number.
2. **Given** Claude waits for the next game event, **When** a player request needs the GM's decision, **Then** the wait ends within 2 seconds with that request and what approving or rejecting it would change.
3. **Given** Claude waits with a time limit and nothing happens, **When** the limit passes, **Then** the wait ends with «ничего не произошло» and the current situation.
4. **Given** a wait is running, **When** Claude cancels it, the GM disables access, or Claude stops checking on it for 60 seconds, **Then** it ends as cancelled and nothing in the game changes. After access is enabled again, its handle is unknown.
5. **Given** no broadcast is running, **When** Claude asks for the situation, **Then** it is told that there is no broadcast and what is needed to start one.

---

### User Story 4 - Run live play through Claude with the GM's confirmation (Priority: P1)

The GM tells Claude: «Одобри дверь и переведи турель в режим тревоги». Claude prepares both actions and asks for confirmation. A dialog in Claude Code lists exactly what will change: approve the controller's request «Открыть гермодверь», which moves «Гермодверь Убежища 76» from «Заперта» to «Открыта», and move «Турель Т-3» from «Дежурство» to «Тревога». The GM presses «Подтвердить». Both changes reach the players at once. If the GM declines, or the scene changes before the answer, nothing changes.

**Why this priority**: Live control is what turns the assistant from an advisor into a co-pilot. The confirmation rule keeps the GM in charge of everything the players experience.

**Independent Test**: Start a broadcast of the demo session. For each live action (start and stop the broadcast, activate a terminal, approve and reject a request, run a device transition, force a state, switch a fault, reset a device, reset the scene, reset a command state, reset a failed hack, force a hack success, hand over control), ask Claude to do it. Check that it waits for confirmation, applies after «Подтвердить», changes nothing after «Отклонить» or expiry, and is refused when the state changed in between. Repeat with a client that cannot show dialogs and confirm in the Overseer.

**Acceptance Scenarios**:

1. **Given** a running broadcast, **When** Claude asks for a live action or for an edit that changes the active terminal's player view, **Then** the change waits for the GM's confirmation. The confirmation names every affected terminal, device, command, or character, and the states before and after.
2. **Given** the GM presses «Подтвердить», **When** the scene has not changed since Claude prepared the action, **Then** the change applies exactly as the same Overseer action would, and connected players see it without reconnecting.
3. **Given** the GM presses «Отклонить», or the confirmation expires after 10 minutes, **When** the wait ends, **Then** nothing changes and Claude is told which of the two happened.
4. **Given** a confirmation is waiting, **When** the GM resolves the same player request in the Overseer or another change makes the prepared action stale, **Then** the confirmation is withdrawn, nothing from it applies, and Claude receives the current state.
5. **Given** Claude's client cannot show confirmation dialogs, **When** Claude asks for a confirmed action, **Then** the Overseer shows a «Claude просит подтвердить» card with the same content and «Подтвердить» and «Отклонить», and Claude's request waits for that answer.
6. **Given** Claude asks to hand over control, **When** the GM confirms, **Then** the chosen connected player with an assigned character becomes the controller and the previous one becomes an observer, as with «СДЕЛАТЬ УПРАВЛЯЮЩИМ».
7. **Given** no broadcast is running, **When** Claude edits content (User Story 2), **Then** no confirmation is asked unless the edit deletes something or resets state.
8. **Given** a running broadcast, **When** Claude adds entries to a terminal that is not active and the active terminal's player view does not change, **Then** the edit applies without confirmation. Activating that terminal later through Claude waits for confirmation.

---

### User Story 5 - Prepare a terminal handout pack (Priority: P2)

The GM prepares session 7 in the campaign repository and asks Claude: «Собери пакет терминала для сессии 7 группы 1». Claude creates a session at `…/session-07/handouts/terminal-medbay.json`, fills it (User Story 2), links the group's existing `…/characters/players.json`, and asks the application to write the pack. The application checks the session and the player configuration together and confirms that the session is saved at its own path. It then writes the run card `…/session-07/terminal-medbay-run-card.md`. The card lists every command that needs a decision, what approval changes, every transition, device, fault, and recovery path, how to start the broadcast, and the fallback without the application. Claude adds the GM's notes about consequences in the world to the generated part.

**Why this priority**: Handout preparation is the third goal of the request. It builds on authoring (User Story 2), so it comes after it.

**Independent Test**: Ask Claude to create a new session at a path in an empty folder, link a player configuration in a sibling folder, add content, and write the pack with a run card and GM notes. Check that the files exist, that the session opens in the application with the player configuration resolved, that the run card lists every decision command and device transition of the session, and that the GM notes appear only in the run card. Repeat the pack and check that the GM is asked before the run card is overwritten.

**Acceptance Scenarios**:

1. **Given** no session is open, **When** Claude asks to create a session at an explicit path, **Then** the application creates an empty valid version-1 session there, opens it, and autosaves later edits to that path.
2. **Given** a session is open and no broadcast is running, **When** Claude asks to open another session file, **Then** the GM confirms the replacement, the application opens the file, and the undo history is cleared as when the GM opens a session.
3. **Given** a broadcast is running, **When** Claude asks to open or create another session, **Then** the request is refused with the reason, and the broadcast continues.
4. **Given** a complete open session and player configuration, **When** Claude asks to write the pack, **Then** the application checks both together. Only when no problem is reported does it confirm that the session is saved at its own path, write the run card atomically, and return the paths. The session's link to the player configuration is relative and resolves from the session's folder.
5. **Given** the requested run card already exists, **When** the pack is written, **Then** the GM confirms the overwrite, naming the file, and declining writes nothing.
6. **Given** the check reports a problem, including a missing player configuration, **When** the pack is requested, **Then** no file is written and Claude receives every problem.
7. **Given** Claude provides a header block and GM notes, **When** the run card is written, **Then** the card contains them verbatim and the generated sections, and the session JSON contains none of them.
8. **Given** the linked player configuration is on a different volume from the session, **When** the pack is requested, **Then** no file is written, `players.json` is not copied, and Claude is told that no relative link exists.

---

### User Story 6 - Playbooks that match the running version (Priority: P2)

In Claude Code the GM types `/fallout-terminal:build-terminal-pack` or simply asks for a terminal. Claude loads the playbook that the running application ships. It describes the current content types, command modes, facility rules, limits, and checks of exactly this application version. When the application updates, the playbooks update with it, and nothing needs to be installed separately. The campaign skill `build-fallout-player-terminal` no longer has to keep its own copy of the application rules.

**Why this priority**: Playbooks make Claude's preparation and play help consistent and current. The tools still work without them, so they follow the P1 stories.

**Independent Test**: Connect Claude Code, list the playbooks, and load each one. Check that every example in every playbook passes the shipping application's checks, that the playbooks name only tools the application offers, and that after a version change the playbook content reported to the client changes with it.

**Acceptance Scenarios**:

1. **Given** a connected client that supports server playbooks, **When** it lists them, **Then** it finds `build-terminal-pack`, `run-live-game`, `design-facility-scenario`, and `rehearse-session`, each with a Russian description of when to use it.
2. **Given** a playbook is loaded, **When** Claude follows it, **Then** it refers only to tools, fields, and modes the running version supports.
3. **Given** a client without playbook support, **When** it connects, **Then** every tool still works and the session check (User Story 7) still runs.
4. **Given** the `run-live-game` playbook, **When** Claude follows it during play, **Then** it proposes situations, consequences, and decisions for the GM, and never writes lines, thoughts, decisions, or actions for player characters.

---

### User Story 7 - Check a session before play (Priority: P2)

The evening before a game the GM asks Claude: «Прогони сессию перед игрой». Claude starts a check of the whole session, which may take a while, and keeps talking to the GM meanwhile. The check reports problems that can stop play: what the Overseer would reject, a fault with no way to clear it that blocks the only command to a critical record, a terminal outside any group, a missing player configuration, and characters with missing fields. It also lists notes, such as a device state that only a forced change reaches. Claude adds its own reading of the narrative, the meaning of terminal groups, and text that might reveal GM secrets to players.

**Why this priority**: A rehearsal prevents a stuck table. It relies on authoring and playbooks being in place.

**Independent Test**: Seed a copy of the demo session with one finding of each kind, run the check, and confirm that each finding is reported once, as a problem or a note, with its location, and nothing else is reported. Run it on the unmodified demo session and confirm it reports no problems.

**Acceptance Scenarios**:

1. **Given** an open session, **When** Claude starts the check, **Then** it gets a handle at once, can ask for progress, and receives the full report when the check ends.
2. **Given** a session with any of the reported finding kinds, **When** the check ends, **Then** each finding appears once, marked as a problem or a note, with the terminal, node, device, condition, or character it concerns.
3. **Given** the session changes during the check, **When** the check ends, **Then** the report says which session revision it checked.
4. **Given** a check is running, **When** Claude cancels it, **Then** it ends as cancelled.
5. **Given** an open session, **When** the GM presses «ПРОВЕРИТЬ СЕССИЮ» in the Overseer, **Then** the Overseer shows the same report as Claude's check of the same revision: problems and notes, each with its item.

---

### User Story 8 - Maintain player characters (Priority: P3)

The GM tells Claude: «У Спока Интеллект теперь 8, и у него появился перк Хакер». Claude updates the character in the linked player configuration, keeping its stable identifier. During a broadcast the roster cannot change, as in the Overseer: Claude's change is refused with the reason, and Claude repeats it after the broadcast.

**Why this priority**: Character upkeep is small but recurring. The Overseer already covers it, so Claude support is a convenience.

**Independent Test**: With a player configuration open, ask Claude to add, rename, and update a character's Intelligence and «Хакер» perk, and then delete an unassigned character. Check the Overseer and the saved file after each step. Check that deleting a character waits for confirmation. Repeat during a broadcast, and check that every change is refused with the reason and nothing changes, as the Overseer's character editor is read-only then.

**Acceptance Scenarios**:

1. **Given** an open player configuration, **When** Claude adds a character with a name, Intelligence `1–10`, and the «Хакер» perk flag, **Then** the character is saved with a stable identifier and appears in the Overseer.
2. **Given** an existing character, **When** Claude renames it or changes its Intelligence or perk, **Then** its identifier stays the same.
3. **Given** Claude asks to delete a character, **When** the GM confirms, **Then** the application applies the Overseer's rules for characters assigned to connected players.
4. **Given** an Intelligence outside `1–10`, **When** Claude sends it, **Then** nothing changes and Claude receives the reason.

---

### Edge Cases

- No session is open: reading tools say so, and edits are refused until Claude or the GM opens or creates one.
- No player configuration is linked: the broadcast cannot start, the situation says why, and the pack is refused because the check reports the missing player configuration as a problem.
- The GM edits the same item in the Overseer while Claude's edit arrives: the later edit is refused as stale, and the Overseer form keeps the GM's entered data and shows the reason, as for any stale edit today.
- Two Claude clients act at once: each request is checked against the revision it was based on. Only one of two conflicting changes applies, and the other is refused with the current state.
- The GM undoes Claude's step in the Overseer: Claude's next reading shows the undone state, and Claude's edits based on the older reading are refused as stale.
- A player request waiting for the GM is resolved in the Overseer while Claude's confirmation is open: the confirmation is withdrawn (Scenario 4.4).
- The controller navigates, opens entries, or makes hacking moves while Claude's device action waits for confirmation: players are not blocked, the facility does not change, and the GM's «Подтвердить» applies the action. If a player command changes the facility first, the action is refused as stale.
- During a broadcast Claude edits a facility binding that shows only in a device state the facility is not in: the active terminal's player view does not change, so the edit applies without confirmation. When a later confirmed action moves the device into that state, the confirmation describes the new view.
- The application quits or restarts with confirmations or long operations open: they end as cancelled. After a restart Claude's handles are unknown, and Claude is told to read the situation again.
- Claude connects in the middle of a broadcast: it reads the history from the first entry in pages, then waits after the last sequence number it read, so no action is missed.
- The broadcast ends while Claude waits: the wait ends with the broadcast's end, and the history is cleared.
- Claude's client disconnects mid-wait: the wait ends as cancelled once the client has not checked on it for 60 seconds, nothing changes, and a confirmation waiting only in that client's dialog is withdrawn.
- The access address is already taken by another program: access stays off, the panel says that the address is busy, and the rest of the application works.
- A request comes from a web page, presents no key, or presents a wrong key: it is refused without revealing whether a key exists, and the refusal is logged.
- A request is oversized, malformed, or names an unknown terminal, node, device, or character: it is refused whole, with the reason, and nothing changes.
- A path for a session, player configuration, or run card is relative, points inside the application bundle or its data folder, has the wrong extension, or names a folder that does not exist: the request is refused with the reason.
- An opened session file is invalid or of another version: it is not opened. The current session stays open, and Claude receives the same problems the Overseer would show.
- The client cannot show dialogs and the Overseer window is minimized: the card waits in the Overseer, and the GM gets the same system notification as for a waiting player request (feature 028).
- Claude asks for a change that the Overseer itself does not offer, such as setting a hacking answer: no such tool exists, and the request is refused as unknown.
- More connections than the supported number try to connect: the extra connection is refused with a clear reason, and the existing ones keep working.

## Requirements *(mandatory)*

### Functional Requirements

#### Access and connection

- **FR-001**: The Overseer MUST offer a «ПОМОЩНИК CLAUDE» panel that turns access for Claude on and off, shows its state («Выключен», «Ожидает подключения», «Подключено: N»), the time of the last request, and any problem that keeps it off.
- **FR-002**: Access MUST be off by default and MUST be enabled only by an explicit GM action in the Overseer. The GM's choice MUST persist across restarts as a non-secret preference.
- **FR-003**: Access MUST accept connections only from programs on the same computer. It MUST NOT be reachable through the LAN player address or through the public access link.
- **FR-004**: Every request MUST present a valid access key. Requests without a key, with a wrong key, or originating from a web page MUST be refused without changing anything and without revealing whether a key exists.
- **FR-005**: On first enable, and on «Новый ключ», the application MUST generate a new random access key and store it only in the operating system's secure credential store. It MUST show the key once, inside a ready-to-paste connection command for Claude Code, with «Скопировать команду». It MUST NOT show or return the key again.
- **FR-006**: «Новый ключ» MUST ask for confirmation, MUST invalidate the previous key at once, and MUST close connections that used it.
- **FR-007**: «Выключить», quitting the application, and key replacement MUST close open connections, withdraw waiting confirmations, and end running long operations as cancelled, within the application's existing shutdown budget. Afterwards their handles MUST be reported as unknown.
- **FR-008**: The access address MUST stay the same across restarts so that a configured client reconnects without changes. When the address is taken, access MUST stay off and the panel MUST say so.
- **FR-009**: When the secure credential store is locked, denied, or unavailable, access MUST stay off with a safe explanation. Local, LAN, and public play MUST be unaffected.
- **FR-010**: The application MUST serve up to four simultaneous connections. It MUST refuse a fifth with a clear reason, without affecting existing connections.
- **FR-011**: The server MUST identify itself to clients as `fallout-terminal` with the application version, so that its playbooks appear in Claude Code as `/fallout-terminal:<playbook>`.

#### What Claude can see

- **FR-012**: Claude MUST be able to read exactly what the Overseer can see of the open session, player configuration, broadcast, and facility, and nothing more. Hacking answers and candidate solutions the Overseer does not see MUST NOT be exposed.
- **FR-013**: Claude MUST NOT be able to read, receive, or infer any stored secret: the access key, the public-access provider token, the player password, or any other secure-store content. Public access MAY be reported only as on or off, with its redacted status and player address.
- **FR-014**: Claude MUST NOT reach any file other than session JSON and player configuration files it opens or creates (FR-024), and the run cards it asks the application to write (FR-040).
- **FR-015**: The session overview (Scenario 2.1) MUST return every identifier Claude needs to address terminals, groups, nodes, commands, devices, states, transitions, bindings, conditions, recovery paths, and characters in later requests, together with the session revision it reflects.

#### Content preparation

- **FR-016**: Claude MUST be able to create, change, reorder, and delete terminals, terminal groups and their order, folders, entries, and commands in each of the three command modes. It MUST also be able to manage facility devices, states, transitions, transition assignments to commands, bindings, diagnostic conditions, recovery paths, and recovery programs. Every operation the Overseer's authoring offers MUST be available.
- **FR-017**: Every edit MUST pass the same validation as the same edit in the Overseer. A rejected edit MUST change nothing and MUST return each problem with the Overseer's wording and target.
- **FR-018**: Claude MUST be able to send many edits as one step. The step MUST apply all edits or none, MUST be saved as one autosave, and MUST form one undo step labelled as Claude's in the Overseer's shared history.
- **FR-019**: When an edit or step is refused as stale under FR-029, the refusal MUST return the current revision and the changed items.
- **FR-020**: Applied edits MUST appear in the Overseer without a reload and MUST reach live players exactly as Overseer edits do.
- **FR-021**: Claude MUST be able to request the Overseer's preview of a terminal in the current state and with chosen device states or conditions, and the Overseer's dependency report for any item. Neither MAY change the players' screens or the session.
- **FR-022**: A step MUST be refused whole when it exceeds the size limits the application applies to sessions and requests. The refusal MUST name the limit.

#### Session and player configuration files

- **FR-023**: Claude MUST be able to ask which session and player configuration are open and at which paths.
- **FR-024**: Claude MUST be able to open an existing session or player configuration, or create a new empty one, at an explicit absolute path with a `.json` extension in an existing folder outside the application bundle and the application's data folder.
- **FR-025**: Opening or creating a session that replaces the open one MUST need the GM's confirmation and MUST be refused while a broadcast is running. Creating a file MUST NOT overwrite an existing file without the GM's confirmation that names it.
- **FR-026**: A session that Claude opens or creates MUST behave exactly as one the GM opened. Its edits autosave atomically to that path, opening clears the undo history, and an invalid file is not opened and leaves the current session open.
- **FR-027**: Claude MUST be able to link the open session to a player configuration by a path that is stored relative to the session's folder.

#### Live play

- **FR-028**: Claude MUST be able to start and stop the broadcast, activate a terminal, and approve or reject a waiting player request (state change or terminal transition). It MUST also be able to run a device transition, force a device into a state, switch a fault, reset a device, reset the scene, reset a command state, reset a failed hack, force a hack success, hand over control, assign and release characters, and rename logical sessions. Each MUST behave exactly as the same Overseer action, including its preconditions, refusals, and effects on players.
- **FR-029**: Every live action and every edit MUST carry the revision of the state it depends on. It MUST be refused, with nothing changed, when that state changed before it applies. The state each action depends on:
  - edits, file actions, and player-configuration changes: the session or player configuration revision;
  - device transitions, forced changes, fault switches, and device and scene resets: the facility revision;
  - approving or rejecting a player request: that request, which must still be waiting;
  - starting or stopping the broadcast and activating a terminal: the broadcast and its active terminal;
  - handover, assigning and releasing characters, and renaming logical sessions: the controller and the connected logical sessions;
  - command-state reset: that command's state;
  - failed-hack reset and forced hack success: that terminal's hacking attempt.

  Player navigation, opening entries, and hacking moves MUST NOT make an action stale unless they change that state. A Claude action waiting for confirmation MUST NOT block players. Navigation, entries, requests, and hacking continue as usual.
- **FR-030**: Claude MUST be able to read the situation as described in Scenario 3.1. It MUST NOT include hacking answers, player passwords, or other values the Overseer does not show.
- **FR-030a**: The application MUST keep a history of player actions for the current broadcast. Each entry has a sequence number increasing within the broadcast, the time, the character, the kind of action, the terminal and item, and the outcome.
  - Claude MUST be able to read the whole history in pages, and every entry after a given sequence number.
  - The history MUST be cleared when the broadcast ends and MUST NOT be saved.
  - Claude MUST NOT be able to read the retained runtime log files.
- **FR-031**: Claude MUST be able to wait for the next game event of a chosen kind: a player request needing a decision, any player action, a controller change, a player connecting or leaving, a facility change, or the broadcast ending.
  - The wait MUST have a time limit of Claude's choice up to 60 minutes.
  - A wait MAY start after a given sequence number. When matching actions after that number already exist, it MUST end at once with them.
  - Otherwise it MUST end within 2 seconds of the event with the event, its sequence number, and the current situation, or at the limit with «ничего не произошло».
- **FR-032**: A waiting player request reported to Claude MUST include its confirmation text and what approval and rejection would each change: the command state, terminal transition, device transitions, and what players would see.

#### Confirmation

- **FR-033**: While a broadcast is running, a change Claude requests MUST wait for the GM's confirmation when it is a live action (FR-028) or when it changes what players can see now. A change is visible now when it changes the active terminal's player view. A character change never is, because the roster cannot change during a broadcast (FR-054).
  - The player view is what the Overseer's preview shows for the current state: the intro text, the hacking level, and the name, visibility, and availability of every menu item, record text, and command that players can reach there.
  - The application MUST decide by comparing the view before and after the change.
  - When any change in a step is visible now, the whole step MUST wait, and its confirmation MUST describe every change in it.
  - Other edits during a broadcast MUST apply without confirmation, such as preparing a terminal that is not active.

  Some actions MUST wait for confirmation at any time:
  - starting the broadcast;
  - deleting anything;
  - resetting a device, the scene, a command state, or a failed hack;
  - replacing the open session;
  - overwriting a file;
  - deleting a character.
  Nothing else MAY ask for confirmation: reading, preview, the session check, writing a pack whose run card is a new file, edits outside a broadcast, and edits during a broadcast that are not visible now.
- **FR-034**: A confirmation MUST describe in Russian every effect of the request, naming each terminal, node, device, command, and character with its display name, and the states before and after. One request MUST produce one confirmation even when it contains many changes.
- **FR-035**: When Claude's client supports dialogs, the confirmation MUST appear there. Otherwise it MUST appear in the Overseer as a «Claude просит подтвердить» card with «Подтвердить» and «Отклонить», next to the waiting player requests, with the same system notification (feature 028).
- **FR-036**: A confirmation MUST end in exactly one outcome: confirmed and applied, refused as stale (FR-029), declined, expired after 10 minutes, or withdrawn. Only «confirmed» MAY change anything, and it MUST apply exactly the described change against the state it described. A confirmed request of several ordered actions MUST apply them in that order, each only while it still makes the change the GM confirmed. Once one or more of them applied, the request MUST end confirmed when a later action fails, becomes impossible, or would make another change, or when access is disabled, the key is replaced, or the application closes. The applied actions stay and are reported by count, and nothing after them applies.
- **FR-037**: A waiting confirmation MUST be withdrawn when any of these happens:
  - its target is resolved or changed by someone else;
  - access is disabled or the key is replaced;
  - the confirmation waits in the requesting client's dialog inside a long operation, and that client stops checking on it for 60 seconds. The protocol keeps no connection, so this silence is how a disconnected client is detected. A dialog shown on the same request (FR-038) has no such check, and it ends at the 10-minute expiry.
- **FR-038**: When the client supports long operations, requests that need confirmation MUST NOT block Claude. Claude MUST receive a handle at once, MUST be able to ask for progress, receive the outcome, and cancel. A client that shows dialogs but does not support long operations MUST confirm in a dialog on the same request. A client that supports neither MUST receive a refusal, with the reason, for every request that needs confirmation. Its reads and its edits that need no confirmation MUST keep working.

#### Long operations

- **FR-039**: Waiting for game events, waiting for confirmations, and the session check MUST run as long operations. Claude MUST receive a handle at once and MUST be able to poll progress, receive the result, and cancel. Results MUST stay retrievable for at least one hour within the application run. A wait for game events whose client stops checking on it for 60 seconds MUST end as cancelled. After a restart, unknown handles MUST be reported as unknown.

#### Handout pack

- **FR-040**: Claude MUST be able to ask the application to write a terminal handout pack: the open session at its own path and, optionally, a run card at an explicit absolute path with the extension `.md`, under the path rules of FR-024. The pack MUST NOT write the session to any other path, and MUST NOT write or copy the player configuration. Both stay at their own paths, where they are opened and autosaved. To pack a session at a new path, Claude first creates or opens it there (FR-024).
- **FR-041**: Before writing anything, the application MUST check the session and the player configuration together with the Overseer's validation and the check of FR-047. It MUST write nothing when any problem is reported. Notes do not block the pack. When no problem is reported, it MUST confirm that the open session is saved at its own path, write the run card atomically, and return the paths.
- **FR-042**: The session MUST link the player configuration by a path relative to the session's folder that resolves to the open player configuration. When the files are on different volumes or no relative path exists, the pack MUST be refused with the reason. The session MUST stay a valid version-1 session that the application opens unchanged.
- **FR-043**: The generated part of the run card MUST list, in Russian and per terminal:
  - the terminal's group, hacking level, and how players reach it;
  - every command that needs the GM's decision, with its confirmation text and what approval changes;
  - every terminal transition and its way back;
  - every device with its states, starting state, transitions, and the commands and programs that run them;
  - every fault with what it blocks and its recovery paths;
  - the launch checklist: player configuration, broadcast, player address, controller choice, and handover;
  - the fallback without the application or network.
- **FR-044**: The run card MUST include, verbatim and in the order given, the header block and GM notes Claude supplies. The session JSON MUST NOT contain the run card or any text supplied only for it.
- **FR-045**: Overwriting an existing run card MUST need the GM's confirmation that names the file. Declining MUST write nothing.

#### Session check

- **FR-046**: Claude MUST be able to start a check of the open session as a long operation (FR-039). The Overseer MUST offer the same check through «ПРОВЕРИТЬ СЕССИЮ» and show the same report. Both run the same application check.
- **FR-047**: The check MUST report each finding once, with the item it concerns. Findings come in two kinds.
  - **Problems**, which can stop play:
    - every problem the Overseer's validation reports;
    - diagnostic conditions that block a capability (a command, an entry, or a transition) and have no recovery path;
    - terminals outside exactly one group;
    - a missing or unresolvable player configuration;
    - characters with missing or out-of-range fields.
  - **Notes**, which are worth a look:
    - device states no authored transition reaches from the starting state, so only a forced change reaches them;
    - transitions that no command, recovery program, or recovery path runs, so only the GM's play controls run them;
    - empty folders, entries, and command results.
  On the unmodified demo sessions the check MUST report no problems.
- **FR-048**: The report MUST state the session revision it checked, and MUST separate problems from notes.

#### Playbooks

- **FR-049**: The application MUST ship four playbooks with every release: `build-terminal-pack`, `run-live-game`, `design-facility-scenario`, and `rehearse-session`, with Russian descriptions and content, offered to clients that support server-provided skills.
- **FR-050**: Each playbook MUST describe the content types, command modes, facility rules, limits, and checks of the shipping version, and MUST name only tools the server offers. Each example in a playbook MUST pass the shipping version's validation.
- **FR-051**: Every playbook MUST tell Claude that session content is visible to the players' browsers, so GM secrets belong only in the run card. The `run-live-game` playbook MUST instruct Claude never to write lines, thoughts, feelings, decisions, or actions for player characters, and to keep every player-visible change subject to the GM's confirmation.
- **FR-052**: Each playbook MUST stay within the size that supported clients load in full. Playbooks MUST change only with the application version.
- **FR-053**: Every tool MUST work for clients that do not support server-provided skills.

#### Player characters

- **FR-054**: Claude MUST be able to list, add, rename, and delete characters in the open player configuration and to set each character's Intelligence `1–10` and «Хакер» perk flag, with the Overseer's validation and rules for assigned characters. During a broadcast every roster change MUST be refused with the reason, as the Overseer refuses it.
- **FR-055**: A character's stable identifier MUST NOT change on rename or update. A new character MUST receive a stable identifier under the Overseer's rules.

#### Records and visibility of Claude's actions

- **FR-056**: Every Claude request that changes or tries to change anything MUST produce correlated records in the retained runtime log: one for the request and one for its outcome. Records MUST include the source «Claude», the action category, the safe target identifiers, the revisions before and after, the confirmation outcome where one applies, and the result. Connecting, disconnecting, and refused authentication MUST also be logged. Reads MUST NOT be logged one by one.
- **FR-057**: These records MUST NOT contain display names, character names, authored text, command output, hacking content, the access key, or other secrets. A failing log sink MUST NOT change any outcome.
- **FR-058**: Places in the Overseer that show who made a change, such as the device change feed and the undo history, MUST show Claude as the author of Claude's changes.

#### Compatibility

- **FR-059**: Session and player configuration files MUST stay in portable version 1. Files saved before this feature MUST open unchanged, and Claude's edits MUST save only what they change.
- **FR-060**: With access off or failing, every existing Overseer, player, LAN, and public-access behavior MUST stay unchanged.
- **FR-061**: Access for Claude MUST work on every supported distribution platform: macOS, Windows, and Linux.

### Impacted Application Surfaces *(mandatory)*

- **Composition and Wails bridge (`main.go`, `app.go`)**: Affected. Composition starts and stops the local agent endpoint with the application lifecycle. The private desktop service gains narrow operations:
  - for the «ПОМОЩНИК CLAUDE» panel: enable, disable, replace key, and status;
  - for deciding Claude confirmation cards;
  - for the «ПРОВЕРИТЬ СЕССИЮ» session check.

  It also gains named events for status and cards.
- **Domain and canonical state (`internal/domain/`, `internal/nav/`, `internal/hack/`, `internal/live/`, `internal/control/`)**: Affected. Claude becomes a second trusted Overseer-level source of authoring edits and live actions. It reuses the existing validation, revision checks, and transactions without new domain rules. Coordination gains confirmation-pending actions that resolve against a captured revision, and attributes Claude as the author.
- **Persistence (`internal/session/`, `internal/playerconfig/`, `sessions/`)**: Affected. Opening, creating, and linking files at explicit paths, and writing the run card atomically. The JSON shape is not changed. Demo sessions are not changed in behavior. They serve as the check baseline (FR-047) and as playbook example sources.
- **Player transport (`internal/player/`)**: Not affected in behavior. The agent endpoint MUST NOT be served from the player server or its listener. Players see Claude's changes through the existing publication.
- **Platform and public access (`internal/platform/`, `internal/tunnel/`)**: Affected. The access key is stored in the OS secure credential store through the existing adapter. The public-access endpoint MUST NOT route to the agent endpoint. Public access exposes only its redacted status to Claude.
- **Application update and release identity (`internal/update/`, `internal/version/`, `wails_updater*.go`)**: Affected only for the version that the server reports (FR-011) and that playbooks are tied to (FR-052). Update flow is unchanged.
- **Overseer UI (`frontend/overseer/src/`)**: Affected. The «ПОМОЩНИК CLAUDE» panel, Claude confirmation cards, the «ПРОВЕРИТЬ СЕССИЮ» report, Claude as author in feeds and the undo history, and live refresh after Claude's edits.
- **Player UI (`frontend/client/`)**: Not affected.
- **Tests and fixtures (`internal/**/*_test.go`, `tests/browser/`, `internal/testutil/`)**: Affected. Endpoint access and refusal, parity of every tool with the Overseer action, confirmations and every outcome, staleness, long operations, the pack, the check, playbook example validation, logging, redaction, and secret-leak scans.
- **Build and packaging (`go.mod`, `frontend/`, `build/`, `scripts/`)**: Affected. Playbooks are embedded in every release. Any protocol dependency needs a recorded need and an exact pin. Packaged builds on every target include the endpoint.

### State and Contract Requirements

- **Session/player-config compatibility**: Version 1 is unchanged (FR-059). The run card is a separate GM document and is not a session or player-configuration file.
- **Wails bridge and event contract**: New private operations and events for the panel and the confirmation cards. Each is protobuf-defined and validated again at the Go boundary. The access key leaves the Go boundary only in the one-time connection command (FR-005).
- **Protobuf/ConnectRPC contract**: The agent endpoint speaks the Model Context Protocol revision 2026-07-28 with its skills and tasks extensions and elicitation. That is a third-party JSON-RPC protocol, not ConnectRPC. The application-owned data it carries MUST derive from the governed protobuf contracts through an explicit adapter, as the constitution amendment in Dependencies permits. Player RPCs are unchanged.
- **Reconnect and multi-tab behavior**: A reconnecting client reads state afresh. Long-operation handles survive client reconnects within one application run. Confirmations shown only in a disconnected client's dialog are withdrawn (FR-037).
- **HTTP/static contract**: The agent endpoint accepts only local connections with the key, refuses browser-originated requests, and is separate from the player server, its port, and the public endpoint.
- **Runtime-state lifecycle**: Persisted state is the enabled preference (non-secret application configuration) and the key (secure store only). Connections, waiting confirmations, long operations, and results live only in the current run. They are cleared on disable, key replacement, and shutdown, and never written to session JSON. The player action history lives only for the current broadcast and is cleared when the broadcast ends.

### Security and Privacy Requirements

- The agent endpoint MUST be a private capability with Overseer-level authority. It MUST NOT be reachable from the player service, the LAN, or the public endpoint, and MUST NOT expose any capability the Overseer UI lacks.
- Every path, identifier, size, and value from Claude MUST be validated again at the privileged Go boundary. File access MUST be limited to FR-014.
- The access key follows Secret and Credential Governance: it is stored only in the OS secure store and shown once at generation. It is never persisted elsewhere, logged, put in events, statuses, process arguments, or fixtures, and never read back. The plain copy that Claude Code keeps in its own configuration is outside the application and is disclosed in the panel text.
- The panel MUST state that enabling access sends the open session, player configuration, and game situation to Claude, so GM secrets stored there reach the Claude service.
- Responses, logs, written files, events, and the Overseer UI MUST contain no access key, provider token, or player password (SC-006).

### Verification Requirements *(mandatory)*

- **Go tests**: Access control (local-only, key, browser origin, disabled, replaced key, connection limit). Parity of every authoring and live tool with the matching Overseer operation, including refusals. Staleness for edits and live actions, scoped to the state each depends on (FR-029), with player navigation and hacking moves leaving pending actions valid. Visible-now detection against the active terminal's player view (FR-033). Every confirmation outcome and withdrawal trigger. The player action history in pages and after a sequence number, a wait that starts after a sequence number, and clearing when the broadcast ends. The Overseer fallback card. Long operations (progress, result, cancel, retention, unknown after restart). Path rules. Pack checks, atomic writes, and overwrite confirmation. Run card contents against the demo sessions. The session check against seeded problems and the clean demo. Playbook presence, tool references, and example validation. Logging, correlation, redaction, and log-sink failure. Version-1 round trips.
- **Race testing**: `task test:race` for the endpoint, coordination with concurrent Overseer and Claude actions, confirmations racing against Overseer decisions, long operations, and shutdown.
- **Browser tests**: Playwright journeys for:
  - the panel: enable, copy, disable, and new key;
  - the «Claude просит подтвердить» card with confirm and decline;
  - the «ПРОВЕРИТЬ СЕССИЮ» report;
  - Claude's edits appearing in the Overseer and on a connected player terminal;
  - Claude shown as author.
- **Interactive verification**: In `task dev`, connect a real Claude Code client and run each user story against the demo session. Record client or model availability limits honestly as `NOT RUN`.
- **Packaging/release verification**: `task package` on the current host includes the embedded playbooks and starts the endpoint after enabling. A packaged double-click start needs no Terminal. `task secret-leak:check` covers the access key.

### Key Entities

- **Agent access**: The GM's permission for Claude to connect. It has an on or off preference, a key in the secure store, a stable local address, a status, and open connections.
- **Agent connection**: One connected client in the current run, with its supported capabilities (dialogs, long operations, playbooks) and its last activity.
- **Claude action**: One request from Claude to read, edit, or act. It has a kind, the revision it is based on, whether it needs confirmation, and an outcome.
- **Confirmation**: The GM's decision on one Claude action. It has a Russian description of every effect, the revision it was prepared against, where it is shown (client dialog or Overseer card), and exactly one outcome.
- **Long operation**: A wait for game events, a wait for confirmation, or a session check. It has a handle, progress, a result or error, cancellation, and retention within the run.
- **Game situation**: A read-only snapshot of the broadcast, active terminal, screen, roles, waiting decisions, facility state, and the 50 latest player actions, at a revision.
- **Player action history**: The numbered player actions of the current broadcast. It can be read in pages or after a sequence number, and is cleared when the broadcast ends.
- **Terminal handout pack**: The open session at its own path and an optional run card at an explicit path. After one shared check, the application confirms the session is saved and writes the run card. The session links by a relative path to the player configuration, which stays at its own path.
- **Run card**: A GM-only Markdown document with generated sections (FR-043) and Claude's verbatim header and notes. It is never part of the session.
- **Playbook**: A versioned guidance document shipped with the application and offered to clients as a skill: `build-terminal-pack`, `run-live-game`, `design-facility-scenario`, or `rehearse-session`.
- **Session check report**: Problems and notes by kind and item, for one session revision. Claude and «ПРОВЕРИТЬ СЕССИЮ» receive the same report.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: On a computer with Claude Code installed, the GM goes from access off to a working Claude connection in under 2 minutes, with at most three actions in the Overseer.
- **SC-002**: From one request, Claude adds to the demo session a terminal with at least ten menu items, one device with two transitions, and one command that runs a transition. The result passes the Overseer's checks with zero problems, and one «Отменить» removes all of it.
- **SC-003**: Across every live action and the always-confirmed actions, 100% apply only after «Подтвердить». None applies after decline, expiry, withdrawal, or a stale state.
- **SC-004**: Claude learns of a player request needing a decision within 2 seconds in 95% of trials, and within 5 seconds in all trials.
- **SC-005**: Every pack written from the demo sessions reopens in the application unchanged. Its run card lists 100% of the session's decision commands, terminal transitions, device transitions, and faults.
- **SC-006**: A leak scan of every response, log, written file, event, and Overseer view finds zero occurrences of the access key, provider token, or player password.
- **SC-007**: 100% of requests are refused when access is off or when the key is missing or wrong, when they come from a web page, from the LAN address, or through the public link.
- **SC-008**: Every change Claude makes or attempts appears in the retained log with source «Claude» and an outcome, with no change missing.
- **SC-009**: All four playbooks load in Claude Code. Every playbook example passes the shipping version's validation with zero failures.
- **SC-010**: On the unmodified demo sessions the session check reports zero problems. On the seeded copy it reports each seeded finding exactly once, with the right kind.
- **SC-011**: Every session and player configuration file from before this feature opens and saves with no format change. With access off, the existing browser journeys pass unchanged.

## Assumptions

- The GM uses Claude Code on the same computer as the application, with a version and model that support server playbooks, long operations, and dialogs. Claude Code documents v2.1.331 or later for playbooks. Without these features the tools still work, with the limits in FR-038 and FR-053. Remote clients such as claude.ai web connectors cannot reach a local-only endpoint and are not supported.
- How the client handles confirmation dialogs (for example, a hook that answers automatically) is the GM's own client configuration. The application treats a dialog answer as the GM's answer.
- A 10-minute confirmation expiry and a 60-minute maximum wait are long enough for table play.
- Four simultaneous connections cover a GM using a few Claude sessions at once.
- The run card is written for the GM in Russian. Campaign-specific conventions, such as front matter and source references, reach it through the header block and notes Claude supplies.
- The four playbooks replace only the application-specific reference in the campaign skill `build-fallout-player-terminal`. Updating that skill in the campaign repository is a separate change.
- No session-driven behavior is added, so the demo sessions need no new paths. They serve as test and check baselines.

## Dependencies

- **Constitution amendment**: This feature adds a second privileged client of Overseer-level capabilities over a third-party JSON-RPC protocol. It MUST amend the constitution in this feature's branch, during planning and before design, as a MINOR version (8.4.0 → 8.5.0). The amendment adds a section on local agent access. That section MUST cover:
  - the local-only key-protected endpoint;
  - parity with Overseer capabilities and nothing beyond them;
  - application data derived from the governed protobuf contracts through an explicit adapter;
  - GM confirmation of player-visible actions;
  - the one-time key display, alongside the generated-password exception.

  It MUST reconcile Principles I to IV and Secret and Credential Governance with that section, and MUST update the Sync Impact Report. A Complexity Tracking exception MUST NOT stand in for the amendment.
- Features 039 (shared undo and live publication of edits), 040 (play controls and the device change feed), and 028 (system notifications for waiting decisions) define the Overseer behavior that Claude's tools and confirmation cards mirror.
- The agent protocol is the Model Context Protocol revision 2026-07-28 with the skills extension (`io.modelcontextprotocol/skills`), the tasks extension (`io.modelcontextprotocol/tasks`), and elicitation, as described in the referenced article and its linked specifications.

## Out of Scope

- Printable in-world documents (PDF notes, diaries, contracts, terminal printouts) and player knowledge sheets.
- Access from other computers, from the LAN, through the public link, or from claude.ai web or mobile connectors.
- Configuring public access, its provider token, or the player password through Claude, and installing application updates through Claude.
- The campaign repository's base-and-state snapshot workflow (`build_terminal_snapshot.py`) and changes to the campaign skills.
- Exposing hacking answers, or any capability the Overseer UI does not have.
- Undo and redo requested by Claude. The GM uses «Отменить» and «Повторить» in the Overseer.
- Generating content inside the application. Claude composes content, and the application validates and stores it.

## Verbatim Constraints

- Reference article: https://claude.com/resources/articles/skills-over-mcp-tasks-and-more
- Server name: `fallout-terminal`. Playbook names: `build-terminal-pack`, `run-live-game`, `design-facility-scenario`, `rehearse-session`.
- UI copy: «ПОМОЩНИК CLAUDE», «Включить», «Выключить», «Новый ключ», «Скопировать команду», «Выключен», «Ожидает подключения», «Подключено: N», «Claude просит подтвердить», «Подтвердить», «Отклонить», «ничего не произошло», «ПРОВЕРИТЬ СЕССИЮ».
- Precedent for local access with a key: the GM's existing `fallout-tracker` MCP server.
