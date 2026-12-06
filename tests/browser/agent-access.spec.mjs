import { expect, test } from '@playwright/test';

import { openOverseer, seedDemo } from './helpers/overseer-forms.mjs';

// The «ПОМОЩНИК CLAUDE» panel (specs/043-overseer-mcp-server/contracts/
// desktop-bridge.md § Overseer UI contract, quickstart J1). The fixture page
// is the Overseer as it launches: the panel is on the start screen, before
// any session is open (FR-001), so the GM can turn access on and Claude can
// then open or create a session.
const DISCLOSURE = 'Claude получит содержимое открытой сессии, player-config и ход игры. '
  + 'Секреты Смотрителя, записанные там, тоже попадут в сервис Claude. '
  + 'Команда подключения содержит ключ: Claude Code сохранит его в своих настройках.';
const FIXTURE_KEY = 'ftk_FIXTURE-one-time-key';
const ADD_COMMAND = 'claude mcp add --transport http --scope user fallout-terminal '
  + `http://127.0.0.1:3691/mcp --header "Authorization: Bearer ${FIXTURE_KEY}"`;
const REMOVE_COMMAND = 'claude mcp remove --scope user fallout-terminal';

const ERROR_SENTENCES = {
  address_in_use: 'Адрес доступа занят другой программой: закройте её и включите доступ снова.',
  secret_store_locked: 'Системное хранилище паролей заблокировано: разблокируйте его и повторите попытку.',
  secret_store_denied: 'Системное хранилище паролей не дало доступа к ключу: разрешите доступ и повторите попытку.',
  secret_store_unavailable: 'Системное хранилище паролей недоступно, поэтому доступ для Claude остаётся выключенным.',
  conflict: 'Состояние доступа уже изменилось: проверьте его и повторите действие.',
  internal: 'Не удалось изменить доступ для Claude: повторите попытку позже.',
};
const KEY_MISSING_SENTENCE = 'Ключ доступа не найден в системном хранилище: '
  + 'нажмите «Включить», чтобы создать новый ключ и показать команду подключения.';

const START_PANEL = '#startScreen #agentAccessSection';

test.beforeEach(async ({ page }) => {
  await page.goto('/__fixture/agent-access');
  await expect(page.locator(START_PANEL)).toBeVisible();
});

async function enable(page) {
  await page.getByRole('button', { name: 'Включить', exact: true }).click();
  const dialog = page.locator('#agentAccessCommandDialog');
  await expect(dialog).toBeVisible();
  return dialog;
}

// leakedCommand reports where the one-time command or its key can still be
// found: the DOM, browser storage, or the page's shared state.
async function leakedCommand(page) {
  return page.evaluate((key) => {
    const places = [];
    if (document.documentElement.outerHTML.includes(key)) places.push('DOM');
    for (const element of document.querySelectorAll('input, textarea, output')) {
      if (String(element.value ?? '').includes(key)) places.push(`value of #${element.id}`);
    }
    for (const [name, storage] of [['localStorage', localStorage], ['sessionStorage', sessionStorage]]) {
      for (let index = 0; index < storage.length; index += 1) {
        const item = storage.key(index);
        if (`${item}=${storage.getItem(item)}`.includes(key)) places.push(name);
      }
    }
    if (JSON.stringify(window.__desktopFixtureState?.agentAccess ?? {}).includes(key)) places.push('fixture state');
    return places;
  }, FIXTURE_KEY);
}

test('on the start screen, before any session, access starts off and discloses what Claude receives', async ({ page }) => {
  await expect(page.locator('#startScreen')).toBeVisible();
  await expect(page.locator('#mainLayout')).toBeHidden();
  await expect(page.locator('#agentAccessSection')).toHaveCount(1);
  const section = page.locator(START_PANEL);
  await expect(section.locator('h2')).toHaveText('ПОМОЩНИК CLAUDE');
  await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
  await expect(page.locator('#agentAccessDisclosure')).toHaveText(DISCLOSURE);
  await expect(page.locator('#agentAccessAddress')).toHaveText('Адрес: http://127.0.0.1:3691/mcp');
  await expect(page.locator('#agentAccessKeyState')).toHaveText('Ключ не создан');
  await expect(page.getByRole('button', { name: 'Включить', exact: true })).toBeVisible();
  await expect(page.locator('#btnDisableAgentAccess')).toBeHidden();
  await expect(page.locator('#btnReplaceAgentAccessKey')).toBeHidden();
  await expect(page.locator('#agentAccessLastRequest')).toBeHidden();
  await expect(page.locator('#agentAccessError')).toBeHidden();
});

// The panel follows the start screen's own actions in the focus order.
test('on the start screen the panel follows the start actions in the focus order', async ({ page }) => {
  await page.getByRole('button', { name: 'ОТКРЫТЬ ЛОГИ', exact: true }).focus();
  await page.keyboard.press('Tab');
  await expect(page.getByRole('button', { name: 'Включить', exact: true })).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(page.getByRole('button', { name: 'ОТКРЫТЬ ЛОГИ', exact: true })).toBeFocused();
});

// A narrow or short window scrolls the start screen, never sideways, so the
// start actions and every control of the panel stay reachable.
for (const viewport of [{ width: 900, height: 600 }, { width: 620, height: 560 }, { width: 390, height: 460 }]) {
  test(`on a ${viewport.width}×${viewport.height} start screen every panel control is reachable`, async ({ page }) => {
    await page.setViewportSize(viewport);
    const overflow = () => page.evaluate(() => [document.getElementById('startScreen'), document.documentElement]
      .map(element => element.scrollWidth - element.clientWidth));
    expect(await overflow()).toEqual([0, 0]);
    await page.locator('#startScreen').evaluate(screen => screen.scrollTo(0, 0));
    await expect(page.locator('.start-title')).toBeInViewport();
    await expect(page.getByRole('button', { name: 'ОТКРЫТЬ СЕССИЮ', exact: true })).toBeInViewport();

    const enable = page.getByRole('button', { name: 'Включить', exact: true });
    await enable.scrollIntoViewIfNeeded();
    await expect(enable).toBeInViewport();
    const panel = await page.locator(START_PANEL).boundingBox();
    expect(panel.x).toBeGreaterThanOrEqual(0);
    expect(panel.x + panel.width).toBeLessThanOrEqual(viewport.width);

    await enable.click();
    const dialog = page.locator('#agentAccessCommandDialog');
    await expect(dialog.getByRole('button', { name: 'Скопировать команду' })).toBeInViewport();
    await dialog.getByRole('button', { name: 'Закрыть' }).click();
    const disable = page.getByRole('button', { name: 'Выключить', exact: true });
    await disable.scrollIntoViewIfNeeded();
    await expect(disable).toBeInViewport();
    expect(await overflow()).toEqual([0, 0]);
  });
}

test('enable shows the command once and closing removes it everywhere (SC-006)', async ({ page }) => {
  const dialog = await enable(page);
  await expect(page.locator('#agentAccessCommandValue')).toHaveText(ADD_COMMAND);
  await expect(page.locator('#agentAccessStatus')).toHaveText('Ожидает подключения');
  const calls = await page.evaluate(() => __desktopFixture.calls
    .filter(call => call.method === 'EnableAgentAccess').map(call => call.args[0]));
  expect(calls).toEqual([{ expectedRevision: 0 }]);

  await dialog.getByRole('button', { name: 'Скопировать команду' }).click();
  await expect(page.locator('#agentAccessCopyStatus')).toHaveText('Команда скопирована');
  await expect(dialog).toBeVisible();
  // The copy goes to the system clipboard: the browser's or, when that is
  // denied, the native one, which the fixture stands in for.
  expect(['', ADD_COMMAND]).toContain(await page.evaluate(() => __desktopFixture.takeClipboardText()));
  await dialog.getByRole('button', { name: 'Закрыть' }).click();
  await expect(dialog).toBeHidden();
  await expect(page.locator('#agentAccessCommandValue')).toHaveText('');
  await expect(page.locator('#agentAccessCopyStatus')).toHaveText('');
  await expect(page.locator('#agentAccessKeyState')).toHaveText('Ключ создан');
  await expect(page.locator('#btnReplaceAgentAccessKey')).toBeFocused();
  expect(await leakedCommand(page)).toEqual([]);

  await page.getByRole('button', { name: 'Выключить', exact: true }).click();
  await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
  await expect(page.locator('#startScreen')).toBeVisible();
  await page.getByRole('button', { name: 'Включить', exact: true }).click();
  await expect(page.locator('#agentAccessStatus')).toHaveText('Ожидает подключения');
  await expect(page.locator('#agentAccessCommandDialog')).toBeHidden();
  expect(await leakedCommand(page)).toEqual([]);
});

// A keyboard GM keeps their place in the panel. «Выключить» hides itself,
// and so does «Включить» once a key exists, when no command dialog opens to
// return focus: each leaves focus on the control that takes its place, never
// on the page itself.
async function expectToggleKeepsFocus(page, panel) {
  const enableButton = page.locator(panel).getByRole('button', { name: 'Включить', exact: true });
  const disableButton = page.locator(panel).getByRole('button', { name: 'Выключить', exact: true });
  const bodyFocused = () => page.evaluate(() => document.activeElement === document.body);

  await disableButton.press('Enter');
  await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
  await expect(disableButton).toBeHidden();
  await expect(enableButton).toBeFocused();
  expect(await bodyFocused()).toBe(false);

  await enableButton.press(' ');
  await expect(page.locator('#agentAccessStatus')).toHaveText('Ожидает подключения');
  await expect(enableButton).toBeHidden();
  await expect(page.locator('#agentAccessCommandDialog')).toBeHidden();
  await expect(disableButton).toBeFocused();
  expect(await bodyFocused()).toBe(false);
}

test('on the start screen a keyboard «Выключить» or «Включить» with a key leaves focus on its counterpart', async ({ page }) => {
  const dialog = await enable(page);
  await dialog.getByRole('button', { name: 'Закрыть' }).click();
  await expectToggleKeepsFocus(page, START_PANEL);
});

test('in the side panel a keyboard «Выключить» or «Включить» with a key leaves focus on its counterpart', async ({ page, request }) => {
  await seedDemo(request);
  await openOverseer(page, '');
  const panel = '#nodePanel #agentAccessSection';
  await expect(page.locator(panel)).toBeVisible();
  await page.locator(panel).getByRole('button', { name: 'Включить', exact: true }).click();
  await page.locator('#agentAccessCommandDialog').getByRole('button', { name: 'Закрыть' }).click();
  await expectToggleKeepsFocus(page, panel);
});

test('Escape closes the command and clears it', async ({ page }) => {
  await enable(page);
  await page.keyboard.press('Escape');
  await expect(page.locator('#agentAccessCommandDialog')).toBeHidden();
  expect(await leakedCommand(page)).toEqual([]);
});

test('the connection count and the last request follow agent-access-status', async ({ page }) => {
  await enable(page);
  await page.locator('#agentAccessCommandDialog').getByRole('button', { name: 'Закрыть' }).click();
  const at = Date.UTC(2026, 10, 30, 18, 42, 7);
  await page.evaluate((lastRequestUnixMs) => __desktopFixture.emit('agent-access-status', {
    state: 'connected', errorCategory: '', address: 'http://127.0.0.1:3691/mcp', keyPresent: true,
    openConnections: 2, lastRequestUnixMs, lastClient: 'claude-code 2.1.400', revision: 5, waitingConfirmations: 0,
  }), at);
  await expect(page.locator('#agentAccessStatus')).toHaveText('Подключено: 2');
  const expectedTime = await page.evaluate((value) => new Date(value).toLocaleTimeString('ru-RU', {
    hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
  }), at);
  await expect(page.locator('#agentAccessLastRequest')).toHaveText(`Последний запрос: ${expectedTime} · claude-code 2.1.400`);

  await page.evaluate(() => __desktopFixture.emit('agent-access-status', {
    state: 'waiting', errorCategory: '', address: 'http://127.0.0.1:3691/mcp', keyPresent: true,
    openConnections: 0, lastClient: '', revision: 4, waitingConfirmations: 0,
  }));
  await expect(page.locator('#agentAccessStatus')).toHaveText('Подключено: 2', { timeout: 500 });

  await page.evaluate((lastRequestUnixMs) => __desktopFixture.emit('agent-access-status', {
    state: 'connected', errorCategory: '', address: 'http://127.0.0.1:3691/mcp', keyPresent: true,
    openConnections: 2, lastRequestUnixMs, lastClient: 'claude-code 2.1.401', revision: 5, waitingConfirmations: 0,
  }), at + 1000);
  await expect(page.locator('#agentAccessLastRequest')).toContainText('claude-code 2.1.401');
});

test('«Новый ключ» asks first and then shows the remove and add lines', async ({ page }) => {
  await enable(page);
  await page.locator('#agentAccessCommandDialog').getByRole('button', { name: 'Закрыть' }).click();
  await expect(page.locator('#btnReplaceAgentAccessKey')).toBeVisible();

  await page.getByRole('button', { name: 'Новый ключ', exact: true }).click();
  const confirm = page.locator('#agentAccessReplaceDialog');
  await expect(confirm).toBeVisible();
  await expect(confirm).toContainText('Старый ключ сразу перестанет работать');
  await confirm.getByRole('button', { name: 'Отмена' }).click();
  await expect(confirm).toBeHidden();
  const cancelled = await page.evaluate(() => __desktopFixture.calls
    .filter(call => call.method === 'ReplaceAgentAccessKey').length);
  expect(cancelled).toBe(0);

  await page.getByRole('button', { name: 'Новый ключ', exact: true }).click();
  await confirm.getByRole('button', { name: 'Новый ключ', exact: true }).click();
  const dialog = page.locator('#agentAccessCommandDialog');
  await expect(dialog).toBeVisible();
  await expect(page.locator('#agentAccessCommandValue')).toHaveText(`${REMOVE_COMMAND}\n${ADD_COMMAND}`);
  const calls = await page.evaluate(() => __desktopFixture.calls
    .filter(call => call.method === 'ReplaceAgentAccessKey').map(call => call.args[0]));
  expect(calls).toEqual([{ expectedRevision: 1 }]);
  await dialog.getByRole('button', { name: 'Закрыть' }).click();
  expect(await leakedCommand(page)).toEqual([]);
});

test('each error category shows one Russian sentence', async ({ page }) => {
  for (const [category, sentence] of Object.entries(ERROR_SENTENCES)) {
    await page.evaluate((failure) => __desktopFixture.failNextAgentAccess(failure), category);
    await page.getByRole('button', { name: 'Включить', exact: true }).click();
    const error = page.locator('#agentAccessError');
    await expect(error).toBeVisible();
    await expect(error).toHaveText(sentence);
    expect(sentence.match(/[.!?]/g)).toHaveLength(1);
    await expect(page.locator('#agentAccessCommandDialog')).toBeHidden();
    await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
  }
  expect(await page.evaluate(() => __desktopFixture.calls.some(call => call.method === 'StartPublicAccess'))).toBe(false);

  await page.evaluate(() => __desktopFixture.emit('agent-access-status', {
    state: 'failed', errorCategory: 'address_in_use', address: 'http://127.0.0.1:3691/mcp', keyPresent: false,
    openConnections: 0, lastClient: '', revision: 50, waitingConfirmations: 0,
  }));
  await expect(page.locator('#agentAccessError')).toHaveText(ERROR_SENTENCES.address_in_use);
  const enabled = await enable(page);
  await expect(page.locator('#agentAccessError')).toBeHidden();
  await enabled.getByRole('button', { name: 'Закрыть' }).click();
});

test('a restored «on» preference without its key says so, and «Включить» creates a new key (US1/AC7)', async ({ page }) => {
  // The key went missing from the secure store, so access stayed off at
  // startup.
  await page.evaluate(() => __desktopFixture.emit('agent-access-status', {
    state: 'failed', errorCategory: 'key_missing', address: 'http://127.0.0.1:3691/mcp', keyPresent: false,
    openConnections: 0, lastClient: '', revision: 1, waitingConfirmations: 0,
  }));
  const error = page.locator('#agentAccessError');
  await expect(error).toHaveText(KEY_MISSING_SENTENCE);
  expect(KEY_MISSING_SENTENCE.match(/[.!?]/g)).toHaveLength(1);
  await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
  await expect(page.locator('#agentAccessKeyState')).toHaveText('Ключ не создан');

  const dialog = await enable(page);
  await expect(page.locator('#agentAccessCommandValue')).toHaveText(ADD_COMMAND);
  await expect(error).toBeHidden();
  await dialog.getByRole('button', { name: 'Закрыть' }).click();
  await expect(page.locator('#agentAccessKeyState')).toHaveText('Ключ создан');
});

// A restored «on» preference that failed at launch shows its reason on the
// start screen, before any session is open, and «Включить» stays offered.
for (const [category, sentence] of Object.entries({
  key_missing: KEY_MISSING_SENTENCE,
  address_in_use: ERROR_SENTENCES.address_in_use,
  secret_store_locked: ERROR_SENTENCES.secret_store_locked,
  secret_store_denied: ERROR_SENTENCES.secret_store_denied,
  secret_store_unavailable: ERROR_SENTENCES.secret_store_unavailable,
})) {
  test(`a «${category}» restore failure at launch shows on the start screen`, async ({ page }) => {
    await page.goto(`/__fixture/agent-access?agent-access-restore=${category}`);
    await expect(page.locator('#startScreen')).toBeVisible();
    await expect(page.locator(`${START_PANEL} #agentAccessError`)).toHaveText(sentence);
    await expect(page.locator('#agentAccessStatus')).toHaveText('Выключен');
    await expect(page.locator('.agent-access-state-row')).toHaveAttribute('data-state', 'failed');
    await expect(page.locator('#agentAccessKeyState')).toHaveText(category === 'key_missing' ? 'Ключ не создан' : 'Ключ создан');
    await expect(page.getByRole('button', { name: 'Включить', exact: true })).toBeVisible();
  });
}

// T231: a refused «Новый ключ» leaves the old key working, so its error stays
// until the GM's next panel command, whatever status events arrive.
test('a failed command keeps its error through status events until the next command', async ({ page }) => {
  await enable(page);
  await page.locator('#agentAccessCommandDialog').getByRole('button', { name: 'Закрыть' }).click();
  await page.evaluate(() => __desktopFixture.failNextAgentAccess('internal'));
  await page.getByRole('button', { name: 'Новый ключ', exact: true }).click();
  await page.locator('#agentAccessReplaceDialog').getByRole('button', { name: 'Новый ключ', exact: true }).click();
  const error = page.locator('#agentAccessError');
  await expect(error).toHaveText(ERROR_SENTENCES.internal);

  await page.evaluate(() => {
    const current = __desktopFixture.agentAccessSnapshot();
    __desktopFixture.emit('agent-access-status', {
      ...current, state: 'connected', openConnections: 1, lastRequestUnixMs: Date.now(), revision: current.revision + 1,
    });
  });
  await expect(page.locator('#agentAccessStatus')).toHaveText('Подключено: 1');
  await expect(error).toHaveText(ERROR_SENTENCES.internal);

  await page.getByRole('button', { name: 'Выключить', exact: true }).click();
  await expect(error).toBeHidden();
});
