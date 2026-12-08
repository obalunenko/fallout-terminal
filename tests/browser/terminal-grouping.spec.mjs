import { expect, test } from '@playwright/test';

import { blockedReason } from './helpers/authoring-bar.mjs';

const FIXTURE = '/__fixture/terminal-grouping';
const OVERSEER = `${FIXTURE}/overseer`;
const PLAYER_TOKEN_KEY = 'fallout-terminal.player-token';

async function resetFixture(request, scenario) {
  const response = await request.post(`${FIXTURE}/reset`, { data: { scenario } });
  expect(response.ok()).toBe(true);
}

async function fixtureSession(request) {
  const response = await request.get(`${FIXTURE}/session`);
  expect(response.ok()).toBe(true);
  const snapshot = await response.json();
  return snapshot.session ?? snapshot;
}

async function activeFixtureSession(request) {
  const response = await request.get(`${FIXTURE}/open-session`);
  expect(response.ok()).toBe(true);
  const snapshot = await response.json();
  expect(snapshot.ok).toBe(true);
  return snapshot.session;
}

async function fixtureStatus(request) {
  const response = await request.get(`${FIXTURE}/status`);
  expect(response.ok()).toBe(true);
  return response.json();
}

async function openOverseer(page) {
  await page.goto(OVERSEER);
  await page.getByRole('button', { name: 'ОТКРЫТЬ СЕССИЮ' }).click();
  await expect(page.locator('#mainLayout')).toBeVisible();
}

async function openParticipant(browser, token = '') {
  const context = await browser.newContext();
  await context.addInitScript(({ tokenKey, retainedToken }) => {
    HTMLMediaElement.prototype.play = () => Promise.resolve();
    try {
      if (retainedToken) localStorage.setItem(tokenKey, retainedToken);
      else localStorage.removeItem(tokenKey);
    } catch { /* about:blank */ }
  }, { tokenKey: PLAYER_TOKEN_KEY, retainedToken: token });
  const page = await context.newPage();
  await page.goto('/');
  await expect(page.locator('#connOverlay')).toBeHidden();
  if (await page.locator('#characterSelect').isVisible()) {
    await page.locator('#characterOptions button:not([disabled])').first().click();
  }
  await expect(page.locator('#roleBadge')).toContainText(/АКТИВЕН|НАБЛЮДАТЕЛЬ/);
  return { context, page };
}

async function navigationSnapshot(request) {
  const response = await request.get(`${FIXTURE}/navigation-state`);
  expect(response.ok()).toBe(true);
  return response.json();
}

async function expectPendingNavigation(page) {
  await expect(page.locator('#termEntry')).toBeVisible({ timeout: 2000 });
  await expect(page.locator('#entryBody')).toHaveText('Выполняется запрос');
  await expect(page.locator('#termList')).toBeHidden();
  await expect(page.locator('#backBtn')).toBeHidden();
}

async function expectJourneySurface(participants, { forwardCommand = '', returnTarget = '' }) {
  await Promise.all(participants.map(async participant => {
    await expect(participant.page.locator('#termList')).toBeVisible({ timeout: 2000 });
    if (forwardCommand) {
      await expect(participant.page.locator('.term-row', { hasText: forwardCommand })).toBeVisible();
    }
    const returnButton = participant.page.getByRole('button', { name: /НАЗАД В/i });
    if (returnTarget) await expect(returnButton).toHaveAccessibleName(`НАЗАД В ${returnTarget}`);
    else await expect(returnButton).toHaveCount(0);
  }));
}

async function approveJourneyStep({
  overseer,
  participants,
  request,
  action,
  direction,
  source,
  target,
  history,
}) {
  await action.click();
  await Promise.all(participants.map(participant => expectPendingNavigation(participant.page)));

  await expect.poll(async () => (await navigationSnapshot(request)).pendingTerminalNavigation)
    .toMatchObject({ direction, sourceTerminalId: source.id, targetTerminalId: target.id });
  const pending = await navigationSnapshot(request);
  expect(pending.activeTerminalId).toBe(source.id);
  expect(pending.activationHistory).toEqual(history);

  const dialog = overseer.getByRole('dialog', { name: 'ПЕРЕХОД МЕЖДУ ТЕРМИНАЛАМИ' });
  await expect(dialog).toContainText(`ИЗ: ${source.name}`);
  await expect(dialog).toContainText(`В: ${target.name}`);
  await dialog.getByRole('button', { name: 'ОДОБРИТЬ' }).click();
  await expect(dialog).toBeHidden();

  const expectedHistory = [...history, target.id];
  await expect.poll(async () => (await navigationSnapshot(request)).activeTerminalId).toBe(target.id);
  const approved = await navigationSnapshot(request);
  expect(approved.pendingTerminalNavigation).toBeNull();
  expect(approved.activationHistory).toEqual(expectedHistory);
  await Promise.all(participants.map(participant =>
    expect(participant.page.locator('#termList')).toBeVisible({ timeout: 2000 })));
  return expectedHistory;
}

function groupRows(page) {
  return page.locator('#termList > .terminal-group');
}

function groupRow(page, groupID) {
  return page.locator(`#termList > .terminal-group[data-group-id="${groupID}"]`);
}

function terminalRow(page, terminalID) {
  return page.locator(`.terminal-group-members > .term-row[data-terminal-id="${terminalID}"]`);
}

function groupActionTrigger(page, groupID) {
  return groupRow(page, groupID).locator('[data-action-menu-trigger="terminal-group"]');
}

function terminalActionTrigger(page, terminalID) {
  return terminalRow(page, terminalID).locator('[data-action-menu-trigger="terminal"]');
}

async function chooseGroupAction(page, groupID, action) {
  const group = groupRow(page, groupID);
  await groupActionTrigger(page, groupID).click();
  await group.locator(`.terminal-group-header > .terminal-action-menu [data-action="${action}"]`).click();
}

async function chooseTerminalAction(page, terminalID, action) {
  const terminal = terminalRow(page, terminalID);
  await terminalActionTrigger(page, terminalID).click();
  await terminal.locator(`:scope > .terminal-action-menu [data-action="${action}"]`).click();
}

function groupDraftDialog(page) {
  return page.locator('#terminalGroupDraftDialog');
}

function groupImpactDialog(page) {
  return page.locator('#terminalGroupImpactDialog');
}

async function mutationCallCount(page) {
  return page.evaluate(() => (__desktopFixture?.calls ?? [])
    .filter(call => call.method === 'ReplaceTerminalGroups').length);
}

async function reviewGroupDraft(page) {
  await groupDraftDialog(page).locator('[data-action="review-terminal-group-change"]').click();
  await expect(groupDraftDialog(page)).toBeHidden();
  await expect(groupImpactDialog(page)).toBeVisible();
}

async function confirmGroupImpact(page) {
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect(groupImpactDialog(page)).toBeHidden();
}

async function renderedGroups(page) {
  return groupRows(page).evaluateAll(groups => groups.map(group => ({
    id: group.dataset.groupId,
    name: group.querySelector('.terminal-group-name')?.textContent?.trim() ?? '',
    singleton: group.dataset.singleton === 'true',
    terminalIds: [...group.querySelectorAll('.terminal-group-members > .term-row')]
      .map(row => row.dataset.terminalId),
    terminalNames: [...group.querySelectorAll('.terminal-group-members > .term-row .term-row-name')]
      .map(name => name.textContent?.trim() ?? ''),
  })));
}

function expectedGroups(session) {
  const terminalNames = new Map(session.terminals.map(terminal => [terminal.id, terminal.name]));
  return session.terminalGroups.map(group => ({
    id: group.id,
    name: group.name,
    singleton: group.terminalIds.length === 1,
    terminalIds: group.terminalIds,
    terminalNames: group.terminalIds.map(id => terminalNames.get(id)),
  }));
}

function candidateMembership(groups, terminals) {
  const names = new Map(terminals.map(terminal => [terminal.id, terminal.name]));
  return groups
    .map(group => `${group.name}: ${group.terminalIds.map(id => names.get(id) ?? id).join(' → ')}`)
    .join(' · ');
}

test('renders groups as the only high-level terminal representation with exact-one membership', async ({ page, request }) => {
  await resetFixture(request, 'canonical');
  const session = await fixtureSession(request);

  await openOverseer(page);

  await expect(page.locator('#termList')).toHaveAttribute('aria-label', 'Группы терминалов');
  await expect(page.locator('#termList > .term-row')).toHaveCount(0);
  await expect(groupRows(page)).toHaveCount(session.terminalGroups.length);
  expect(await renderedGroups(page)).toEqual(expectedGroups(session));

  const renderedTerminalIDs = (await renderedGroups(page)).flatMap(group => group.terminalIds);
  expect(renderedTerminalIDs).toHaveLength(session.terminals.length);
  expect(new Set(renderedTerminalIDs).size).toBe(session.terminals.length);
  expect(new Set(renderedTerminalIDs)).toEqual(new Set(session.terminals.map(terminal => terminal.id)));
});

test('keeps the group hierarchy readable and contextual actions reachable at supported desktop viewports', async ({ page, request }) => {
  await resetFixture(request, 'ordered');

  for (const viewport of [{ width: 1280, height: 720 }, { width: 1600, height: 900 }]) {
    await page.setViewportSize(viewport);
    await openOverseer(page);

    await expect(page.locator('.term-panel > .panel-hdr').first()).toHaveText('ГРУППЫ И ТЕРМИНАЛЫ');
    await expect(groupRow(page, 'north-route').locator('.terminal-group-member-count')).toHaveText('2 ТЕРМИНАЛА');
    await expect(groupRow(page, 'north-route').locator('.terminal-group-name')).toHaveText('Северный маршрут');
    await expect(terminalRow(page, 'gamma').locator('.term-row-name')).toHaveText('Терминал Гамма');

    const layout = await page.locator('.term-panel').evaluate(panel => ({
      panelWidth: panel.getBoundingClientRect().width,
      panelOverflow: panel.scrollWidth > panel.clientWidth,
      clippedLabels: [...panel.querySelectorAll('.terminal-group-name, .term-row-name')]
        .filter(label => label.scrollWidth > label.clientWidth || label.scrollHeight > label.clientHeight)
        .map(label => label.textContent.trim()),
      overflowingRows: [...panel.querySelectorAll('.terminal-group-header, .term-row')]
        .filter(row => row.scrollWidth > row.clientWidth).length,
    }));
    expect(layout.panelWidth).toBeGreaterThanOrEqual(300);
    expect(layout.panelOverflow).toBe(false);
    expect(layout.clippedLabels).toEqual([]);
    expect(layout.overflowingRows).toBe(0);

    await expect(groupRow(page, 'north-route').locator('[data-action="rename-terminal-group"]')).toBeHidden();
    await groupActionTrigger(page, 'north-route').click();
    const groupMenu = groupRow(page, 'north-route')
      .locator('.terminal-group-header > .terminal-action-menu > .terminal-action-menu-panel');
    await expect(groupMenu).toBeVisible();
    await expect(groupMenu.getByRole('menuitem', { name: 'ПЕРЕИМЕНОВАТЬ ГРУППУ' })).toBeVisible();
    await expect(groupMenu.getByRole('menuitem', { name: 'ПЕРЕМЕСТИТЬ ГРУППУ ВНИЗ' })).toBeVisible();
    await expect(groupMenu.getByRole('menuitem', { name: 'РАСФОРМИРОВАТЬ ГРУППУ' }))
      .toHaveClass(/terminal-action-menu-destructive/);
    await page.keyboard.press('Escape');
    await expect(groupMenu).toBeHidden();
    await expect(groupActionTrigger(page, 'north-route')).toBeFocused();

    await terminalActionTrigger(page, 'gamma').click();
    const terminalMenu = terminalRow(page, 'gamma')
      .locator(':scope > .terminal-action-menu > .terminal-action-menu-panel');
    await expect(terminalMenu).toBeVisible();
    await expect(terminalMenu.getByRole('menuitem', { name: 'ПЕРЕИМЕНОВАТЬ ТЕРМИНАЛ' })).toBeVisible();
    await expect(terminalMenu.getByRole('menuitem', { name: 'ПЕРЕМЕСТИТЬ В ДРУГУЮ ГРУППУ' })).toBeVisible();
    await expect(terminalMenu.getByRole('menuitem', { name: 'УДАЛИТЬ ТЕРМИНАЛ' }))
      .toHaveClass(/terminal-action-menu-destructive/);
    await page.locator('.tree-hdr').click();
    await expect(terminalMenu).toBeHidden();
    await terminalActionTrigger(page, 'gamma').click();
    await page.keyboard.press('Escape');
    await expect(terminalMenu).toBeHidden();
    await expect(terminalActionTrigger(page, 'gamma')).toBeFocused();

    await chooseGroupAction(page, 'north-route', 'rename-terminal-group');
    await expect(groupDraftDialog(page)).toBeVisible();
    await groupDraftDialog(page).locator('[data-action="cancel-terminal-group-draft"]').click();
    await expect(groupDraftDialog(page)).toBeHidden();
    await expect(groupActionTrigger(page, 'north-route')).toBeFocused();

    const northToggle = groupRow(page, 'north-route').locator('[data-action="toggle-terminal-group"]');
    await expect(northToggle).toHaveAttribute('aria-expanded', 'true');
    await northToggle.focus();
    await page.keyboard.press('Enter');
    await expect(northToggle).toHaveAttribute('aria-expanded', 'false');
    await expect(terminalRow(page, 'gamma')).toBeHidden();

    await terminalRow(page, 'delta').click();
    await expect(northToggle).toHaveAttribute('aria-expanded', 'false');
    await northToggle.focus();
    await page.keyboard.press('Space');
    await expect(northToggle).toHaveAttribute('aria-expanded', 'true');
    await expect(terminalRow(page, 'gamma')).toBeVisible();
    await expect(terminalRow(page, 'delta')).toHaveClass(/editing/);

    await page.goto('about:blank');
  }
});

test('renders every standalone terminal through an ordinary singleton group', async ({ page, request }) => {
  await resetFixture(request, 'singleton');
  const session = await fixtureSession(request);
  expect(session.terminalGroups).toHaveLength(session.terminals.length);
  expect(session.terminalGroups.every(group => group.terminalIds.length === 1)).toBe(true);

  await openOverseer(page);

  const groups = await renderedGroups(page);
  expect(groups).toEqual(expectedGroups(session));
  expect(groups.every(group => group.singleton)).toBe(true);
  await expect(page.locator('.terminal-group[data-singleton="true"]')).toHaveCount(session.terminals.length);
});

test('preserves group and member order across a terminal save and reopen', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));

  await page.locator('#btnAddTerminal').click();
  const dialog = page.getByRole('dialog', { name: 'СОЗДАТЬ ТЕРМИНАЛ' });
  await expect(dialog).toBeVisible();
  await page.locator('#createTerminalName').fill('Резервный терминал');
  await dialog.getByRole('button', { name: 'СОЗДАТЬ ТЕРМИНАЛ' }).click();
  await expect(dialog).toBeHidden();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');

  const saved = await fixtureSession(request);
  const created = saved.terminals.find(terminal => terminal.name === 'Резервный терминал');
  expect(created).toBeTruthy();
  expect(saved.terminalGroups.find(group => group.terminalIds.includes(created.id))).toEqual(
    expect.objectContaining({ terminalIds: [created.id] }),
  );
  expect(saved.terminalGroups.slice(0, initial.terminalGroups.length)).toEqual(initial.terminalGroups);

  await page.reload();
  await page.getByRole('button', { name: 'ОТКРЫТЬ СЕССИЮ' }).click();
  await expect(page.locator('#mainLayout')).toBeVisible();
  expect(await renderedGroups(page)).toEqual(expectedGroups(saved));
});

test('creates a group only after reviewing complete impact and renames it without destructive confirmation', async ({ page, request }) => {
  await resetFixture(request, 'canonical');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  await page.locator('#btnCreateTerminalGroup').click();
  const draft = groupDraftDialog(page);
  await expect(draft).toBeVisible();
  await draft.locator('[name="groupName"]').fill('Северный маршрут');
  await draft.locator('[name="terminalIds"][value="security"]').check();
  await draft.locator('[name="terminalIds"][value="vault"]').check();
  await reviewGroupDraft(page);

  const impact = groupImpactDialog(page);
  await expect(impact).toContainText('СОЗДАНИЕ ГРУППЫ');
  await expect(impact).toContainText('Маршрут хранилища');
  await expect(impact).toContainText('Отдельное хранилище');
  await expect(impact).toContainText('Терминал охраны');
  await expect(impact).toContainText('Терминал хранилища');
  await expect(impact.locator('[data-impact="membership"]')).toContainText('Северный маршрут');
  await expect.poll(() => mutationCallCount(page)).toBe(0);

  await impact.locator('[data-action="cancel-terminal-group-change"]').click();
  await expect(impact).toBeHidden();
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));
  await expect.poll(() => mutationCallCount(page)).toBe(0);

  await page.locator('#btnCreateTerminalGroup').click();
  await draft.locator('[name="groupName"]').fill('Северный маршрут');
  await draft.locator('[name="terminalIds"][value="security"]').check();
  await draft.locator('[name="terminalIds"][value="vault"]').check();
  await reviewGroupDraft(page);
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);

  const created = groupRows(page).filter({ hasText: 'Северный маршрут' });
  await expect(created).toHaveCount(1);
  const createdID = await created.getAttribute('data-group-id');
  expect(createdID).toBeTruthy();
  await expect(created.locator('.term-row')).toHaveCount(2);

  await chooseGroupAction(page, createdID, 'rename-terminal-group');
  await expect(draft).toBeVisible();
  await draft.locator('[name="groupName"]').fill('Северный путь');
  await draft.locator('[data-action="save-terminal-group-rename"]').click();
  await expect(draft).toBeHidden();
  await expect(impact).toBeHidden();
  await expect(groupRow(page, createdID).locator('.terminal-group-name')).toHaveText('Северный путь');
  await expect(groupRow(page, createdID).locator('.term-row')).toHaveCount(2);
  await expect.poll(() => mutationCallCount(page)).toBe(2);
});

test('move and reorder previews are cancellable or closable with zero mutation', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  await chooseTerminalAction(page, 'delta', 'move-terminal');
  const draft = groupDraftDialog(page);
  await expect(draft).toBeVisible();
  await draft.locator('[name="destinationGroupId"]').selectOption('north-route');
  await reviewGroupDraft(page);

  const impact = groupImpactDialog(page);
  await expect(impact).toContainText('ПЕРЕМЕЩЕНИЕ ТЕРМИНАЛА');
  await expect(impact).toContainText('Терминал Дельта');
  await expect(impact).toContainText('Южный маршрут');
  await expect(impact).toContainText('Северный маршрут');
  await page.keyboard.press('Escape');
  await expect(impact).toBeHidden();
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));
  await expect.poll(() => mutationCallCount(page)).toBe(0);

  await chooseTerminalAction(page, 'alpha', 'move-terminal-up');
  await expect(impact).toBeVisible();
  await expect(impact).toContainText('ИЗМЕНЕНИЕ ПОРЯДКА');
  await expect(impact.locator('[data-impact="order-before"]')).toContainText(/Гамма[\s\S]*Альфа/);
  await expect(impact.locator('[data-impact="order-after"]')).toContainText(/Альфа[\s\S]*Гамма/);
  await impact.locator('[data-action="close-terminal-group-change"]').click();
  await expect(impact).toBeHidden();
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));
  await expect.poll(() => mutationCallCount(page)).toBe(0);
});

test('splits one terminal into a collision-safe singleton only after confirmation', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  await chooseTerminalAction(page, 'gamma', 'move-terminal');
  const draft = groupDraftDialog(page);
  await draft.locator('[name="destinationGroupId"]').selectOption({ label: 'НОВАЯ ОДИНОЧНАЯ ГРУППА' });
  await reviewGroupDraft(page);

  const impact = groupImpactDialog(page);
  await expect(impact).toContainText('ОТДЕЛЕНИЕ ТЕРМИНАЛА');
  await expect(impact.locator('[data-impact="source-group"]')).toHaveText('Северный маршрут');
  await expect(impact.locator('[data-impact="destination-group"]')).toHaveText('Терминал Гамма (2)');
  await expect(impact.locator('[data-impact="membership"]')).toContainText('Северный маршрут: Терминал Альфа');
  await expect(impact.locator('[data-impact="membership"]')).toContainText('Терминал Гамма (2): Терминал Гамма');
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));
  await expect.poll(() => mutationCallCount(page)).toBe(0);

  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);

  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.find(group => group.id === 'north-route')?.terminalIds).toEqual(['alpha']);
  expect(saved.terminalGroups.find(group => group.terminalIds.includes('gamma'))).toEqual(
    expect.objectContaining({ name: 'Терминал Гамма (2)', terminalIds: ['gamma'] }),
  );
  expect(saved.terminals).toEqual(initial.terminals);
});

test('moves, reorders, and dissolves groups atomically without losing terminal content', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  const initial = await fixtureSession(request);
  const initialTerminals = structuredClone(initial.terminals);
  await openOverseer(page);

  await chooseTerminalAction(page, 'delta', 'move-terminal');
  await groupDraftDialog(page).locator('[name="destinationGroupId"]').selectOption('north-route');
  await reviewGroupDraft(page);
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  expect((await renderedGroups(page)).find(group => group.id === 'north-route')?.terminalIds)
    .toEqual(['gamma', 'alpha', 'delta']);

  await chooseTerminalAction(page, 'delta', 'move-terminal-up');
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(2);
  expect((await renderedGroups(page)).find(group => group.id === 'north-route')?.terminalIds)
    .toEqual(['gamma', 'delta', 'alpha']);

  await chooseGroupAction(page, 'north-route', 'dissolve-terminal-group');
  const impact = groupImpactDialog(page);
  await expect(impact).toBeVisible();
  await expect(impact).toContainText('РАСФОРМИРОВАНИЕ ГРУППЫ');
  for (const name of ['Терминал Гамма', 'Терминал Дельта', 'Терминал Альфа']) {
    await expect(impact).toContainText(name);
  }
  await expect(impact.locator('[data-impact="groups"]')).toContainText('Северный маршрут');
  for (const resultantGroup of ['Терминал Гамма (2)', 'Терминал Дельта', 'Терминал Альфа']) {
    await expect(impact.locator('[data-impact="groups"]')).toContainText(resultantGroup);
  }
  const membership = impact.locator('[data-impact="membership"]');
  await expect(membership).toContainText('Терминал Гамма (2): Терминал Гамма');
  await expect(membership).toContainText('Терминал Дельта: Терминал Дельта');
  await expect(membership).toContainText('Терминал Альфа: Терминал Альфа');
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(3);
  await expect(groupRow(page, 'north-route')).toHaveCount(0);

  const saved = await fixtureSession(request);
  expect(saved.terminals).toEqual(initialTerminals);
  const resultantNames = new Map([
    ['gamma', 'Терминал Гамма (2)'],
    ['delta', 'Терминал Дельта'],
    ['alpha', 'Терминал Альфа'],
  ]);
  for (const [terminalID, groupName] of resultantNames) {
    const resultant = saved.terminalGroups.find(group => group.terminalIds.includes(terminalID));
    expect(resultant?.terminalIds).toEqual([terminalID]);
    expect(resultant?.name).toBe(groupName);
  }
});

test('rejects a stale proposal, refreshes canonical state, and applies a reviewed retry once', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  await chooseTerminalAction(page, 'delta', 'move-terminal');
  await groupDraftDialog(page).locator('[name="destinationGroupId"]').selectOption('north-route');
  await reviewGroupDraft(page);

  const advanced = await request.post(`${FIXTURE}/advance-revisions`, {
    data: { session: true, coordination: true },
  });
  expect(advanced.ok()).toBe(true);
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect(groupImpactDialog(page)).toBeHidden();
  await expect(page.locator('#terminalGroupError')).toContainText(/изменилось|устарел/i);
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));

  await chooseTerminalAction(page, 'delta', 'move-terminal');
  await groupDraftDialog(page).locator('[name="destinationGroupId"]').selectOption('north-route');
  await reviewGroupDraft(page);
  const confirm = groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]');
  await confirm.evaluate(button => {
    button.click();
    button.click();
  });
  await expect(groupImpactDialog(page)).toBeHidden();
  await expect.poll(() => mutationCallCount(page)).toBe(2);
  expect((await renderedGroups(page)).find(group => group.id === 'north-route')?.terminalIds)
    .toEqual(['gamma', 'alpha', 'delta']);
});

// replaceGroupsAsClaude replaces the groups as Claude's
// replace_terminal_groups does, then delivers the App's attributed
// session-state event and the coordination state that follows it.
async function replaceGroupsAsClaude(page, request, terminalGroups) {
  const { savedRevision } = await fixtureStatus(request);
  const response = await request.post(`${FIXTURE}/agent-replace-groups`, {
    data: { terminalGroups, expectedSessionRevision: savedRevision, label: 'Группы терминалов' },
  });
  expect(response.ok()).toBe(true);
  const replaced = await response.json();
  expect(replaced.result).toMatchObject({ ok: true });
  expect(replaced.event.authoringChange).toMatchObject({ actor: 'agent', label: 'Группы терминалов' });
  await page.evaluate(({ event, coordination }) => {
    window.__desktopFixture.emit('session-state', event);
    window.__desktopFixture.emit('coordination-state', coordination);
  }, { event: replaced.event, coordination: replaced.result.coordinationState });
}

// Feature 043 (FR-020): Claude's group replacement shows in the Overseer at
// once, and the GM's next group edit is based on Claude's groups, so it
// never silently restores the groups the Overseer showed before.
test('a Claude group replacement shows at once and the next Overseer group edit keeps it', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);

  await replaceGroupsAsClaude(page, request, [
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['beta'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma', 'alpha', 'delta'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);

  const claudeGroups = await fixtureSession(request);
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(claudeGroups));
  // A group replacement is no undo step, as the Overseer's own is not:
  // «ОТМЕНИТЬ» restores authored content, which keeps the groups.
  expect(await blockedReason(page.locator('#btnUndo'))).toBe('НЕЧЕГО ОТМЕНЯТЬ');

  // The Overseer adopted the authoring revision Claude's replacement
  // advanced, so its next terminal edit saves instead of coming back stale.
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Резервный терминал');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');
  const created = (await fixtureSession(request)).terminals.find(terminal => terminal.name === 'Резервный терминал');
  expect(created).toBeTruthy();

  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  await expect(page.locator('#terminalGroupError')).toBeHidden();

  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.slice(0, 3)).toEqual([
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma', 'alpha', 'delta'] },
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['beta'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  expect(saved.terminalGroups.slice(3).map(group => group.terminalIds)).toEqual([[created.id]]);
  expect(await renderedGroups(page)).toEqual(expectedGroups(saved));
});

// The groups show at once also while the GM's own save is in flight; that
// save was sent against the older revision, so it is held, not lost.
test('a Claude group replacement during an Overseer save shows at once and keeps the held edit', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));
  await page.locator('#btnAddTerminal').click();
  await page.locator('#createTerminalName').fill('Резервный терминал');
  await page.locator('#btnConfirmCreateTerminal').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');

  await replaceGroupsAsClaude(page, request, [
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['beta'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma', 'alpha', 'delta'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);

  const members = async groupID => (await renderedGroups(page)).find(group => group.id === groupID)?.terminalIds;
  await expect.poll(() => members('north-route')).toEqual(['gamma', 'alpha', 'delta']);
  expect(await members('south-route')).toEqual(['beta']);
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');

  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('SaveAuthoring'));
  await expect(page.locator('#saveStatus')).toHaveText(/СЕССИЯ ИЗМЕНИЛАСЬ ДРУГИМ ДЕЙСТВИЕМ/);
  await page.locator('#btnReapplyEdit').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');

  const saved = await fixtureSession(request);
  expect(saved.terminals.map(terminal => terminal.name)).toContain('Резервный терминал');
  expect(saved.terminalGroups.slice(0, 3)).toEqual([
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['beta'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma', 'alpha', 'delta'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  expect(await renderedGroups(page)).toEqual(expectedGroups(saved));
});

// saveStepAsClaude saves a Claude authoring step as the agent port does and
// returns the App's attributed session-state event without delivering it.
async function saveStepAsClaude(request, label, mutate) {
  const response = await request.get(`${FIXTURE}/open-session`);
  expect(response.ok()).toBe(true);
  const { session, authoringRevision } = await response.json();
  mutate(session);
  const saved = await request.post(`${FIXTURE}/agent-save`, {
    data: { session, expectedAuthoringRevision: authoringRevision, label },
  });
  expect(saved.ok()).toBe(true);
  const { result, event } = await saved.json();
  expect(result).toMatchObject({ ok: true, changed: true });
  expect(event.authoringChange).toMatchObject({ actor: 'agent', label, previousAuthoringRevision: authoringRevision });
  return event;
}

// saveAsClaude saves a Claude authoring step as the agent port does, then
// delivers the App's attributed session-state event.
async function saveAsClaude(page, request, label, mutate) {
  const event = await saveStepAsClaude(request, label, mutate);
  await page.evaluate(stepEvent => window.__desktopFixture.emit('session-state', stepEvent), event);
}

function renameTerminal(terminalID, name) {
  return session => { session.terminals.find(terminal => terminal.id === terminalID).name = name; };
}

async function groupReplacementsAnswered(page) {
  return page.evaluate(() => window.__desktopFixture.answeredCount('ReplaceTerminalGroups'));
}

// FR-018, FR-058: the server applies the GM's group move, Claude's step
// follows it, and the step's event reaches the window before the move's
// result. The window shows both, and the step has its own undo entry.
test('a Claude step whose event overtakes the GM’s group change result shows with its «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await page.evaluate(() => window.__desktopFixture.holdResults('ReplaceTerminalGroups'));

  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect.poll(() => groupReplacementsAnswered(page)).toBe(1);
  await saveAsClaude(page, request, 'Альфа', renameTerminal('alpha', 'Терминал Альфа · CLAUDE'));
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('ReplaceTerminalGroups'));
  await expect(groupImpactDialog(page)).toBeHidden();

  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.map(group => group.id)).toEqual(['north-route', 'south-route', 'epsilon-singleton']);
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(saved));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Альфа');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  // One press removes Claude's step and keeps the GM's move.
  await page.locator('#btnUndo').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');
  const undone = await fixtureSession(request);
  expect(undone.terminals.find(terminal => terminal.id === 'alpha').name).toBe('Терминал Альфа');
  expect(undone.terminalGroups.map(group => group.id)).toEqual(['north-route', 'south-route', 'epsilon-singleton']);
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(undone));
});

// FR-018, FR-058: the server refuses the GM's group move as stale against
// Claude's first step, and Claude's next step reaches the window before that
// refusal. The refusal carries the older canonical session; the window keeps
// the newer step and its «ОТМЕНИТЬ: CLAUDE: …» entry.
test('a refused group change result that arrives after a newer Claude step keeps that step and its «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await expect(groupImpactDialog(page)).toBeVisible();
  await saveAsClaude(page, request, 'Альфа', renameTerminal('alpha', 'Терминал Альфа · CLAUDE'));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Альфа');

  await page.evaluate(() => window.__desktopFixture.holdResults('ReplaceTerminalGroups'));
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect.poll(() => groupReplacementsAnswered(page)).toBe(1);
  await saveAsClaude(page, request, 'Бета', renameTerminal('beta', 'Терминал Бета · CLAUDE'));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Бета');
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('ReplaceTerminalGroups'));
  await expect(page.locator('#terminalGroupError')).toBeVisible();

  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.map(group => group.id)).toEqual(['south-route', 'north-route', 'epsilon-singleton']);
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(saved));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Бета');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  await page.locator('#btnUndo').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');
  const undone = await fixtureSession(request);
  expect(undone.terminals.find(terminal => terminal.id === 'beta').name).toBe('Терминал Бета');
  expect(undone.terminals.find(terminal => terminal.id === 'alpha').name).toBe('Терминал Альфа · CLAUDE');
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(undone));
});

// FR-018, FR-058, US2/AC2: Claude's step lands while the GM reviews a group
// move, so the server refuses the move, and the refusal, which already
// carries the step, reaches the window before the step's event. The step
// still forms its own «ОТМЕНИТЬ: CLAUDE: …» entry.
test('a refused group change result that already carries a Claude step keeps the step’s «ОТМЕНИТЬ: CLAUDE: …» entry', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await expect(groupImpactDialog(page)).toBeVisible();
  const event = await saveStepAsClaude(request, 'Альфа', renameTerminal('alpha', 'Терминал Альфа · CLAUDE'));

  // The refusal installs the step before its event arrives.
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect(page.locator('#terminalGroupError')).toBeVisible();
  await expect(terminalRow(page, 'alpha')).toContainText('Терминал Альфа · CLAUDE');
  await page.evaluate(stepEvent => window.__desktopFixture.emit('session-state', stepEvent), event);

  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Альфа');
  await expect(page.locator('#btnUndo')).not.toHaveAttribute('aria-disabled', 'true');

  // One press removes Claude's step.
  await page.locator('#btnUndo').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');
  const undone = await fixtureSession(request);
  expect(undone.terminals.find(terminal => terminal.id === 'alpha').name).toBe('Терминал Альфа');
  await expect(terminalRow(page, 'alpha')).not.toContainText('CLAUDE');
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(undone));
});

// Edge Case (the GM edits the same item while Claude's edit arrives): Claude
// renames the group the GM is renaming. The GM's first save is refused with
// the reason and keeps the typed name; the next save applies it.
test('a group rename after Claude renamed the same group is refused once as stale and keeps the typed name', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseGroupAction(page, 'north-route', 'rename-terminal-group');
  const draft = groupDraftDialog(page);
  await expect(draft).toBeVisible();
  const name = draft.locator('[name="groupName"]');
  await name.fill('Северный путь');

  const { terminalGroups } = await activeFixtureSession(request);
  await replaceGroupsAsClaude(page, request, terminalGroups.map(group => (group.id === 'north-route'
    ? { ...group, name: 'Северный маршрут · CLAUDE' } : group)));
  await expect(groupRow(page, 'north-route').locator('.terminal-group-name')).toHaveText('Северный маршрут · CLAUDE');

  const save = draft.locator('[data-action="save-terminal-group-rename"]');
  await save.click();
  await expect(draft).toBeVisible();
  await expect(page.locator('#terminalGroupError')).toHaveText('СЕССИЯ ИЗМЕНИЛАСЬ ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА');
  await expect(name).toHaveValue('Северный путь');
  expect(await mutationCallCount(page)).toBe(0);
  expect((await fixtureSession(request)).terminalGroups.find(group => group.id === 'north-route').name)
    .toBe('Северный маршрут · CLAUDE');

  await save.click();
  await expect(draft).toBeHidden();
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  await expect(page.locator('#terminalGroupError')).toBeHidden();
  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.find(group => group.id === 'north-route').name).toBe('Северный путь');
  await expect(groupRow(page, 'north-route').locator('.terminal-group-name')).toHaveText('Северный путь');
});

const STALE_EDIT = 'СЕССИЯ ИЗМЕНИЛАСЬ ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА';
const DELETED_EDIT = 'ЭЛЕМЕНТ УДАЛЁН ДРУГИМ ДЕЙСТВИЕМ — ПРАВКА НЕ ПРИМЕНЕНА';

async function authoringSaves(page) {
  return page.evaluate(() => (__desktopFixture?.calls ?? [])
    .filter(call => call.method === 'SaveAuthoring').map(call => call.args[0]));
}

// T189: the GM opens the group rename dialog and keeps the name while Claude
// renames the group. The refusal shows Claude's name in the field, as the GM
// did not change it, so the next save keeps Claude's rename.
test('a group rename the GM left unchanged shows Claude’s name after the stale refusal and keeps it', async ({ page, request }) => {
  const CLAUDE_NORTH = 'Северный маршрут · CLAUDE';
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseGroupAction(page, 'north-route', 'rename-terminal-group');
  const draft = groupDraftDialog(page);
  await expect(draft).toBeVisible();
  const name = draft.locator('[name="groupName"]');
  await expect(name).toHaveValue('Северный маршрут');

  const { terminalGroups } = await activeFixtureSession(request);
  await replaceGroupsAsClaude(page, request, terminalGroups.map(group => (group.id === 'north-route'
    ? { ...group, name: CLAUDE_NORTH } : group)));
  await expect(groupRow(page, 'north-route').locator('.terminal-group-name')).toHaveText(CLAUDE_NORTH);

  const save = draft.locator('[data-action="save-terminal-group-rename"]');
  await save.click();
  await expect(draft).toBeVisible();
  await expect(page.locator('#terminalGroupError')).toHaveText(STALE_EDIT);
  await expect(name).toHaveValue(CLAUDE_NORTH);
  expect(await mutationCallCount(page)).toBe(0);

  await save.click();
  await expect(draft).toBeHidden();
  await expect(page.locator('#terminalGroupError')).toBeHidden();
  expect((await fixtureSession(request)).terminalGroups.find(group => group.id === 'north-route').name).toBe(CLAUDE_NORTH);
  await expect(groupRow(page, 'north-route').locator('.terminal-group-name')).toHaveText(CLAUDE_NORTH);
});

// Edge Case (T183): Claude dissolves the group the GM is renaming. Every save
// says the group was deleted by another action, keeps the typed name, and
// never sends a replacement.
test('a group rename after Claude dissolved the group says it was deleted and keeps the typed name', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseGroupAction(page, 'north-route', 'rename-terminal-group');
  const draft = groupDraftDialog(page);
  const name = draft.locator('[name="groupName"]');
  await name.fill('Северный путь');

  await replaceGroupsAsClaude(page, request, [
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['delta', 'beta'] },
    { id: 'gamma-post', name: 'Пост Гамма', terminalIds: ['gamma'] },
    { id: 'alpha-post', name: 'Пост Альфа', terminalIds: ['alpha'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  await expect(groupRow(page, 'north-route')).toHaveCount(0);

  const save = draft.locator('[data-action="save-terminal-group-rename"]');
  for (let attempt = 0; attempt < 2; attempt++) {
    await save.click();
    await expect(draft).toBeVisible();
    await expect(page.locator('#terminalGroupError')).toHaveText(DELETED_EDIT);
    await expect(name).toHaveValue('Северный путь');
  }
  expect(await mutationCallCount(page)).toBe(0);
  expect((await fixtureSession(request)).terminalGroups.map(group => group.id)).not.toContain('north-route');
});

function pageErrors(page) {
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  return errors;
}

async function startSingletonSplit(page, terminalID) {
  await chooseTerminalAction(page, terminalID, 'move-terminal');
  const draft = groupDraftDialog(page);
  await expect(draft).toBeVisible();
  await draft.locator('[name="destinationGroupId"]').selectOption({ label: 'НОВАЯ ОДИНОЧНАЯ ГРУППА' });
  return draft;
}

// T190 (Edge Case): the GM splits Гамма out of «Северный маршрут» into a new
// singleton while Claude moves Альфа, the group's other terminal, away. The
// split would leave the group empty, so «ПРОВЕРИТЬ» refuses the draft as
// stale instead of failing, and the draft then offers what the groups allow
// now: Гамма sits alone, so no new singleton is offered.
test('a singleton split whose source group another action left with only that terminal is refused as stale', async ({ page, request }) => {
  const errors = pageErrors(page);
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  const draft = await startSingletonSplit(page, 'gamma');

  await replaceGroupsAsClaude(page, request, [
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['delta', 'beta', 'alpha'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  await expect(groupRow(page, 'north-route').locator('.term-row')).toHaveCount(1);

  const review = draft.locator('[data-action="review-terminal-group-change"]');
  await review.click();
  await expect(draft).toBeVisible();
  await expect(groupImpactDialog(page)).toBeHidden();
  await expect(page.locator('#terminalGroupError')).toHaveText(STALE_EDIT);
  const destination = draft.locator('[name="destinationGroupId"]');
  await expect(destination).toHaveValue('');
  expect(await destination.locator('option').allTextContents())
    .toEqual(['ВЫБЕРИТЕ ГРУППУ', 'Южный маршрут', 'Терминал Гамма']);

  await destination.selectOption('south-route');
  await reviewGroupDraft(page);
  const impact = groupImpactDialog(page);
  await expect(impact).toContainText('ПЕРЕМЕЩЕНИЕ ТЕРМИНАЛА');
  await expect(impact.locator('[data-impact="source-group"]')).toHaveText('Северный маршрут');
  await impact.locator('[data-action="cancel-terminal-group-change"]').click();
  await expect(impact).toBeHidden();
  expect(await mutationCallCount(page)).toBe(0);
  expect(errors).toEqual([]);
});

// T190: Claude moves the terminal the GM is moving to another group. The
// draft's review is refused once as stale, then moves the terminal out of
// the group that holds it now, so the impact names that group.
test('a group move whose terminal another action moved elsewhere is refused once, then moves it from its new group', async ({ page, request }) => {
  const errors = pageErrors(page);
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseTerminalAction(page, 'alpha', 'move-terminal');
  const draft = groupDraftDialog(page);
  const destination = draft.locator('[name="destinationGroupId"]');
  await destination.selectOption('south-route');

  await replaceGroupsAsClaude(page, request, [
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['delta', 'beta'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon', 'alpha'] },
  ]);
  await expect(groupRow(page, 'epsilon-singleton').locator('.term-row')).toHaveCount(2);

  await draft.locator('[data-action="review-terminal-group-change"]').click();
  await expect(draft).toBeVisible();
  await expect(groupImpactDialog(page)).toBeHidden();
  await expect(page.locator('#terminalGroupError')).toHaveText(STALE_EDIT);
  await expect(destination).toHaveValue('south-route');

  await reviewGroupDraft(page);
  const impact = groupImpactDialog(page);
  await expect(impact.locator('[data-impact="source-group"]')).toHaveText('Терминал Гамма');
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  expect((await fixtureSession(request)).terminalGroups).toEqual([
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['delta', 'beta', 'alpha'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  expect(errors).toEqual([]);
});

// T190: Claude dissolves the group the GM splits a terminal out of. Every
// «ПРОВЕРИТЬ» says the group was deleted by another action and sends nothing.
test('a singleton split whose source group another action removed says it was deleted', async ({ page, request }) => {
  const errors = pageErrors(page);
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  const draft = await startSingletonSplit(page, 'gamma');

  await replaceGroupsAsClaude(page, request, [
    { id: 'south-route', name: 'Южный маршрут', terminalIds: ['delta', 'beta'] },
    { id: 'gamma-post', name: 'Пост Гамма', terminalIds: ['gamma'] },
    { id: 'alpha-post', name: 'Пост Альфа', terminalIds: ['alpha'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  await expect(groupRow(page, 'north-route')).toHaveCount(0);

  const review = draft.locator('[data-action="review-terminal-group-change"]');
  for (let attempt = 0; attempt < 2; attempt++) {
    await review.click();
    await expect(draft).toBeVisible();
    await expect(groupImpactDialog(page)).toBeHidden();
    await expect(page.locator('#terminalGroupError')).toHaveText(DELETED_EDIT);
  }
  expect(await mutationCallCount(page)).toBe(0);
  expect(errors).toEqual([]);
});

// T200 (Edge Case): Claude dissolves the group the GM picked to move Альфа
// into. The draft's list follows the groups at once and the GM's choice
// empties; «ПРОВЕРИТЬ» then says once that the destination was deleted by
// another action, and the GM picks again from the fresh list.
test('a group move whose destination another action dissolved says it was deleted once and offers the groups now', async ({ page, request }) => {
  const errors = pageErrors(page);
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseTerminalAction(page, 'alpha', 'move-terminal');
  const draft = groupDraftDialog(page);
  const destination = draft.locator('[name="destinationGroupId"]');
  await destination.selectOption('south-route');

  await replaceGroupsAsClaude(page, request, [
    { id: 'delta-post', name: 'Пост Дельта', terminalIds: ['delta'] },
    { id: 'beta-post', name: 'Пост Бета', terminalIds: ['beta'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma', 'alpha'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  await expect(groupRow(page, 'south-route')).toHaveCount(0);
  await expect(destination).toHaveValue('');
  expect(await destination.locator('option').allTextContents())
    .toEqual(['ВЫБЕРИТЕ ГРУППУ', 'НОВАЯ ОДИНОЧНАЯ ГРУППА', 'Пост Дельта', 'Пост Бета', 'Терминал Гамма']);

  const review = draft.locator('[data-action="review-terminal-group-change"]');
  await review.click();
  await expect(draft).toBeVisible();
  await expect(groupImpactDialog(page)).toBeHidden();
  await expect(page.locator('#terminalGroupError')).toHaveText(DELETED_EDIT);
  // The reason is given once; the empty choice then asks for a destination.
  await review.click();
  await expect(page.locator('#terminalGroupError')).toHaveText('ВЫБЕРИТЕ ГРУППУ НАЗНАЧЕНИЯ');
  expect(await mutationCallCount(page)).toBe(0);

  await destination.selectOption('beta-post');
  await reviewGroupDraft(page);
  await expect(groupImpactDialog(page).locator('[data-impact="destination-group"]')).toHaveText('Пост Бета');
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  expect((await fixtureSession(request)).terminalGroups).toEqual([
    { id: 'delta-post', name: 'Пост Дельта', terminalIds: ['delta'] },
    { id: 'beta-post', name: 'Пост Бета', terminalIds: ['beta', 'alpha'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  expect(errors).toEqual([]);
});

// Edge Case: Claude dissolves the group the GM picked to move Альфа into,
// and the GM picks again from the fresh list before any review. The GM has
// acted on the groups as they are now, so the first «ПРОСМОТРЕТЬ ИЗМЕНЕНИЯ»
// reviews the new pick instead of giving the reason for the old one.
test('a group move whose destination another action dissolved reviews the GM’s new pick at once', async ({ page, request }) => {
  const errors = pageErrors(page);
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseTerminalAction(page, 'alpha', 'move-terminal');
  const draft = groupDraftDialog(page);
  const destination = draft.locator('[name="destinationGroupId"]');
  await destination.selectOption('south-route');

  await replaceGroupsAsClaude(page, request, [
    { id: 'delta-post', name: 'Пост Дельта', terminalIds: ['delta'] },
    { id: 'beta-post', name: 'Пост Бета', terminalIds: ['beta'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma', 'alpha'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  await expect(groupRow(page, 'south-route')).toHaveCount(0);
  await expect(destination).toHaveValue('');

  await destination.selectOption('beta-post');
  await reviewGroupDraft(page);
  await expect(page.locator('#terminalGroupError')).toBeHidden();
  await expect(groupImpactDialog(page).locator('[data-impact="destination-group"]')).toHaveText('Пост Бета');
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  expect((await fixtureSession(request)).terminalGroups).toEqual([
    { id: 'delta-post', name: 'Пост Дельта', terminalIds: ['delta'] },
    { id: 'beta-post', name: 'Пост Бета', terminalIds: ['beta', 'alpha'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  expect(errors).toEqual([]);
});

// T200 (Edge Case): Claude renames the group the GM picked to move Альфа
// into. The draft's list shows the new name with the GM's choice kept, and
// the review moves Альфа into that group.
test('a group move whose destination another action renamed keeps the choice under the new name', async ({ page, request }) => {
  const CLAUDE_SOUTH = 'Южный маршрут · CLAUDE';
  const errors = pageErrors(page);
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseTerminalAction(page, 'alpha', 'move-terminal');
  const draft = groupDraftDialog(page);
  const destination = draft.locator('[name="destinationGroupId"]');
  await destination.selectOption('south-route');

  const { terminalGroups } = await activeFixtureSession(request);
  await replaceGroupsAsClaude(page, request, terminalGroups.map(group => (group.id === 'south-route'
    ? { ...group, name: CLAUDE_SOUTH } : group)));
  await expect(groupRow(page, 'south-route').locator('.terminal-group-name')).toHaveText(CLAUDE_SOUTH);
  await expect(destination).toHaveValue('south-route');
  await expect(destination.locator('option:checked')).toHaveText(CLAUDE_SOUTH);

  await reviewGroupDraft(page);
  await expect(page.locator('#terminalGroupError')).toBeHidden();
  await expect(groupImpactDialog(page).locator('[data-impact="destination-group"]')).toHaveText(CLAUDE_SOUTH);
  await confirmGroupImpact(page);
  await expect.poll(() => mutationCallCount(page)).toBe(1);
  expect((await fixtureSession(request)).terminalGroups).toEqual([
    { id: 'south-route', name: CLAUDE_SOUTH, terminalIds: ['delta', 'beta', 'alpha'] },
    { id: 'north-route', name: 'Северный маршрут', terminalIds: ['gamma'] },
    { id: 'epsilon-singleton', name: 'Терминал Гамма', terminalIds: ['epsilon'] },
  ]);
  expect(errors).toEqual([]);
});

// FR-018 (T173):Claude's step lands while the GM reviews a group move, and
// the refusal, which already carries the step, reaches the window before
// the step's event. The step forms its «ОТМЕНИТЬ: CLAUDE: …» entry, the GM's
// unapplied input on the terminal Claude changed is refused once as stale,
// and the next «ПРИМЕНИТЬ» saves it against Claude's revision.
test('a refused group change that carries a Claude step marks unapplied input on the item Claude changed stale', async ({ page, request }) => {
  const GM_INTRO = 'Вступление Альфы · ПРАВКА СМОТРИТЕЛЯ';
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await terminalRow(page, 'alpha').click();
  const intro = page.locator('#introTextArea');
  await intro.fill(GM_INTRO);
  const status = page.locator('#saveStatus');
  await expect(status).toHaveAttribute('data-unapplied-count', '1');

  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await expect(groupImpactDialog(page)).toBeVisible();
  const event = await saveStepAsClaude(request, 'Альфа', session => {
    session.terminals.find(terminal => terminal.id === 'alpha').introText = 'Вступление Альфы · CLAUDE';
  });
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect(page.locator('#terminalGroupError')).toBeVisible();
  await page.evaluate(stepEvent => window.__desktopFixture.emit('session-state', stepEvent), event);
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Альфа');

  const apply = page.locator('#btnApplySettings');
  await apply.click();
  await expect(status).toContainText(`ОШИБКА СОХРАНЕНИЯ: ${STALE_EDIT}`);
  await expect(intro).toHaveValue(GM_INTRO);
  expect(await authoringSaves(page)).toEqual([]);
  expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'alpha').introText)
    .toBe('Вступление Альфы · CLAUDE');

  await apply.click();
  await expect(status).toHaveAttribute('data-state', 'saved');
  const saves = await authoringSaves(page);
  expect(saves.map(save => save.expectedAuthoringRevision)).toEqual([event.authoringChange.authoringRevision]);
  expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'alpha').introText).toBe(GM_INTRO);
});

const SAVED_INTRO = 'Вступление Альфы · СОХРАНЕНО';
const TYPED_INTRO = 'Вступление Альфы · ВВЕДЕНО ПОСЛЕ';

function introText(session, terminalID) {
  return session.terminals.find(terminal => terminal.id === terminalID).introText;
}

async function fixtureIntro(request, terminalID) {
  return introText(await fixtureSession(request), terminalID);
}

async function savesAnswered(page) {
  return page.evaluate(() => window.__desktopFixture.answeredCount('SaveAuthoring'));
}

// applySettingsDuringGroupReview applies alpha's settings, types more into
// them, and reviews a group move while that save is on its way. Then the
// server applies the save, whose result stays on its way.
async function applySettingsDuringGroupReview(page) {
  await terminalRow(page, 'alpha').click();
  const intro = page.locator('#introTextArea');
  await page.evaluate(() => window.__desktopFixture.holdCalls('SaveAuthoring'));
  await intro.fill(SAVED_INTRO);
  await page.locator('#btnApplySettings').click();
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saving');
  await intro.fill(TYPED_INTRO);
  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await expect(groupImpactDialog(page)).toBeVisible();
  await page.evaluate(() => {
    window.__desktopFixture.holdResults('SaveAuthoring');
    window.__desktopFixture.releaseHeldCalls('SaveAuthoring');
  });
  await expect.poll(() => savesAnswered(page)).toBe(1);
}

// confirmGroupMoveBeforeSaveResult confirms the reviewed move. Whatever group
// change the window sent meanwhile comes back before the save's result does;
// then the save's result goes through, and the move has its answer.
async function confirmGroupMoveBeforeSaveResult(page) {
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  const sent = await mutationCallCount(page);
  await expect.poll(() => groupReplacementsAnswered(page)).toBe(sent);
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('SaveAuthoring'));
  await expect.poll(() => groupReplacementsAnswered(page)).toBe(1);
  await expect(groupImpactDialog(page)).toBeHidden();
}

// FR-018, FR-058, Edge Case (the GM edits the same item): the GM confirms a
// group move reviewed while the GM's own save was on its way, and the server
// applies that save first. The move waits for the save's result, so the
// window never takes its own save for another action's: the input typed
// after the save applies at once, the save keeps its own undo entry, and no
// «CLAUDE» entry appears. Reviewed on the session before the save, the move
// itself is refused as stale.
test('a group change confirmed during the GM’s own save never takes that save for another action’s', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  const original = await fixtureIntro(request, 'alpha');
  await openOverseer(page);
  await applySettingsDuringGroupReview(page);
  await confirmGroupMoveBeforeSaveResult(page);

  const status = page.locator('#saveStatus');
  await expect(page.locator('#terminalGroupError')).toBeVisible();
  expect((await fixtureSession(request)).terminalGroups.map(group => group.id))
    .toEqual(['south-route', 'north-route', 'epsilon-singleton']);
  await expect(status).toHaveAttribute('data-state', 'saved');
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: НАСТРОЙКИ ТЕРМИНАЛА');
  await expect(page.locator('#introTextArea')).toHaveValue(TYPED_INTRO);
  await expect(status).toHaveAttribute('data-unapplied-count', '1');

  // The input typed after the save is no other action's: it applies at once.
  await page.locator('#btnApplySettings').click();
  await expect.poll(() => fixtureIntro(request, 'alpha')).toBe(TYPED_INTRO);
  await expect(status).toHaveAttribute('data-state', 'saved');

  // Each GM save undoes itself, and no Claude entry lies beneath them.
  await page.locator('#btnUndo').click();
  await expect.poll(() => fixtureIntro(request, 'alpha')).toBe(SAVED_INTRO);
  await expect(status).toHaveAttribute('data-state', 'saved');
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: НАСТРОЙКИ ТЕРМИНАЛА');
  await page.locator('#btnUndo').click();
  await expect.poll(() => fixtureIntro(request, 'alpha')).toBe(original);
  await expect(status).toHaveAttribute('data-state', 'saved');
  expect(await blockedReason(page.locator('#btnUndo'))).toBe('НЕЧЕГО ОТМЕНЯТЬ');
});

// FR-018, FR-058, Edge Case: as above, and a Claude step on beta lands
// between the GM's save and the move. The move's refusal brings Claude's
// step before its event. The step keeps its «ОТМЕНИТЬ: CLAUDE: …» entry, and
// only the GM's input on beta, the item Claude changed, is refused once as
// stale.
test('a Claude step between the GM’s save and group change keeps its «ОТМЕНИТЬ: CLAUDE: …» entry and makes only its item’s input stale', async ({ page, request }) => {
  const GM_BETA = 'Вступление Беты · ПРАВКА СМОТРИТЕЛЯ';
  const CLAUDE_BETA = 'Вступление Беты · CLAUDE';
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await terminalRow(page, 'beta').click();
  const intro = page.locator('#introTextArea');
  await intro.fill(GM_BETA);
  await applySettingsDuringGroupReview(page);
  const status = page.locator('#saveStatus');
  await expect(status).toHaveAttribute('data-unapplied-count', '2');
  const event = await saveStepAsClaude(request, 'Бета', session => {
    session.terminals.find(terminal => terminal.id === 'beta').introText = CLAUDE_BETA;
  });
  await confirmGroupMoveBeforeSaveResult(page);
  await expect(page.locator('#terminalGroupError')).toBeVisible();
  await page.evaluate(stepEvent => window.__desktopFixture.emit('session-state', stepEvent), event);
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Бета');

  // Only the GM's own save changed alpha, so the input on it applies at once.
  await page.locator('#btnApplySettings').click();
  await expect.poll(() => fixtureIntro(request, 'alpha')).toBe(TYPED_INTRO);
  await expect(status).toHaveAttribute('data-state', 'saved');

  // Claude changed beta, so the input on it is refused once and kept.
  await terminalRow(page, 'beta').click();
  await expect(intro).toHaveValue(GM_BETA);
  await page.locator('#btnApplySettings').click();
  await expect(status).toContainText(`ОШИБКА СОХРАНЕНИЯ: ${STALE_EDIT}`);
  await expect(intro).toHaveValue(GM_BETA);
  expect(await fixtureIntro(request, 'beta')).toBe(CLAUDE_BETA);
  await page.locator('#btnApplySettings').click();
  await expect.poll(() => fixtureIntro(request, 'beta')).toBe(GM_BETA);
  await expect(status).toHaveAttribute('data-state', 'saved');
});

// Authoring writes go one at a time the other way round too: the GM applies
// an edit while the GM's own group move is on its way, and the server
// applies the move first. The save waits for the move's result and goes
// against the revision it brought, so it is never held as another action's.
test('a save made while the GM’s group change is in flight waits for its result and is not held as another action’s', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await page.evaluate(() => window.__desktopFixture.holdResults('ReplaceTerminalGroups'));
  await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
  await expect.poll(() => groupReplacementsAnswered(page)).toBe(1);
  await page.keyboard.press('Escape');
  await expect(groupImpactDialog(page)).toBeHidden();

  await terminalRow(page, 'alpha').click();
  await page.locator('#introTextArea').fill(SAVED_INTRO);
  await page.locator('#btnApplySettings').click();
  await page.evaluate(() => window.__desktopFixture.releaseHeldResults('ReplaceTerminalGroups'));

  const status = page.locator('#saveStatus');
  await expect.poll(() => fixtureIntro(request, 'alpha')).toBe(SAVED_INTRO);
  await expect(status).toHaveAttribute('data-state', 'saved');
  await expect(page.locator('#terminalGroupError')).toBeHidden();
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: НАСТРОЙКИ ТЕРМИНАЛА');
  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.map(group => group.id)).toEqual(['north-route', 'south-route', 'epsilon-singleton']);
  await expect.poll(() => renderedGroups(page)).toEqual(expectedGroups(saved));
});

// A save queued behind the GM's group change was made on the session before
// that change's result. When a Claude step lands meanwhile, and the change's
// refusal brings it, the save is held for «ПРИМЕНИТЬ СНОВА», never sent over
// the step, whether the step's event arrives while the change is on its way
// or after its refusal.
for (const { when, eventBeforeRefusal } of [
  { when: 'while the change is on its way', eventBeforeRefusal: true },
  { when: 'after its refusal', eventBeforeRefusal: false },
]) {
  test(`a save queued behind a group change is held, not saved over a Claude step whose event arrives ${when}`, async ({ page, request }) => {
    const CLAUDE_BETA = 'Терминал Бета · CLAUDE';
    await resetFixture(request, 'ordered');
    await openOverseer(page);
    await chooseGroupAction(page, 'north-route', 'move-terminal-group-up');
    await expect(groupImpactDialog(page)).toBeVisible();
    const event = await saveStepAsClaude(request, 'Бета', renameTerminal('beta', CLAUDE_BETA));
    const deliverStep = () => page.evaluate(stepEvent => window.__desktopFixture.emit('session-state', stepEvent), event);
    await page.evaluate(() => window.__desktopFixture.holdResults('ReplaceTerminalGroups'));
    await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();
    await expect.poll(() => groupReplacementsAnswered(page)).toBe(1);
    await page.keyboard.press('Escape');
    await expect(groupImpactDialog(page)).toBeHidden();

    await terminalRow(page, 'alpha').click();
    await page.locator('#introTextArea').fill(SAVED_INTRO);
    await page.locator('#btnApplySettings').click();
    if (eventBeforeRefusal) await deliverStep();
    await page.evaluate(() => window.__desktopFixture.releaseHeldResults('ReplaceTerminalGroups'));

    const status = page.locator('#saveStatus');
    await expect(page.locator('#terminalGroupError')).toBeVisible();
    await expect(status).toContainText(`ОШИБКА СОХРАНЕНИЯ: ${STALE_EDIT}`);
    if (!eventBeforeRefusal) await deliverStep();
    await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Бета');
    expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'beta').name).toBe(CLAUDE_BETA);

    await page.locator('#btnReapplyEdit').click();
    await expect.poll(() => fixtureIntro(request, 'alpha')).toBe(SAVED_INTRO);
    await expect(status).toHaveAttribute('data-state', 'saved');
    expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'beta').name).toBe(CLAUDE_BETA);
    await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: НАСТРОЙКИ ТЕРМИНАЛА');
  });
}

function renameInput(page, terminalID) {
  return terminalRow(page, terminalID).locator('input.field-input');
}

async function startTerminalRename(page, terminalID, name) {
  await chooseTerminalAction(page, terminalID, 'rename-terminal');
  const input = renameInput(page, terminalID);
  await expect(input).toBeFocused();
  await input.fill(name);
  return input;
}

// Edge Case (T182): a Claude step re-renders the terminal list while the GM
// renames a terminal inline. The rename keeps its text, focus, and caret,
// and Enter applies it.
test('an inline terminal rename survives a Claude step with its text, focus, and caret', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  const input = await startTerminalRename(page, 'alpha', 'Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');
  await input.evaluate(field => field.setSelectionRange(9, 14));

  await saveAsClaude(page, request, 'Бета', renameTerminal('beta', 'Терминал Бета · CLAUDE'));
  await expect(terminalRow(page, 'beta').locator('.term-row-name')).toHaveText('Терминал Бета · CLAUDE');

  await expect(input).toHaveValue('Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');
  await expect(input).toBeFocused();
  expect(await input.evaluate(field => [field.selectionStart, field.selectionEnd])).toEqual([9, 14]);

  await input.press('Enter');
  await expect(input).toHaveCount(0);
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');
  const session = await fixtureSession(request);
  expect(session.terminals.find(terminal => terminal.id === 'alpha').name).toBe('Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');
  expect(session.terminals.find(terminal => terminal.id === 'beta').name).toBe('Терминал Бета · CLAUDE');
});

// Claude renames the terminal the GM is renaming: the first Enter is refused
// with the reason and keeps the typed name; the next one applies it.
test('an inline terminal rename after Claude renamed the same terminal is refused once as stale and keeps the typed name', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  const input = await startTerminalRename(page, 'alpha', 'Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');

  await saveAsClaude(page, request, 'Альфа', renameTerminal('alpha', 'Терминал Альфа · CLAUDE'));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Альфа');
  await expect(input).toHaveValue('Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');

  await input.press('Enter');
  await expect(page.locator('#saveStatus')).toHaveText(`ОШИБКА СОХРАНЕНИЯ: ${STALE_EDIT}`);
  await expect(input).toHaveValue('Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');
  await expect(input).toBeFocused();
  expect(await authoringSaves(page)).toEqual([]);
  expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'alpha').name)
    .toBe('Терминал Альфа · CLAUDE');

  await input.press('Enter');
  await expect(input).toHaveCount(0);
  await expect(page.locator('#saveStatus')).toHaveAttribute('data-state', 'saved');
  expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'alpha').name)
    .toBe('Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');
  await expect(terminalRow(page, 'alpha').locator('.term-row-name')).toHaveText('Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');
});

// T189: the GM opens the inline rename and types nothing while Claude
// renames the terminal. The refusal shows Claude's name in the input, as
// the GM did not change the name, so the next Enter keeps Claude's rename
// instead of silently restoring the old name.
test('an inline terminal rename the GM left unchanged shows Claude’s name after the stale refusal and keeps it', async ({ page, request }) => {
  const CLAUDE_ALPHA = 'Терминал Альфа · CLAUDE';
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  await chooseTerminalAction(page, 'alpha', 'rename-terminal');
  const input = renameInput(page, 'alpha');
  await expect(input).toBeFocused();
  await expect(input).toHaveValue('Терминал Альфа');

  await saveAsClaude(page, request, 'Альфа', renameTerminal('alpha', CLAUDE_ALPHA));
  await expect(page.locator('#btnUndoReason')).toHaveText('ОТМЕНИТЬ: CLAUDE: Альфа');
  await expect(input).toHaveValue('Терминал Альфа');

  await input.press('Enter');
  await expect(page.locator('#saveStatus')).toHaveText(`ОШИБКА СОХРАНЕНИЯ: ${STALE_EDIT}`);
  await expect(input).toHaveValue(CLAUDE_ALPHA);
  await expect(input).toBeFocused();
  expect(await authoringSaves(page)).toEqual([]);

  await input.press('Enter');
  await expect(input).toHaveCount(0);
  await expect(terminalRow(page, 'alpha').locator('.term-row-name')).toHaveText(CLAUDE_ALPHA);
  expect(await authoringSaves(page)).toEqual([]);
  expect((await fixtureSession(request)).terminals.find(terminal => terminal.id === 'alpha').name).toBe(CLAUDE_ALPHA);
});

// Claude deletes the terminal the GM is renaming: the rename goes with the
// row, the bar says the terminal was deleted, and nothing is saved.
test('an inline terminal rename of a terminal Claude deleted says so and saves nothing', async ({ page, request }) => {
  await resetFixture(request, 'ordered');
  await openOverseer(page);
  const input = await startTerminalRename(page, 'alpha', 'Терминал Альфа · ПРАВКА СМОТРИТЕЛЯ');

  await saveAsClaude(page, request, 'Удаление Альфы', session => {
    session.terminals = session.terminals.filter(terminal => terminal.id !== 'alpha');
    session.terminalGroups = session.terminalGroups.map(group => ({
      ...group, terminalIds: group.terminalIds.filter(id => id !== 'alpha'),
    }));
  });

  await expect(terminalRow(page, 'alpha')).toHaveCount(0);
  await expect(input).toHaveCount(0);
  await expect(page.locator('#saveStatus')).toHaveText(`ОШИБКА СОХРАНЕНИЯ: ${DELETED_EDIT}`);
  expect(await authoringSaves(page)).toEqual([]);
  expect((await fixtureSession(request)).terminals.map(terminal => terminal.id)).not.toContain('alpha');
});

test('rejects dissolving a singleton group without leaving its terminal ungrouped', async ({ page, request }) => {
  await resetFixture(request, 'singleton');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  await chooseGroupAction(page, 'medical-singleton', 'dissolve-terminal-group');
  await expect(page.locator('#terminalGroupError')).toContainText(/одиночн|единственн|singleton/i);
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));
  const saved = await fixtureSession(request);
  expect(saved.terminalGroups.find(group => group.id === 'medical-singleton')?.terminalIds)
    .toEqual(['medical']);
});

test('rejects a group proposal that would split an authored transition', async ({ page, request }) => {
  await resetFixture(request, 'ordered-navigation');
  const initial = await fixtureSession(request);
  await openOverseer(page);

  await page.locator('#btnCreateTerminalGroup').click();
  const draft = groupDraftDialog(page);
  await draft.locator('[name="groupName"]').fill('Разорванный маршрут');
  await draft.locator('[name="terminalIds"][value="gamma"]').check();
  await draft.locator('[name="terminalIds"][value="delta"]').check();
  await reviewGroupDraft(page);
  await groupImpactDialog(page).locator('[data-action="confirm-terminal-group-change"]').click();

  await expect.poll(() => mutationCallCount(page)).toBe(1);
  await expect(groupImpactDialog(page)).toBeVisible();
  await expect(page.locator('#terminalGroupError')).toContainText('go-gamma');
  await expect(page.locator('#terminalGroupError')).toContainText('go-gamma-backup');
  await expect(page.locator('#terminalGroupError')).toContainText('beta');
  await expect(page.locator('#terminalGroupError')).toContainText('gamma');
  await expect(page.locator('#terminalGroupError')).toContainText(/crosses groups/i);
  const actionableError = groupImpactDialog(page).locator('#terminalGroupImpactError');
  await expect(actionableError).toContainText('go-gamma');
  await expect(actionableError).toContainText('go-gamma-backup');
  await expect(actionableError).toContainText('Терминал Бета');
  await expect(actionableError).toContainText('Терминал Гамма');
  await expect(groupImpactDialog(page).locator('[data-action="amend-terminal-group-change"]'))
    .toBeVisible();
  expect(await renderedGroups(page)).toEqual(expectedGroups(initial));
  expect(await fixtureSession(request)).toEqual(initial);
});

test('legacy load keeps content intact, projects singleton groups, and leaves its cross-link dormant', async ({ browser, request }) => {
  await resetFixture(request, 'legacy');
  const persisted = await fixtureSession(request);
  expect(persisted.terminalGroups ?? []).toHaveLength(0);

  const normalized = await activeFixtureSession(request);
  expect(normalized.terminals).toEqual(persisted.terminals);
  expect(normalized.terminalGroups).toHaveLength(normalized.terminals.length);
  expect(normalized.terminalGroups.every(group => group.terminalIds.length === 1)).toBe(true);
  expect(new Set(normalized.terminalGroups.flatMap(group => group.terminalIds)))
    .toEqual(new Set(normalized.terminals.map(terminal => terminal.id)));

  const overseerContext = await browser.newContext();
  const overseer = await overseerContext.newPage();
  await openOverseer(overseer);
  const controller = await openParticipant(browser);
  try {
    expect(await renderedGroups(overseer)).toEqual(expectedGroups(normalized));
    await expect(overseer.locator('.terminal-group[data-singleton="true"]'))
      .toHaveCount(normalized.terminals.length);

    const before = await navigationSnapshot(request);
    expect(before).toMatchObject({
      activeTerminalId: 'legacy-one',
      pendingTerminalNavigation: null,
      activationHistory: ['legacy-one'],
    });
    const oldLink = controller.page.locator('.term-row', { hasText: 'СТАРЫЙ ПЕРЕХОД' });
    await expect(oldLink).toBeVisible();
    await oldLink.click();

    await expect(overseer.getByRole('dialog', { name: 'ПЕРЕХОД МЕЖДУ ТЕРМИНАЛАМИ' })).toBeHidden();
    await expect.poll(async () => (await navigationSnapshot(request)).pendingTerminalNavigation).toBeNull();
    const after = await navigationSnapshot(request);
    expect(after).toMatchObject({
      activeTerminalId: 'legacy-one',
      activationHistory: ['legacy-one'],
    });
    await expect(controller.page.locator('#termList')).toBeVisible();
    await expect(oldLink).toBeVisible();
    expect(await fixtureSession(request)).toEqual(persisted);
  } finally {
    await controller.context.close();
    await overseerContext.close();
  }
});

test('repairs a dormant legacy transition by moving its target into the source singleton', async ({ browser, request }) => {
  await resetFixture(request, 'legacy');
  const normalized = await activeFixtureSession(request);
  const sourceGroup = normalized.terminalGroups.find(group => group.terminalIds.includes('legacy-one'));
  const targetGroup = normalized.terminalGroups.find(group => group.terminalIds.includes('legacy-two'));
  expect(sourceGroup).toBeTruthy();
  expect(targetGroup).toBeTruthy();

  const overseerContext = await browser.newContext();
  const overseer = await overseerContext.newPage();
  await openOverseer(overseer);
  try {
    await chooseTerminalAction(overseer, 'legacy-two', 'move-terminal');
    await groupDraftDialog(overseer).locator('[name="destinationGroupId"]').selectOption(sourceGroup.id);
    await reviewGroupDraft(overseer);

    const impact = groupImpactDialog(overseer);
    await expect(impact.locator('[data-impact="source-group"]')).toHaveText(targetGroup.name);
    await expect(impact.locator('[data-impact="destination-group"]')).toHaveText(sourceGroup.name);
    await expect(impact.locator('[data-impact="membership"]'))
      .toContainText(`${sourceGroup.name}: Старый терминал 1 → Старый терминал 2`);
    await expect(impact.locator('[data-impact="membership"]'))
      .toContainText('Старый терминал 3: Старый терминал 3');
    await expect(impact.locator('[data-impact="groups"]')).toContainText(targetGroup.name);
    await expect(impact.locator('[data-impact="groups"]')).toContainText(sourceGroup.name);

    await confirmGroupImpact(overseer);
    await expect.poll(() => mutationCallCount(overseer)).toBe(1);
    const repaired = await fixtureSession(request);
    expect(repaired.terminalGroups).toEqual([{
      id: sourceGroup.id,
      name: sourceGroup.name,
      terminalIds: ['legacy-one', 'legacy-two'],
    }, normalized.terminalGroups.find(group => group.terminalIds.includes('legacy-three'))]);
    expect(repaired.terminalGroups.some(group => group.id === targetGroup.id)).toBe(false);
    expect(repaired.terminals).toEqual(normalized.terminals);

    await overseer.reload();
    await openOverseer(overseer);
    expect(await renderedGroups(overseer)).toEqual(expectedGroups(repaired));

    const controller = await openParticipant(browser);
    try {
      const repairedLink = controller.page.locator('.term-row', { hasText: 'СТАРЫЙ ПЕРЕХОД' });
      await expect(repairedLink).toBeVisible();
      await repairedLink.click();
      await expectPendingNavigation(controller.page);
      await expect.poll(async () => (await navigationSnapshot(request)).pendingTerminalNavigation)
        .toMatchObject({
          direction: 'forward',
          sourceTerminalId: 'legacy-one',
          targetTerminalId: 'legacy-two',
        });
    } finally {
      await controller.context.close();
    }
  } finally {
    await overseerContext.close();
  }
});

async function runColdStorageRepairJourney({ browser, request }, scenario) {
  await resetFixture(request, scenario);
  const persisted = await fixtureSession(request);
  const normalized = await activeFixtureSession(request);
  const statusBefore = await fixtureStatus(request);
  const serviceGroup = normalized.terminalGroups
    .find(group => group.terminalIds.includes('t-krel-service'));
  const emergencyGroup = normalized.terminalGroups
    .find(group => group.terminalIds.includes('t-krel-emergency'));
  expect(serviceGroup).toBeTruthy();
  expect(emergencyGroup).toBeTruthy();

  const overseerContext = await browser.newContext();
  const overseer = await overseerContext.newPage();
  await openOverseer(overseer);
  try {
    await chooseTerminalAction(overseer, 't-krel-admin', 'move-terminal');
    await groupDraftDialog(overseer).locator('[name="destinationGroupId"]').selectOption(serviceGroup.id);
    await reviewGroupDraft(overseer);
    const partialMembership = await groupImpactDialog(overseer)
      .locator('[data-impact="membership"]').textContent();
    await expect(groupImpactDialog(overseer).locator('[data-impact="membership"]'))
      .toContainText(`${emergencyGroup.name}: K-REL / АВАРИЙНОЕ УПРАВЛЕНИЕ`);
    await groupImpactDialog(overseer).locator('[data-action="confirm-terminal-group-change"]').click();

    await expect.poll(() => mutationCallCount(overseer)).toBe(1);
    await expect(groupImpactDialog(overseer)).toBeVisible();
    const partialCall = await overseer.evaluate(() => __desktopFixture.calls
      .filter(call => call.method === 'ReplaceTerminalGroups').at(-1));
    expect(partialMembership).toBe(candidateMembership(partialCall.args[0].terminalGroups, normalized.terminals));
    expect(partialCall.args[0]).toMatchObject({
      expectedSessionRevision: statusBefore.savedRevision,
      expectedCoordinationRevision: statusBefore.coordinationState.revision,
    });
    expect(partialCall.args[0].terminalGroups).toEqual([
      { ...serviceGroup, terminalIds: ['t-krel-service', 't-krel-admin'] },
      emergencyGroup,
    ]);
    const actionableError = groupImpactDialog(overseer).locator('#terminalGroupImpactError');
    await expect(actionableError).toContainText('adm-emergency');
    await expect(actionableError).not.toContainText('svc-access-admin');
    await expect(actionableError).toContainText('K-REL / АДМИНИСТРАТОР');
    await expect(actionableError).toContainText('K-REL / АВАРИЙНОЕ УПРАВЛЕНИЕ');
    await expect(actionableError).toContainText(serviceGroup.name);
    await expect(actionableError).toContainText(emergencyGroup.name);
    expect(await fixtureStatus(request)).toEqual(statusBefore);
    expect(await fixtureSession(request)).toEqual(persisted);

    await groupImpactDialog(overseer)
      .locator('[data-action="amend-terminal-group-change"]').click();
    const draft = groupDraftDialog(overseer);
    await expect(draft).toBeVisible();
    await expect(draft.locator('[name="groupName"]')).toHaveValue(serviceGroup.name);
    for (const terminalID of ['t-krel-service', 't-krel-admin', 't-krel-emergency']) {
      await expect(draft.locator(`[name="terminalIds"][value="${terminalID}"]`)).toBeChecked();
    }
    await reviewGroupDraft(overseer);
    const completeMembership = await groupImpactDialog(overseer)
      .locator('[data-impact="membership"]').textContent();
    await expect(groupImpactDialog(overseer).locator('[data-impact="membership"]'))
      .toContainText(`${serviceGroup.name}: K-REL / СЕРВИСНЫЙ КОНТУР → K-REL / АДМИНИСТРАТОР → K-REL / АВАРИЙНОЕ УПРАВЛЕНИЕ`);
    await confirmGroupImpact(overseer);

    await expect.poll(() => mutationCallCount(overseer)).toBe(2);
    const completeCall = await overseer.evaluate(() => __desktopFixture.calls
      .filter(call => call.method === 'ReplaceTerminalGroups').at(-1));
    expect(completeMembership).toBe(candidateMembership(completeCall.args[0].terminalGroups, normalized.terminals));
    expect(completeCall.args[0]).toMatchObject({
      expectedSessionRevision: statusBefore.savedRevision,
      expectedCoordinationRevision: statusBefore.coordinationState.revision,
    });
    expect(completeCall.args[0].terminalGroups).toEqual([{
      ...serviceGroup,
      terminalIds: ['t-krel-service', 't-krel-admin', 't-krel-emergency'],
    }]);
    const statusAfter = await fixtureStatus(request);
    expect(statusAfter.savedRevision).toBe(statusBefore.savedRevision + 1);
    expect(statusAfter.coordinationState.revision)
      .toBe(statusBefore.coordinationState.revision + 1);
    const repaired = await fixtureSession(request);
    expect(repaired.terminalGroups).toHaveLength(1);
    expect(repaired.terminalGroups[0]).toEqual({
      ...serviceGroup,
      terminalIds: ['t-krel-service', 't-krel-admin', 't-krel-emergency'],
    });
    expect(repaired.terminals).toEqual(normalized.terminals);

    await overseer.reload();
    await openOverseer(overseer);
    expect(await renderedGroups(overseer)).toEqual(expectedGroups(repaired));

    const controller = await openParticipant(browser);
    try {
      await controller.page.locator('.term-row', { hasText: 'ВХОД АДМИНИСТРАТОРА' }).click();
      await expectPendingNavigation(controller.page);
      await expect.poll(async () => (await navigationSnapshot(request)).pendingTerminalNavigation)
        .toMatchObject({
          sourceTerminalId: 't-krel-service',
          targetTerminalId: 't-krel-admin',
        });
      const firstPending = (await navigationSnapshot(request)).pendingTerminalNavigation;
      const approved = await request.post(`${FIXTURE}/resolve-navigation`, {
        data: { requestId: firstPending.requestId, decision: 'approve' },
      });
      expect(approved.ok()).toBe(true);
      await expect.poll(async () => (await navigationSnapshot(request)).activeTerminalId)
        .toBe('t-krel-admin');

      const emergencyLink = controller.page.locator('.term-row', { hasText: 'АВАРИЙНОЕ УПРАВЛЕНИЕ' });
      await expect(emergencyLink).toBeVisible();
      await emergencyLink.click();
      await expectPendingNavigation(controller.page);
      await expect.poll(async () => (await navigationSnapshot(request)).pendingTerminalNavigation)
        .toMatchObject({
          sourceTerminalId: 't-krel-admin',
          targetTerminalId: 't-krel-emergency',
        });
    } finally {
      await controller.context.close();
    }
  } finally {
    await overseerContext.close();
  }
}

test('classifies partial multi-link repair and accepts the complete cold-storage fixture group', async ({ browser, request }) => {
  await runColdStorageRepairJourney({ browser, request }, 'legacy-multi-link');
});

test('classifies and repairs the exact authored cold-storage document', async ({ browser, request }) => {
  await runColdStorageRepairJourney({ browser, request }, 'legacy-multi-link-authored');
});

test('ordinary command keeps its approval and reconnect behavior without changing the grouped route', async ({ browser, request }) => {
  await resetFixture(request, 'ordered-navigation');
  const overseerContext = await browser.newContext();
  const overseer = await overseerContext.newPage();
  await openOverseer(overseer);
  const controller = await openParticipant(browser);
  let observer = await openParticipant(browser);
  try {
    const before = await navigationSnapshot(request);
    expect(before).toMatchObject({
      activeTerminalId: 'gamma',
      pendingCommandExecution: null,
      pendingTerminalNavigation: null,
      activationHistory: ['gamma'],
    });
    // The summary names the live terminal, never its ID.
    await expect(overseer.locator('#broadcastSummary')).toHaveText('ТРАНСЛЯЦИЯ АКТИВНА · ТЕРМИНАЛ: Терминал Гамма');

    await controller.page.locator('.term-row', { hasText: 'ПРОВЕРИТЬ СВЯЗЬ' }).click();
    await Promise.all([controller, observer].map(participant => expectPendingNavigation(participant.page)));
    await expect.poll(async () => (await navigationSnapshot(request)).pendingCommandExecution)
      .toMatchObject({ terminalId: 'gamma', commandName: 'ПРОВЕРИТЬ СВЯЗЬ' });
    await expect(overseer.getByRole('dialog', { name: 'ПЕРЕХОД МЕЖДУ ТЕРМИНАЛАМИ' })).toBeHidden();

    const retainedToken = await observer.page.evaluate(tokenKey => localStorage.getItem(tokenKey), PLAYER_TOKEN_KEY);
    await observer.context.close();
    observer = await openParticipant(browser, retainedToken);
    await expect(observer.page.locator('#roleBadge')).toContainText('НАБЛЮДАТЕЛЬ');
    await expectPendingNavigation(observer.page);

    const dialog = overseer.getByRole('dialog', { name: 'ПОДТВЕРЖДЕНИЕ КОМАНДЫ' });
    await expect(dialog).toContainText('РЕЖИМ: ОБЫЧНАЯ');
    await expect(dialog).toContainText('КОМАНДА: ПРОВЕРИТЬ СВЯЗЬ');
    await dialog.getByRole('button', { name: 'ОДОБРИТЬ' }).click();
	await expect(dialog).toBeHidden();
	await Promise.all([controller, observer].map(participant =>
	  expect(participant.page.locator('#entryBody')).toContainText('СВЯЗЬ СТАБИЛЬНА', { timeout: 2000 })));

    const approved = await navigationSnapshot(request);
    expect(approved).toMatchObject({
      activeTerminalId: 'gamma',
      pendingCommandExecution: null,
      pendingTerminalNavigation: null,
      activationHistory: ['gamma'],
    });
    await controller.page.keyboard.press('Backspace');
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА',
      returnTarget: 'Терминал Бета',
    });
  } finally {
    await controller.context.close();
    await observer.context.close();
    await overseerContext.close();
  }
});

test('ordered middle start completes C to B to A to B to C to D once across reconnect', async ({ browser, request }) => {
  await resetFixture(request, 'ordered-navigation');
  const overseerContext = await browser.newContext();
  const overseer = await overseerContext.newPage();
  await openOverseer(overseer);
  const controller = await openParticipant(browser);
  let observer = await openParticipant(browser);

  const terminals = {
    alpha: { id: 'alpha', name: 'Терминал Альфа' },
    beta: { id: 'beta', name: 'Терминал Бета' },
    gamma: { id: 'gamma', name: 'Терминал Гамма' },
    delta: { id: 'delta', name: 'Терминал Дельта' },
  };
  let history = ['gamma'];

  try {
    await expect(controller.page.locator('#roleBadge')).toContainText('АКТИВЕН');
    await expect(observer.page.locator('#roleBadge')).toContainText('НАБЛЮДАТЕЛЬ');
    expect(await navigationSnapshot(request)).toMatchObject({
      activeTerminalId: 'gamma',
      pendingTerminalNavigation: null,
      activationHistory: history,
    });
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА',
      returnTarget: terminals.beta.name,
    });

    history = await approveJourneyStep({
      overseer,
      participants: [controller, observer],
      request,
      action: controller.page.getByRole('button', { name: `НАЗАД В ${terminals.beta.name}` }),
      direction: 'return',
      source: terminals.gamma,
      target: terminals.beta,
      history,
    });
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ ГАММА',
      returnTarget: terminals.alpha.name,
    });

    history = await approveJourneyStep({
      overseer,
      participants: [controller, observer],
      request,
      action: controller.page.getByRole('button', { name: `НАЗАД В ${terminals.alpha.name}` }),
      direction: 'return',
      source: terminals.beta,
      target: terminals.alpha,
      history,
    });
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ БЕТА',
    });

    history = await approveJourneyStep({
      overseer,
      participants: [controller, observer],
      request,
      action: controller.page.locator('.term-row', { hasText: 'ПЕРЕЙТИ В ТЕРМИНАЛ БЕТА' }),
      direction: 'forward',
      source: terminals.alpha,
      target: terminals.beta,
      history,
    });
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ ГАММА',
      returnTarget: terminals.alpha.name,
    });

    history = await approveJourneyStep({
      overseer,
      participants: [controller, observer],
      request,
      action: controller.page.locator('.term-row', { hasText: 'ПЕРЕЙТИ В ТЕРМИНАЛ ГАММА' }),
      direction: 'forward',
      source: terminals.beta,
      target: terminals.gamma,
      history,
    });
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА',
      returnTarget: terminals.beta.name,
    });

    const retainedToken = await observer.page.evaluate(tokenKey => localStorage.getItem(tokenKey), PLAYER_TOKEN_KEY);
    await observer.context.close();
    observer = await openParticipant(browser, retainedToken);
    await expect(observer.page.locator('#roleBadge')).toContainText('НАБЛЮДАТЕЛЬ');
    await expectJourneySurface([controller, observer], {
      forwardCommand: 'ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА',
      returnTarget: terminals.beta.name,
    });
    expect(await navigationSnapshot(request)).toMatchObject({
      activeTerminalId: 'gamma',
      pendingTerminalNavigation: null,
      activationHistory: history,
    });

    history = await approveJourneyStep({
      overseer,
      participants: [controller, observer],
      request,
      action: controller.page.locator('.term-row', { hasText: 'ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА' }),
      direction: 'forward',
      source: terminals.gamma,
      target: terminals.delta,
      history,
    });
    await expectJourneySurface([controller, observer], { returnTarget: terminals.gamma.name });

    expect(history).toEqual(['gamma', 'beta', 'alpha', 'beta', 'gamma', 'delta']);
    await expect.poll(() => overseer.evaluate(() => (__desktopFixture?.calls ?? [])
      .filter(call => call.method === 'ResolveTerminalNavigation' && call.args?.[0]?.decision === 'approve')
      .length)).toBe(5);
  } finally {
    await controller.context.close();
    await observer.context.close();
    await overseerContext.close();
  }
});

test('cross-group direct Overseer activation clears the player-created return route', async ({ browser, request }) => {
  await resetFixture(request, 'ordered-navigation');
  const overseerContext = await browser.newContext();
  const overseer = await overseerContext.newPage();
  await openOverseer(overseer);
  const controller = await openParticipant(browser);
  const gamma = { id: 'gamma', name: 'Терминал Гамма' };
  const delta = { id: 'delta', name: 'Терминал Дельта' };

  try {
    let history = ['gamma'];
    history = await approveJourneyStep({
      overseer,
      participants: [controller],
      request,
      action: controller.page.locator('.term-row', { hasText: 'ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА' }),
      direction: 'forward',
      source: gamma,
      target: delta,
      history,
    });
    await expectJourneySurface([controller], { returnTarget: gamma.name });

    await terminalRow(overseer, 'epsilon').locator('.term-row-name').click();
    await expect(overseer.locator('#btnMakeLive')).toBeVisible();
    await overseer.locator('#btnMakeLive').click();

    await expect.poll(async () => (await navigationSnapshot(request)).activeTerminalId).toBe('epsilon');
    await expectJourneySurface([controller], {});
    const activated = await navigationSnapshot(request);
    expect(activated).toMatchObject({
      activeTerminalId: 'epsilon',
      pendingTerminalNavigation: null,
      activationHistory: [...history, 'epsilon'],
    });
  } finally {
    await controller.context.close();
    await overseerContext.close();
  }
});
