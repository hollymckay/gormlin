// A message sent while a settings change is still being saved, on a computer that saves slowly: settings.json is made so
// large that one save takes seconds, as on a slow or busy disk.
//   send-after-access: Plan is on, the person chooses Full access and presses Send at once: the message is answered with
//     Full access. A message whose work folder is gone then comes back into the box with the reason on the screen.
//     It is there once after a reload. Sent again from one window it goes out once and leaves a second window, which keeps
//     what the person typed or changed there. Deleted, it does not come
//     back. Either way the reason is folded at once in both windows.
//   send-without-access: the choice cannot be saved, and a message edited during a save.
//   image-notice: a picture sent to a model that takes pictures, then two messages to one that does not: the notice that the
//     picture is not sent stands open after the turn it belongs to, and is folded once the later turn has ended.
//   send-during-save: another window saves a setting of its own while the message is sent; the message is delivered.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { composer } from './first-day.mjs';
import { admin, connectModel } from './local-model.mjs';
import { requireAll, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const BALLAST = 80 << 20; // bytes of settings.json that every save reads, encodes and writes again
const HOLD_MS = 600; // the composer keeps an idle chat's message this long before it goes (sendHoldTiming.ts)
const command = (line) => ({ name: 'exec', args: { command: line } });
const calls = (...list) => `WITNESS_CALLS ${JSON.stringify(list)}`;
const published = (r) => r.msg === 'configuration published';
const refusal = (r) => r.msg === 'conversation.inbox.delivery' && r.state === 'failed';

export async function choose(page, tier) {
  await page.getByRole('button', { name: /^Permission tier:/ }).click();
  await page.getByRole('option', { name: tier }).click();
}

// The chat is open: its model is on the screen.
const opened = (page) => page.getByRole('button', { name: /^Selected model for next message: .*witness-model/ }).waitFor({ timeout: 60000 });

// The app again, started in a project folder, with the large settings file.
async function slowSaves(ctx) {
  const project = path.join(path.dirname(ctx.mockLog), 'project');
  execFileSync('git', ['init', '-q', project]);
  await ctx.restartApp((dataRoot) => {
    const file = path.join(dataRoot, 'settings.json');
    fs.writeFileSync(file, JSON.stringify({ ...JSON.parse(fs.readFileSync(file, 'utf8')), witness_ballast: 'x'.repeat(BALLAST) }));
  }, { cwd: project });
  await opened(ctx.page);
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
  // A second window of the same chat, in which the person has typed something of their own.
  const own = 'my own words in the second window';
  const other = await (await page.context().browser().newContext()).newPage();
  await other.goto(page.url());
  await opened(other);
  await composer(other).fill(own);
  const box = async (at) => (await composer(at).innerText()).trim();
  const times = (all, part) => all.split(part).length - 1;
  const shotOther = (name) => other.screenshot({ path: path.join(path.dirname(ctx.mockLog), `second-window-${name}.png`) });
  const text = 'a message without a work folder';
  await sendPrompt(ctx, text);
  await untilTrue(async () => (await box(page)).includes(text), 60000, 'the message is back in the box');
  const reason = page.getByText(/^Your message was not sent and is back in the message box\. The selected workspace is unavailable\./);
  await reason.waitFor({ timeout: 10000 }).catch(() => {});
  await ctx.shot('back-with-reason');
  await untilTrue(async () => (await box(other)).includes(text), 15000, 'the text in the second window').catch((e) => console.log(e.message));
  await shotOther('1-text-back');
  const second = await box(other);
  console.log(`second window: ${JSON.stringify(second)}`);
  requireAll('second-window', { 'what the person typed there is still there': second.includes(own), 'the returned text is there once': times(second, text) === 1 });
  requireAll('back-with-reason', { 'the screen says why': await reason.isVisible() });
  await page.reload();
  await opened(page);
  await untilTrue(async () => (await box(page)).includes(text), 30000, 'the text after a reload').catch((e) => console.log(e.message));
  await ctx.shot('back-after-reload');
  requireAll('back-after-reload', { 'the text is in the box once': times(await box(page), text) === 1 });

  // The folder is there again and the person sends the text from this window.
  execFileSync('git', ['init', '-q', project]);
  await page.getByRole('button', { name: 'Send message' }).click();
  await page.getByText('mock reply', { exact: true }).waitFor({ timeout: 60000 });
  await untilTrue(async () => await box(other) === own, 15000, 'only their own words in the second window').catch((e) => console.log(e.message));
  const reasons = async () => Promise.all([page, other].map((at) => at.getByText(/is back in the message box/).filter({ visible: true }).count()));
  const noReason = () => untilTrue(async () => (await reasons()).every((n) => n === 0), 15000, 'the reason is folded in both windows').then(() => true, () => false);
  const folded = await noReason();
  await ctx.shot('sent-again');
  await shotOther('2-sent-again');
  const asked = fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter((line) => line.includes('"kind":"chat"') && JSON.parse(line).prompt?.startsWith(text)).length;
  console.log(`sent again: the model was asked ${asked} times; boxes ${JSON.stringify([await box(page), await box(other)])}`);
  requireAll('sent-again', { 'it went out once': asked === 1, 'this box is empty': !(await box(page)).includes(text), 'the second window has only their own words': await box(other) === own,
    'the reason is folded in both windows': folded });

  // Another message comes back. The person changes it in the second window and deletes it in this one.
  fs.rmSync(project, { recursive: true });
  const next = 'another message without a work folder';
  await sendPrompt(ctx, next);
  for (const at of [page, other]) await untilTrue(async () => (await box(at)).includes(next), 60000, 'the second message is back in both boxes');
  const changed = `${next}, changed in the second window`;
  await composer(other).fill(changed);
  const cleared = ctx.log.mark();
  await composer(page).fill('');
  await untilLine(ctx, cleared, (r) => r.msg === 'conversation.inbox.changed' && r.state === 'removed', 3000);
  const foldedAgain = await noReason();
  await ctx.shot('deleted');
  await shotOther('3-deleted-in-the-first');
  requireAll('deleted', { 'the reason is folded in both windows': foldedAgain, 'the changed text stays in the second window': await box(other) === changed });
  await page.reload();
  await opened(page);
  const again = await untilTrue(async () => (await box(page)).includes(next), 5000, 'the deleted text').then(() => true, () => false);
  await ctx.shot('deleted-after-reload');
  requireAll('deleted-after-reload', { 'it does not come back': !again });
  await other.close();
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

export async function imageNotice(ctx) {
  const { page } = ctx;
  await connectModel(page, ctx.mock.port, 'openrouter', 'witness-pictures-not-a-secret'); // one key connects one account
  const pick = async (which) => {
    await page.getByRole('button', { name: /^Selected model for next message/ }).click();
    await page.locator('.gormlinComposer__modelChoice').filter({ hasText: 'witness-model', ...which }).first().click();
  };
  const turn = async (text) => {
    const replies = await page.getByText('mock reply', { exact: true }).count();
    await sendPrompt(ctx, text);
    await untilTrue(async () => await page.getByText('mock reply', { exact: true }).count() > replies, 60000, `the reply to "${text}"`);
    await page.getByRole('button', { name: 'Stop current chat' }).waitFor({ state: 'hidden', timeout: 30000 });
  };
  await pick({ hasNotText: 'Image input not reported' });
  const mark = ctx.log.mark();
  const picture = path.join(path.dirname(ctx.mockLog), '01-setup-1-start.png');
  const chooser = page.waitForEvent('filechooser', { timeout: 10000 });
  await page.getByRole('button', { name: /^Attach file/ }).first().click();
  await (await chooser).setFiles(picture);
  await untilLine(ctx, mark, (r) => r.msg === 'image import reply' && r.state === 'ready', 60000);
  await turn('a message with a picture');
  await ctx.shot('picture-sent');
  await pick({ hasText: /witness-model[^]*Image input not reported/ });
  const notice = page.getByText(/images in this conversation are not sent to it/).first();
  const folded = page.getByText('Earlier notice', { exact: true });
  await turn('the first message to the other model');
  await page.reload(); // the page reads the chat as it is after that turn
  await page.getByText('the first message to the other model').first().waitFor({ timeout: 60000 });
  const open = await notice.waitFor({ timeout: 15000 }).then(() => true, () => false);
  await ctx.shot('notice-after-its-turn');
  requireAll('notice-after-its-turn', { 'the notice is on the screen': open, 'it is not folded': await folded.count() === 0 });
  await turn('the second message to the other model');
  const foldedLater = await folded.first().waitFor({ timeout: 30000 }).then(() => true, () => false);
  await ctx.shot('notice-after-a-later-turn');
  requireAll('notice-after-a-later-turn', { 'the notice is folded': foldedLater });
}

// The access choice cannot be saved: the message sent after it does not go, and says why. Then a message is edited while its
// choice is being saved: only the edited text goes.
export async function sendWithoutAccess(ctx) {
  const { page } = ctx;
  await slowSaves(ctx);
  const out = path.dirname(ctx.mockLog);
  const file = (name) => path.join(out, name);
  const touch = (name) => calls(command(`touch ${file(name)}`));
  fs.chmodSync(ctx.dataRoot, 0o555); // settings.json can be read there, but not replaced
  await composer(page).fill(touch('sent-in-plan.txt'));
  await choose(page, /^Plan/);
  await page.getByRole('button', { name: 'Send message' }).click();
  const reason = page.getByText('Your message was not sent, because Gormlin could not confirm the access you chose.').first();
  const said = await reason.waitFor({ timeout: 60000 }).then(() => true, () => false);
  await ctx.shot('access-not-saved');
  fs.chmodSync(ctx.dataRoot, 0o755);
  requireAll('access-not-saved', { 'the screen says why': said, 'the message did not go': !fs.existsSync(file('sent-in-plan.txt')) });
  await page.getByRole('button', { name: 'Retry', exact: true }).click();
  await untilTrue(() => fs.existsSync(file('sent-in-plan.txt')), 60000, 'after Retry the message is answered');

  await choose(page, /^Plan/);
  await page.getByRole('button', { name: /^Permission tier: Plan/ }).waitFor({ timeout: 60000 });
  await composer(page).fill(touch('before-edit.txt'));
  const mark = ctx.log.mark();
  await choose(page, /^Full/);
  await composer(page).press('Control+Enter');
  await page.locator('.pendingInbox__actions summary').click();
  await page.getByRole('button', { name: 'Edit', exact: true }).click();
  const field = page.getByLabel('Edit pending message');
  await field.fill(touch('after-edit.txt'));
  const early = ctx.log.after(mark).some(published);
  await untilLine(ctx, mark, published, 60000);
  await page.getByRole('button', { name: /^Permission tier: Full/ }).waitFor({ timeout: 60000 });
  await ctx.shot('editing-while-saved');
  requireAll('editing-while-saved', { 'the edit began before the save ended': !early, 'the edit is still open': await field.isVisible(), 'nothing went': !fs.existsSync(file('before-edit.txt')) });
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await untilTrue(() => fs.existsSync(file('after-edit.txt')), 60000, 'the edited message is answered');
  await page.getByText('calls-done').last().waitFor({ timeout: 30000 });
  await ctx.shot('edited-went');
  requireAll('edited-went', { 'only the edited text went': !fs.existsSync(file('before-edit.txt')) });
}
