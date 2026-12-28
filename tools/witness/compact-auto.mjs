// compact-auto: a chat fills its window and Gormlin compacts it by itself, on the profile first-run setup leaves: no
// .palace.toon, no Palace profile, no earlier handoff. The scripted model (mock-window.mjs) states a window of 64,000 tokens,
// half of it usable, and counts each request. Four parts in one chat, each going on after the compaction: a short question
// after long messages, the same again, a long tool loop, and messages with a picture. In the first three the agent's handoff
// must be taken at the first try; a turn with a picture has no handoff and is summarized.
import fs from 'node:fs';
import path from 'node:path';
import { mono, sleep } from './lib.mjs';
import { requireAll, sendPrompt, untilTrue } from './scenarios.mjs';

export const COMPACT_AUTO_WINDOW = 64000;
const FULL = COMPACT_AUTO_WINDOW / 2;
const filler = (tag, kb) => Array.from({ length: Math.round(kb * 1024 / 64) }, (_, i) => `${tag} ${String(i).padStart(4, '0')} plain words of a long message that a person pasted.`).join('\n');
const rows = (ctx) => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } });
const EVENTS = /automatic handoff generation|controlled compaction (awaiting|handoff recorded|ended|finished|continuation)|summary recovery|context compaction (started|ended)|context compacted|committed_in_place|closeout incomplete|tool.*(failed|refused|error)/i;
const compacted = (records) => records.filter((r) => r.msg === 'conversation.context_rollover.committed_in_place' || (r.msg === 'message: context compaction ended' && r.outcome === 'done'));

// One message, until the chat is quiet again: no Stop button and no model request for 4 s (a continuation turn may follow).
async function turn(ctx, label, prompt, picture) {
  const { page } = ctx;
  const t0 = ctx.log.mark(), from = rows(ctx).length, began = mono();
  if (picture) {
    const chooser = page.waitForEvent('filechooser', { timeout: 10000 });
    await page.getByRole('button', { name: /^Attach file/ }).first().click();
    await (await chooser).setFiles(picture);
    await untilTrue(() => ctx.log.after(t0).some((r) => r.msg === 'image import reply' && r.state === 'ready'), 60000, 'the picture is attached');
  }
  await sendPrompt(ctx, prompt);
  await untilTrue(() => rows(ctx).length > from, 30000, `${label}: a request reached the model`);
  const stop = page.getByRole('button', { name: /^Stop/ });
  let quiet = mono(), seen = rows(ctx).length;
  const pictured = new Set();
  await untilTrue(async () => {
    const now = rows(ctx).length;
    if (now !== seen || await stop.first().isVisible()) { quiet = mono(); seen = now; }
    for (const [what, line] of [['handoff-card', 'message: controlled compaction awaiting agent handoff'], ['summary-card', 'message: context compaction started']]) {
      if (!pictured.has(what) && ctx.log.after(t0).some((r) => r.msg === line)) { pictured.add(what); await sleep(1500); await ctx.shot(`${label}-${what}`); }
    }
    return mono() - quiet > 4000;
  }, 240000, `${label}: the chat is quiet again`);
  const records = ctx.log.after(t0), sizes = rows(ctx).slice(from).filter((r) => r.kind === 'size');
  const done = compacted(records).length;
  if (done || picture) await ctx.shot(`${label}-after`);
  const meter = (await page.getByRole('group', { name: 'Context usage' }).innerText({ timeout: 2000 }).catch(() => 'no meter')).replace(/\s+/g, ' ');
  console.log(`\n--- ${label}: ${Math.round((mono() - began) / 1000)} s, meter "${meter}", requests ${sizes.map((s) => `${s.tokens}${s.handoff_order ? ' (handoff)' : s.summary ? ' (summary)' : ''}${s.pictures ? ` ${s.pictures} pic` : ''}`).join(', ')}`);
  for (const r of records.filter((x) => EVENTS.test(x.msg || ''))) {
    console.log(`  ${r.time.slice(11, 23)} ${r.level} ${r.msg} ${JSON.stringify(Object.fromEntries(['outcome', 'cause', 'effect', 'decision', 'handoff_memory_ref', 'session_memory_ref', 'handoff_memory', 'estimated_tokens_before', 'estimated_tokens_after', 'error'].filter((k) => k in r).map((k) => [k, r[k]])))}`);
  }
  for (const r of rows(ctx).slice(from).filter((x) => x.kind === 'tool-result' && /introspect/.test(x.for || ''))) console.log(`  the handoff call was answered: ${r.content}`);
  return { label, done, sizes, meter, records };
}

const cards = (page) => page.evaluate(() => document.body.innerText.split('\n').filter((l) => /compact|handoff/i.test(l)));
const answered = async (page, words) => { const last = (await page.getByText(/^(mock reply|loop-done \w+)$/).allInnerTexts()).at(-1); return last === words; };

// Messages from make(i, tokens of the request before) until one of them compacts the chat, then two short questions.
async function fill(ctx, name, make) {
  const turns = [];
  for (let i = 1; i <= 10 && !turns.at(-1)?.done; i++) {
    const [prompt, picture] = make(i, turns.at(-1)?.sizes.at(-1).tokens ?? 0);
    turns.push(await turn(ctx, `${name}-${i}`, prompt, picture));
  }
  const compacting = turns.at(-1);
  const reached = await answered(ctx.page, name === 'loop' ? 'loop-done build' : 'mock reply');
  const after = [await turn(ctx, `${name}-next`, `short question after ${name}`), await turn(ctx, `${name}-next2`, `another short question after ${name}`)];
  await ctx.shot(`${name}-went-on`);
  console.log(`\n${name}: rows about compaction on the page:\n  ${(await cards(ctx.page)).join('\n  ')}`);
  console.log(`compact-auto ${name}: ${[...turns, ...after].map((t) => `${t.label} ${t.sizes.at(-1).tokens}${t.done ? ` COMPACTED x${t.done}` : ''}`).join(' | ')}`);
  const refused = compacting.records.some((r) => r.msg === 'message: automatic compaction using summary recovery');
  const handoff = compacting.records.some((r) => r.msg === 'conversation.context_rollover.committed_in_place');
  return {
    [`${name}: the chat was compacted`]: compacting.done > 0,
    ...(name === 'pictures' ? {} : { [`${name}: with the agent's handoff, at the first try`]: handoff && !refused }),
    [`${name}: the message that met the full chat was answered`]: reached,
    [`${name}: the next two were answered too`]: after.every((t) => t.sizes.length > 0) && await answered(ctx.page, 'mock reply'),
    [`${name}: they were small and did not compact again`]: after.every((t) => t.done === 0 && t.sizes.at(-1).tokens < FULL),
  };
}

// The row speaks to a person; the name and number of the database are in it once it is opened.
async function openedRow(ctx) {
  const place = ctx.page.getByText(/Handoff in the Palace: \S+:\d+/).first();
  const row = ctx.page.getByText('Context compacted. This chat continues from its saved handoff.', { exact: true }).first();
  const plain = await row.isVisible() && !await place.isVisible();
  await row.click();
  const opened = await place.waitFor({ timeout: 5000 }).then(() => true, () => false);
  await place.scrollIntoViewIfNeeded().catch(() => {});
  await ctx.shot('row-opened');
  await row.click();
  return { 'the row says in plain words that the chat was compacted': plain, 'the opened row names the place of the handoff': opened };
}

export async function compactAuto(ctx) {
  const picture = path.join(path.dirname(ctx.mockLog), 'compact-picture.png');
  await ctx.page.screenshot({ path: picture });
  const long = (name) => (i, tokens) => [tokens > FULL ? `a short question to a full chat, ${name}` : `long message ${i}\n${filler(`${name}${i}`, 28)}`];
  const seen = {
    ...await fill(ctx, 'first', long('first')),
    ...await openedRow(ctx),
    ...await fill(ctx, 'second', long('second')),
    ...await fill(ctx, 'loop', () => ['please work through it: WITNESS_LOOP build 7']),
    ...await fill(ctx, 'pictures', (i) => [`what is on picture ${i}?\n${filler(`picture${i}`, 24)}`, picture]),
  };
  seen['no row on the page speaks of a failure'] = !(await cards(ctx.page)).some((l) => /failed|nothing was compacted/.test(l));
  for (const [what, ok] of Object.entries(seen)) console.log(`compact-auto: ${ok ? 'yes' : 'NO '} ${what}`);
  ctx.results.push({ name: 'compact-auto', ...seen });
  requireAll('compact-auto', seen);
}
