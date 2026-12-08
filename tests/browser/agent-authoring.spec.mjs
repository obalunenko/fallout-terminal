import { expect, test } from '@playwright/test';

import { expectSaved, redo, undo } from './helpers/authoring-bar.mjs';
import {
  commandActionDialog, faultDialog, openDeviceDialog, programDialog, ruleDialog,
} from './helpers/facility-editors.mjs';
import { selectDevice } from './helpers/facility-play.mjs';
import { PLAYER_FIXTURE, openPlayerTable } from './helpers/facility-play.mjs';
import { FIXTURE, fixtureSession, openOverseer, seedDemo } from './helpers/overseer-forms.mjs';

// User Story 2 of feature 043: a step Claude applies reaches the Overseer at
// once and forms one undo step labelled as Claude's
// (specs/043-overseer-mcp-server/contracts/desktop-bridge.md, Undo history).

const MED_TERMINAL = 'Терминал медотсека';
const MED_DEVICE = 'Аптечный шкаф';
const STALE_REASON = 'СЕССИЯ ИЗМЕНИЛАСЬ ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА';
const STALE = `ОШИБКА СОХРАНЕНИЯ: ${STALE_REASON}`;
const DELETED_REASON = 'ЭЛЕМЕНТ УДАЛЁН ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА; '
  + 'ЧТОБЫ ВЕРНУТЬ ЕГО, ЗАКРОЙТЕ ОКНО И ОТМЕНИТЕ УДАЛЕНИЕ';

async function fixtureStatus(request) {
  const response = await request.get(`${FIXTURE}/status`);
  expect(response.ok()).toBe(true);
  return response.json();
}

// addMedicalBay is the J2 step: a terminal with a menu and a device.
function addMedicalBay(session) {
  session.terminals.push({
    id: 't_med',
    name: MED_TERMINAL,
    hackLevel: 1,
    introText: 'МЕДОТСЕК',
    root: {
      id: 'root',
      type: 'folder',
      name: 'ROOT',
      children: [
        { id: 'n_med_log', type: 'entry', name: 'ЖУРНАЛ ГЛАВВРАЧА', description: 'Запись главврача.' },
        { id: 'n_med_cards', type: 'folder', name: 'КАРТЫ ПАЦИЕНТОВ', children: [
          { id: 'n_med_card_1', type: 'entry', name: 'КАРТА 1', description: 'Карта пациента.' },
        ] },
      ],
    },
  });
  session.facility.devices.push({
    id: 'med-cabinet',
    name: MED_DEVICE,
    kind: 'custom',
    customKind: 'cabinet',
    initialStateId: 'locked',
    currentStateId: 'locked',
    states: [{ id: 'locked', name: 'Заперт' }, { id: 'unlocked', name: 'Открыт' }],
    transitions: [
      { id: 'unlock', name: 'Открыть', sourceStateId: 'locked', destinationStateId: 'unlocked' },
      { id: 'lock', name: 'Закрыть', sourceStateId: 'unlocked', destinationStateId: 'locked' },
    ],
  });
}

// saveClaudeStep saves a Claude step as the agent port does and returns the
// App's attributed session-state event without delivering it.
async function saveClaudeStep(request, label, mutate) {
  const { authoringRevision } = await fixtureStatus(request);
  const session = await fixtureSession(request);
  mutate(session);
  const response = await request.post(`${FIXTURE}/agent-save`, {
    data: { session, expectedAuthoringRevision: authoringRevision, label },
  });
  expect(response.ok()).toBe(true);
  const saved = await response.json();
  expect(saved.result).toMatchObject({ ok: true, changed: true });
  expect(saved.event.authoringChange).toMatchObject({
    actor: 'agent', label, previousAuthoringRevision: authoringRevision,
  });
  return saved;
}

async function deliverSessionState(page, event) {
  await page.evaluate(stepEvent => window.__desktopFixture.emit('session-state', stepEvent), event);
}

// applyClaudeStep saves a Claude step as the agent port does, then delivers
// the App's attributed session-state event to the Overseer.
async function applyClaudeStep(page, request, label, mutate) {
  const saved = await saveClaudeStep(request, label, mutate);
  await deliverSessionState(page, saved.event);
  return saved;
}

function facilityDevice(session, id) {
  return session.facility.devices.find(device => device.id === id);
}

// expectRefusedAsStale presses a facility dialog's «ГОТОВО» after a Claude
// step changed its item: nothing is saved, and the dialog stays open with
// the reason, which the bar shows too.
async function expectRefusedAsStale(page, { dialog, error, save }) {
  await save.click();
  await expect(dialog).toBeVisible();
  await expect(error).toHaveText(STALE_REASON);
  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  expect(await saveCalls(page)).toBe(0);
}

async function saveAgain(page, { dialog, save }) {
  await save.click();
  await expect(dialog).toBeHidden();
  await expectSaved(page);
}

async function saveCalls(page) {
  return page.evaluate(() => window.__desktopFixture.calls.filter(call => call.method === 'SaveAuthoring').length);
}

function findNode(node, id) {
  if (node?.id === id) return node;
  for (const child of node?.children ?? []) {
    const found = findNode(child, id);
    if (found) return found;
  }
  return null;
}

function nodeOf(session, terminalID, nodeID) {
  return findNode(session.terminals.find(terminal => terminal.id === terminalID)?.root, nodeID);
}

test('a Claude step shows at once and one «ОТМЕНИТЬ: CLAUDE: …» press removes all of it', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);

  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);

  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');
  await page.getByRole('tab', { name: 'ОБЪЕКТЫ', exact: true }).click();
  await expect(page.locator('[data-facility-kind="device"][data-facility-id="med-cabinet"]')).toContainText(MED_DEVICE);
  expect(await saveCalls(page)).toBe(0);

  await undo(page);

  expect(await saveCalls(page)).toBe(1);
  const session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  await expect(page.locator('[data-facility-kind="device"][data-facility-id="med-cabinet"]')).toHaveCount(0);
  await page.getByRole('tab', { name: 'ТЕРМИНАЛЫ', exact: true }).click();
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);
  await expect(page.locator('#btnRedoReason')).toHaveText('ПОВТОРИТЬ: CLAUDE: Медотсек');
});

test('a Claude step during an Overseer save loses no held edit', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));

  // The GM creates a terminal; its save is still in flight.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');

  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));

  // The GM's edit was based on the older session, so it is held, not lost.
  const status = page.locator('#saveStatus');
  await expect(status).toHaveText(STALE);
  const reapply = page.locator('#btnReapplyEdit');
  await expect(reapply).toBeVisible();
  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);

  await reapply.click();
  await expectSaved(page);
  const names = (await fixtureSession(request)).terminals.map(terminal => terminal.name);
  expect(names).toContain(MED_TERMINAL);
  expect(names).toContain('Пост охраны');
  await expect(page.locator('#termList')).toContainText('Пост охраны');
  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
});

// FR-018 and FR-058: the step stays one undo entry labelled as Claude's even
// when it arrives while the GM's own save is in flight.
test('a Claude step during an Overseer save is one «ОТМЕНИТЬ: CLAUDE: …» step and keeps the held edit', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));

  // The GM creates a terminal; its save is still in flight when Claude's
  // step, saved against the revision the window holds, arrives.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));

  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  const reapply = page.locator('#btnReapplyEdit');
  await expect(reapply).toBeVisible();
  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  // One press removes Claude's whole step; the GM's edit stays held.
  await undo(page);
  let session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  expect(session.terminals.map(terminal => terminal.name)).not.toContain('Пост охраны');
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);
  await expect(page.locator('#btnRedoReason')).toHaveText('ПОВТОРИТЬ: CLAUDE: Медотсек');
  await expect(reapply).toBeVisible();

  await reapply.click();
  await expectSaved(page);
  await expect(reapply).toBeHidden();
  session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.name)).toContain('Пост охраны');
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  await expect(page.locator('#termList')).toContainText('Пост охраны');
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);
});

// FR-018, FR-020, FR-058: the GM's save is accepted, Claude's step follows
// it, and the step's event reaches the window before the save's result. The
// step still shows with its own undo entry, above the GM's.
test('a Claude step whose event overtakes the GM’s save result shows with its «ОТМЕНИТЬ: CLAUDE: …» entry above the save', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const { authoringRevision } = await fixtureStatus(request);
  await page.evaluate(() => window.__desktopFixture.holdResults('SaveAuthoring'));

  // The server accepts the GM's new terminal; its result is still on the way.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect.poll(async () => (await fixtureStatus(request)).authoringRevision).toBe(authoringRevision + 1);
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');

  // Claude's step follows the GM's save, and its event arrives first.
  const saved = await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);
  expect(saved.event.authoringChange.previousAuthoringRevision).toBe(authoringRevision + 1);
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('SaveAuthoring'));

  await expectSaved(page);
  const terminals = page.locator('#termList');
  await expect(terminals).toContainText(MED_TERMINAL);
  await expect(terminals).toContainText('Пост охраны');
  await expect(page.locator('#btnReapplyEdit')).toBeHidden();
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  // One press removes only Claude's step.
  await undo(page);
  let session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  expect(session.terminals.map(terminal => terminal.name)).toContain('Пост охраны');
  await expect(terminals).not.toContainText(MED_TERMINAL);
  await expect(terminals).toContainText('Пост охраны');
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: НОВЫЙ ТЕРМИНАЛ «Пост охраны»');

  // The next press reverts the GM's save.
  await undo(page);
  session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.name)).not.toContain('Пост охраны');
  await expect(terminals).not.toContainText('Пост охраны');
  expect(await saveCalls(page)).toBe(3);
});

// Edge Case (the GM edits the same item while Claude's edit arrives): input
// the GM typed into an item's form before a Claude step changed that item is
// refused as stale before any save; the form keeps it and the bar shows the
// reason. Input on an item the step did not change applies as usual.
test('a GM form edit of an item a Claude step changed meanwhile is refused as stale and keeps the input', async ({ page, request }) => {
  const CHANNEL = 'КАНАЛ СМОТРИТЕЛЯ 76/ОМЕГА';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.locator('.term-row[data-terminal-id="t_demo2"]').click();
  await page.locator('.tree-row', { has: page.locator(`.tree-label[data-authored-name="${CHANNEL}"]`) }).click();
  const name = page.locator('#fldName');
  await expect(name).toHaveValue(CHANNEL);
  await name.fill('КАНАЛ ОМЕГА · ПРАВКА СМОТРИТЕЛЯ');
  const status = page.locator('#saveStatus');
  await expect(status).toHaveAttribute('data-unapplied-count', '1');

  // Claude renames the same entry while the GM's input is unapplied.
  await applyClaudeStep(page, request, 'Канал', session => {
    nodeOf(session, 't_demo2', 'n2_entry_channel').name = 'КАНАЛ ОМЕГА · CLAUDE';
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Канал');
  await expect(name).toHaveValue('КАНАЛ ОМЕГА · ПРАВКА СМОТРИТЕЛЯ');

  await page.locator('#btnApplyNode').click();
  await expect(status).toHaveAttribute('data-state', 'error');
  await expect(status).toContainText(STALE);
  await expect(status).toHaveAttribute('data-unapplied-count', '1');
  await expect(name).toHaveValue('КАНАЛ ОМЕГА · ПРАВКА СМОТРИТЕЛЯ');
  await expect(name).toHaveAttribute('data-unapplied', 'true');
  expect(await saveCalls(page)).toBe(0);
  expect(nodeOf(await fixtureSession(request), 't_demo2', 'n2_entry_channel').name).toBe('КАНАЛ ОМЕГА · CLAUDE');
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Канал');

  // Told why, the GM applies the input on Claude's entry.
  await page.locator('#btnApplyNode').click();
  await expectSaved(page);
  expect(nodeOf(await fixtureSession(request), 't_demo2', 'n2_entry_channel').name).toBe('КАНАЛ ОМЕГА · ПРАВКА СМОТРИТЕЛЯ');

  // A step that changes another item leaves the GM's input on this one valid.
  await name.fill('КАНАЛ ОМЕГА · ВТОРАЯ ПРАВКА');
  await expect(status).toHaveAttribute('data-unapplied-count', '1');
  await applyClaudeStep(page, request, 'Диагностика', session => {
    nodeOf(session, 't_demo2', 'n2_folder_diagnostics').name = 'ДИАГНОСТИКА · CLAUDE';
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Диагностика');
  await expect(name).toHaveValue('КАНАЛ ОМЕГА · ВТОРАЯ ПРАВКА');
  await page.locator('#btnApplyNode').click();
  await expectSaved(page);
  await expect(status).toHaveAttribute('data-unapplied-count', '0');
  const session = await fixtureSession(request);
  expect(nodeOf(session, 't_demo2', 'n2_entry_channel').name).toBe('КАНАЛ ОМЕГА · ВТОРАЯ ПРАВКА');
  expect(nodeOf(session, 't_demo2', 'n2_folder_diagnostics').name).toBe('ДИАГНОСТИКА · CLAUDE');
});

// Edge Case (the GM edits the same item while Claude's edit arrives): the
// refused input keeps only what the GM typed. The form's other fields show
// Claude's newer values, so applying it again never restores the values
// Claude replaced.
test('a refused GM form edit keeps the GM’s field and Claude’s other changes to that menu item', async ({ page, request }) => {
  const COMMAND = 'Проследить последний пакет';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.locator('.term-row[data-terminal-id="t_demo2"]').click();
  await page.locator('.tree-row', { has: page.locator(`.tree-label[data-authored-name="${COMMAND}"]`) }).click();
  const name = page.locator('#fldName');
  const text = page.locator('#fldText');
  await expect(name).toHaveValue(COMMAND);
  await text.fill('ПАКЕТ ПРОСЛЕЖЕН · ПРАВКА СМОТРИТЕЛЯ');

  // Claude changes both the name and the text of the same command.
  await applyClaudeStep(page, request, 'Трассировка', session => {
    const command = nodeOf(session, 't_demo2', 'n2_cmd_trace');
    command.name = 'ТРАССИРОВКА · CLAUDE';
    command.text = 'ПАКЕТ ПРОСЛЕЖЕН · CLAUDE';
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Трассировка');

  await page.locator('#btnApplyNode').click();
  const status = page.locator('#saveStatus');
  await expect(status).toContainText(STALE);
  expect(await saveCalls(page)).toBe(0);
  await expect(text).toHaveValue('ПАКЕТ ПРОСЛЕЖЕН · ПРАВКА СМОТРИТЕЛЯ');
  await expect(text).toHaveAttribute('data-unapplied', 'true');
  await expect(name).toHaveValue('ТРАССИРОВКА · CLAUDE');
  await expect(name).not.toHaveAttribute('data-unapplied', 'true');

  await page.locator('#btnApplyNode').click();
  await expectSaved(page);
  const command = nodeOf(await fixtureSession(request), 't_demo2', 'n2_cmd_trace');
  expect(command.text).toBe('ПАКЕТ ПРОСЛЕЖЕН · ПРАВКА СМОТРИТЕЛЯ');
  expect(command.name).toBe('ТРАССИРОВКА · CLAUDE');
});

// Edge Case (the GM edits the same item while Claude's edit arrives), for a
// facility dialog: the device dialog's first «ГОТОВО» after Claude changed
// the device is refused with the reason, and the draft stays. The draft then
// holds Claude's transition, so the next «ГОТОВО» saves the GM's name
// without deleting it.
test('a device dialog save after a Claude step changed the device is refused, keeps the draft, and then keeps Claude’s transition', async ({ page, request }) => {
  const DOOR_NAME = 'Гермодверь Убежища 76 · ПРАВКА СМОТРИТЕЛЯ';
  await seedDemo(request);
  await openOverseer(page);
  const dialog = await openDeviceDialog(page, 'vault-door-main');
  await expect(dialog.cell('sealed', 'open')).toHaveAttribute('data-count', '1');
  await dialog.name.fill(DOOR_NAME);

  await applyClaudeStep(page, request, 'Аварийное открытие', session => {
    session.facility.devices.find(device => device.id === 'vault-door-main').transitions.push({
      id: 'emergency-open', name: 'Аварийно открыть гермодверь', sourceStateId: 'sealed', destinationStateId: 'open',
    });
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Аварийное открытие');

  await expectRefusedAsStale(page, dialog);
  await expect(dialog.name).toHaveValue(DOOR_NAME);
  await expect(dialog.cell('sealed', 'open')).toHaveAttribute('data-count', '2');
  expect(facilityDevice(await fixtureSession(request), 'vault-door-main').name).toBe('Гермодверь Убежища 76');

  await saveAgain(page, dialog);
  const door = facilityDevice(await fixtureSession(request), 'vault-door-main');
  expect(door.name).toBe(DOOR_NAME);
  expect(door.transitions.map(transition => transition.id)).toEqual(['open', 'seal', 'emergency-open']);
});

// The same holds for every facility dialog: the fault, the recovery program,
// the display rule, and the command's action.
test('a fault dialog save after a Claude step changed the fault is refused, then keeps Claude’s starting activity', async ({ page, request }) => {
  const FAULT_NAME = 'Контроллер гермодвери · ПРАВКА СМОТРИТЕЛЯ';
  await seedDemo(request);
  await openOverseer(page);
  await selectDevice(page, 'vault-door-main');
  await page.locator('#facilityTabConditions').click();
  await page.locator('#facilityConditionList button[data-facility-kind="condition"][data-facility-id="door-offline"]').click();
  const fault = faultDialog(page);
  await expect(fault.dialog).toBeVisible();
  await fault.name.fill(FAULT_NAME);

  await applyClaudeStep(page, request, 'Неисправность', session => {
    session.facility.conditions.find(condition => condition.id === 'door-offline').initialActive = true;
  });

  await expectRefusedAsStale(page, fault);
  await expect(fault.name).toHaveValue(FAULT_NAME);
  await expect(page.locator('#facilityConditionInitialActive')).toBeChecked();

  await saveAgain(page, fault);
  const saved = (await fixtureSession(request)).facility.conditions.find(condition => condition.id === 'door-offline');
  expect(saved).toMatchObject({ name: FAULT_NAME, initialActive: true });
});

test('a recovery program save after a Claude step changed the program is refused, then keeps Claude’s transitions', async ({ page, request }) => {
  const PROGRAM_NAME = 'СЕТЬ-76 · ПРАВКА СМОТРИТЕЛЯ';
  await seedDemo(request);
  await openOverseer(page);
  await selectDevice(page, 'network-overseer');
  await page.locator('#facilityTabPrograms').click();
  await page.locator('[data-facility-kind="recovery-program"][data-facility-id="network-recovery-76"]')
    .getByRole('button', { name: /^Изменить/ }).click();
  const program = programDialog(page);
  await expect(program.dialog).toBeVisible();
  await expect(program.rows).toHaveCount(2);
  await program.name.fill(PROGRAM_NAME);

  await applyClaudeStep(page, request, 'Программа', session => {
    const saved = session.facility.recoveryPrograms.find(value => value.id === 'network-recovery-76');
    saved.transitions = saved.transitions.filter(request => request.transitionId === 'connect');
  });

  await expectRefusedAsStale(page, program);
  await expect(program.name).toHaveValue(PROGRAM_NAME);
  await expect(program.rows).toHaveCount(1);

  await saveAgain(page, program);
  const saved = (await fixtureSession(request)).facility.recoveryPrograms.find(value => value.id === 'network-recovery-76');
  expect(saved).toMatchObject({ name: PROGRAM_NAME, transitions: [{ deviceId: 'network-overseer', transitionId: 'connect' }] });
});

test('a display rule save after a Claude step changed the rule is refused, then keeps Claude’s state', async ({ page, request }) => {
  const RULE_TEXT = 'Выход открыт · ПРАВКА СМОТРИТЕЛЯ';
  await seedDemo(request);
  await openOverseer(page);
  await selectDevice(page, 'vault-door-main');
  await page.locator('#facilityTabInformation').click();
  await page.locator('[data-facility-kind="binding"][data-facility-id="t_demo1/n_cmd_open_evacuation/menu-name/0"]')
    .getByRole('button', { name: /^Изменить/ }).click();
  const rule = ruleDialog(page);
  await expect(rule.dialog).toBeVisible();
  await expect(rule.state).toHaveValue('open');
  await rule.text.fill(RULE_TEXT);

  await applyClaudeStep(page, request, 'Правило', session => {
    nodeOf(session, 't_demo1', 'n_cmd_open_evacuation').facilityNameVariants[0].when.stateId = 'sealed';
  });

  await expectRefusedAsStale(page, rule);
  await expect(rule.text).toHaveValue(RULE_TEXT);
  await expect(rule.state).toHaveValue('sealed');

  await saveAgain(page, rule);
  expect(nodeOf(await fixtureSession(request), 't_demo1', 'n_cmd_open_evacuation').facilityNameVariants)
    .toEqual([{ when: { deviceId: 'vault-door-main', stateId: 'sealed' }, text: RULE_TEXT }]);
});

test('a command action save after a Claude step changed the action is refused, then keeps Claude’s transition', async ({ page, request }) => {
  const actionOf = session => nodeOf(session, 't_demo_hack_2', 'n4_cmd_call_lift').stateChange.facilityAction;
  await seedDemo(request);
  await openOverseer(page);
  await selectDevice(page, 'freight-elevator');
  await page.locator('#facilityTabActions').click();
  await page.locator('[data-facility-kind="binding"][data-facility-id="t_demo_hack_2/n4_cmd_call_lift/command-action/0"]')
    .getByRole('button', { name: /^Изменить/ }).click();
  const action = commandActionDialog(page);
  await expect(action.dialog).toBeVisible();
  await expect(action.rows).toHaveCount(1);
  await action.addTransition.click();
  const added = action.rows.nth(1);
  await added.locator('select.facility-action-device').selectOption('evacuation-alarm');
  await added.locator('select.facility-action-transition').selectOption('sound-evacuation');

  await applyClaudeStep(page, request, 'Действие', session => {
    actionOf(session).transitions.transitions.push({ deviceId: 'security-turret', transitionId: 'safe' });
  });

  await expectRefusedAsStale(page, action);
  await expect.poll(() => action.rows.evaluateAll(rows => rows.map(row => [
    row.querySelector('select.facility-action-device').value, row.querySelector('select.facility-action-transition').value,
  ]))).toEqual([['freight-elevator', 'lower'], ['security-turret', 'safe'], ['evacuation-alarm', 'sound-evacuation']]);

  await saveAgain(page, action);
  expect(actionOf(await fixtureSession(request)).transitions.transitions).toEqual([
    { deviceId: 'freight-elevator', transitionId: 'lower' },
    { deviceId: 'security-turret', transitionId: 'safe' },
    { deviceId: 'evacuation-alarm', transitionId: 'sound-evacuation' },
  ]);
});

// expectRefusedAsDeleted presses a facility dialog's «ГОТОВО» after a Claude
// step deleted its item: nothing is saved or recreated, and the dialog keeps
// the draft and says the item was deleted, as the bar does.
async function expectRefusedAsDeleted(page, { dialog, error, save }) {
  await save.click();
  await expect(dialog).toBeVisible();
  await expect(error).toHaveText(DELETED_REASON);
  await expect(page.locator('#saveStatus')).toHaveText(`ОШИБКА СОХРАНЕНИЯ: ${DELETED_REASON}`);
  expect(await saveCalls(page)).toBe(0);
}

// Edge Case (the GM edits the same item while Claude's edit arrives): Claude
// deletes, with the GM's confirmation, the device whose dialog the GM has
// open. Every «ГОТОВО» says the device was deleted and keeps the draft, and
// none recreates it; undoing Claude's deletion is the explicit way back.
test('a device dialog save after a Claude step deleted the device says so and never recreates it', async ({ page, request }) => {
  const CABINET_NAME = 'Аптечный шкаф · ПРАВКА СМОТРИТЕЛЯ';
  await seedDemo(request);
  await openOverseer(page);
  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);
  const dialog = await openDeviceDialog(page, 'med-cabinet');
  await dialog.name.fill(CABINET_NAME);

  await applyClaudeStep(page, request, 'Удаление шкафа', session => {
    session.facility.devices = session.facility.devices.filter(device => device.id !== 'med-cabinet');
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Удаление шкафа');

  await expectRefusedAsDeleted(page, dialog);
  await expect(dialog.name).toHaveValue(CABINET_NAME);
  await expectRefusedAsDeleted(page, dialog);
  await expect(dialog.name).toHaveValue(CABINET_NAME);
  expect(facilityDevice(await fixtureSession(request), 'med-cabinet')).toBeUndefined();

  await dialog.cancel.click();
  await expect(dialog.dialog).toBeHidden();
  await undo(page);
  expect(facilityDevice(await fixtureSession(request), 'med-cabinet')).toMatchObject({ name: MED_DEVICE });
  expect(await saveCalls(page)).toBe(1);
});

test('a fault dialog save after a Claude step deleted the fault says so and never recreates it', async ({ page, request }) => {
  const FAULT_NAME = 'Контроллер гермодвери · ПРАВКА СМОТРИТЕЛЯ';
  const doorFault = session => session.facility.conditions.find(condition => condition.id === 'door-offline');
  await seedDemo(request);
  await openOverseer(page);
  await selectDevice(page, 'vault-door-main');
  await page.locator('#facilityTabConditions').click();
  await page.locator('#facilityConditionList button[data-facility-kind="condition"][data-facility-id="door-offline"]').click();
  const fault = faultDialog(page);
  await expect(fault.dialog).toBeVisible();
  await fault.name.fill(FAULT_NAME);

  await applyClaudeStep(page, request, 'Удаление неисправности', session => {
    session.facility.conditions = session.facility.conditions.filter(condition => condition.id !== 'door-offline');
    for (const device of session.facility.devices) {
      for (const transition of device.transitions ?? []) {
        transition.conditionEffects = (transition.conditionEffects ?? [])
          .filter(effect => effect.conditionId !== 'door-offline');
      }
    }
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Удаление неисправности');

  await expectRefusedAsDeleted(page, fault);
  await expect(fault.name).toHaveValue(FAULT_NAME);
  await expectRefusedAsDeleted(page, fault);
  await expect(fault.name).toHaveValue(FAULT_NAME);
  expect(doorFault(await fixtureSession(request))).toBeUndefined();

  await fault.cancel.click();
  await expect(fault.dialog).toBeHidden();
  await undo(page);
  expect(doorFault(await fixtureSession(request))).toMatchObject({ name: 'Контроллер гермодвери не отвечает' });
});

// T191: the «ИСПРАВЛЕНИЕ ССЫЛОК» dialog deletes a device and re-points its
// references to the replacement. Claude changes the device's references
// after the GM reviewed them: the first deletion is refused with the
// reason, and the dialog reviews the device again, so the next press
// re-points only references the GM saw.
const MED_SAFE = 'Сейф медотсека';

// addMedicalSafe adds a second cabinet with the medical cabinet's states.
function addMedicalSafe(session) {
  session.facility.devices.push({
    id: 'med-safe',
    name: MED_SAFE,
    kind: 'custom',
    customKind: 'safe',
    initialStateId: 'locked',
    currentStateId: 'locked',
    states: [{ id: 'locked', name: 'Заперт' }, { id: 'unlocked', name: 'Открыт' }],
    transitions: [{ id: 'unlock', name: 'Открыть', sourceStateId: 'locked', destinationStateId: 'unlocked' }],
  });
}

// showMedicalCabinet names the medical bay's nodeID text while the cabinet
// is in stateID: a reference to the cabinet.
function showMedicalCabinet(nodeID, stateID, text) {
  return session => {
    nodeOf(session, 't_med', nodeID).facilityNameVariants = [{ when: { deviceId: 'med-cabinet', stateId: stateID }, text }];
  };
}

async function pressDeviceDeletion(page, deviceID) {
  await selectDevice(page, deviceID);
  await page.locator('#btnFacilityDeviceMenu').click();
  await page.getByRole('menuitem', { name: 'УДАЛИТЬ УСТРОЙСТВО', exact: true }).click();
}

async function openDeviceDeletion(page, deviceID) {
  await pressDeviceDeletion(page, deviceID);
  const repair = repairDialog(page);
  await expect(repair.dialog).toBeVisible();
  return repair;
}

function repairDialog(page) {
  const dialog = page.locator('#facilityRepairDialog');
  return {
    dialog,
    error: page.locator('#facilityRepairError'),
    references: page.locator('#facilityRepairDependencyList [role="listitem"]'),
    target: page.locator('#facilityRepairTarget'),
    review: dialog.getByRole('button', { name: 'ПРОВЕРИТЬ ИСПРАВЛЕНИЕ' }),
    impact: page.locator('#facilityRepairImpact'),
    repair: dialog.getByRole('button', { name: 'ИСПРАВИТЬ И УДАЛИТЬ' }),
    remove: dialog.getByRole('button', { name: 'УДАЛИТЬ', exact: true }),
    cancel: dialog.getByRole('button', { name: 'ОТМЕНА' }),
  };
}

// expectDeletionRefused presses one of the repair dialog's deletions after a
// Claude step: nothing is saved, and the dialog stays open with reason,
// which the bar shows too.
async function expectDeletionRefused(page, repair, press, reason) {
  await press.click();
  await expect(repair.dialog).toBeVisible();
  await expect(repair.error).toHaveText(reason);
  await expect(page.locator('#saveStatus')).toHaveText(`ОШИБКА СОХРАНЕНИЯ: ${reason}`);
  expect(await saveCalls(page)).toBe(0);
}

test('a repair deletion after a Claude step added a reference to the device is refused once, then re-points every reviewed reference', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page);
  await applyClaudeStep(page, request, 'Медотсек', session => {
    addMedicalBay(session);
    addMedicalSafe(session);
    showMedicalCabinet('n_med_log', 'unlocked', 'ЖУРНАЛ ОТКРЫТ')(session);
  });
  const repair = await openDeviceDeletion(page, 'med-cabinet');
  await expect(repair.references).toHaveCount(1);
  await expect(repair.remove).toBeDisabled();
  await repair.target.selectOption('med-safe');
  await repair.review.click();
  await expect(repair.impact).toContainText(`ПЕРЕНАЗНАЧЕНО ССЫЛОК: 1 · УДАЛЯЕТСЯ «${MED_DEVICE}» · НАЗНАЧАЕТСЯ «${MED_SAFE}»`);

  await applyClaudeStep(page, request, 'Карта', showMedicalCabinet('n_med_card_1', 'locked', 'КАРТА ЗАПЕРТА'));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Карта');

  await expectDeletionRefused(page, repair, repair.repair, STALE_REASON);
  await expect(repair.references).toHaveCount(2);
  await expect(repair.target).toHaveValue('med-safe');
  await expect(repair.impact).toContainText(`ПЕРЕНАЗНАЧЕНО ССЫЛОК: 2 · УДАЛЯЕТСЯ «${MED_DEVICE}» · НАЗНАЧАЕТСЯ «${MED_SAFE}»`);
  expect(facilityDevice(await fixtureSession(request), 'med-cabinet')).toMatchObject({ name: MED_DEVICE });

  await repair.repair.click();
  await expect(repair.dialog).toBeHidden();
  await expectSaved(page);
  const saved = await fixtureSession(request);
  expect(facilityDevice(saved, 'med-cabinet')).toBeUndefined();
  expect(nodeOf(saved, 't_med', 'n_med_log').facilityNameVariants)
    .toEqual([{ when: { deviceId: 'med-safe', stateId: 'unlocked' }, text: 'ЖУРНАЛ ОТКРЫТ' }]);
  expect(nodeOf(saved, 't_med', 'n_med_card_1').facilityNameVariants)
    .toEqual([{ when: { deviceId: 'med-safe', stateId: 'locked' }, text: 'КАРТА ЗАПЕРТА' }]);
});

// The first review races Claude's step: the App inspects the device before
// the step, and the step's event reaches the window before the report. The
// dialog never counts the step's reference as reviewed: it inspects the
// device again, lists both references, and the deletion re-points both.
test('a first repair review whose report predates a Claude step that arrived first inspects the device again', async ({ page, request }) => {
  const inspections = () => page.evaluate(() => window.__desktopFixture.calls
    .filter(call => call.method === 'InspectFacilityDependencies').length);
  await seedDemo(request);
  await openOverseer(page);
  await applyClaudeStep(page, request, 'Медотсек', session => {
    addMedicalBay(session);
    addMedicalSafe(session);
    showMedicalCabinet('n_med_log', 'unlocked', 'ЖУРНАЛ ОТКРЫТ')(session);
  });
  await page.evaluate(() => window.__desktopFixture.holdResults('InspectFacilityDependencies'));
  await pressDeviceDeletion(page, 'med-cabinet');
  await expect.poll(() => page.evaluate(() => window.__desktopFixture.answeredCount('InspectFacilityDependencies')))
    .toBe(1);

  await applyClaudeStep(page, request, 'Карта', showMedicalCabinet('n_med_card_1', 'locked', 'КАРТА ЗАПЕРТА'));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Карта');
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('InspectFacilityDependencies'));

  const repair = repairDialog(page);
  await expect(repair.dialog).toBeVisible();
  await expect(repair.references).toHaveCount(2);
  expect(await inspections()).toBe(2);
  await expect(repair.error).toHaveText('Устройство используется: 2 ссылок. Выполните полное переназначение.');
  await repair.target.selectOption('med-safe');
  await repair.review.click();
  await expect(repair.impact).toContainText(`ПЕРЕНАЗНАЧЕНО ССЫЛОК: 2 · УДАЛЯЕТСЯ «${MED_DEVICE}» · НАЗНАЧАЕТСЯ «${MED_SAFE}»`);

  await repair.repair.click();
  await expect(repair.dialog).toBeHidden();
  await expectSaved(page);
  const saved = await fixtureSession(request);
  expect(facilityDevice(saved, 'med-cabinet')).toBeUndefined();
  expect(nodeOf(saved, 't_med', 'n_med_log').facilityNameVariants)
    .toEqual([{ when: { deviceId: 'med-safe', stateId: 'unlocked' }, text: 'ЖУРНАЛ ОТКРЫТ' }]);
  expect(nodeOf(saved, 't_med', 'n_med_card_1').facilityNameVariants)
    .toEqual([{ when: { deviceId: 'med-safe', stateId: 'locked' }, text: 'КАРТА ЗАПЕРТА' }]);
  expect(await inspections()).toBe(2);
});

test('a plain deletion after a Claude step referenced the device is refused once, and the device then needs a repair', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page);
  await applyClaudeStep(page, request, 'Медотсек', session => {
    addMedicalBay(session);
    addMedicalSafe(session);
  });
  const repair = await openDeviceDeletion(page, 'med-cabinet');
  await expect(repair.error).toHaveText('ССЫЛКИ НЕ НАЙДЕНЫ. УСТРОЙСТВО МОЖНО УДАЛИТЬ.');
  await expect(repair.remove).toBeEnabled();

  await applyClaudeStep(page, request, 'Журнал', showMedicalCabinet('n_med_log', 'unlocked', 'ЖУРНАЛ ОТКРЫТ'));

  await expectDeletionRefused(page, repair, repair.remove, STALE_REASON);
  await expect(repair.references).toHaveCount(1);
  await expect(repair.remove).toBeDisabled();
  await expect(repair.target).toBeFocused();
  expect(facilityDevice(await fixtureSession(request), 'med-cabinet')).toMatchObject({ name: MED_DEVICE });

  await repair.target.selectOption('med-safe');
  await repair.review.click();
  await expect(repair.impact).toContainText('ПЕРЕНАЗНАЧЕНО ССЫЛОК: 1 ·');
  await repair.repair.click();
  await expect(repair.dialog).toBeHidden();
  await expectSaved(page);
  const saved = await fixtureSession(request);
  expect(facilityDevice(saved, 'med-cabinet')).toBeUndefined();
  expect(nodeOf(saved, 't_med', 'n_med_log').facilityNameVariants)
    .toEqual([{ when: { deviceId: 'med-safe', stateId: 'unlocked' }, text: 'ЖУРНАЛ ОТКРЫТ' }]);
});

test('a deletion after a Claude step deleted the device says so and saves nothing', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page);
  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);
  const repair = await openDeviceDeletion(page, 'med-cabinet');
  await expect(repair.remove).toBeEnabled();

  await applyClaudeStep(page, request, 'Удаление шкафа', session => {
    session.facility.devices = session.facility.devices.filter(device => device.id !== 'med-cabinet');
  });

  await expectDeletionRefused(page, repair, repair.remove, DELETED_REASON);
  await expectDeletionRefused(page, repair, repair.remove, DELETED_REASON);
  await repair.cancel.click();
  await expect(repair.dialog).toBeHidden();
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Удаление шкафа');
});

// The «КОМАНДА ДЛЯ ТЕКСТОВОГО БЛОКА» dialog on the second block of
// «СВОДКА ЭВАКУАЦИИ», which «Открыть выход и подать сигнал» changes.
const EVACUATION_ENTRY = 'n_entry_vault_shutdown';
const EVACUATION_BLOCK = 'b_vault_shutdown_body';
const EVACUATION_COMMAND = 'n_cmd_open_evacuation';

function evacuationCommand(session) {
  return nodeOf(session, 't_demo1', EVACUATION_COMMAND);
}

async function openBlockCommandDialog(page) {
  await page.locator('.tree-row', { hasText: 'ДИРЕКТИВЫ VAULT-TEC' }).click();
  await page.locator('.tree-row', { hasText: 'СВОДКА ЭВАКУАЦИИ' }).click();
  await page.locator(`.entry-content-block[data-block-id="${EVACUATION_BLOCK}"] [data-entry-block-action="configure-command"]`)
    .click();
  const dialog = page.locator('#entryBlockCommandDialog');
  await expect(dialog).toBeVisible();
  await expect(page.locator('#entryBlockExistingCommand')).toHaveValue(EVACUATION_COMMAND);
  return {
    dialog,
    error: page.locator('#entryBlockCommandError'),
    save: dialog.locator('[data-entry-block-command-action="apply"]'),
    remove: dialog.locator('[data-entry-block-command-action="remove"]'),
    cancel: dialog.locator('[data-entry-block-command-action="cancel"]'),
    completedText: page.locator('#entryBlockCompletedText'),
  };
}

// Edge Case (the GM edits the same item while Claude's edit arrives), for the
// entry-block command dialog: Claude changes the block's command while the
// GM edits the block's text after it. The first «ПРИМЕНИТЬ» is refused with
// the reason and writes nothing; the next one saves the GM's text and keeps
// Claude's change to the command.
test('a block command save after a Claude step changed the block’s command is refused once, then keeps Claude’s change', async ({ page, request }) => {
  const GM_TEXT = 'Гермодверь открыта · ПРАВКА СМОТРИТЕЛЯ';
  const CLAUDE_RESULT = 'Гермодверь открывается · CLAUDE';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const block = await openBlockCommandDialog(page);
  await block.completedText.fill(GM_TEXT);

  await applyClaudeStep(page, request, 'Сигнал эвакуации', session => {
    const command = evacuationCommand(session);
    command.text = CLAUDE_RESULT;
    command.stateChange.entryContentChange.completedText = 'Гермодверь открыта · CLAUDE';
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Сигнал эвакуации');

  await expectRefusedAsStale(page, block);
  await expect(block.completedText).toHaveValue(GM_TEXT);
  expect(evacuationCommand(await fixtureSession(request)).stateChange.entryContentChange.completedText)
    .toBe('Гермодверь открыта · CLAUDE');

  await saveAgain(page, block);
  const command = evacuationCommand(await fixtureSession(request));
  expect(command.text).toBe(CLAUDE_RESULT);
  expect(command.stateChange.entryContentChange).toEqual({ blockId: EVACUATION_BLOCK, completedText: GM_TEXT });
});

// Claude deletes the block the GM's dialog edits: every «ПРИМЕНИТЬ» and
// «УБРАТЬ СВЯЗЬ» says so, and none recreates the link.
test('a block command save after a Claude step deleted the block says so and never recreates its link', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const block = await openBlockCommandDialog(page);
  await block.completedText.fill('Гермодверь открыта · ПРАВКА СМОТРИТЕЛЯ');

  await applyClaudeStep(page, request, 'Удаление блока', session => {
    const entry = nodeOf(session, 't_demo1', EVACUATION_ENTRY);
    entry.blocks = entry.blocks.filter(value => value.id !== EVACUATION_BLOCK);
    delete evacuationCommand(session).stateChange.entryContentChange;
  });
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Удаление блока');

  await expectRefusedAsDeleted(page, block);
  await expectRefusedAsDeleted(page, { ...block, save: block.remove });
  await expect(block.completedText).toHaveValue('Гермодверь открыта · ПРАВКА СМОТРИТЕЛЯ');
  expect(evacuationCommand(await fixtureSession(request)).stateChange.entryContentChange).toBeUndefined();

  await block.cancel.click();
  await expect(block.dialog).toBeHidden();
  await undo(page);
  expect(evacuationCommand(await fixtureSession(request)).stateChange.entryContentChange)
    .toMatchObject({ blockId: EVACUATION_BLOCK });
});

test('a block command save after a Claude step deleted the block’s command says so and never recreates it', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const block = await openBlockCommandDialog(page);
  await block.completedText.fill('Гермодверь открыта · ПРАВКА СМОТРИТЕЛЯ');

  await applyClaudeStep(page, request, 'Удаление команды', session => {
    const actions = nodeOf(session, 't_demo1', 'n_folder_actions');
    actions.children = actions.children.filter(node => node.id !== EVACUATION_COMMAND);
  });

  await expectRefusedAsDeleted(page, block);
  await expectRefusedAsDeleted(page, block);
  expect(evacuationCommand(await fixtureSession(request))).toBeNull();

  await block.cancel.click();
  await expect(block.dialog).toBeHidden();
  await undo(page);
  expect(evacuationCommand(await fixtureSession(request))).toMatchObject({ id: EVACUATION_COMMAND });
});

// FR-018, FR-058: the GM's save was refused as stale against Claude's first
// step, and Claude's next step reaches the window before that refusal. The
// refusal carries the older canonical session; the window keeps the newer
// step, its «ОТМЕНИТЬ: CLAUDE: …» entry, and the held edit.
test('a stale save result that arrives after a newer Claude step keeps that step and its «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  const CHANNEL = 'КАНАЛ СМОТРИТЕЛЯ 76/ОМЕГА';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));

  // The GM creates a terminal; Claude's first step lands before the save.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);

  // The server refuses the save as stale; the refusal is still on the way
  // when Claude's next step lands and reaches the window.
  await page.evaluate(() => {
    window.__desktopFixture.holdResults('SaveAuthoring');
    window.__desktopFixture.releaseHeldCalls('SaveAuthoring');
  });
  await expect.poll(() => page.evaluate(() => window.__desktopFixture.answeredCount('SaveAuthoring'))).toBe(1);
  await applyClaudeStep(page, request, 'Канал', session => {
    nodeOf(session, 't_demo2', 'n2_entry_channel').name = 'КАНАЛ ОМЕГА · CLAUDE';
  });
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('SaveAuthoring'));

  const status = page.locator('#saveStatus');
  await expect(status).toHaveText(STALE);
  const reapply = page.locator('#btnReapplyEdit');
  await expect(reapply).toBeVisible();
  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
  await page.locator('.term-row[data-terminal-id="t_demo2"]').click();
  await expect(page.locator('.tree-label[data-authored-name="КАНАЛ ОМЕГА · CLAUDE"]')).toHaveCount(1);
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Канал');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  // One press removes only Claude's newer step; the held edit stays.
  await undo(page);
  let session = await fixtureSession(request);
  expect(nodeOf(session, 't_demo2', 'n2_entry_channel').name).toBe(CHANNEL);
  expect(session.terminals.map(terminal => terminal.id)).toContain('t_med');
  await expect(page.locator(`.tree-label[data-authored-name="${CHANNEL}"]`)).toHaveCount(1);
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(reapply).toBeVisible();

  await reapply.click();
  await expectSaved(page);
  session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.name)).toEqual(expect.arrayContaining(['Пост охраны', MED_TERMINAL]));
});

// FR-018, FR-058, US2/AC2: Claude's step lands before the GM's save, so the
// server refuses that save as stale, and the refusal, which already carries
// the step, reaches the window before the step's event. The step still
// forms its own «ОТМЕНИТЬ: CLAUDE: …» entry, and the GM's edit stays held.
test('a stale save refusal that already carries a Claude step keeps the step’s «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));

  // The GM creates a terminal; Claude's step lands before the save.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  const saved = await saveClaudeStep(request, 'Медотсек', addMedicalBay);

  // The refusal installs the step before its event arrives.
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  const terminals = page.locator('#termList');
  await expect(terminals).toContainText(MED_TERMINAL);
  await deliverSessionState(page, saved.event);

  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');
  const reapply = page.locator('#btnReapplyEdit');
  await expect(reapply).toBeVisible();

  // One press removes all of Claude's step; the GM's edit stays held.
  await undo(page);
  let session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  await expect(terminals).not.toContainText(MED_TERMINAL);
  await expect(page.locator('#btnRedoReason')).toHaveText('ПОВТОРИТЬ: CLAUDE: Медотсек');
  await expect(reapply).toBeVisible();

  await reapply.click();
  await expectSaved(page);
  session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.name)).toContain('Пост охраны');
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
});

// FR-018 (T185): two Claude steps land before the GM's save, and the stale
// refusal, which carries both, reaches the window before their events. Each
// step still forms its own «ОТМЕНИТЬ: CLAUDE: …» entry, so one press removes
// only Claude's last step.
test('a stale save refusal that carries two Claude steps gives each its own «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  const CHANNEL = 'КАНАЛ СМОТРИТЕЛЯ 76/ОМЕГА';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));

  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  const first = await saveClaudeStep(request, 'Медотсек', addMedicalBay);
  const second = await saveClaudeStep(request, 'Канал', session => {
    nodeOf(session, 't_demo2', 'n2_entry_channel').name = 'КАНАЛ ОМЕГА · CLAUDE';
  });
  expect(second.event.authoringChange.previousAuthoringRevision).toBe(first.event.authoringChange.authoringRevision);

  // The refusal installs both steps before their events arrive.
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  await deliverSessionState(page, first.event);
  await deliverSessionState(page, second.event);

  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Канал');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');
  const reapply = page.locator('#btnReapplyEdit');
  await expect(reapply).toBeVisible();

  // One press removes only Claude's last step.
  await undo(page);
  let session = await fixtureSession(request);
  expect(nodeOf(session, 't_demo2', 'n2_entry_channel').name).toBe(CHANNEL);
  expect(session.terminals.map(terminal => terminal.id)).toContain('t_med');
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  // The next press removes Claude's first step; the GM's edit stays held.
  await undo(page);
  session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);
  await expect(reapply).toBeVisible();
});

// linkPlayersAsClaude links the player configuration at reference as
// Claude's open_player_config does and returns the App's announcement
// without delivering it.
async function linkPlayersAsClaude(request, reference) {
  const { authoringRevision } = await fixtureStatus(request);
  const response = await request.post(`${FIXTURE}/agent-link`, {
    data: { playerConfig: reference, expectedAuthoringRevision: authoringRevision },
  });
  expect(response.ok()).toBe(true);
  const event = await response.json();
  expect(event.documentChange).toEqual({ opened: false, authoringRevision: authoringRevision + 1 });
  expect(event.authoringChange).toBeUndefined();
  return event;
}

// FR-018, FR-058 (T199): Claude links another player configuration, then
// applies a step, both before the GM's save, and the stale refusal, which
// carries both, reaches the window before their events. The link, a path
// command, forms no undo entry, as the GM's own link does not, but it leads
// to Claude's step, which still forms its own «ОТМЕНИТЬ: CLAUDE: …» entry;
// one press removes that step and keeps the link.
test('a stale save refusal that carries Claude’s player-config link and step keeps the step’s «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  const OTHER_PLAYERS = 'vault-12-players.json';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));

  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  const link = await linkPlayersAsClaude(request, OTHER_PLAYERS);
  const step = await saveClaudeStep(request, 'Медотсек', addMedicalBay);
  expect(step.event.authoringChange.previousAuthoringRevision).toBe(link.documentChange.authoringRevision);

  // The refusal installs the link and the step before their events arrive.
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
  await deliverSessionState(page, link);
  await deliverSessionState(page, step.event);

  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');
  const reapply = page.locator('#btnReapplyEdit');
  await expect(reapply).toBeVisible();

  // One press removes Claude's step and keeps the link, which has no entry.
  await undo(page);
  const session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  expect(session.playerConfig).toBe(OTHER_PLAYERS);
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);
  await expect(page.locator('#btnUndoReason')).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');
  await expect(reapply).toBeVisible();
});

const GUARD_POST = 'Пост охраны';
const GUARD_POST_ENTRY = `НОВЫЙ ТЕРМИНАЛ «${GUARD_POST}»`;

// refuseGuardPostOverClaudeStep has the GM create «Пост охраны» while Claude
// saves label's step, so the server refuses the GM's save as stale with a
// session that already carries the step. It returns the step's event, which
// it does not deliver.
async function refuseGuardPostOverClaudeStep(page, request, label, mutate) {
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill(GUARD_POST);
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  const step = await saveClaudeStep(request, label, mutate);
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
  return step.event;
}

async function terminalNames(request) {
  return (await fixtureSession(request)).terminals.map(terminal => terminal.name);
}

// FR-018, FR-058: the stale refusal installs Claude's step, and the GM saves
// the held edit again with «ПРИМЕНИТЬ СНОВА» before the step's event arrives.
// The step still forms its «ОТМЕНИТЬ: CLAUDE: …» entry, below the GM's newer
// save, so «ОТМЕНИТЬ» takes back the GM's save first, then Claude's step, and
// «ПОВТОРИТЬ» brings them back in the same order.
test('a Claude step a stale refusal carried keeps its «ОТМЕНИТЬ: CLAUDE: …» entry below the GM’s save made before its event', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const event = await refuseGuardPostOverClaudeStep(page, request, 'Медотсек', addMedicalBay);

  await page.locator('#btnReapplyEdit').click();
  await expectSaved(page);
  const undoReason = page.locator('#btnUndoReason');
  await expect(undoReason).toHaveText(`ОТМЕНИТЬ: ${GUARD_POST_ENTRY}`);
  await deliverSessionState(page, event);
  await expect(undoReason).toHaveText(`ОТМЕНИТЬ: ${GUARD_POST_ENTRY}`);

  await undo(page);
  expect(await terminalNames(request)).not.toContain(GUARD_POST);
  expect(await terminalNames(request)).toContain(MED_TERMINAL);
  await expect(undoReason).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  await undo(page);
  const session = await fixtureSession(request);
  expect(session.terminals.map(terminal => terminal.id)).not.toContain('t_med');
  expect(session.facility.devices.map(device => device.id)).not.toContain('med-cabinet');
  await expect(page.locator('#termList')).not.toContainText(MED_TERMINAL);
  await expect(undoReason).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');

  const redoReason = page.locator('#btnRedoReason');
  await expect(redoReason).toHaveText('ПОВТОРИТЬ: CLAUDE: Медотсек');
  await redo(page);
  expect(await terminalNames(request)).toContain(MED_TERMINAL);
  await expect(redoReason).toHaveText(`ПОВТОРИТЬ: ${GUARD_POST_ENTRY}`);
  await redo(page);
  expect(await terminalNames(request)).toEqual(expect.arrayContaining([MED_TERMINAL, GUARD_POST]));
  await expect(undoReason).toHaveText(`ОТМЕНИТЬ: ${GUARD_POST_ENTRY}`);
});

// FR-018, FR-058: as above, but the GM also takes the saved edit back before
// Claude's event arrives. The step forms its entry, and the GM's
// «ПОВТОРИТЬ», newer than the step, stays.
test('a Claude step a stale refusal carried forms its entry and keeps the GM’s redo made before its event', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const event = await refuseGuardPostOverClaudeStep(page, request, 'Медотсек', addMedicalBay);

  await page.locator('#btnReapplyEdit').click();
  await expectSaved(page);
  await undo(page);
  expect(await terminalNames(request)).not.toContain(GUARD_POST);
  const undoReason = page.locator('#btnUndoReason');
  const redoReason = page.locator('#btnRedoReason');
  await expect(redoReason).toHaveText(`ПОВТОРИТЬ: ${GUARD_POST_ENTRY}`);
  await deliverSessionState(page, event);

  await expect(undoReason).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(redoReason).toHaveText(`ПОВТОРИТЬ: ${GUARD_POST_ENTRY}`);
  await redo(page);
  expect(await terminalNames(request)).toEqual(expect.arrayContaining([MED_TERMINAL, GUARD_POST]));
  await expect(undoReason).toHaveText(`ОТМЕНИТЬ: ${GUARD_POST_ENTRY}`);

  await undo(page);
  await undo(page);
  expect(await terminalNames(request)).not.toContain(MED_TERMINAL);
  await expect(undoReason).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');
});

// FR-018, FR-058: two stale refusals each install a Claude step before its
// event: the GM's «ПРИМЕНИТЬ СНОВА» after the first is refused again over
// Claude's next step. Each step still forms its own «ОТМЕНИТЬ: CLAUDE: …»
// entry, in step order, and the GM's edit stays held.
test('Claude steps two stale refusals carried before their events each keep their «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  const CHANNEL = 'КАНАЛ СМОТРИТЕЛЯ 76/ОМЕГА';
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const first = await refuseGuardPostOverClaudeStep(page, request, 'Медотсек', addMedicalBay);

  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));
  const reapply = page.locator('#btnReapplyEdit');
  await reapply.click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  const second = await saveClaudeStep(request, 'Канал', session => {
    nodeOf(session, 't_demo2', 'n2_entry_channel').name = 'КАНАЛ ОМЕГА · CLAUDE';
  });
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect(page.locator('#saveStatus')).toHaveText(STALE);
  await deliverSessionState(page, first);
  await deliverSessionState(page, second.event);

  const undoReason = page.locator('#btnUndoReason');
  await expect(undoReason).toHaveText('ОТМЕНИТЬ: CLAUDE: Канал');
  await undo(page);
  expect(nodeOf(await fixtureSession(request), 't_demo2', 'n2_entry_channel').name).toBe(CHANNEL);
  expect(await terminalNames(request)).toContain(MED_TERMINAL);
  await expect(undoReason).toHaveText('ОТМЕНИТЬ: CLAUDE: Медотсек');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');
  await undo(page);
  expect(await terminalNames(request)).not.toContain(MED_TERMINAL);
  await expect(undoReason).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');
  await expect(reapply).toBeVisible();
});

test('a Claude step the Overseer cannot attribute still shows, without an undo entry', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');

  // An earlier step's event never reached the Overseer, so the next one does
  // not follow the revision it knows.
  const { authoringRevision } = await fixtureStatus(request);
  const missed = await fixtureSession(request);
  missed.name = 'Убежище 76 — переименовано Claude';
  const first = await request.post(`${FIXTURE}/agent-save`, {
    data: { session: missed, expectedAuthoringRevision: authoringRevision, label: 'Название' },
  });
  expect(first.ok()).toBe(true);
  await applyClaudeStep(page, request, 'Медотсек', addMedicalBay);

  await expect(page.locator('#termList')).toContainText(MED_TERMINAL);
  await expect(page.locator('#btnUndoReason')).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');

  // The Overseer authors on the newest revision afterwards.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Пост охраны');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expectSaved(page);
  expect((await fixtureSession(request)).terminals.map(terminal => terminal.name)).toContain('Пост охраны');
});

// Verification Requirements (Browser tests), FR-020: a step Claude applies
// reaches a connected player terminal exactly as an Overseer edit does, on
// the player's open stream, without a reload or a reconnect.
test('a Claude step reaches a connected player terminal without a reconnect', async ({ browser, request }) => {
  const table = await openPlayerTable(browser, request);
  try {
    const { overseer, player } = table;
    const subscriptions = [];
    player.on('request', sent => {
      if (sent.url().endsWith('/Subscribe')) subscriptions.push(sent.url());
    });
    await player.evaluate(() => { window.__beforeClaudeStep = true; });
    const note = player.locator('.term-row[data-node-id="entry-claude-note"]');
    await expect(note).toHaveCount(0);

    const opened = await (await request.get(`${PLAYER_FIXTURE}/open-session`)).json();
    const session = structuredClone(opened.session);
    session.terminals.find(terminal => terminal.id === 'terminal-facility-security').root.children.push({
      id: 'entry-claude-note', type: 'entry', name: 'ЗАПИСКА ДЛЯ ОХРАНЫ',
      blocks: [{ id: 'block-claude-note', initialText: 'СМЕНА В 22:00' }],
    });
    const response = await request.post(`${PLAYER_FIXTURE}/agent-save`, {
      data: { session, expectedAuthoringRevision: opened.authoringRevision, label: 'Записка для охраны' },
    });
    expect(response.ok()).toBe(true);
    const saved = await response.json();
    expect(saved.result).toMatchObject({ ok: true, changed: true });
    await overseer.evaluate(event => window.__desktopFixture.emit('session-state', event), saved.event);

    await expect(overseer.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Записка для охраны');
    await expect(note).toHaveText('> ЗАПИСКА ДЛЯ ОХРАНЫ');
    await note.click();
    await expect(player.locator('#entryBody')).toContainText('СМЕНА В 22:00');
    await expect(player.locator('#connOverlay')).toBeHidden();
    expect(await player.evaluate(() => window.__beforeClaudeStep)).toBe(true);
    expect(subscriptions).toEqual([]);

    // A reconnect would have shown: a reload subscribes again.
    await player.reload();
    await expect(player.locator('#connOverlay')).toBeHidden();
    await expect.poll(() => subscriptions.length).toBeGreaterThan(0);
  } finally {
    await table.close();
  }
});
