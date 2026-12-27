import fs from 'node:fs';
import { sendPrompt, untilTrue, recordLine, requireAll } from './scenarios.mjs';
import { sleep } from './lib.mjs';

// Esc's take-back asks the host first, so the text is not in the message box at once.
// An Esc pressed before it is there acts on the same queued message again and stops nothing.
const waitTakenBack = ctx => untilTrue(async () => /queue takeback unique/.test(await ctx.page.getByLabel('Message', {exact:true}).innerText()), 10000, 'the queued message is back in the message box');
const rows = ctx => fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map(x => JSON.parse(x)) : [];
export async function phase1Queue(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, 'witness idle delivery probe');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && r.prompt?.startsWith('witness idle delivery probe')), 30000, 'idle request');
  await sleep(2000);
  await ctx.shot('w1-idle-delivered');
  console.log('W1 idle logs:', JSON.stringify(ctx.log.after(mark).filter(r => /conversation.send.hold|conversation.inbox.delivery/.test(r.msg || ''))));
  await sendPrompt(ctx, 'witness WITNESS_SLOW 25');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && /WITNESS_SLOW 25/.test(r.prompt)), 30000, 'slow request');
  await sendPrompt(ctx, 'witness queue takeback unique');
  await ctx.page.getByText(/Queued/).first().waitFor({timeout:10000});
  await ctx.shot('w1-queued');
  await sleep(2000);
  await ctx.page.getByLabel('Message', {exact:true}).focus();
  await ctx.page.keyboard.press('Escape');
  await ctx.shot('w1-escape');
  await sleep(27000);
  console.log('W1 queue mock rows:', JSON.stringify(rows(ctx).filter(r => /queue takeback unique/.test(r.prompt || ''))));
  console.log('W1 logs:', JSON.stringify(ctx.log.after(mark).filter(r => /conversation.send.hold|conversation.inbox|conversation.stop/.test(r.msg || ''))));
  requireAll('phase1-queue', { 'the message Escape took back never reaches the model': !rows(ctx).some(r => r.kind === 'chat' && /queue takeback unique/.test(r.prompt || '')) });
}

export async function phase1Stop(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, 'witness WITNESS_SLOW 30');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && /WITNESS_SLOW 30/.test(r.prompt)), 30000, 'slow request');
  await sendPrompt(ctx, 'witness stopped unique');
  await ctx.page.getByText(/Queued/).first().waitFor({timeout:10000});
  await ctx.shot('w2-queued');
  await ctx.page.getByRole('button', {name:'Stop current chat'}).click();
  await ctx.shot('w2-stopped');
  await sleep(3000);
  await sendPrompt(ctx, 'witness next request probe');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && r.prompt?.startsWith('witness next request probe')), 30000, 'next request');
  await ctx.shot('w2-next-request');
  console.log('W2 mock:', JSON.stringify(rows(ctx).filter(r => r.kind === 'chat' && /witness next request probe/.test(r.prompt || ''))));
  console.log('W2 logs:', JSON.stringify(ctx.log.after(mark).filter(r => /stopped|conversation.inbox|conversation.stop/.test(r.msg || ''))));
  const next = rows(ctx).find(r => r.kind === 'chat' && r.prompt?.startsWith('witness next request probe'));
  requireAll('phase1-stop', { 'the queued message is in the next request': next.witness_history.some(m => m.role === 'user' && m.content.startsWith('witness stopped unique')) });
}

// The mock's /never-load page was read, with all 30 characters of its text.
const readable = (r) => r?.outcome === 'ok' && r.unfinished && r.total_chars === 'Witness readable article text.'.length;
export async function phase1Fetch(ctx) {
  for (const [label, url] of [['plain','https://muxup.com/2026q1/per-query-energy-consumption-of-llms'], ['fixture',`http://127.0.0.1:${ctx.mock.port}/never-load`], ['challenge','https://www.merriam-webster.com/']]) {
    const mark = ctx.log.mark();
    await sendPrompt(ctx, `witness WITNESS_FETCH ${url}`);
    const result = await recordLine(ctx, mark, /web_fetch finished/, 45000);
    await ctx.shot(`w3-${label}`);
    console.log(`W3 ${label} result:`, JSON.stringify(result));
    console.log(`W3 ${label} mock:`, JSON.stringify(rows(ctx).filter(r => r.kind === 'tool-result').slice(-3)));
    // The other two are pages on the internet, whose answer is not this app's.
    if (label === 'fixture') requireAll('phase1-fetch', { 'a page that never finishes loading is read': readable(result) });
    if (!result) { await ctx.page.getByRole('button', {name:'Stop current chat'}).click().catch(() => {}); await sleep(3000); }
    else await sleep(2000);
  }
}

export async function phase1Checkpoint(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, 'witness history before summary');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && r.prompt?.startsWith('witness history before summary')), 30000, 'initial request');
  await sleep(2000);
  await sendPrompt(ctx, 'witness compact WITNESS_COMPACT');
  const committed = await recordLine(ctx, mark, /context_rollover\.committed_in_place/, 60000);
  if (!committed) throw new Error('checkpoint not committed');
  await ctx.shot('w4-checkpoint');
  await sendPrompt(ctx, 'witness after checkpoint');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && r.prompt?.startsWith('witness after checkpoint')), 30000, 'post-checkpoint request');
  await sleep(1000);
  await ctx.shot('w4-after');
  console.log('W4 log:', JSON.stringify(ctx.log.after(mark).filter(r => /history|checkpoint|transcript/i.test(r.msg || ''))));
}

export async function phase1Stall(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, 'witness stopped unique WITNESS_STALL 90');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'stall-start' && /stopped unique/.test(r.prompt)), 30000, 'stall request');
  const delivered = await recordLine(ctx, mark, /conversation.inbox.delivery/, 25000);
  console.log('STALL delivery:', JSON.stringify(delivered));
  await ctx.shot('stall-before-stop');
  console.log('STALL DOM:', await ctx.page.locator('body').innerText());
  if (!delivered || delivered.state !== 'delivered') throw new Error('stalled request not delivered; cannot stop past delivery');
  await ctx.page.getByRole('button', {name:'Stop current chat'}).click();
  await sleep(2000);
  await ctx.shot('stall-after-stop');
  await sendPrompt(ctx, 'witness next request probe');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && r.prompt?.startsWith('witness next request probe')), 30000, 'next request');
  await sleep(1500);
  await ctx.shot('stall-next');
  const next = rows(ctx).find(r => r.kind === 'chat' && /witness next request probe/.test(r.prompt || ''));
  console.log('STALL next:', JSON.stringify(next));
  const history = next?.witness_history || [];
  if (!history.some(m => m.role === 'user' && m.content.includes('witness stopped unique WITNESS_STALL 90')) || !history.some(m => m.role === 'assistant' && m.content.includes('[Turn stopped by the operator before I replied. Their message above was received; no tools ran and nothing was said in this turn. Their next message says what to do now.]'))) throw new Error('stopped message or marker missing from next request');
  console.log('STALL logs:', JSON.stringify(ctx.log.after(mark).filter(r => /stopped|conversation.inbox|conversation.stop/.test(r.msg || ''))));
}
export async function phase1FetchId(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, `witness WITNESS_FETCH http://127.0.0.1:${ctx.mock.port}/never-load`);
  const finished = await recordLine(ctx, mark, /web_fetch finished/, 45000);
  await ctx.shot('fetch-id');
  console.log('FETCH logs:', JSON.stringify(ctx.log.after(mark).filter(r => /web_fetch/.test(r.msg || ''))));
  const began = ctx.log.after(mark).find(r => r.msg === 'web_fetch started');
  requireAll('phase1-fetch-id', { 'the page is read': readable(finished), 'its start and end carry one fetch id': began?.fetch_id && began.fetch_id === finished?.fetch_id });
}

export async function phase1Escape(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, 'witness stopped unique escape WITNESS_STALL 90');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'stall-start' && /unique escape/.test(r.prompt)), 30000, 'escape stall request');
  const delivered = await recordLine(ctx, mark, /conversation.inbox.delivery/, 25000);
  console.log('ESC delivery:', JSON.stringify(delivered));
  await ctx.shot('escape-delivered');
  console.log('ESC DOM:', await ctx.page.locator('body').innerText());
  if (!delivered || delivered.state !== 'delivered') throw new Error('stall not delivered');
  await sendPrompt(ctx, 'witness queue takeback unique');
  await ctx.page.getByText(/Queued/).first().waitFor({timeout:10000});
  await ctx.shot('escape-queued');
  await sleep(2000);
  await ctx.page.getByLabel('Message', {exact:true}).focus();
  await ctx.page.keyboard.press('Escape');
  await waitTakenBack(ctx);
  await ctx.shot('escape-taken-back');
  const takenBack = await ctx.page.getByLabel('Message', {exact:true}).innerText();
  console.log('ESC composer after takeback:', takenBack);
  await ctx.page.getByLabel('Message', {exact:true}).fill('');
  await ctx.page.keyboard.press('Escape');
  await sleep(2000);
  await ctx.shot('escape-stopped');
  await sendPrompt(ctx, 'witness escape next request');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && /witness escape next request/.test(r.prompt || '')), 30000, 'escape next request');
  console.log('ESC next:', JSON.stringify(rows(ctx).filter(r => /witness escape next request/.test(r.prompt || ''))));
  console.log('ESC logs:', JSON.stringify(ctx.log.after(mark).filter(r => /conversation.inbox|conversation.stop|stopped turns/.test(r.msg || ''))));
  const next = rows(ctx).find(r => r.kind === 'chat' && /witness escape next request/.test(r.prompt || ''));
  requireAll('phase1-escape', {
    'Escape puts the queued message back in the composer': takenBack.trim() === 'witness queue takeback unique',
    'a second Escape stops the turn': next.witness_history.some(m => m.role === 'assistant' && m.content.startsWith('[Turn stopped by the operator')),
  });
}

export async function phase1QueueSibling(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, 'witness stopped unique sibling WITNESS_STALL 90');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'stall-start' && /unique sibling/.test(r.prompt)), 30000, 'sibling stall');
  await sendPrompt(ctx, 'witness queue takeback unique');
  await ctx.page.getByText(/Queued/).first().waitFor({timeout:10000});
  await ctx.shot('queued-held');
  await ctx.page.getByLabel('Message', {exact:true}).focus();
  await ctx.page.keyboard.press('Escape');
  await waitTakenBack(ctx);
  await ctx.shot('queue-taken-back');
  const takenBack = await ctx.page.getByLabel('Message', {exact:true}).innerText();
  console.log('QUEUE composer:', takenBack);
  requireAll('phase1-queue-sibling', { 'Escape puts the queued message back in the composer': takenBack.trim() === 'witness queue takeback unique' });
  await ctx.page.getByLabel('Message', {exact:true}).fill('');
  await sendPrompt(ctx, '/new');
  await sleep(1500);
  await sendPrompt(ctx, 'witness sibling delivery unique');
  await untilTrue(() => rows(ctx).some(r => r.kind === 'chat' && /sibling delivery unique/.test(r.prompt || '')), 30000, 'sibling request');
  await sleep(2000);
  await ctx.shot('sibling-delivered');
  console.log('SIBLING logs:', JSON.stringify(ctx.log.after(mark).filter(r => /conversation.inbox.delivery|conversation.stop/.test(r.msg || ''))));
}

export async function phase1Progress(ctx) {
  const mark = ctx.log.mark();
  await sendPrompt(ctx, `witness WITNESS_FETCH http://127.0.0.1:${ctx.mock.port}/never-progress`);
  const progress = await recordLine(ctx, mark, /web_fetch still loading/, 40000);
  await ctx.shot('fetch-progress');
  console.log('PROGRESS:', JSON.stringify(progress));
  await ctx.page.getByRole('button', {name:'Stop current chat'}).click();
  await sleep(3000);
  console.log('PROGRESS logs:', JSON.stringify(ctx.log.after(mark).filter(r => /web_fetch/.test(r.msg || ''))));
  const ended = ctx.log.after(mark).find(r => r.msg === 'web_fetch finished');
  requireAll('phase1-progress', { 'the log says the page is still loading': progress, 'Stop ends the fetch': ended?.code === 'ERR-WEB-FETCH-CANCELLED' });
}
