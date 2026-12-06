import { expect, test } from '@playwright/test';

import { FIXTURE, demoSession, openOverseer, resetFixture, seedSession } from './helpers/overseer-forms.mjs';

// User Story 7 of feature 043: «ПРОВЕРИТЬ СЕССИЮ» shows the report of the
// session check Claude's check_session runs
// (specs/043-overseer-mcp-server/contracts/desktop-bridge.md, Overseer UI
// contract). The fixture checks its canonical session with the demo roster
// loaded.

const BLOCKED_TERMINAL = 'Терминал смотрителя — Убежище 76';

// seedJ6 is quickstart J6 step 2 on the demo copy: a fault that blocks the
// commands of the overseer's terminal and that nothing clears.
async function seedJ6(request) {
  await resetFixture(request);
  const session = await demoSession();
  session.facility.conditions.push({
    id: 'console-locked',
    name: 'Пульт заблокирован',
    category: 'authorization-corrupted',
    terminal: { terminalId: 't_demo1' },
    initialActive: false,
    currentActive: false,
    effects: [{ capabilityBlock: { capability: 'execute-command' } }],
  });
  return seedSession(request, session);
}

async function fixtureStatus(request) {
  const response = await request.get(`${FIXTURE}/status`);
  expect(response.ok()).toBe(true);
  return response.json();
}

async function checkSession(page) {
  await page.getByRole('button', { name: 'ПРОВЕРИТЬ СЕССИЮ', exact: true }).click();
  await expect(page.locator('#sessionCheckReport')).toBeVisible();
  await expect(page.locator('#sessionCheckReport')).not.toHaveAttribute('aria-busy', 'true');
}

test('«ПРОВЕРИТЬ СЕССИЮ» shows the checked revision, problems before notes, and Russian kinds with items', async ({ page, request }) => {
  await seedJ6(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  const { sessionRevision } = await fixtureStatus(request);

  await checkSession(page);

  const report = page.locator('#sessionCheckReport');
  await expect(page.locator('#sessionCheckRevision')).toHaveText(`ПРОВЕРЕНА РЕВИЗИЯ СЕССИИ ${sessionRevision}`);
  const problems = page.locator('#sessionCheckProblems .session-check-finding');
  await expect(problems).toHaveCount(1);
  const problem = problems.first();
  await expect(problem).toHaveAttribute('data-kind', 'unrecoverable-block');
  await expect(problem.locator('.session-check-kind')).toHaveText('БЛОКИРОВКА БЕЗ ВОССТАНОВЛЕНИЯ');
  await expect(problem.locator('.session-check-message')).toContainText('Пульт заблокирован');
  await expect(problem.locator('.session-check-item')).toHaveText(`Неисправность «Пульт заблокирован» · терминал «${BLOCKED_TERMINAL}»`);
  const notes = page.locator('#sessionCheckNotes .session-check-finding');
  await expect(notes).toHaveCount(15);
  await expect(notes.first().locator('.session-check-kind')).toHaveText('НЕДОСТИЖИМОЕ СОСТОЯНИЕ');
  await expect(notes.nth(1).locator('.session-check-kind')).toHaveText('НЕИСПОЛЬЗУЕМЫЙ ПЕРЕХОД');
  await expect(page.locator('#sessionCheckSummary')).toHaveText('ПРОБЛЕМ: 1 · ЗАМЕТОК: 15');
  const order = await report.evaluate(element => [...element.querySelectorAll('.session-check-finding')]
    .map(finding => finding.dataset.severity));
  expect(order.indexOf('note')).toBeGreaterThan(order.lastIndexOf('problem'));

  // The item opens the fault in its editor.
  await problem.locator('.session-check-item').click();
  await expect(page.locator('#facilityConditionDialog')).toBeVisible();
  await expect(page.locator('#facilityConditionName')).toHaveValue('Пульт заблокирован');
});

test('the next check replaces the report', async ({ page, request }) => {
  await seedJ6(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await checkSession(page);
  await expect(page.locator('#sessionCheckProblems .session-check-finding')).toHaveCount(1);

  // The fault is removed outside the window, as Claude would remove it.
  const session = await demoSession();
  const { sessionRevision } = await seedSession(request, session);
  await checkSession(page);

  await expect(page.locator('#sessionCheckRevision')).toHaveText(`ПРОВЕРЕНА РЕВИЗИЯ СЕССИИ ${sessionRevision}`);
  await expect(page.locator('#sessionCheckProblems .session-check-finding')).toHaveCount(0);
  await expect(page.locator('#sessionCheckSummary')).toHaveText('ПРОБЛЕМ НЕТ · ЗАМЕТОК: 15');
});

test('the report clears when another session opens, and a check still running is dropped', async ({ page, request }) => {
  await seedJ6(request);
  await openOverseer(page, 'ТЕРМИНАЛЫ');
  await checkSession(page);

  const response = await request.post(`${FIXTURE}/agent-open`, {
    data: {
      filePath: '/Campaigns/vault-12.json',
      session: {
        version: 1,
        name: 'Убежище 12',
        terminals: [{
          id: 't_v12', name: 'Терминал Убежища 12', hackLevel: 0, introText: '',
          root: { id: 'root', type: 'folder', name: 'ROOT', children: [] },
        }],
      },
    },
  });
  expect(response.ok()).toBe(true);
  const opened = await response.json();
  await page.evaluate(() => window.__desktopFixture.holdCalls('CheckSession'));
  await page.getByRole('button', { name: 'ПРОВЕРИТЬ СЕССИЮ', exact: true }).click();
  await page.evaluate(event => window.__desktopFixture.emit('session-state', event), opened);

  await expect(page.locator('#sessionCheckReport')).toBeHidden();
  await page.evaluate(() => window.__desktopFixture.releaseHeldCalls('CheckSession'));
  await expect.poll(() => page.evaluate(() => window.__desktopFixture.inFlightCount('CheckSession'))).toBe(0);
  await expect(page.locator('#sessionCheckReport')).toBeHidden();
  await expect(page.locator('#sessionCheckProblems .session-check-finding')).toHaveCount(0);
});
