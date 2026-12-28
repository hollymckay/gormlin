// A chat has its own folder, and the app another as its default. A helper that chat starts with Full access writes in the
// chat's folder. Then the folder is deleted while a turn runs, once alone and once with the default folder: the tools say
// that it is gone, nothing is written anywhere else, and the reply ends as usual. Then the helper's own chat goes to Plan,
// takes a message, and goes back to Project while it works on it.
// The chat's folder is written into gormlin.json, which the app follows: the Repository dialog opens the system's folder
// picker, which only the app's own window has.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { choose } from './send-after-access.mjs';
import { requireAll, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const calls = (...list) => `WITNESS_CALLS ${JSON.stringify(list)}`;
const write = (file, more = {}) => ({ name: 'fs', args: { action: 'write', path: file, content: `text of ${path.basename(file)}` }, ...more });
const read = (file) => ({ name: 'fs', args: { action: 'read', path: file } });

export async function helperAndFolder(ctx) {
  const { page } = ctx;
  const out = path.dirname(ctx.mockLog);
  const [usual, chosen] = ['default-folder', 'chat-folder'].map((name) => path.join(out, name));
  const make = (folder) => { execFileSync('git', ['init', '-q', folder]); fs.writeFileSync(path.join(folder, 'start.txt'), 'text of start.txt'); };
  const remove = (folder) => fs.rmSync(folder, { recursive: true, force: true });
  const there = (folder, name) => fs.existsSync(path.join(folder, name));
  const gate = (name) => path.join(out, `go-hf-${name}`);
  const go = (name) => fs.writeFileSync(gate(name), '');
  const results = () => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l)).filter((r) => r.kind === 'tool-result' && !/^call_wit_tool_search/.test(r.for)).map((r) => r.content);
  const since = (n) => results().slice(n);
  const tell = (title, n) => console.log(`helper-and-folder ${title}: tool results\n${since(n).map((r, i) => `  ${i + 1}: ${r.slice(0, 260)}`).join('\n')}`);
  const committed = (r) => r.msg === 'conversation commit' && r.outcome === 'completed';
  const access = async (option) => {
    const mark = ctx.log.mark();
    await choose(page, option);
    if (!await untilLine(ctx, mark, (r) => r.msg === 'configuration published', 30000)) throw new Error('the access was not saved');
  };

  const quiet = () => page.getByRole('button', { name: 'Stop current chat' }).waitFor({ state: 'hidden', timeout: 30000 });

  make(usual); make(chosen);
  await page.locator('[data-session-picker]').click(); // a chat of its own: an earlier walk's helper is in the open one
  await page.locator('.conversationWorkflowControls__actions').getByRole('button', { name: 'New conversation' }).click();
  await sleep(2500);
  await page.locator('[data-transcript-row-id]').first().waitFor({ state: 'hidden', timeout: 30000 });
  const first = ctx.log.mark();
  await sendPrompt(ctx, 'hello');
  await untilLine(ctx, first, committed, 60000);
  const chat = ctx.log.after(first).find((r) => r.msg === 'conversation.dispatch.admitted')?.conversation_id;
  if (!chat) throw new Error('the chat has no id in the log');
  const settings = (more) => fs.writeFileSync(path.join(ctx.dataRoot, 'gormlin.json'), JSON.stringify({ tools: { workspace: usual }, ...more }));
  const mark = ctx.log.mark();
  settings({ conversation_workspaces: { [chat]: { path: chosen, revision: 1 } } });
  if (!await untilLine(ctx, mark, (r) => r.msg === 'configuration published', 30000)) throw new Error('the app did not follow gormlin.json');

  // The helper starts in the chat's folder.
  if (!await page.getByRole('button', { name: /^Permission tier: Full/ }).isVisible()) await access(/^Full/);
  let before = results().length;
  await sendPrompt(ctx, calls(write('from-chat.txt'), { name: 'spawn_agent', args: { standing_agent_id: 'agent:prime:main', title: 'witness helper', input: calls(write('from-helper.txt')) } }));
  const card = page.locator('[aria-label^="Child result from"]').first();
  await card.waitFor({ timeout: 60000 });
  await quiet();
  await ctx.shot('helper-in-the-chats-folder');
  tell('start', before);
  const seen = { 'the chat wrote in its own folder': there(chosen, 'from-chat.txt') && !there(usual, 'from-chat.txt'),
    'its helper wrote in the same folder': there(chosen, 'from-helper.txt') && !there(usual, 'from-helper.txt') };

  // The folder is deleted while a turn runs.
  const gone = async (name, folders) => {
    before = results().length;
    const ended = await page.getByText('calls-done', { exact: true }).count();
    await sendPrompt(ctx, calls(read('start.txt'), write(`${name}.txt`, { after: gate(name) }), write(path.join(chosen, `${name}-by-path.txt`)), { name: 'exec', args: { command: `touch ${name}-command.txt` } }));
    await untilTrue(() => since(before).length >= 1, 60000, 'the first read');
    folders.forEach(remove);
    go(name);
    const finished = await untilTrue(async () => await page.getByText('calls-done', { exact: true }).count() > ended, 60000, 'the reply ended').then(() => true, () => false);
    await quiet();
    await ctx.shot(name);
    tell(name, before);
    const said = since(before).slice(1);
    seen[`${name}: each of the three tools says that the folder is gone`] = said.length === 3 && said.every((r) => r.includes('is gone'));
    seen[`${name}: the folder was not made again`] = !fs.existsSync(chosen);
    seen[`${name}: nothing was written in the default folder`] = !['.txt', '-by-path.txt', '-command.txt'].some((end) => there(usual, name + end));
    seen[`${name}: the reply ended`] = finished;
  };
  await gone('folder-gone', [chosen]);
  make(chosen);
  await gone('both-folders-gone', [chosen, usual]);
  make(chosen); make(usual);

  // The helper's own chat goes to Plan, takes a message, and goes back to Project while it works on it.
  await card.scrollIntoViewIfNeeded();
  await card.click();
  await page.getByRole('button', { name: 'Open child conversation' }).first().click();
  await card.waitFor({ state: 'hidden', timeout: 30000 }); // the helper's own chat is on the screen
  await access(/^Plan/);
  before = results().length;
  await sendPrompt(ctx, calls(write('helper-in-plan.txt'), write('helper-in-project.txt', { after: gate('project') })));
  await untilTrue(() => since(before).length >= 1, 60000, 'the write in Plan');
  await ctx.shot('helper-in-plan');
  await access(/^Project/);
  go('project');
  await untilTrue(() => since(before).length >= 2, 60000, 'the write in Project');
  await page.getByText('calls-done', { exact: true }).last().waitFor({ timeout: 30000 });
  await ctx.shot('helper-back-in-project');
  tell('helper in its own chat', before);
  seen['in Plan the helper wrote nothing'] = !there(chosen, 'helper-in-plan.txt');
  seen['back in Project it wrote in the folder of the chat'] = there(chosen, 'helper-in-project.txt') && !there(usual, 'helper-in-project.txt');
  settings();
  requireAll('helper-and-folder', seen);
}
