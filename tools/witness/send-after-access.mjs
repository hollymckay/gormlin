// A message sent while a settings change is still being saved, on a computer that saves slowly: settings.json is made so
// large that one save takes seconds, as on a slow or busy disk.
//   send-after-access: Plan is on, the person chooses Full access and presses Send at once: the message is answered with
//     Full access. A message whose work folder is gone then comes back into the box with the reason on the screen.
//   send-during-save: another window saves a setting of its own while the message is sent; the message is delivered.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { composer } from './first-day.mjs';
import { admin } from './local-model.mjs';
import { requireAll, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const BALLAST = 80 << 20; // bytes of settings.json that every save reads, encodes and writes again
const HOLD_MS = 600; // the composer keeps an idle chat's message this long before it goes (sendHoldTiming.ts)
const command = (line) => ({ name: 'exec', args: { command: line } });
const calls = (...list) => `WITNESS_CALLS ${JSON.stringify(list)}`;
const published = (r) => r.msg === 'configuration published';
const refusal = (r) => r.msg === 'conversation.inbox.delivery' && r.state === 'failed';

async function choose(page, tier) {
  await page.getByRole('button', { name: /^Permission tier:/ }).click();
  await page.getByRole('option', { name: tier }).click();
}

// The app again, started in a project folder, with the large settings file.
async function slowSaves(ctx) {
  const project = path.join(path.dirname(ctx.mockLog), 'project');
  execFileSync('git', ['init', '-q', project]);
  await ctx.restartApp((dataRoot) => {
    const file = path.join(dataRoot, 'settings.json');
    fs.writeFileSync(file, JSON.stringify({ ...JSON.parse(fs.readFileSync(file, 'utf8')), witness_ballast: 'x'.repeat(BALLAST) }));
  }, { cwd: project });
  return project;
}

// Sends a message that writes a file, while the save that `save` starts is still under way, and waits for the file.
async function sendInto(ctx, name, save) {
  const file = path.join(path.dirname(ctx.mockLog), `${name}.txt`);
  await composer(ctx.page).fill(calls(command(`touch ${file}`)));
  const mark = ctx.log.mark();
  await save();
  await ctx.page.getByRole('button', { name: 'Send message' }).click();
  await ctx.shot(`${name}-sent`);
  const saved = await untilLine(ctx, mark, published, 60000);
  const sent = await untilLine(ctx, mark, (r) => r.msg === 'conversation.send.hold', 5000);
  await untilTrue(() => fs.existsSync(file) || ctx.log.after(mark).some(refusal), 45000, `${name}: the message's command, or a refusal`).catch((e) => console.log(e.message));
  if (fs.existsSync(file)) await ctx.page.getByText('calls-done').last().waitFor({ timeout: 30000 });
  await ctx.shot(`${name}-after`);
  const after = saved && sent ? Date.parse(saved.time) - Date.parse(sent.time) : NaN;
  const refused = ctx.log.after(mark).filter(refusal).map((r) => r.cause);
  const left = (await composer(ctx.page).innerText()).trim();
  console.log(`${name}: the save ended ${after} ms after Send; refused=${JSON.stringify(refused)}; file ${fs.existsSync(file)}; message box ${JSON.stringify(left)}`);
  ctx.results.push({ name, save_ended_after_send_ms: after, refused, answered: fs.existsSync(file) });
  requireAll(name, { 'the save was still under way when the message went': after > HOLD_MS + 100, 'no refusal': refused.length === 0,
    'the command ran with the chosen access': fs.existsSync(file), 'the message box is empty': !left.includes('WITNESS_CALLS') });
}

export async function sendAfterAccess(ctx) {
  const { page } = ctx;
  await choose(page, /^Plan/);
  await page.getByRole('button', { name: /^Permission tier: Plan/ }).waitFor();
  const project = await slowSaves(ctx);
  await page.getByRole('button', { name: /^Permission tier: Plan/ }).waitFor({ timeout: 30000 });
  await sendInto(ctx, 'send-after-access', () => choose(page, /^Full/));

  fs.rmSync(project, { recursive: true });
  const text = 'a message without a work folder';
  await sendPrompt(ctx, text);
  await untilTrue(async () => (await composer(page).innerText()).includes(text), 60000, 'the message is back in the box');
  const reason = page.getByText(/^Your message was not sent and is back in the message box\. The selected workspace is unavailable\./);
  await reason.waitFor({ timeout: 10000 }).catch(() => {});
  await ctx.shot('back-with-reason');
  requireAll('back-with-reason', { 'the screen says why': await reason.isVisible() });
}

export async function sendDuringSave(ctx) {
  await slowSaves(ctx);
  const other = await (await ctx.page.context().browser().newContext()).newPage();
  await other.goto(ctx.page.url());
  await composer(other).waitFor({ timeout: 30000 });
  await admin(other, 'Tools & Sandbox');
  const save = other.getByRole('button', { name: 'Save editor settings' });
  await untilTrue(() => save.isEnabled(), 30000, 'the other window has read its settings');
  await other.getByLabel('Arguments, one per line').fill('--witness');
  await sendInto(ctx, 'send-during-save', () => save.click());
  await other.close();
}
