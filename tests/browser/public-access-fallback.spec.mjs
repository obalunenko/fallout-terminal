import { expect, test } from '@playwright/test';
import { allowOnlyPresentationUplinkWebSocket } from './helpers/player-websocket-guard.mjs';
import {
  installMovementCueDiagnostics,
  movementCueDiagnostics,
  resetMovementCueDiagnostics,
} from './helpers/movement-cue-diagnostics.mjs';

const PLAYER_SERVICE = '/fallout.terminal.player.v1.PlayerService/';

async function installLocalDiagnostics(context) {
  await allowOnlyPresentationUplinkWebSocket(context, '__fallbackLegacySockets');
  await context.addInitScript(() => {
    window.__fallbackAudioPlays = 0;
    HTMLMediaElement.prototype.play = () => {
      window.__fallbackAudioPlays += 1;
      return Promise.resolve();
    };
  });
}

test.beforeEach(async ({ request }) => {
  const response = await request.post('/__fixture/reset');
  expect(response.status()).toBe(204);
});

test('direct LAN HTTP streams presentation over the uplink WebSocket', async ({ browser }) => {
  const direct = await browser.newPage();
  const uplinkSockets = [];
  const unaryPresentations = [];
  direct.on('websocket', socket => uplinkSockets.push(socket));
  direct.on('request', observed => {
    if (observed.url().endsWith(`${PLAYER_SERVICE}SetPresentation`)) unaryPresentations.push(observed.url());
  });
  await direct.goto('/');
  await expect(direct.locator('#connOverlay')).toBeHidden();
  await direct.locator('#characterOptions button:not([disabled])').first().click();
  await expect(direct.locator('#termList')).toBeVisible();
  await expect.poll(() => uplinkSockets.length).toBe(1);
  expect(uplinkSockets[0].url()).toMatch(/^ws:\/\/[^/]+\/fallout\.terminal\.player\.v1\.PlayerService\/PresentationUplink$/);
  // The client streams presentation only once the uplink reported ready.
  const target = direct.locator('.term-row').nth(1);
  await target.hover();
  await expect(target).toHaveClass(/sel/);
  // An intent the server never answered over the stream would go out as
  // unary after the client's 1.5 s result timeout.
  await direct.waitForTimeout(2_000);
  expect(unaryPresentations).toHaveLength(0);
  await direct.close();
});

test('refused uplink handshakes fall back to unary and back off between retries', async ({ browser, request }) => {
  const edgeStatus = await request.get('/__fixture/edge/status');
  const protectedOrigin = (await edgeStatus.json()).publicUrl;
  const context = await browser.newContext({
    httpCredentials: { username: 'players', password: 'password-long-enough' },
    ignoreHTTPSErrors: true,
  });
  await context.addInitScript(() => { window.__falloutTerminalUplinkRetryBaseMs = 500; });
  const page = await context.newPage();
  const uplinkAttempts = [];
  let unaryPresentations = 0;
  await page.routeWebSocket(`**${PLAYER_SERVICE}PresentationUplink`, socket => {
    uplinkAttempts.push(Date.now());
    socket.close();
  });
  page.on('request', observed => {
    if (observed.url().endsWith(`${PLAYER_SERVICE}SetPresentation`)) unaryPresentations += 1;
  });
  await page.goto(protectedOrigin + '/');
  await expect(page.locator('#connOverlay')).toBeHidden();
  await expect.poll(() => uplinkAttempts.length, { timeout: 5_000 }).toBeGreaterThanOrEqual(3);
  const [first, second, third] = uplinkAttempts;
  expect(third - second, JSON.stringify(uplinkAttempts)).toBeGreaterThan((second - first) * 1.5);

  await page.locator('#characterOptions button:not([disabled])').first().click();
  await expect(page.locator('#termList')).toBeVisible();
  await page.locator('.term-row').nth(1).hover();
  await expect.poll(() => unaryPresentations).toBe(1);
  await expect(page.locator('.term-row').nth(1)).toHaveClass(/sel/);
  await context.close();
});

test('a subscription reconnect waits out the uplink backoff', async ({ browser, request }) => {
  const context = await browser.newContext();
  await context.addInitScript(() => { window.__falloutTerminalUplinkRetryBaseMs = 6000; });
  const page = await context.newPage();
  const uplinkAttempts = [];
  await page.routeWebSocket(`**${PLAYER_SERVICE}PresentationUplink`, socket => {
    uplinkAttempts.push(Date.now());
    socket.close();
  });
  await page.goto('/');
  await expect(page.locator('#connOverlay')).toBeHidden();
  await expect.poll(() => uplinkAttempts.length).toBe(1);

  // The subscription comes back after 3 s, inside the 6 s backoff.
  expect((await request.post('/__fixture/local/disconnect')).status()).toBe(204);
  await expect(page.locator('#connOverlay')).toBeVisible();
  await expect(page.locator('#connOverlay')).toBeHidden({ timeout: 10_000 });
  await expect.poll(() => uplinkAttempts.length, { timeout: 10_000 }).toBe(2);
  expect(uplinkAttempts[1] - uplinkAttempts[0], JSON.stringify(uplinkAttempts)).toBeGreaterThanOrEqual(5_500);
  await context.close();
});

test('an uplink that reached ready resets the backoff', async ({ browser }) => {
  const context = await browser.newContext();
  await context.addInitScript(() => {
    window.__falloutTerminalUplinkRetryBaseMs = 300;
    window.__uplinkFailures = 0;
    window.__falloutTerminalPresentationObserver = event => {
      if (event.stage === 'uplink-failed') window.__uplinkFailures += 1;
    };
  });
  const page = await context.newPage();
  const uplinkAttempts = [];
  let readyUplink = null;
  await page.routeWebSocket(`**${PLAYER_SERVICE}PresentationUplink`, socket => {
    uplinkAttempts.push(Date.now());
    if (uplinkAttempts.length === 4) {
      socket.connectToServer();
      readyUplink = socket;
    } else {
      socket.close();
    }
  });
  await page.goto('/');
  await expect.poll(() => uplinkAttempts.length, { timeout: 5_000 }).toBe(4);
  // The 2 s readiness probe fails an uplink that never reaches ready.
  await page.waitForTimeout(2_500);
  expect(await page.evaluate(() => window.__uplinkFailures)).toBe(3);

  // Three refusals grew the delay to 2.4 s; ready must reset it to 300 ms.
  const closedAt = Date.now();
  readyUplink.close();
  await expect.poll(() => uplinkAttempts.length, { timeout: 5_000 }).toBe(5);
  expect(uplinkAttempts[4] - closedAt, JSON.stringify(uplinkAttempts)).toBeLessThan(1_200);
  await context.close();
});

test('stream cancellation preserves the surviving cue and later fresh-generation cues', async ({ browser, request }) => {
  const edgeStatus = await request.get('/__fixture/edge/status');
  const protectedOrigin = (await edgeStatus.json()).publicUrl;
  const context = await browser.newContext({
    httpCredentials: { username: 'players', password: 'password-long-enough' },
    ignoreHTTPSErrors: true,
  });
  await installMovementCueDiagnostics(context);
  const page = await context.newPage();
  let uplinkRequests = 0;
  let unaryPresentations = 0;
  page.on('websocket', socket => {
    if (socket.url().endsWith(`${PLAYER_SERVICE}PresentationUplink`)) uplinkRequests += 1;
  });
  page.on('request', observed => {
    if (observed.url().endsWith(`${PLAYER_SERVICE}SetPresentation`)) unaryPresentations += 1;
  });
  await page.goto(protectedOrigin + '/');
  await expect(page.locator('#connOverlay')).toBeHidden();
  await page.locator('#characterOptions button:not([disabled])').first().click();
  await expect(page.locator('#termList')).toBeVisible();
  expect((await request.post('/__fixture/local/crt/content')).status()).toBe(204);
  await expect(page.locator('.term-row')).toHaveCount(25);
  await expect.poll(() => uplinkRequests).toBeGreaterThanOrEqual(1);
  await page.waitForTimeout(250);

  await resetMovementCueDiagnostics(page);
  expect((await request.post('/__fixture/edge/presentation-gate/arm')).status()).toBe(204);
  const rows = page.locator('.term-row');
  const unselectedRows = page.locator('.term-row:not(.sel)');
  await expect.poll(() => unselectedRows.count()).toBeGreaterThanOrEqual(3);
  await unselectedRows.nth(0).hover();
  await expect.poll(async () => (await request.get('/__fixture/edge/presentation-gate/blocked')).status()).toBe(204);
  const fallbackTarget = unselectedRows.nth(1);
  const fallbackText = (await fallbackTarget.textContent()).trim();
  await fallbackTarget.hover();
  expect((await request.post('/__fixture/edge/presentation-gate/cancel-uplinks')).status()).toBe(204);
  await expect(page.locator('.term-row.sel')).toHaveText(fallbackText);
  await expect.poll(() => unaryPresentations).toBeGreaterThanOrEqual(1);
  await expect.poll(async () => (await movementCueDiagnostics(page)).urls
    .filter(url => url.includes('/sounds/menu-focus/')).length).toBe(1);

  await expect.poll(() => uplinkRequests, { timeout: 5_000 }).toBeGreaterThanOrEqual(2);
  await page.waitForTimeout(250);
  const unaryBeforeRecovery = unaryPresentations;
  await resetMovementCueDiagnostics(page);
  const recoveredTarget = page.locator('.term-row:not(.sel)').nth(0);
  const recoveredText = (await recoveredTarget.textContent()).trim();
  await recoveredTarget.hover();
  await expect(page.locator('.term-row.sel')).toHaveText(recoveredText);
  await expect.poll(async () => (await movementCueDiagnostics(page)).urls
    .filter(url => url.includes('/sounds/menu-focus/')).length).toBe(1);
  expect(unaryPresentations).toBe(unaryBeforeRecovery);

  expect((await request.post('/__fixture/edge/hacking')).status()).toBe(204);
  await expect(page.locator('#hackBoard')).toBeVisible();
  await resetMovementCueDiagnostics(page);
  const recoveredHackTarget = page.locator('.hcell.word').last();
  await recoveredHackTarget.hover();
  await expect.poll(async () => (await movementCueDiagnostics(page)).urls
    .filter(url => /\/sounds\/(?:single|multiple)\//.test(url)).length).toBe(1);
  expect((await movementCueDiagnostics(page)).urls
    .filter(url => /\/sounds\/(?:single|multiple)\//.test(url))).toHaveLength(1);

  await context.close();
});

test('all public failures leave local gameplay live and a later public generation recovers without restart', async ({ browser, request }) => {
  const playerContext = await browser.newContext();
  await installLocalDiagnostics(playerContext);
  const player = await playerContext.newPage();
  let subscribeCount = 0;
  let soundManifestCount = 0;
  player.on('request', observed => {
    if (!observed.url().includes(PLAYER_SERVICE)) return;
    if (observed.url().endsWith('/Subscribe')) subscribeCount += 1;
    if (observed.url().endsWith('/SoundManifest')) soundManifestCount += 1;
  });
  await player.goto('/');
  await expect(player.locator('#connOverlay')).toBeHidden();
  const character = player.locator('#characterOptions button:not([disabled])').first();
  const characterName = (await character.textContent()).trim();
  await character.click();
  await expect(player.locator('#playerCharacterName')).toHaveText(characterName);
  await expect(player.locator('#termList')).toBeVisible();

  const overseer = await browser.newPage();
  await overseer.goto('/__fixture/public-access-settings');
  await expect(overseer.locator('#publicAccessSection')).toBeVisible();

  const failures = [
    'invalid-token', 'revoked-token', 'no-network', 'dns-timeout', 'domain-conflict',
    'keychain-locked', 'keychain-denied', 'keychain-unavailable', 'policy-failure',
    'provider-failure', 'unexpected-done', 'close-failure', 'stale-completion',
  ];
  for (const [index, failure] of failures.entries()) {
    const response = await request.post(`/__fixture/public-access/failure/${failure}`);
    expect(response.status(), failure).toBe(200);
    const snapshot = await response.json();
    await overseer.evaluate(value => __desktopFixture.emit('public-access-status', value), snapshot);
    await expect(overseer.locator('#publicAccessStatus')).toHaveText('ОШИБКА');
    await expect(overseer.locator('#publicAccessURL')).toHaveText('ПОЯВИТСЯ ПОСЛЕ ЗАПУСКА');
    await expect(overseer.locator('#publicAccessError')).toContainText('ЛОКАЛЬНЫЙ РЕЖИМ ПРОДОЛЖАЕТ РАБОТАТЬ');

    await expect(player.locator('#connOverlay')).toBeHidden();
    await expect(player.locator('#playerCharacterName')).toHaveText(characterName);
    if (index % 2 === 0) {
      await player.locator('.term-row', { hasText: 'DOCS' }).click();
      await expect(player.locator('.term-row', { hasText: 'REPORT' })).toBeVisible();
      await expect(player.locator('#screen')).not.toHaveClass(/shared-input-pending/);
    } else {
      await player.locator('#backBtn').click();
      await expect(player.locator('.term-row', { hasText: 'DOCS' })).toBeVisible();
    }
  }

  const hacking = await request.post('/__fixture/local/hacking');
  expect(hacking.status()).toBe(204);
  await expect(player.locator('#hackBoard')).toBeVisible();
  const guess = player.locator('#hackColumns [data-target]:not([data-target=""])').first();
  await expect(guess).toBeVisible();
  await guess.click();
  await expect(player.locator('#hackLog')).not.toHaveText('');

  const disconnect = await request.post('/__fixture/local/disconnect');
  expect(disconnect.status()).toBe(204);
  await expect(player.locator('#connOverlay')).toBeHidden({ timeout: 5_000 });
  await expect.poll(() => subscribeCount, { timeout: 5_000 }).toBeGreaterThanOrEqual(2);
  await expect.poll(() => soundManifestCount).toBeGreaterThan(0);
  expect(await player.evaluate(() => window.__fallbackLegacySockets)).toBe(0);

  const recoveryResponse = await request.post('/__fixture/public-access/recover');
  expect(recoveryResponse.status()).toBe(200);
  const recovered = await recoveryResponse.json();
  await overseer.evaluate(value => __desktopFixture.emit('public-access-status', value), recovered);
  await expect(overseer.locator('#publicAccessStatus')).toHaveText('ГОТОВ');
  await expect(overseer.locator('#publicAccessURL')).toHaveText('https://recovered.example');
  await expect(player.locator('#connOverlay')).toBeHidden();
  await expect(player.locator('#playerCharacterName')).toHaveText(characterName);

  await overseer.close();
  await playerContext.close();
});
