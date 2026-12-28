// First-run setup while the page's connection to the app drops and comes back, as it does when a laptop lid is closed for
// some minutes (gormlin_bugs:832). While it is down the page says so; once it is back no red box is left, what was typed
// is still there, the sign-in or the connecting of an account goes on, and who works by keyboard has kept their place. When the app itself was restarted meanwhile,
// the page says what to press. The ChatGPT sign-in is on Linux only: there the browser the app opens is a script that
// notes the address. On a Mac it would be the real one, on OpenAI's real page.
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { requireAll, untilTrue } from './scenarios.mjs';

// The page's connection, which can be cut and stays cut until up(). It covers sockets made after it is set up.
async function cuttable(page) {
  let cut = 0, at = null;
  const sockets = [];
  await page.routeWebSocket(/\/lan\/ws/, (ws) => {
    if (cut) { ws.close({ code: cut, reason: 'witness: no connection' }); return; }
    const app = ws.connectToServer();
    sockets.push({ ws, app });
    app.onMessage((message) => {
      const hit = at !== null && String(message).includes(at.text);
      if (!hit || at.heard) ws.send(message);
      if (hit) { at = null; link.down(); }
    });
  });
  const link = {
    // The connection drops with the app's next message that has text in it; heard: the page still gets that one.
    dropAt(text, heard) { at = { text, heard }; },
    down() { cut = 1013; const { ws, app } = sockets.at(-1); ws.close({ code: 1001, reason: 'witness: the lid was closed' }); app.close(); },
    // From the next try on the page is told that there is no use in trying (1002, a protocol error).
    forGood() { cut = 1002; },
    up() { cut = 0; },
  };
  return link;
}

// A model host whose first answer waits until it is let go.
async function slowHost() {
  let letGo;
  const held = new Promise((resolve) => { letGo = resolve; });
  const host = { asked: 0, letGo };
  const server = http.createServer(async (req, res) => {
    host.asked++;
    await held;
    res.setHeader('content-type', 'application/json');
    res.end(JSON.stringify({ object: 'list', data: [{ id: 'witness-model', object: 'model' }] }));
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  host.url = `http://127.0.0.1:${server.address().port}/v1`;
  host.close = () => server.close();
  return host;
}

// A browser that only notes what it was asked to open.
function notingBrowser(dir) {
  const bin = path.join(dir, 'browser'), opened = path.join(dir, 'opened.txt');
  fs.mkdirSync(bin, { recursive: true });
  fs.writeFileSync(path.join(bin, 'xdg-open'), `#!/bin/sh\nprintf '%s\\n' "$1" >>'${opened}'\n`, { mode: 0o755 });
  process.env.PATH = `${bin}:${process.env.PATH}`;
  return () => fs.existsSync(opened) ? fs.readFileSync(opened, 'utf8').split('\n').filter(Boolean) : [];
}

export async function setupReconnect(ctx) {
  const seen = {};
  // What was seen is printed when a step fails too.
  try { await walk(ctx, seen); } finally { for (const [what, ok] of Object.entries(seen)) console.log(`setup-reconnect: ${ok ? 'yes' : 'NO '} ${what}`); }
  ctx.results.push({ name: 'setup-reconnect', ...seen });
  requireAll('setup-reconnect', seen);
}

async function walk(ctx, seen) {
  const { page, shot, restartApp } = ctx;
  const notice = page.locator('.remote-connection-status');
  const service = page.locator('#setup-provider-route');
  const next = page.locator('.onboarding__continue');
  const waiting = page.getByRole('button', { name: 'Cancel connection', exact: true });
  const shown = (locator, ms = 15000) => locator.waitFor({ timeout: ms }).then(() => true, () => false);
  // What the page says is wrong, apart from the line that is there while the connection is down.
  const errors = async () => (await page.locator('.setup__row--failed, [role=alert]:not(.remote-connection-status):not(.setup__row--cancelled)').allTextContents()).map((text) => text.trim()).filter(Boolean);
  const noError = async (where) => {
    const wrong = await errors();
    seen[`${where}: no error`] = wrong.length === 0;
    if (wrong.length) console.log(`setup-reconnect: ${where}: the page says: ${wrong.join(' | ')}`);
  };
  const hasFocus = (locator) => locator.evaluate((control) => control === document.activeElement);
  const link = await cuttable(page);
  // The connection is down for some seconds; meanwhile runs in them.
  const drop = async (where, meanwhile = async () => {}) => {
    link.down();
    seen[`${where}: the page says that the connection is lost`] = await shown(notice.filter({ hasText: 'The connection to Gormlin was lost.' }), 5000);
    await meanwhile();
    await sleep(3000);
    await noError(`${where}, connection down`);
    await shot(`${where.replace(/\W+/g, '-')}-down`);
    link.up();
    await untilTrue(async () => await notice.count() === 0, 30000, `${where}: the line about the connection goes`);
    await sleep(2000);
    await shot(`${where.replace(/\W+/g, '-')}-back`);
  };

  const opened = process.platform === 'linux' ? notingBrowser(path.dirname(ctx.mockLog)) : null;
  await restartApp((root) => fs.rmSync(root, { recursive: true, force: true }));
  await service.waitFor({ timeout: 30000 });

  if (opened) {
    await service.selectOption('openai-chatgpt');
    seen['before the sign-in it says what to press, and not "empty"'] = await shown(page.locator('.setup__row').filter({ hasText: 'Continue with ChatGPT to connect' }))
      && await page.locator('.setup__row .statusIndicator--full').filter({ hasText: 'empty' }).count() === 0; // the word a person sees
    await next.click();
    await untilTrue(() => opened().length > 0, 30000, 'the app opens the sign-in page');
    const signingIn = page.locator('.setup__row').filter({ hasText: 'Gormlin is waiting for you to sign in to ChatGPT in your browser.' });
    seen['it says that it waits for the sign-in in the browser'] = await shown(signingIn);
    await drop('sign-in', async () => { seen['while the connection is down it says that the sign-in goes on afterwards'] = await shown(page.getByText('Gormlin goes on with the sign-in when the connection is back.')); });
    seen['then it waits for the sign-in again'] = await shown(signingIn);
    await noError('sign-in, connection back');
    seen['the sign-in still waits'] = await waiting.isVisible();
    seen['it is the same sign-in'] = opened().length === 1;
    // The app is restarted while the sign-in waits.
    link.down();
    await restartApp(undefined, {}, true);
    link.up();
    seen['a restart ends the sign-in and says what to press'] = await shown(page.getByText('Gormlin was restarted before it answered. Press Continue again.'), 60000);
    await sleep(3000);
    await shot('app-restarted');
    seen['a restart opens no sign-in page by itself'] = opened().length === 1;

    // By keyboard, both while the connection is down: Continue, and then Cancel.
    await drop('cancelled', async () => { await next.press('Enter'); await waiting.press('Enter'); });
    seen['after a cancel it says what came of it'] = await shown(page.getByText('Cancelled. No account was added.'));
    await untilTrue(() => next.isEnabled(), 15000, 'Continue after the cancel');
    seen['after a cancel the focus is on Continue'] = await hasFocus(next);
    await shot('cancelled-by-keyboard');
  } else console.log('setup-reconnect: the ChatGPT sign-in is checked on the Linux build only');

  const host = await slowHost();
  await service.selectOption('compat:custom'); // another service: what the last one said is dealt with
  const address = page.getByPlaceholder('https://host.example/v1'), key = page.getByPlaceholder('API key');
  await address.fill(host.url);
  await page.locator('input[id$="-name"]').fill('Witness slow host');
  await key.fill('witness-not-a-secret');
  await page.locator('input[type=radio][value=unpriced]').check();
  // By keyboard: from the field to Retry, pressed while there is no connection yet. Then the person is in the field again.
  const retry = notice.getByRole('button', { name: 'Retry', exact: true });
  await key.focus();
  await drop('half filled in', async () => {
    await retry.focus();
    await page.keyboard.press('Enter');
    await sleep(2000);
    seen['Retry keeps the focus from one try to the next'] = await hasFocus(retry);
  });
  await noError('half filled in, connection back');
  seen['the focus is back in the field'] = await hasFocus(key);
  seen['a screen reader is told that the connection is back'] = await page.locator('#gormlin-announcer').textContent() === 'Connected to Gormlin again.';
  seen['what was typed is still there'] = await address.inputValue() === host.url && await key.inputValue() === 'witness-not-a-secret';
  await next.click();
  await untilTrue(() => host.asked > 0, 15000, 'the app asks the model host');
  await drop('connecting', async () => { host.letGo(); }); // the answer comes while nobody is there to hear it
  await noError('connecting, connection back');
  seen['the account is connected and setup goes on'] = await shown(page.locator('#setup-model'));
  seen['a list of models that was just read needs no words'] = await page.getByText(/retained|list of models was read/).count() === 0;

  await page.locator('#setup-person-name').fill('Witness Person');
  await untilTrue(() => next.isEnabled(), 15000, 'Continue on page 2');
  // Continue is pressed while the connection is down, and the connection does not come back by itself.
  link.down();
  await shown(notice);
  await next.press('Enter');
  link.forGood();
  seen['a connection that does not come back is told in plain words'] = await shown(notice.filter({ hasText: 'The connection to Gormlin ended and does not come back by itself. Press Retry to connect again.' }), 40000);
  seen['a save without an answer is unconfirmed'] = await shown(page.getByText('What to call you could not be confirmed as saved: the connection to Gormlin ended.'), 5000);
  seen['the focus is on Continue again'] = await hasFocus(next);
  await shot('unconfirmed');
  link.up();
  await retry.press('Enter');
  await untilTrue(async () => await notice.count() === 0, 30000, 'Retry connects again');
  seen['after Retry the focus is on Continue'] = await hasFocus(next);

  // Continue is pressed while the connection is down: it takes effect when it is back.
  await drop('continue while down', () => next.press('Enter'));
  await noError('continue while down, connection back');
  const decline = page.getByRole('button', { name: 'Decline', exact: true });
  seen['the page pressed on goes on'] = await shown(page.getByRole('button', { name: 'Not now', exact: true }).or(decline).first());
  await shot('next-page');

  // The same key a second time, in setup and in Admin: the person reads the app's own sentence, without a code.
  const sameKey = async (where, form, connect) => {
    await form.getByPlaceholder('https://host.example/v1').fill(host.url);
    await form.locator('input[id$="-name"]').fill('Witness second host');
    await form.getByPlaceholder('API key').fill('witness-not-a-secret');
    await form.locator('input[type=radio][value=unpriced]').check();
    await connect.click();
    const told = form.locator('.providerAccounts__cause').filter({ hasText: 'already uses this exact key' });
    seen[`${where}: a key that is already connected is said to be`] = await shown(told) && !/ERR-|undefined|Not confirmed/.test(await told.innerText());
    if (await told.count()) await told.scrollIntoViewIfNeeded();
    await shot(`same-key-${where}`);
  };
  await page.locator('.onboarding__step--done').filter({ hasText: 'AI service' }).click();
  // Another service picked, and nothing typed for it: the person goes on with the account that is connected.
  await service.selectOption('claude-api');
  seen['another service picked: the page says which account Continue uses'] = await shown(page.getByText('Connected. Continue uses Witness slow host'));
  await shot('another-service-picked');
  await next.click();
  await page.locator('#setup-model').waitFor({ timeout: 30000 });
  await untilTrue(async () => await page.locator('#setup-model').inputValue() === 'witness-model', 30000, 'the model of the connected account');
  await page.locator('.onboarding__step--done').filter({ hasText: 'AI service' }).click();
  await service.selectOption('claude-api');
  await service.selectOption('compat:custom');
  seen['the host picked again has its account'] = await shown(page.getByText('Use Witness slow host'));
  await page.getByRole('button', { name: 'Set up a different account', exact: true }).click();
  await sameKey('setup', page.locator('.setup__question'), next);
  await page.getByRole('button', { name: 'Skip setup', exact: true }).click();
  await page.getByRole('tab', { name: 'Admin', exact: true }).first().click();
  await page.locator('#admin-section-providers').click();
  await page.getByRole('button', { name: 'Add an OpenAI-compatible host', exact: true }).click();
  const form = page.getByRole('form', { name: 'Add an OpenAI-compatible host' });
  await form.getByLabel('Host', { exact: true }).selectOption('custom');
  await sameKey('admin', form, form.getByRole('button', { name: 'Connect', exact: true }));

  // Admin's saves. The app says saved, and the reading after it is cut twice.
  const back = () => untilTrue(async () => await notice.count() === 0, 60000, 'the line about the connection goes');
  await page.locator('#admin-section-tools').click();
  const runtimes = page.locator('.execRuntimes'), runtime = runtimes.locator('input').first();
  await runtime.fill('/bin/sh');
  link.dropAt('"gormlin.config.apply.v1"', true);
  await runtimes.getByRole('button', { name: 'Save runtime settings', exact: true }).click();
  await notice.waitFor({ timeout: 15000 });
  link.dropAt('"gormlin.config.read.v1"', false);
  link.up();
  await sleep(6000);
  link.up();
  await back();
  await sleep(2000);
  seen['a save the app has answered is shown as saved'] = await runtimes.getByText('Saved.', { exact: true }).isVisible() && await runtimes.getByRole('alert').count() === 0;
  await runtimes.getByText('Saved.', { exact: true }).scrollIntoViewIfNeeded().catch(() => {});
  await shot('runtimes-saved');

  // A new memory is saved, the answer is lost, and the app is restarted: the page finds the memory instead of saving it twice.
  await page.locator('#admin-section-memory').click();
  const editor = page.locator('.memoryBank__editor');
  await editor.getByLabel('Subject').fill('Witness memory');
  await editor.getByLabel('Content').fill('Kept once.');
  link.dropAt('"gormlin.palace.memory.mutate.v1"', false);
  await editor.getByRole('button', { name: /^Save/ }).click();
  await notice.waitFor({ timeout: 15000 });
  await restartApp(undefined, {}, true);
  link.up();
  await back();
  seen['a memory saved before a restart is shown as saved'] = await shown(editor.getByText(/^Saved successfully/), 30000);
  await sleep(2000);
  seen['and is there once'] = await page.locator('.memoryBank__item').filter({ hasText: 'Witness memory' }).count() === 1;
  await shot('memory-saved');
  host.close();
}
