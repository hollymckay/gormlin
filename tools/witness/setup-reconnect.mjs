// First-run setup while the page's connection to the app drops and comes back, as it does when a laptop lid is closed for
// some minutes (gormlin_bugs:832), and Admin's saves over the same. While it is down the page says so; once it is back nothing says that anything failed,
// what was typed is still there, and what was waiting for an answer still waits or has it. An error that is not about
// the connection stays. On Linux a ChatGPT sign-in waits too: there the browser the app opens is a script that notes the
// address. On a Mac it would be the real one, on OpenAI's real page, so only the other steps run there.
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { requireAll, untilTrue } from './scenarios.mjs';

// The page's connection, which can be cut and stays cut until up(). It covers sockets made after it is set up.
async function cuttable(page) {
  let refusal = 0, deaf = false;
  const sockets = [];
  await page.routeWebSocket(/\/lan\/ws/, (ws) => {
    if (refusal) { ws.close({ code: refusal, reason: 'witness: no connection' }); return; }
    const app = ws.connectToServer();
    app.onMessage((message) => { if (!deaf) ws.send(message); });
    sockets.push({ ws, app });
  });
  return {
    // The app still hears the page, and the page hears nothing more: an answer is lost.
    deafen() { deaf = true; },
    down() { refusal = 1013; const { ws, app } = sockets.at(-1); ws.close({ code: 1001, reason: 'witness: the lid was closed' }); app.close(); },
    // From the next try on the page is told that there is no use in trying (1002, a protocol error).
    forGood() { refusal = 1002; },
    up() { refusal = 0; deaf = false; },
  };
}

// Asks the app over a connection of its own, which is never cut.
async function direct(page) {
  const side = await page.context().browser().newPage();
  await side.route('**/*.js', (route) => route.abort());
  await side.goto(page.url());
  await side.evaluate(() => new Promise((resolve, reject) => {
    const socket = new WebSocket(`ws://${location.host}/lan/ws`), waiting = new Map();
    window.ask = (kind, schema_version, payload) => new Promise((answer) => {
      const correlation_id = crypto.randomUUID(); waiting.set(correlation_id, answer);
      socket.send(JSON.stringify({ kind, payload: { schema_version, correlation_id, payload } }));
    });
    socket.onclose = () => reject(new Error('the direct connection was closed'));
    socket.onmessage = ({ data }) => {
      const { kind, payload } = JSON.parse(data);
      if (payload.schema_version === 'gormlin.host.ready.v1' && !payload.payload.chat_only) resolve();
      if (kind === 'reply') waiting.get(payload.correlation_id)?.({ schema: payload.schema_version, ...payload.payload });
    };
  }));
  return { ask: (...request) => side.evaluate((asked) => window.ask(...asked), request), close: () => side.close() };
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
  const { page, shot, log, restartApp } = ctx;
  const notice = page.locator('.remote-connection-status');
  const service = page.locator('#setup-provider-route');
  const next = page.locator('.onboarding__continue');
  const waiting = page.getByRole('button', { name: 'Cancel connection', exact: true });
  const shown = (locator, ms = 15000) => locator.waitFor({ timeout: ms }).then(() => true, () => false);
  // What the page says is wrong, apart from the line that is there while the connection is down.
  const errors = async () => (await page.locator('.setup__row--failed, [role=alert]:not(.remote-connection-status)').allTextContents()).map((text) => text.trim()).filter(Boolean);
  const noError = async (where) => {
    const wrong = await errors();
    seen[`${where}: no error`] = wrong.length === 0;
    if (wrong.length) console.log(`setup-reconnect: ${where}: the page says: ${wrong.join(' | ')}`);
  };
  const link = await cuttable(page);
  // The connection is down for some seconds; meanwhile runs in them. clean: no error is on the page before.
  const drop = async (where, meanwhile = async () => {}, clean = true) => {
    link.down();
    seen[`${where}: the page says that the connection is lost`] = await shown(notice.filter({ hasText: 'The connection to Gormlin was lost.' }), 5000);
    await meanwhile();
    await sleep(3000);
    if (clean) await noError(`${where}, connection down`);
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
    await next.click();
    await untilTrue(() => opened().length > 0, 30000, 'the app opens the sign-in page');
    await drop('sign-in');
    await noError('sign-in, connection back');
    seen['the sign-in still waits'] = await waiting.isVisible();
    seen['it is the same sign-in'] = opened().length === 1;
    // The person says no in their browser while the page is away: that is an answer, and it stays.
    const asked = new URL(opened()[0]).searchParams;
    await drop('sign-in refused', async () => { await fetch(`${asked.get('redirect_uri')}?${new URLSearchParams({ state: asked.get('state'), error: 'access_denied' })}`); });
    const refused = page.getByText('ChatGPT plan access was not granted.');
    seen['a refused sign-in is an error'] = await shown(refused);
    await drop('another drop', undefined, false);
    seen['the refusal stays after another drop'] = await refused.isVisible();
    seen['no second sign-in page was opened'] = opened().length === 1;

    // Continue and then Cancel, both while the connection is down: no page opens after the cancel.
    const cancelling = log.mark();
    await drop('cancelled while down', async () => {
      await next.click();
      await waiting.click();
      seen['a cancelled sign-in does not wait for the connection'] = await page.getByRole('button', { name: /^(Cancel connection|Requesting cancellation)/ }).waitFor({ state: 'detached', timeout: 3000 }).then(() => true, () => false);
      seen['it is not shown as a failure'] = await page.locator('.setup__row--failed').count() === 0;
    }, false);
    seen['a sign-in cancelled while down opens no page'] = opened().length === 1;
    seen['nor does it reach the app'] = !log.after(cancelling).some((r) => /^provider route enrollment/.test(r.msg || ''));

    // The app is restarted while a sign-in waits: that one is over, and only the person starts another.
    await untilTrue(() => next.isEnabled(), 15000, 'Continue after the cancel');
    await next.click();
    await untilTrue(() => opened().length === 2, 30000, 'the app opens the next sign-in page');
    link.down();
    await restartApp(undefined, {}, true);
    link.up();
    seen['a restart ends the sign-in and says what to press'] = await shown(page.getByText('Gormlin was restarted before it answered. Press Continue again.'), 60000);
    await sleep(3000);
    await shot('app-restarted');
    seen['a restart opens no sign-in page'] = opened().length === 2;
  } else console.log('setup-reconnect: the ChatGPT sign-in is checked on the Linux build only');

  const host = await slowHost();
  await service.selectOption('compat:custom'); // another service: what the last one said is dealt with
  const address = page.getByPlaceholder('https://host.example/v1'), key = page.getByPlaceholder('API key');
  await address.fill(host.url);
  await page.locator('input[id$="-name"]').fill('Witness slow host');
  await key.fill('witness-not-a-secret');
  await page.locator('input[type=radio][value=unpriced]').check();
  await drop('half filled in');
  await noError('half filled in, connection back');
  seen['what was typed is still there'] = await address.inputValue() === host.url && await key.inputValue() === 'witness-not-a-secret';
  const connecting = log.mark();
  await next.click();
  await untilTrue(() => host.asked > 0, 15000, 'the app asks the model host');
  await drop('connecting', async () => { host.letGo(); }); // the answer comes while nobody is there to hear it
  await noError('connecting, connection back');
  seen['the account is connected and setup goes on'] = await shown(page.locator('#setup-model'));
  seen['it was connected once'] = log.after(connecting).filter((r) => r.msg === 'api key connect preparing exact selected source').length === 1;

  // The page is told that it need not try again: it says why, and what waited for the connection waits no longer.
  const app = await direct(page);
  const settings = async () => await app.ask('query', 'gormlin.config.read.v1', {});
  const person = page.locator('#setup-person-name');
  await person.fill('Witness Person');
  await untilTrue(() => next.isEnabled(), 15000, 'Continue on page 2');
  link.down();
  await shown(notice);
  await next.click();
  link.forGood();
  seen['a connection that does not come back is shown with its cause'] = await shown(notice.filter({ hasText: 'does not come back by itself: socket closed by peer (code 1002)' }), 40000);
  seen['what waited for it ends and says so'] = await shown(page.getByText('What to call you was not saved: the connection to Gormlin ended.'), 5000);
  await shot('connection-ended');
  link.up();
  await notice.getByRole('button', { name: 'Retry', exact: true }).click();
  await untilTrue(async () => await notice.count() === 0, 30000, 'Retry connects again');

  // Continue is pressed while the connection is down: it takes effect when it is back.
  await untilTrue(() => next.isEnabled(), 15000, 'Continue on page 2, again');
  await drop('continue while down', () => next.click());
  await noError('continue while down, connection back');
  const decline = page.getByRole('button', { name: 'Decline', exact: true });
  seen['the page pressed on goes on'] = await shown(page.getByRole('button', { name: 'Not now', exact: true }).or(decline).first());
  seen['the name was saved'] = (await settings()).general.person_name === 'Witness Person';
  await shot('next-page');

  // Back to the first page while Continue waits, and another service: the Continue is over.
  const step = (name) => page.locator('.onboarding__step--done').filter({ hasText: name });
  await step('Primary agent').click();
  await untilTrue(async () => await person.inputValue() === 'Witness Person', 15000, 'page 2 has the saved name');
  await person.fill('Another Name');
  await untilTrue(() => next.isEnabled(), 15000, 'Continue on page 2, a third time');
  await drop('gone back while Continue waits', async () => {
    await next.click();
    seen['Continue waits for the connection'] = await next.isDisabled();
    await step('AI service').click();
    await service.selectOption('claude-api');
  }, false);
  seen['what the page read by itself is no error either'] = !/disconnected|connection to Gormlin/.test(await page.locator('.onboarding__content').innerText());
  seen['a Continue left behind says nothing about the other service'] = await page.getByText('Setup could not confirm this step').count() === 0;
  seen['a Continue left behind does not move setup'] = await service.isVisible() && await service.inputValue() === 'claude-api';

  seen['the name pressed on before going back is saved'] = (await settings()).general.person_name === 'Another Name';

  // Admin: the app saves, and its answer is lost with the connection. The page asks for it again; nothing failed.
  await page.getByRole('button', { name: 'Skip setup', exact: true }).click();
  await page.getByRole('tab', { name: 'Admin', exact: true }).first().click();
  const general = page.locator('.generalPanel'), refusal = general.locator('.generalPanel__capability');
  const save = general.getByRole('button', { name: 'Save changes', exact: true });
  const width = general.getByLabel(/^Sidebar width/);
  await untilTrue(async () => await width.inputValue() !== '', 30000, 'Admin shows the settings');
  await width.fill('300');
  link.deafen();
  await save.click();
  await untilTrue(async () => (await settings()).general.browser_sidebar_width === 300, 15000, 'the app saves the width');
  const { revision } = await settings();
  await drop('saved but not heard', undefined, false);
  seen['a save whose answer was lost is no error'] = await general.getByRole('alert').count() === 0;
  seen['Admin shows it as saved'] = await shown(general.getByText('All changes saved', { exact: true })) && await width.inputValue() === '300';
  seen['it was saved once'] = (await settings()).revision === revision;
  // A refusal whose answer was lost is still a refusal.
  await general.getByLabel(/^Download folder/).fill('/witness/no/such/folder');
  link.deafen();
  await save.click();
  await sleep(2000);
  await drop('refused but not heard', undefined, false);
  seen['a refused save says so after the drop'] = await refusal.filter({ hasText: 'the download folder does not exist' }).count() === 1;
  await general.getByRole('heading', { name: 'General', exact: true }).scrollIntoViewIfNeeded();
  await shot('refusal');

  // A command sent again gets its answer again; once that is no longer kept, it is refused and not run a second time.
  const setWidth = (command_id, browser_sidebar_width) => app.ask('command', 'gormlin.config.apply.v1', { command_id, patch: { general: { browser_sidebar_width } } });
  const first = await setWidth('witness-first', 201), repeated = await setWidth('witness-first', 201);
  seen['a repeated command gets the first answer'] = first.outcome === 'applied' && repeated.resulting_revision === first.resulting_revision;
  for (let i = 0; i < 64; i++) await setWidth(`witness-later-${i}`, 210 + i);
  const late = await setWidth('witness-first', 201);
  seen['a command whose answer is gone is refused'] = late.code === 'ERR-UNSAFE-RETRY';
  seen['and does not run again'] = (await settings()).general.browser_sidebar_width === 273;
  await app.close();
  host.close();
}
