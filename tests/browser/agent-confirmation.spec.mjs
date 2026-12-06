import { expect, test } from '@playwright/test';

import { feedEntries, selectDevice } from './helpers/facility-play.mjs';
import { FIXTURE, facilityState, openOverseer, seedDemo } from './helpers/overseer-forms.mjs';

// User Story 4 of feature 043: a Claude Code client without dialogs asks for
// the GM's confirmation on an Overseer card, and the device feed names
// Claude as the author of Claude's changes
// (specs/043-overseer-mcp-server/contracts/desktop-bridge.md, Overseer UI contract).

const TITLE = 'Claude просит подтвердить';
const ALARM = 'evacuation-alarm';

function card(confirmationId, effects, { minutes = 10, createdUnixMs = Date.now() } = {}) {
  return {
    confirmationId,
    description: {
      title: TITLE,
      effects,
      expiresAt: new Date(Date.now() + minutes * 60_000).toISOString().replace(/\.\d{3}Z$/, 'Z'),
    },
    createdUnixMs,
  };
}

async function emitCards(page, revision, cards) {
  await page.evaluate(event => window.__desktopFixture.emit('agent-confirmations', event), { revision, cards });
}

async function decisions(page) {
  return page.evaluate(() => window.__desktopFixture.calls
    .filter(call => call.method === 'DecideAgentConfirmation')
    .map(call => call.args[0]));
}

const panel = page => page.locator('#agentConfirmationPanel');
const cards = page => page.locator('#agentConfirmationList li.agent-confirmation-card');
const cardFor = (page, id) => page.locator(`#agentConfirmationList li.agent-confirmation-card[data-confirmation-id="${id}"]`);

test('a card shows Claude\'s request with its effects and a countdown, and «Подтвердить» decides it', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await expect(panel(page)).toBeHidden();

  await emitCards(page, 1, [card('c_door', [
    'Одобрить запрос «Открыть гермодверь»',
    'Гермодверь Убежища 76: Заперта → Открыта',
    'Сигнал эвакуации: Тишина → Эвакуация',
  ])]);

  await expect(panel(page)).toBeVisible();
  await expect(cards(page)).toHaveCount(1);
  const shown = cardFor(page, 'c_door');
  await expect(shown.locator('.agent-confirmation-title')).toHaveText(TITLE);
  await expect(shown.locator('.agent-confirmation-effects li')).toHaveText([
    'Одобрить запрос «Открыть гермодверь»',
    'Гермодверь Убежища 76: Заперта → Открыта',
    'Сигнал эвакуации: Тишина → Эвакуация',
  ]);
  await expect(shown.locator('.agent-confirmation-countdown')).toHaveText(/^ОСТАЛОСЬ (10:00|9:[0-5]\d)$/);
  const first = await shown.locator('.agent-confirmation-countdown').textContent();
  await expect.poll(() => shown.locator('.agent-confirmation-countdown').textContent(), { timeout: 3_000 })
    .not.toBe(first);

  await shown.getByRole('button', { name: 'Подтвердить', exact: true }).click();

  await expect.poll(() => decisions(page)).toEqual([{ confirmationId: 'c_door', decision: 'confirm' }]);
  await expect(shown.getByRole('button', { name: 'Подтвердить', exact: true })).toBeDisabled();
  await expect(shown.getByRole('button', { name: 'Отклонить', exact: true })).toBeDisabled();
  await expect(cards(page)).toHaveCount(1, { timeout: 500 });

  await emitCards(page, 2, []);
  await expect(cards(page)).toHaveCount(0);
  await expect(panel(page)).toBeHidden();
});

test('«Отклонить» declines only its own card, and cards stay in creation order', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const now = Date.now();
  await emitCards(page, 1, [
    card('c_turret', ['Перевести устройство «Турель внешнего поста» в состояние «Сопровождение»'], { createdUnixMs: now }),
    card('c_scene', ['Вернуть весь объект в начальное состояние', 'Гермодверь Убежища 76: Открыта → Заперта'], {
      createdUnixMs: now + 1,
    }),
  ]);
  await expect(cards(page)).toHaveCount(2);
  await expect(cards(page).locator('.agent-confirmation-effects li:first-child'))
    .toHaveText([/Турель внешнего поста/, 'Вернуть весь объект в начальное состояние']);

  await cardFor(page, 'c_scene').getByRole('button', { name: 'Отклонить', exact: true }).click();

  await expect.poll(() => decisions(page)).toEqual([{ confirmationId: 'c_scene', decision: 'decline' }]);
  await expect(cardFor(page, 'c_turret').getByRole('button', { name: 'Подтвердить', exact: true })).toBeEnabled();

  await emitCards(page, 2, [card('c_turret', ['Перевести устройство «Турель внешнего поста» в состояние «Сопровождение»'], {
    createdUnixMs: now,
  })]);
  await expect(cards(page)).toHaveCount(1);
  await expect(cardFor(page, 'c_scene')).toHaveCount(0);

  // An older event that arrives late never brings an ended card back.
  await emitCards(page, 1, [card('c_scene', ['Вернуть весь объект в начальное состояние'])]);
  await expect(cardFor(page, 'c_scene')).toHaveCount(0);
});

// The waiting player requests open as modal dialogs, which make the rest of
// the page inert, so Claude's cards must stay readable and decidable beside
// an open request (FR-035).
const PLAYER_REQUESTS = [
  {
    kind: 'command execution',
    dialog: 'ПОДТВЕРЖДЕНИЕ КОМАНДЫ',
    method: 'ResolveCommandExecution',
    coordination: {
      pendingCommandExecution: {
        requestId: 'player-request-1', broadcastId: 'fixture-broadcast', terminalId: 't_demo1',
        commandId: 'n_cmd_1', commandName: 'Активировать маршрут выхода', mode: 'state-change',
        confirmationText: 'Активировать маршрут выхода?',
      },
    },
  },
  {
    kind: 'terminal navigation',
    dialog: 'ПЕРЕХОД МЕЖДУ ТЕРМИНАЛАМИ',
    method: 'ResolveTerminalNavigation',
    coordination: {
      pendingTerminalNavigation: {
        requestId: 'player-request-1', direction: 'forward', sourceTerminalId: 't_demo1', commandId: 'n_cmd_1',
        commandName: 'Активировать маршрут выхода', targetTerminalId: 't_demo2',
      },
    },
  },
];

async function requestDecisions(page, method) {
  return page.evaluate(name => window.__desktopFixture.calls
    .filter(call => call.method === name)
    .map(call => call.args[0]), method);
}

// tabTo presses Tab until the target has focus, as a GM on the keyboard does.
async function tabTo(page, target, presses = 12) {
  for (let pressed = 0; pressed < presses; pressed += 1) {
    if (await target.evaluate(element => element === document.activeElement)) return;
    await page.keyboard.press('Tab');
  }
  await expect(target).toBeFocused();
}

// openPlayerRequest opens the waiting player request as its modal dialog.
async function openPlayerRequest(page, request, playerRequest) {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await page.evaluate(coordination => window.__desktopFixture.emit('coordination-state', {
    revision: 1000, roster: [], sessions: [], ...coordination,
  }), playerRequest.coordination);
  const dialog = page.getByRole('dialog', { name: playerRequest.dialog });
  await expect(dialog).toBeVisible();
  return dialog;
}

const cardButton = (shown, name) => shown.getByRole('button', { name, exact: true });

for (const playerRequest of PLAYER_REQUESTS) {
  test(`a card is readable and decidable beside a waiting ${playerRequest.kind} request, which the GM still decides`, async ({ page, request }) => {
    const dialog = await openPlayerRequest(page, request, playerRequest);

    await emitCards(page, 1, [card('c_door', [
      'Одобрить запрос «Открыть гермодверь»',
      'Гермодверь Убежища 76: Заперта → Открыта',
    ])]);

    const shown = cardFor(page, 'c_door');
    await expect(shown).toBeVisible();
    await expect(shown.locator('.agent-confirmation-title')).toHaveText(TITLE);
    await expect(shown.locator('.agent-confirmation-effects li')).toHaveText([
      'Одобрить запрос «Открыть гермодверь»',
      'Гермодверь Убежища 76: Заперта → Открыта',
    ]);
    await expect(shown.locator('.agent-confirmation-countdown')).toHaveText(/^ОСТАЛОСЬ (10:00|9:[0-5]\d)$/);

    // The keyboard reaches the card from the open request, and the request
    // stays open while Claude's card is decided.
    const confirm = shown.getByRole('button', { name: 'Подтвердить', exact: true });
    await tabTo(page, confirm);
    await page.keyboard.press('Enter');
    await expect.poll(() => decisions(page)).toEqual([{ confirmationId: 'c_door', decision: 'confirm' }]);
    await expect(dialog).toBeVisible();

    // The decided card ends and Claude asks again; the GM then decides the
    // player's request, and the waiting card returns to its own panel.
    await emitCards(page, 2, [card('c_alarm', ['Сигнал эвакуации: Тишина → Эвакуация'])]);
    await expect(cardFor(page, 'c_door')).toHaveCount(0);
    await expect(cardFor(page, 'c_alarm')).toBeVisible();
    await dialog.getByRole('button', { name: 'ОДОБРИТЬ', exact: true }).click();
    await expect.poll(() => requestDecisions(page, playerRequest.method))
      .toEqual([{ requestId: 'player-request-1', decision: 'approve' }]);
    await expect(dialog).toBeHidden();

    await expect(panel(page)).toBeVisible();
    await cardFor(page, 'c_alarm').getByRole('button', { name: 'Отклонить', exact: true }).click();
    await expect.poll(() => decisions(page)).toEqual([
      { confirmationId: 'c_door', decision: 'confirm' },
      { confirmationId: 'c_alarm', decision: 'decline' },
    ]);
  });

  // A key pressed on Claude's card belongs to the card: the request dialog's
  // own keys must never decide the player's request from there (FR-036).
  test(`Escape on a card leaves the waiting ${playerRequest.kind} request open, and Escape off the cards still rejects it`, async ({ page, request }) => {
    const dialog = await openPlayerRequest(page, request, playerRequest);
    await emitCards(page, 1, [card('c_door', ['Гермодверь Убежища 76: Заперта → Открыта'])]);
    const confirm = cardButton(cardFor(page, 'c_door'), 'Подтвердить');

    await tabTo(page, confirm);
    await page.keyboard.press('Escape');
    // A second Escape gets no cancelable cancel from Chromium, which would
    // then close the dialog without a decision.
    await page.keyboard.press('Escape');
    expect(await requestDecisions(page, playerRequest.method)).toEqual([]);
    await expect(dialog).toBeVisible();
    // An engine that still fires cancel for an Escape on the card is covered too.
    await dialog.evaluate(element => element.dispatchEvent(new Event('cancel', { cancelable: true })));
    expect(await requestDecisions(page, playerRequest.method)).toEqual([]);
    await expect(dialog).toBeVisible();
    await expect(confirm).toBeFocused();
    expect(await decisions(page)).toEqual([]);

    await tabTo(page, dialog.getByRole('button', { name: 'ОДОБРИТЬ', exact: true }));
    await page.keyboard.press('Escape');
    await expect.poll(() => requestDecisions(page, playerRequest.method))
      .toEqual([{ requestId: 'player-request-1', decision: 'reject' }]);
    await expect(dialog).toBeHidden();
  });

  test(`the arrows on a card beside a waiting ${playerRequest.kind} request stay on the card, so Enter decides only Claude's request`, async ({ page, request }) => {
    const dialog = await openPlayerRequest(page, request, playerRequest);
    const now = Date.now();
    await emitCards(page, 1, [
      card('c_door', ['Гермодверь Убежища 76: Заперта → Открыта'], { createdUnixMs: now }),
      card('c_alarm', ['Сигнал эвакуации: Тишина → Эвакуация'], { createdUnixMs: now + 1 }),
    ]);
    const door = cardFor(page, 'c_door');
    const alarm = cardFor(page, 'c_alarm');

    await tabTo(page, cardButton(door, 'Подтвердить'));
    await page.keyboard.press('ArrowRight');
    await page.keyboard.press('Enter');
    await expect.poll(() => decisions(page)).toEqual([{ confirmationId: 'c_door', decision: 'decline' }]);

    await tabTo(page, cardButton(alarm, 'Отклонить'));
    await page.keyboard.press('ArrowLeft');
    await expect(cardButton(alarm, 'Подтвердить')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect.poll(() => decisions(page)).toEqual([
      { confirmationId: 'c_door', decision: 'decline' },
      { confirmationId: 'c_alarm', decision: 'confirm' },
    ]);

    expect(await requestDecisions(page, playerRequest.method)).toEqual([]);
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole('button', { name: 'ОДОБРИТЬ', exact: true })).toBeEnabled();
  });
}

test('an expired card says so and offers no decision', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');

  await emitCards(page, 1, [card('c_late', ['Начать трансляцию'], { minutes: -1 })]);

  const shown = cardFor(page, 'c_late');
  await expect(shown.locator('.agent-confirmation-countdown')).toHaveText('ИСТЕКЛО');
  await expect(shown.getByRole('button', { name: 'Подтвердить', exact: true })).toBeDisabled();
});

test('the device feed names Claude as the author of Claude\'s changes (FR-058)', async ({ page, request }) => {
  await seedDemo(request);
  const devices = (await facilityState(request)).facility.devices;
  expect(devices.find(device => device.id === ALARM).currentStateId).toBe('quiet');
  await openOverseer(page);
  await selectDevice(page, ALARM);

  const before = await facilityState(request);
  const response = await request.post(`${FIXTURE}/agent-transition`, {
    data: {
      deviceId: ALARM, transitionId: 'sound-evacuation',
      expectedFacilityRevision: before.facility.revision, correlationId: 'a_claude_alarm',
    },
  });
  expect(response.ok()).toBe(true);
  expect(await response.json()).toMatchObject({ ok: true, changed: true });

  await expect.poll(async () => (await feedEntries(page))[0]?.author).toBe('agent');
  const [entry] = await feedEntries(page);
  expect(entry.kind).toBe('transition');
  expect(entry.text).toMatch(/^\d\d:\d\d · «Подать сигнал эвакуации»: Тишина → Эвакуация · Claude$/);
  expect(entry.text).not.toContain('Смотритель');
});
