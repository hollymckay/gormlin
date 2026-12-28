// A person changes the access and the folder while a turn runs, and the turn goes on with them from its next tool call:
// Plan, then Project (it may write), another folder (it writes there), Plan again (it reads, and writes nothing), then
// Full access (it runs a command). Then the same with a helper: the chat goes to Plan while its helper works; the helper
// goes on, can read, and writes nothing more. Then a message that waits on a usage limit while both are changed.
// The folder is changed in gormlin.json, which the app follows while it runs: the chat's own Repository dialog opens the
// system's folder picker, which only the app's own window has.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { admin, connectModel } from './local-model.mjs';
import { choose } from './send-after-access.mjs';
import { requireAll, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const calls = (...list) => `WITNESS_CALLS ${JSON.stringify(list)}`;
const write = (file, more = {}) => ({ name: 'fs', args: { action: 'write', path: file, content: `text of ${path.basename(file)}` }, ...more });
const read = (file) => ({ name: 'fs', args: { action: 'read', path: file } });

export async function accessInTurn(ctx) {
  const { page } = ctx;
  const out = path.dirname(ctx.mockLog);
  const [first, second] = ['first-folder', 'second-folder'].map((name) => path.join(out, name));
  for (const folder of [first, second]) execFileSync('git', ['init', '-q', folder]);
  fs.writeFileSync(path.join(first, 'start.txt'), 'text of start.txt');
  await ctx.restartApp(undefined, { cwd: first });

  const gate = (name) => path.join(out, `go-${name}`);
  const go = (name) => fs.writeFileSync(gate(name), '');
  const results = () => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l)).filter((r) => r.kind === 'tool-result' && !/^call_wit_tool_search/.test(r.for)).map((r) => r.content);
  const answered = (n) => untilTrue(() => results().length >= n, 60000, `${n} tool results`);
  const there = (folder, name) => fs.existsSync(path.join(folder, name));
  const access = async (option, name) => {
    await choose(page, option);
    await page.getByRole('button', { name: new RegExp(`^Permission tier: ${name}`) }).waitFor({ timeout: 30000 });
  };

  const latest = async () => { // the newest row, as a person scrolls to it
    const jump = page.getByRole('button', { name: /jump to latest/ });
    if (await jump.isVisible()) await jump.click();
    await jump.waitFor({ state: 'hidden', timeout: 10000 });
  };

  const folder = (name) => {
    const mark = ctx.log.mark();
    fs.writeFileSync(path.join(ctx.dataRoot, 'gormlin.json'), JSON.stringify({ tools: { workspace: name } }));
    return untilLine(ctx, mark, (r) => r.msg === 'configuration published', 30000);
  };

  await access(/^Plan/, 'Plan');
  await sendPrompt(ctx, calls(read('start.txt'), write('in-project.txt', { after: gate('project') }), write('in-second.txt', { after: gate('folder') }),
    write('in-plan.txt', { after: gate('plan') }), read('in-second.txt'), { name: 'exec', args: { command: 'touch in-full.txt' }, after: gate('full') }));
  await answered(1);
  await access(/^Project/, 'Project');
  go('project');
  await answered(2);
  await ctx.shot('project-writes');
  const followed = await folder(second);
  go('folder');
  await answered(3);
  await access(/^Plan/, 'Plan');
  go('plan');
  await answered(5);
  await ctx.shot('plan-reads');
  const readInPlan = results()[4].includes('text of in-second.txt');
  await access(/^Full/, 'Full');
  go('full');
  await page.getByText('calls-done').last().waitFor({ timeout: 60000 });
  await ctx.shot('turn-ended');
  console.log(`access-in-turn: tool results\n${results().map((r, i) => `  ${i + 1}: ${r.slice(0, 260)}`).join('\n')}`);
  requireAll('access-in-turn', { 'the app followed the folder': Boolean(followed), 'after Project the turn wrote in the first folder': there(first, 'in-project.txt'),
    'after the change it wrote in the second folder': there(second, 'in-second.txt') && !there(first, 'in-second.txt'),
    'after Plan it wrote nothing': !there(first, 'in-plan.txt') && !there(second, 'in-plan.txt'), 'in Plan it went on reading': readInPlan,
    'after Full access its command ran in the second folder': there(second, 'in-full.txt') });

  // A message sent while a turn runs waits for its end. The folder is changed in between: the message's own turn uses the new one.
  const count = await page.getByText('calls-done').count();
  await sendPrompt(ctx, calls(read('in-second.txt'), { ...read('in-second.txt'), after: gate('queue') }));
  await answered(7);
  await page.getByLabel('Message', { exact: true }).fill(calls(write('after-waiting-turn.txt')));
  await page.getByRole('button', { name: 'Send message to the running agent' }).click();
  await folder(first);
  await ctx.shot('message-queued');
  go('queue');
  await untilTrue(() => there(first, 'after-waiting-turn.txt') || there(second, 'after-waiting-turn.txt'), 60000, 'the queued message wrote its file');
  await untilTrue(async () => await page.getByText('calls-done').count() > count, 30000, 'its turn ended');
  await ctx.shot('queued-went');
  requireAll('access-in-turn queued', { 'it wrote in the folder chosen while it waited': there(first, 'after-waiting-turn.txt') && !there(second, 'after-waiting-turn.txt') });
  await folder(second);

  const before = results().length;
  const helper = (name) => path.join(second, name);
  await sendPrompt(ctx, calls({ name: 'spawn_agent', args: { standing_agent_id: 'agent:prime:main', title: 'witness helper',
    input: calls(write(helper('helper-full.txt')), write(helper('helper-plan.txt'), { after: gate('helper') }), read(helper('helper-full.txt'))) } }));
  await untilTrue(() => there(second, 'helper-full.txt'), 60000, 'the helper wrote its first file');
  await access(/^Plan/, 'Plan');
  await ctx.shot('helper-running');
  go('helper');
  const helperRead = () => results().slice(before).some((r) => r.includes('text of helper-full.txt') && !r.includes('helper-plan.txt'));
  await untilTrue(helperRead, 60000, 'the helper read its file in Plan').catch((e) => console.log(e.message));
  const card = page.locator('[aria-label^="Child result from"]').first();
  const ended = await card.waitFor({ timeout: 60000 }).then(() => true, () => false);
  await ctx.shot('helper-ended');
  console.log(`access-in-turn helper: tool results\n${results().slice(before).map((r, i) => `  ${i + 1}: ${r.slice(0, 260)}`).join('\n')}`);
  requireAll('access-in-turn helper', { 'it wrote nothing after Plan': !there(second, 'helper-plan.txt'), 'it went on reading': helperRead(), 'it ended with its answer': ended });

  // A message that waits on a usage limit: sent in Plan, and while it waits the person chooses Full access and the first folder.
  // Once the person raises the limit it goes on with those. A model of this computer only warns at its limit, so the scripted
  // model is connected once more as one that costs money.
  await connectModel(page, ctx.mock.port, 'custom', 'witness-priced-not-a-secret'); // one key connects one account
  await page.getByRole('button', { name: /^Selected model for next message/ }).click();
  await page.locator('.gormlinComposer__modelChoice', { hasText: 'connection 2' }).click();
  await ctx.shot('priced-model');
  await admin(page, 'Usage & limits');
  const limits = page.getByRole('region', { name: 'Policy limits administration' });
  const models = limits.getByLabel('Route and model');
  const both = async () => await models.locator('option').count() > 1;
  if (!await untilTrue(both, 10000, 'both accounts').then(() => true, () => false)) { // opened right after a settings change, the page keeps an old list
    await ctx.shot('limits-without-the-new-account');
    await page.getByRole('tab', { name: 'Chat', exact: true }).click(); // for a priced account the page has no button that reads the models again
    await admin(page, 'Usage & limits');
  }
  await untilTrue(both, 60000, 'both accounts are in the limits form');
  // The local account only offers a time limit; the other one a cost limit, or a request limit when the app sees no price for it.
  const cost = limits.getByLabel('Estimated API cost ceiling');
  const requests = limits.getByLabel('Request limit');
  for (const value of await models.locator('option').evaluateAll((list) => list.map((o) => o.value))) {
    await models.selectOption(value);
    if (await cost.or(requests).first().isVisible()) break;
  }
  const byCost = await cost.isVisible();
  await (byCost ? cost : requests).fill('0', { timeout: 30000 });
  if (byCost) await limits.getByLabel('Currency').fill('USD');
  await limits.getByLabel('UTC start').fill('2020-01-01T00:00:00');
  await limits.getByLabel('UTC end').fill('2090-01-01T00:00:00');
  await limits.getByLabel('Enabled').check();
  await limits.getByRole('button', { name: byCost ? 'Save estimated-money limit' : 'Save request limit' }).click();
  await limits.getByText('Saved.', { exact: true }).waitFor({ timeout: 30000 });
  await page.getByRole('tab', { name: 'Chat', exact: true }).click();
  await sendPrompt(ctx, calls({ name: 'exec', args: { command: 'touch after-waiting.txt' } }));
  const ruling = page.getByRole('button', { name: 'Open the ruling' });
  await ruling.waitFor({ timeout: 60000 });
  await access(/^Full/, 'Full');
  await folder(first);
  await latest();
  await ctx.shot('message-waits');
  await ruling.click();
  const limitCard = page.getByRole('article', { name: 'Pending ceiling ruling' });
  await limitCard.getByLabel(byCost ? 'New estimated API cost in USD' : 'New request limit').fill('1000');
  await limitCard.getByRole('button', { name: 'Raise the ceiling' }).click();
  await untilTrue(() => there(first, 'after-waiting.txt') || there(second, 'after-waiting.txt'), 60000, 'the command of the message that waited').catch((e) => console.log(e.message));
  await page.getByRole('tab', { name: 'Chat', exact: true }).click();
  await page.getByRole('button', { name: 'Stop current chat' }).waitFor({ state: 'hidden', timeout: 30000 });
  await latest();
  await ctx.shot('message-went-on');
  console.log(`access-in-turn waiting: the last tool result ${results().at(-1).slice(0, 260)}`);
  requireAll('access-in-turn waiting', { 'it went on with Full access in the first folder': there(first, 'after-waiting.txt') });
}
