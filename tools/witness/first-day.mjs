// What a person sees on the first day. setupWalk goes through first-run setup, page by page, with the scripted model;
// every scenario starts with it. first-day then checks that setup stays away from a profile that has an account, and
// what a chat without a model says and offers.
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

export async function setupWalk(ctx, label = 'setup') {
  const { page, shot } = ctx;
  await connectMock(ctx, label);
  await sleep(2000); // the new account is a settings change, which used to close setup here
  requireAll('setup page 2', { 'the listed model is selected': await page.locator('#setup-model').inputValue() === 'witness-model' });
  await shot(`${label}-2-agent`);
  await page.locator('.onboarding__continue').click();
  await page.getByRole('heading', { name: 'Prepare Ollama embeddings?' }).waitFor({ timeout: 30000 });
  await sleep(1500);
  await shot(`${label}-3-ollama`);
  await page.locator('.onboarding__continue').click();
  await page.getByRole('button', { name: 'Decline', exact: true }).waitFor({ timeout: 30000 });
  await shot(`${label}-4-accessibility`);
  await page.getByRole('button', { name: 'Decline', exact: true }).click();
  const done = page.getByRole('button', { name: 'Open Gormlin', exact: true });
  await done.waitFor({ timeout: 30000 });
  await shot(`${label}-5-review`);
  await done.click();
  await composer(page).waitFor({ timeout: 30000 });
  await chosenModel(page).waitFor({ timeout: 30000 });
}

export async function firstDay(ctx) {
  const { page, shot, restartApp } = ctx;
  const seen = {};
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

  // A fresh profile whose person skips setup.
  await restartApp((root) => { fs.rmSync(root, { recursive: true, force: true }); });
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
  await page.getByRole('alert').getByRole('button', { name: 'Choose a model', exact: true }).click();
  const row = page.locator('.gormlinComposer__modelMenu').getByRole('button', { name: /witness-model/ }).first();
  await see('its button opens the model menu', row);
  await shot('no-model-menu');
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
