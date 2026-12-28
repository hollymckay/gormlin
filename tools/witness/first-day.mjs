// What a person sees on the first day. setupWalk goes through first-run setup, page by page, with the scripted model;
// every scenario starts with it. first-day then checks that setup stays away from a profile that has an account, that a
// setup the app was closed in goes on, and what a chat without a model says and offers. On Linux it also has the agent
// capture the whole app window with harness_screenshot (gormlin_bugs:806) and checks the picture it got.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { requireAll, sendPrompt, untilTrue } from './scenarios.mjs';

export const setupShown = (page) => page.getByRole('button', { name: 'Skip setup', exact: true });
export const composer = (page) => page.getByLabel('Message', { exact: true });
const chosenModel = (page) => page.getByRole('button', { name: /^Selected model for next message: .*witness-model/ });

// Page 1: nothing is chosen and nothing is reported before the person chooses; then the scripted model as a custom host.
async function connectMock({ page, mock, shot }, label) {
  const service = page.locator('#setup-provider-route');
  // A Mac without Ollama says so on the first page and offers to install it, before anything is chosen.
  if (process.platform === 'darwin' && !['/Applications', path.join(os.homedir(), 'Applications')].some((dir) => fs.existsSync(path.join(dir, 'Ollama.app')))) {
    await page.getByRole('heading', { name: 'Ollama is not installed.', exact: true }).waitFor({ timeout: 30000 });
    requireAll('setup page 1, Ollama', { 'it can be installed from here': await page.getByRole('button', { name: 'Install Ollama', exact: true }).isEnabled(),
      'it can be left for later': await page.getByRole('button', { name: 'Not now', exact: true }).isEnabled() });
  }
  await shot(`${label}-1-start`);
  requireAll('setup page 1', {
    'nothing is chosen at first': await service.inputValue() === '',
    'nothing is reported before a choice': await page.locator('.setup__row').count() === 0,
  });
  await service.selectOption('compat:custom');
  await page.getByPlaceholder('https://host.example/v1').fill(`http://127.0.0.1:${mock.port}/v1`);
  await page.locator('input[id$="-name"]').fill('Witness mock');
  await page.getByPlaceholder('API key').fill('witness-not-a-secret');
  await page.locator('input[type=radio][value=unpriced]').check();
  await shot(`${label}-1-filled`);
  await page.locator('.onboarding__continue').click();
  await page.locator('#setup-model').waitFor({ timeout: 30000 });
}

// start brings setup to page 2; review looks at the last page before Open Gormlin is pressed.
export async function setupWalk(ctx, label = 'setup', { start = connectMock, review = async () => {} } = {}) {
  const { page, shot } = ctx;
  await start(ctx, label);
  await sleep(2000); // the new account is a settings change, which used to close setup here
  requireAll('setup page 2', { 'the listed model is selected': await page.locator('#setup-model').inputValue() === 'witness-model',
    'no line about a listing in progress': await page.getByText('Joined a model listing').count() === 0 });
  await shot(`${label}-2-agent`);
  await page.locator('.onboarding__continue').click();
  // Finding by meaning is asked only while something is missing: on a computer whose Ollama has the model there is no page.
  const notNow = page.getByRole('button', { name: 'Not now', exact: true });
  const decline = page.getByRole('button', { name: 'Decline', exact: true });
  await notNow.or(decline).first().waitFor({ timeout: 30000 });
  const asked = await notNow.isVisible();
  console.log(`setup: finding by meaning ${asked ? 'asked' : 'left out'}`);
  if (asked) {
    await shot(`${label}-3-memory`);
    await notNow.click();
  }
  await decline.waitFor({ timeout: 30000 });
  await shot(`${label}-4-accessibility`);
  await decline.click();
  const done = page.getByRole('button', { name: 'Open Gormlin', exact: true });
  await done.waitFor({ timeout: 30000 });
  await shot(`${label}-5-review`);
  await review(done);
  if (asked) requireAll('setup review', { 'it says what was chosen': await page.getByText('You chose not now: Gormlin finds things in its memory by exact words.').isVisible(),
    'nothing declined is an error': await page.locator('.onboarding__checkRow--warn').count() === 0 });
  await done.click();
  await composer(page).waitFor({ timeout: 30000 });
  await chosenModel(page).waitFor({ timeout: 30000 });
}

// The picture the agent's harness_screenshot returns (gormlin_bugs:806): one this run made (after t0), answered to the
// model as the result of the tool call the host receipt names, of the size that receipt says, and showing a window
// rather than a blank or one flat colour. The stored object is decoded here as hidden-screenshot.mjs does; a picture of
// the harness page (ctx.shot) would say nothing about what the app captured. The capture must be of the shell's own
// native window: the capture worker's child_hwnd is compared with the window shell.cef.attached logged, where both are logged.
const objectURI = /gormlin-objects:\/\/sha256\/([0-9a-f]{2})\/([0-9a-f]{2})\/([0-9a-f]{64})/;
const mockRows = (ctx) => fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } }) : [];

async function wholeAppShot(ctx, t0) {
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'harness_screenshot', args: {} }])}`);
  let row;
  await untilTrue(() => (row = mockRows(ctx).reverse().find((r) => r.kind === 'tool-result' && /^call_wit_harness_screenshot_/.test(r.for || ''))) !== undefined, 60000, 'the harness_screenshot result reached the model');
  // A refusal reaches the model as text with no object URI: say what it said instead of waiting for a receipt that will not come.
  const uri = objectURI.exec(String(row.content || ''));
  if (!uri) throw new Error(`the model was given no picture for ${row.for}: ${String(row.content || '').slice(0, 200)}`);
  let receipt;
  await untilTrue(() => (receipt = ctx.log.after(t0).find((r) => r.msg === 'harness screenshot completed' && r.tool_call_id === row.for)) !== undefined, 30000, `a fresh 'harness screenshot completed' receipt for ${row.for}`);
  const digest = uri[3];
  const file = path.join(ctx.dataRoot, 'objects', 'sha256', digest.slice(0, 2), digest.slice(2, 4), digest);
  if (!fs.existsSync(file)) throw new Error(`the picture ${row.for} names (${digest}) is not in the object store`);
  const bytes = fs.readFileSync(file);
  const mime = bytes[0] === 0x89 && bytes.toString('latin1', 1, 4) === 'PNG' ? 'image/png' : bytes[0] === 0xff && bytes[1] === 0xd8 ? 'image/jpeg' : '';
  if (!mime) throw new Error(`the stored picture ${digest} is neither PNG nor JPEG`);
  const saved = path.join(path.dirname(ctx.mockLog), `harness-screenshot-${row.for}.${mime.slice(6)}`);
  fs.writeFileSync(saved, bytes);
  const got = await ctx.page.evaluate(async ({ data, type }) => {
    const image = await createImageBitmap(await (await fetch(`data:${type};base64,${data}`)).blob());
    const w = Math.min(image.width, 96), h = Math.min(image.height, 60);
    const small = new OffscreenCanvas(w, h).getContext('2d');
    small.drawImage(image, 0, 0, w, h); // the window at a glance: every pixel of it, not a few points
    const pixels = small.getImageData(0, 0, w, h).data;
    const colours = new Set();
    let brightest = 0;
    for (let i = 0; i < pixels.length; i += 4) {
      const r = pixels[i], g = pixels[i + 1], b = pixels[i + 2];
      colours.add(((r >> 3) << 10) | ((g >> 3) << 5) | (b >> 3));
      brightest = Math.max(brightest, r, g, b);
    }
    return { width: image.width, height: image.height, colours: colours.size, pixels: w * h, brightest };
  }, { data: bytes.toString('base64'), type: mime }).catch((e) => { throw new Error(`the stored picture could not be decoded: ${e.message}`); });
  const size = `${got.width}x${got.height}`;
  if (got.width !== receipt.width || got.height !== receipt.height) throw new Error(`the picture is ${size} but the receipt says ${receipt.width}x${receipt.height}`);
  if (got.colours < 8) throw new Error(`the picture is one flat colour: ${got.colours} distinct of ${got.pixels} sampled`);
  if (got.brightest < 32) throw new Error(`the picture is blank: its brightest sampled channel is ${got.brightest}`);
  const settled = ctx.log.after(t0).find((r) => r.msg === 'browser capture worker settled' && Number.isFinite(Number(r.child_hwnd)));
  const shell = ctx.log.all().reverse().find((r) => r.msg === 'shell.cef.attached' && r.native_window);
  let sameWindow = null;
  let windows = 'shell native_window and capture child_hwnd not both logged';
  if (settled && shell) {
    const shellWindow = parseInt(String(shell.native_window), 16);
    sameWindow = shellWindow === Number(settled.child_hwnd);
    windows = `shell native_window ${shell.native_window}, capture child_hwnd ${Number(settled.child_hwnd)} (${Number(settled.child_hwnd).toString(16)} in hex)`;
    if (!sameWindow) throw new Error(`the capture was of another window: ${windows}`);
  }
  // The turn is over before the app is asked to restart: a turn cut in the middle is noise in the next boot's log.
  await ctx.page.getByText('calls-done').last().waitFor({ timeout: 30000 });
  return { size, saved, colours: got.colours, brightest: got.brightest, windows, sameWindow, captured: receipt.captured_width ? `${receipt.captured_width}x${receipt.captured_height}` : '', elapsed_ms: receipt.elapsed_ms };
}

const DESKTOP = { width: 1440, height: 900 };
const PHONE = { width: 390, height: 844 };
const settingsOf = (root) => JSON.parse(fs.readFileSync(path.join(root, 'settings.json'), 'utf8')).config;
// Both footer buttons lie whole inside the window.
const footerWhole = (page) => page.locator('.onboarding__footer button').evaluateAll((all) => all.length === 2 && all.every((button) => {
  const box = button.getBoundingClientRect();
  return box.left >= 0 && box.right <= innerWidth && box.bottom <= innerHeight && button.scrollWidth <= button.clientWidth;
}));

// Stands between the page and the app for the save of the starting model only: held while hold is set, then refused.
// It covers connections made after it is set up, so the app is restarted first.
async function modelSaveGate(page) {
  const gate = { hold: false, held: [] };
  await page.routeWebSocket(/\/lan\/ws/, (ws) => {
    const host = ws.connectToServer();
    ws.onMessage((message) => { if (gate.hold && String(message).includes('"action":"set_default"')) gate.held.push({ ws, message }); else host.send(message); });
  });
  gate.refuse = () => {
    gate.hold = false;
    for (const { ws, message } of gate.held.splice(0)) ws.send(JSON.stringify({ kind: 'reply', payload: { schema_version: 'gormlin.bridge.error.v1',
      correlation_id: JSON.parse(String(message)).payload.correlation_id, payload: { code: 'ERR-ROUTE-UNAVAILABLE', message: 'witness: refused' } } }));
  };
  return gate;
}

export async function firstDay(ctx) {
  const { page, shot, restartApp } = ctx;
  const seen = {};
  const gate = await modelSaveGate(page);
  const see = async (what, locator, ms = 15000) => { seen[what] = await locator.waitFor({ timeout: ms }).then(() => true, () => false); };
  await sendPrompt(ctx, 'witness hello after setup');
  await see('a message sent after setup is answered', page.getByText('mock reply').last(), 30000);
  await shot('after-setup-reply');

  // The agent asks for the whole app window (gormlin_bugs:806): before the first restart, so it is this boot's shell.
  if (process.platform === 'linux') {
    const picture = await wholeAppShot(ctx, ctx.log.mark());
    seen['the agent gets the whole app window as a picture'] = true;
    // Only a compared match counts; a run that logged neither window id (sameWindow null) records nothing for this key, so it is not read as a match.
    if (picture.sameWindow === true) seen['the picture is of the shell window'] = true;
    console.log(`first-day: whole app window ${picture.size} (${picture.colours} colours, brightest ${picture.brightest}) ${picture.windows}; saved ${picture.saved}`);
    ctx.results.push({ name: 'first-day-screenshot', ...picture });
  } else {
    console.log('first-day: the whole app window picture is checked on the Linux build only');
  }

  // A profile from before the setup marker: an account, no marker.
  await restartApp((root) => {
    const file = path.join(root, 'settings.json');
    const settings = JSON.parse(fs.readFileSync(file, 'utf8'));
    seen['setup was saved as completed'] = settings.config.onboarding === 'completed';
    delete settings.config.onboarding;
    fs.writeFileSync(file, JSON.stringify(settings, null, 2));
  });
  await sleep(3000);
  seen['no setup for a profile that has an account'] = await composer(page).isVisible() && !await setupShown(page).isVisible();
  await shot('existing-profile');

  // A fresh profile, closed after its account is connected: the next start goes on with setup.
  await restartApp((root) => { fs.rmSync(root, { recursive: true, force: true }); });
  await connectMock(ctx, 'closed');
  await restartApp((root) => { seen['setup was saved as in progress'] = settingsOf(root).onboarding === 'in_progress'; });
  await page.setViewportSize(PHONE);
  await see('setup goes on after the app was closed', setupShown(page));
  await see('the connected account is chosen', page.getByText('Current account: Witness mock'));
  gate.hold = true;
  await setupWalk(ctx, 'resumed-phone', {
    start: async () => {
      seen['the footer is whole at phone width'] = await footerWhole(page);
      await shot('resumed-phone-1-account');
      await page.locator('.onboarding__continue').click();
      await page.locator('#setup-model').waitFor({ timeout: 30000 });
    },
    review: async (open) => {
      seen['Open Gormlin waits while the model is being saved'] = gate.held.length === 1 && await open.isDisabled();
      gate.refuse();
      const again = page.getByRole('button', { name: 'Try again', exact: true });
      await see('a failed save says so', page.locator('.setup__rowLine').filter({ hasText: 'Starting model could not be saved' }));
      seen['Open Gormlin still waits, Skip does not'] = await open.isDisabled() && await setupShown(page).isEnabled();
      await shot('resumed-phone-6-save-failed');
      await again.click();
      await untilTrue(() => open.isEnabled(), 15000, 'Open Gormlin after Try again');
      seen['the failure goes once the model is saved'] = await again.count() === 0;
      await page.setViewportSize(DESKTOP);
    },
  });
  await sendPrompt(ctx, 'witness hello after a restart');
  await see('a message sent after the resumed setup is answered', page.getByText('mock reply').last(), 30000);
  await shot('resumed-reply');

  // A fresh profile whose person skips setup.
  await restartApp((root) => {
    seen['the resumed setup was saved as completed'] = settingsOf(root).onboarding === 'completed';
    fs.rmSync(root, { recursive: true, force: true });
  });
  await page.setViewportSize({ width: 320, height: 640 });
  await page.locator('#setup-provider-route').selectOption('openai-chatgpt'); // the longest button
  seen['the footer is whole when its buttons do not fit side by side'] = await footerWhole(page);
  await shot('footer-320');
  await page.setViewportSize(DESKTOP);
  await setupShown(page).click();
  await see('the empty chat says to connect an AI service', page.getByText('Connect an AI service to start chatting.'));
  await shot('skipped-empty-chat');
  await sendPrompt(ctx, 'witness kept words');
  await see('the message box says it too', page.getByText('Connect an AI service first. Your message is still here.'));
  const kept = () => composer(page).evaluate((el) => (el.value ?? el.innerText).includes('witness kept words'));
  seen['the text stays'] = await kept();
  await shot('skipped-send');
  await page.getByRole('alert').getByRole('button', { name: 'Open setup', exact: true }).click();
  await setupShown(page).waitFor({ timeout: 15000 });

  // Connected, but left before a model was chosen.
  await connectMock(ctx, 'again');
  await setupShown(page).click();
  await see('the empty chat says to choose a model', page.getByText('Choose a model to start chatting.'));
  seen['the text is still there after setup'] = await kept();
  await page.getByRole('button', { name: 'Send message' }).click();
  await see('the message box says to choose a model', page.getByText('Choose a model first. Your message is still here.'));
  await shot('no-model-send');
  const choose = page.getByRole('alert').getByRole('button', { name: 'Choose a model', exact: true });
  await choose.click();
  const row = page.locator('.gormlinComposer__modelMenu').getByRole('button', { name: /witness-model/ }).first();
  await see('its button opens the model menu', row);
  await shot('no-model-menu');
  await page.keyboard.press('Escape');
  await row.waitFor({ state: 'detached', timeout: 5000 });
  seen['Escape returns to the button that opened the menu'] = await choose.evaluate((button) => button === document.activeElement);
  await choose.click();
  await row.click();
  await chosenModel(page).waitFor({ timeout: 15000 });
  await untilTrue(async () => await page.getByText('Your message is still here.').count() === 0, 5000, 'the notice goes once a model is chosen');
  await page.getByRole('button', { name: 'Send message' }).click();
  await see('the kept message is answered', page.getByText('mock reply').last(), 30000);
  await shot('no-model-answered');
  for (const [what, ok] of Object.entries(seen)) console.log(`first-day: ${ok ? 'yes' : 'NO '} ${what}`);
  ctx.results.push({ name: 'first-day', ...seen });
  requireAll('first-day', seen);
}
