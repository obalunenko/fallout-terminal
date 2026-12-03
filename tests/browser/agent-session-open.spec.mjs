import { expect, test } from '@playwright/test';

import { expectSaved } from './helpers/authoring-bar.mjs';
import { FIXTURE, fixtureSession, openOverseer, seedDemo } from './helpers/overseer-forms.mjs';

// FR-026 of feature 043: a session Claude opens or creates behaves exactly as
// one the GM opened. The Overseer window installs it from the App's
// session-state announcement: the new document, an empty undo history, and
// no held edits. A save the window sent for the replaced session never
// reaches the new one.

const OTHER_PATH = '/Campaigns/vault-12.json';
const OTHER_TERMINAL = 'Терминал Убежища 12';

function vault12() {
  return {
    version: 1,
    name: 'Убежище 12',
    terminals: [{
      id: 't_v12',
      name: OTHER_TERMINAL,
      hackLevel: 0,
      introText: '',
      root: { id: 'root', type: 'folder', name: 'ROOT', children: [] },
    }],
  };
}

// openForClaude opens Vault 12 as Claude's open_session does, then delivers
// the App's announcement to the Overseer.
async function openForClaude(page, request) {
  const response = await request.post(`${FIXTURE}/agent-open`, { data: { session: vault12(), filePath: OTHER_PATH } });
  expect(response.ok()).toBe(true);
  const event = await response.json();
  expect(event.documentChange).toMatchObject({ opened: true, filePath: OTHER_PATH });
  await page.evaluate(opened => window.__desktopFixture.emit('session-state', opened), event);
  return event;
}

async function addTerminal(page, name) {
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill(name);
  await page.locator('#btnConfirmCreateTerminal').click();
}

test('a session Claude opens replaces the window\'s document and its undo history', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await addTerminal(page, 'Пост охраны');
  await expectSaved(page);
  await expect(page.locator('#btnUndoReason')).not.toHaveText('НЕЧЕГО ОТМЕНЯТЬ');
  // A dialog working on the old document is open when Claude opens another.
  await page.locator('#btnAddTerminal').click();
  await expect(page.locator('#createTerminalDialog')).toBeVisible();

  await openForClaude(page, request);

  await expect(page.locator('#createTerminalDialog')).toBeHidden();
  await expect(page.locator('#sessionFileLabel')).toHaveText(OTHER_PATH);
  await expect(page.locator('#termList')).toContainText(OTHER_TERMINAL);
  await expect(page.locator('#termList')).not.toContainText('Пост охраны');
  await expect(page.locator('#btnUndoReason')).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');
  await expect(page.locator('#btnUndo')).toHaveAttribute('aria-disabled', 'true');
  await expect(page.locator('#btnReapplyEdit')).toBeHidden();

  // The window works on the new session's authoring revision.
  await addTerminal(page, 'Шлюз');
  await expectSaved(page);
  const saved = await fixtureSession(request);
  expect(saved.name).toBe('Убежище 12');
  expect(saved.terminals.map(terminal => terminal.name)).toEqual([OTHER_TERMINAL, 'Шлюз']);
});

test('an Overseer save in flight when Claude opens a session never reaches it', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));
  await addTerminal(page, 'Пост охраны');
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');

  await openForClaude(page, request);
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect.poll(() => page.evaluate(() => window.__desktopFixture.inFlightCount('SaveAuthoring'))).toBe(0);

  const session = await fixtureSession(request);
  expect(session.name).toBe('Убежище 12');
  expect(session.terminals.map(terminal => terminal.name)).toEqual([OTHER_TERMINAL]);
  await expect(page.locator('#termList')).toContainText(OTHER_TERMINAL);
  await expect(page.locator('#termList')).not.toContainText('Пост охраны');
  await expect(page.locator('#saveStatus')).not.toHaveAttribute('data-state', 'error');
  await expect(page.locator('#btnReapplyEdit')).toBeHidden();
  await expect(page.locator('#btnUndoReason')).toHaveText('НЕЧЕГО ОТМЕНЯТЬ');
});

// FR-001, US5/AC1: the GM turns Claude's access on from the start screen,
// before any session is open. Once Claude, or the GM, opens a session, the
// same «ПОМОЩНИК CLAUDE» panel sits in the side panel below «ПУБЛИЧНЫЙ
// ДОСТУП» with the state it had, and keeps working there.
for (const opener of ['Claude', 'the GM']) {
  test(`after ${opener} opens a session from the start screen, «ПОМОЩНИК CLAUDE» keeps its state below «ПУБЛИЧНЫЙ ДОСТУП»`, async ({ page, request }) => {
    await seedDemo(request);
    await page.goto(`${FIXTURE}/overseer`);
    await expect(page.locator('#startScreen')).toBeVisible();
    await expect(page.locator('#startScreen #agentAccessSection')).toBeVisible();
    await page.getByRole('button', { name: 'Включить', exact: true }).click();
    await page.locator('#agentAccessCommandDialog').getByRole('button', { name: 'Закрыть' }).click();
    await expect(page.locator('#agentAccessStatus')).toHaveText('Ожидает подключения');
    const replaceKey = page.getByRole('button', { name: 'Новый ключ', exact: true });
    await expect(replaceKey).toBeFocused();

    if (opener === 'Claude') {
      await openForClaude(page, request);
      await expect(page.locator('#sessionFileLabel')).toHaveText(OTHER_PATH);
      await expect(page.locator('#termList')).toContainText(OTHER_TERMINAL);
      // The GM's focus stays on the panel's control the window moved.
      await expect(replaceKey).toBeFocused();
    } else {
      await page.getByRole('button', { name: 'ОТКРЫТЬ СЕССИЮ', exact: true }).click();
    }
    await expect(page.locator('#mainLayout')).toBeVisible();
    await expect(page.locator('#startScreen')).toBeHidden();
    await expect(page.locator('#agentAccessSection')).toHaveCount(1);
    await expect(page.locator('#nodePanel #agentAccessSection')).toBeVisible();
    expect(await page.evaluate(() => {
      const publicAccess = document.getElementById('publicAccessSection');
      const agentAccess = document.getElementById('agentAccessSection');
      return [publicAccess.nextElementSibling === agentAccess,
        publicAccess.getBoundingClientRect().top < agentAccess.getBoundingClientRect().top];
    })).toEqual([true, true]);
    await expect(page.locator('#agentAccessStatus')).toHaveText('Ожидает подключения');
    await expect(page.locator('#agentAccessKeyState')).toHaveText('Ключ создан');

    await page.evaluate(() => window.__desktopFixture.emit('agent-access-status', {
      state: 'connected', errorCategory: '', address: 'http://127.0.0.1:3691/mcp', keyPresent: true,
      openConnections: 1, lastClient: 'claude-code 2.1.400', revision: 5, waitingConfirmations: 0,
    }));
    await expect(page.locator('#agentAccessStatus')).toHaveText('Подключено: 1');
    await page.getByRole('button', { name: 'Выключить', exact: true }).click();
    await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
  });
}

// renderedGroups lists the terminal groups the window shows, with their
// members in order.
function renderedGroups(page) {
  return page.locator('#termList > .terminal-group').evaluateAll(groups => groups.map(group => ({
    id: group.dataset.groupId,
    terminalIds: [...group.querySelectorAll('.terminal-group-members > .term-row')].map(row => row.dataset.terminalId),
  })));
}

function groupsOf(session) {
  return session.terminalGroups.map(group => ({ id: group.id, terminalIds: group.terminalIds }));
}

async function heldCall(page, method) {
  await expect.poll(() => page.evaluate(name => window.__desktopFixture.inFlightCount(name), method)).toBe(1);
  return page.evaluate(name => window.__desktopFixture.calls.findLast(call => call.method === name).args[0], method);
}

// FR-020, FR-026, FR-060: a live result of the replaced session that comes
// back after Claude opened another belongs to a document the window no
// longer holds. It brings none of that session's terminal groups into the
// opened one and does not raise the revision the opened session's events
// must pass, so the opened session's next event still shows.
test('a late live result of the replaced session leaves the opened session and its next event alone', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page);
  const replaced = await fixtureSession(request);
  await page.evaluate(() => window.__desktopFixture.holdCalls('ResetScene'));
  await page.getByRole('button', { name: 'СБРОСИТЬ СЦЕНУ', exact: true }).click();
  await page.locator('#btnConfirmSceneReset').click();
  const reset = await heldCall(page, 'ResetScene');

  await openForClaude(page, request);
  const opened = await fixtureSession(request);
  await expect.poll(() => renderedGroups(page)).toEqual(groupsOf(opened));

  // The App reset the replaced session's scene before Claude's open took
  // the lock; its answer reaches the window after the announcement.
  await page.evaluate(({ call, session }) => {
    window.__desktopFixture.setNextTerminalActionResult('ResetScene', {
      ok: true, changed: true, correlationId: call.correlationId,
      sessionRevision: call.expectedSessionRevision + 1,
      previousFacilityRevision: call.expectedFacilityRevision,
      resultingFacilityRevision: call.expectedFacilityRevision + 1,
      session,
    });
    window.__desktopFixture.releaseHeldCalls('ResetScene');
  }, { call: reset, session: replaced });
  await expect.poll(() => page.evaluate(() => window.__desktopFixture.inFlightCount('ResetScene'))).toBe(0);

  expect(await renderedGroups(page)).toEqual(groupsOf(opened));

  // Vault 12's first event, Claude's step at session revision 1, shows.
  const { authoringRevision } = await (await request.get(`${FIXTURE}/status`)).json();
  const step = await fixtureSession(request);
  step.terminals.push({
    id: 't_v12_lock', name: 'Шлюз', hackLevel: 0, introText: '',
    root: { id: 'root', type: 'folder', name: 'ROOT', children: [] },
  });
  const response = await request.post(`${FIXTURE}/agent-save`, {
    data: { session: step, expectedAuthoringRevision: authoringRevision, label: 'Шлюз' },
  });
  expect(response.ok()).toBe(true);
  const saved = await response.json();
  expect(saved.event.revision).toBeLessThanOrEqual(reset.expectedSessionRevision + 1);
  await page.evaluate(event => window.__desktopFixture.emit('session-state', event), saved.event);

  await expect(page.locator('#termList')).toContainText('Шлюз');
  expect(await renderedGroups(page)).toEqual(groupsOf(saved.event.session));
});
