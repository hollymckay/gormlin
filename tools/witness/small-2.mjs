// Four small fixes seen in the app: the Board's review area (gormlin_bugs:617), a file name with letters outside
// ASCII (520), a command in a folder that is not there (450) and the 8-character run id (551, 299).
import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { sleep } from './lib.mjs';
import { alive, reap, requireAll, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const calls = (...list) => `WITNESS_CALLS ${JSON.stringify(list.map(([name, args]) => ({ name, args })))}`;
const outDirOf = (ctx) => path.dirname(ctx.mockLog);
const toolResults = (ctx) => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean)
  .map((l) => { try { return JSON.parse(l); } catch { return {}; } }).filter((r) => r.kind === 'tool-result' && !/^call_wit_tool_search_/.test(r.for || ''));

// The text a tool result gave the model, for the call made after `seen` earlier results.
async function nextToolResult(ctx, seen, what) {
  await untilTrue(() => toolResults(ctx).length > seen, 60000, `the model got the result of ${what}`);
  return toolResults(ctx)[seen].content || '';
}

// A PNG of one colour, width x height, so a picture wider than any screen can be made without a library.
function png(width, height) {
  const chunk = (type, data) => {
    const body = Buffer.concat([Buffer.from(type), data]);
    const out = Buffer.alloc(body.length + 8);
    out.writeUInt32BE(data.length, 0); body.copy(out, 4); out.writeUInt32BE(zlib.crc32(body), body.length + 4);
    return out;
  };
  const head = Buffer.alloc(13); head.writeUInt32BE(width, 0); head.writeUInt32BE(height, 4); head[8] = 8; head[9] = 2;
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(width * 3, 0x7f)]);
  return Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk('IHDR', head),
    chunk('IDAT', zlib.deflateSync(Buffer.concat(Array.from({ length: height }, () => row)))), chunk('IEND', Buffer.alloc(0))]);
}

const markdown = (title) => ['artifact', { action: 'create', title, filename: `${title}.md`, content: `# ${title}\n\nA note the Board opens.\n` }];

// 617: with nothing chosen the Board has no review area; an artifact opens in it; Close and Escape close it again.
export async function boardClose(ctx) {
  const { page } = ctx;
  await page.getByRole('tab', { name: /^Board/ }).first().click();
  const area = page.locator('.boardReviewLayout__review');
  const splitter = page.locator('.boardReviewLayout__splitter');
  await sleep(1500);
  await ctx.shot('board-nothing-chosen');
  requireAll('board-close', { 'no review area while nothing is chosen': !(await area.isVisible()) && (await splitter.count()) === 0 });
  // A chat tab dragged onto the Board: the empty review area is drawn while the drag lasts (a target to drop on), gone again after it.
  const tab = page.locator('.chat-tab-strip__tab').first();
  const box = await tab.boundingBox();
  if (box !== null) {
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width / 2 + 40, box.y + box.height / 2 + 120, { steps: 8 });
    await page.mouse.move(box.x + box.width / 2 + 60, box.y + box.height / 2 + 240, { steps: 8 });
    await untilTrue(async () => await area.isVisible(), 5000, 'the review area drawn during a chat tab drag').catch(() => {});
    const during = await area.isVisible();
    const targets = await page.locator('.boardPaneDragLayer__target').count();
    await ctx.shot('board-tab-drag');
    await page.keyboard.press('Escape');
    await page.mouse.up();
    await untilTrue(async () => !(await area.isVisible()), 5000, 'the review area gone after the drag was cancelled').catch(() => {});
    console.log(`board-close: chat tab drag: review area visible during ${during}, drop targets ${targets}, visible after ${await area.isVisible()}`);
    requireAll('board-close', { 'the review area is drawn during a chat tab drag': during, 'the review area is a drop target': targets >= 2,
      'the review area is gone after the drag': !(await area.isVisible()) });
  }
  const viewerClose = page.locator('.boardArtifactSlot__viewer').getByRole('button', { name: 'Close', exact: true });
  const shown = async (title) => {
    await page.getByRole('tab', { name: /^Board/ }).first().click();
    await viewerClose.waitFor({ state: 'visible', timeout: 30000 });
    await untilTrue(async () => (await area.isVisible()) && (await page.locator('.boardArtifactSlot__viewer').innerText()).includes(title), 15000, `${title} in the Board slot`);
  };
  const gone = (what) => untilTrue(async () => !(await area.isVisible()) && (await splitter.count()) === 0, 10000, `the review area gone after ${what}`);

  await sendPrompt(ctx, calls(markdown('witness close note')));
  await shown('witness close note');
  await ctx.shot('board-artifact-open');
  await viewerClose.click();
  await gone('Close');
  await ctx.shot('board-artifact-closed');

  await sendPrompt(ctx, calls(markdown('witness escape note')));
  await shown('witness escape note');
  await viewerClose.focus();
  await page.keyboard.press('Escape');
  await gone('Escape');

  // A picture wider than the screen: its card in the chat and the Board slot show it scaled to fit, not at its own 3000 px.
  const file = path.join(outDirOf(ctx), 'witness-wide.png');
  fs.writeFileSync(file, png(3000, 40));
  await sendPrompt(ctx, calls(['artifact', { action: 'create', title: 'witness wide picture', filename: 'witness-wide.png', path: file }]));
  const card = page.locator('article[data-artifact-family="image"]').last();
  await card.locator('img').first().waitFor({ state: 'visible', timeout: 60000 });
  const inChat = await card.locator('img').first().boundingBox();
  await card.getByRole('button', { name: 'Open', exact: true }).click();
  await page.getByRole('tab', { name: /^Board/ }).first().click();
  const picture = page.locator('.boardArtifactSlot__viewer img').first();
  await picture.waitFor({ state: 'visible', timeout: 30000 });
  const inSlot = await picture.boundingBox();
  const natural = await picture.evaluate((img) => img.naturalWidth);
  const room = (await page.locator('.boardArtifactSlot__viewer').boundingBox())?.width ?? 0;
  await ctx.shot('board-wide-picture');
  console.log(`board-close: picture widths: chat card ${Math.round(inChat?.width ?? -1)}, Board slot ${Math.round(inSlot?.width ?? -1)} of ${Math.round(room)} px of room, file ${natural}`);
  requireAll('board-close', { 'the picture in the Board slot fits its slot': inSlot !== null && inSlot.width <= room });
  await viewerClose.click();
  await gone('Close on the picture');
}

// 520: a download whose name has an umlaut and Japanese letters keeps its name.
export async function fileNameDownload(ctx) {
  const { page } = ctx;
  const name = 'Überblick 日本.pdf';
  const file = path.join(outDirOf(ctx), 'witness-pdf-source.pdf');
  fs.writeFileSync(file, '%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]>>endobj\ntrailer<</Root 1 0 R/Size 4>>\n%%EOF\n');
  await sendPrompt(ctx, calls(['artifact', { action: 'create', title: 'witness umlaut', filename: name, path: file }]));
  const card = page.locator('article[data-artifact-family="pdf"]').last();
  const link = card.getByRole('link', { name: 'Download' });
  await link.waitFor({ state: 'visible', timeout: 60000 });
  const href = await link.getAttribute('href');
  const asked = new URL(href, page.url()).searchParams.get('filename');
  const [download] = await Promise.all([page.waitForEvent('download', { timeout: 30000 }), link.click()]);
  const reply = await page.request.get(new URL(href, page.url()).href);
  const disposition = reply.headers()['content-disposition'] || '';
  console.log(`file-name-download: link asks for ${JSON.stringify(asked)}; header ${disposition}; saved as ${JSON.stringify(download.suggestedFilename())}`);
  requireAll('file-name-download', { 'the link asks for the name': asked === name,
    'the header carries the name encoded': disposition.includes(`filename*=utf-8''${encodeURIComponent(name)}`),
    'the file is saved under its name': download.suggestedFilename() === name });
}

// 450: a command in a folder that is not there gives the agent one plain sentence and the Diagnostics log no error.
export async function execMissingFolder(ctx) {
  const dir = path.join(ctx.dataRoot, 'no-such-folder');
  const t0 = ctx.log.mark();
  const seen = toolResults(ctx).length;
  await sendPrompt(ctx, calls(['exec', { command: 'echo hi', workdir: dir }]));
  const answer = await nextToolResult(ctx, seen, 'exec in a missing folder');
  await sleep(2000);
  const errors = ctx.log.after(t0).filter((r) => r.level === 'ERROR');
  console.log(`exec-missing-folder: the model got ${JSON.stringify(answer.slice(0, 200))}; ERROR records: ${errors.map((r) => r.msg).join(' | ') || 'none'}`);
  await ctx.shot('exec-missing-folder');
  requireAll('exec-missing-folder', { 'the agent got the plain sentence': answer.includes(`The working directory ${dir} does not exist.`),
    'Diagnostics got no job dependency row': !errors.some((r) => /job dependency failed/.test(r.msg || '')) });
}

// 551, 299: dag status answers for the first 8 characters of a run id.
export async function dagShortId(ctx) {
  const secs = 4;
  const t0 = ctx.log.mark();
  await sendPrompt(ctx, `witness shortid WITNESS_DAG ${secs}`);
  const made = await untilLine(ctx, t0, (r) => r.module === 'dag' && /^[0-9a-f]{32}$/.test(r.run_id || ''), 60000);
  if (!made) throw new Error('dag-short-id: no run was made');
  const id = made.run_id;
  await untilTrue(() => alive(secs) > 0, 30000, `sleep ${secs} started`);
  const seen = toolResults(ctx).length;
  await sendPrompt(ctx, calls(['dag', { action: 'status', run_id: id.slice(0, 8) }]));
  const answer = await nextToolResult(ctx, seen, `dag status ${id.slice(0, 8)}`);
  const missing = await (async () => {
    const before = toolResults(ctx).length;
    await sendPrompt(ctx, calls(['dag', { action: 'status', run_id: '00000000' }]));
    return nextToolResult(ctx, before, 'dag status of a run that is not there');
  })();
  console.log(`dag-short-id: status of ${id.slice(0, 8)}: ${JSON.stringify(answer.slice(0, 200))}; of a run that is not there: ${JSON.stringify(missing.slice(0, 120))}`);
  requireAll('dag-short-id', { 'the 8 characters name the run': answer.includes(id) || /witness run/.test(answer) && !/does not exist/.test(answer),
    'an id that matches no run is still refused': /does not exist/.test(missing) });
  reap(secs);
  await untilTrue(() => alive(secs) === 0, 15000, `sleep ${secs} ended`).catch(() => {});
}
