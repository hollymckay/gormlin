// What a person sees on the first day. setupWalk goes through first-run setup, page by page, with the scripted model;
// every scenario starts with it. first-day then checks that setup stays away from a profile that has an account, that a
// setup the app was closed in goes on, and what a chat without a model says and offers.
import fs from 'node:fs';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { requireAll, sendPrompt, untilTrue } from './scenarios.mjs';

export const setupShown = (page) => page.getByRole('button', { name: 'Skip setup', exact: true });
export const composer = (page) => page.getByLabel('Message', { exact: true });
const chosenModel = (page) => page.getByRole('button', { name: /^Selected model for next message: .*witness-model/ });

// Page 1: nothing is chosen and nothing is reported before the person chooses; then the scripted model as a custom host.
async function connectMock({ page, mock, shot }, label) {
  const service = page.locator('#setup-provider-route');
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
