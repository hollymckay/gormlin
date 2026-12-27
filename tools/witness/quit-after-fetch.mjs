// A page that replaces itself while it loads ends its fetch at the moment the next document arrives. The hidden browser
// of that fetch must close all the same, and a restart asked for after it must end the app and bring its tabs back.
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

// The listener makes the browser ask the page before it closes it. The first page is large, so that taking it down
// lasts longer than asking for the close: without the fix every such close was lost on Linux and Windows.
const page = (title, body = '') => `<!doctype html><title>${title}</title><p>${title}</p><script>addEventListener('beforeunload', () => {});</script>${body}`;
const LARGE = `<script>for (let i = 0; i < 60000; i++) document.body.append(document.createElement('p'), 'x');
  setTimeout(() => location.replace('/next'), 300);</script><img src="/never">`;
const FETCHES = 3;
// Only the document /first replaces itself with carries this text. A fetch that ended on /next must show it in the page
// text it returned: the title ('next') and the URL it was asked for (/first) cannot prove that.
const NEXT_MARKER = 'next-document-body-marker-812';

// The mock's request rows written since `from` lines. The mock logs the text of each tool result the model was sent.
const mockRowsSince = (ctx, from) => (fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).slice(from)
  .map((l) => { try { return JSON.parse(l); } catch { return {}; } }) : []);

// The full text of every tool result the host saved and sent, from its transcripts. The mock log keeps only the first
// 600 characters of a result, and a fetch reply's URL begins about 682 characters in (the paging line, then the security
// frame header), so the returned page text itself is read from the transcript of the message that carried it.
const toolResultTexts = (ctx) => {
  const root = path.join(ctx.dataRoot, 'transcripts');
  const files = [];
  const walk = (dir) => { for (const e of fs.readdirSync(dir, { withFileTypes: true })) { const f = path.join(dir, e.name); if (e.isDirectory()) walk(f); else if (e.name.endsWith('.jsonl')) files.push(f); } };
  if (fs.existsSync(root)) walk(root);
  const texts = [];
  for (const file of files) {
    for (const line of fs.readFileSync(file, 'utf8').split('\n')) {
      if (!line) continue;
      let row; try { row = JSON.parse(line); } catch { continue; }
      const content = row?.message?.content;
      const blocks = Array.isArray(content) ? content : content?.blocks;
      if (!Array.isArray(blocks)) continue;
      for (const block of blocks) {
        if (block?.type !== 'tool_result') continue;
        for (const part of block.tool_result?.content?.blocks || []) if (typeof part?.text === 'string') texts.push(part.text);
      }
    }
  }
  return texts;
};

export async function quitAfterFetch(ctx) {
  let tabLoads = 0;
  const server = http.createServer((req, res) => {
    if (req.url === '/never') return; // the picture never arrives: the page is still loading when it replaces itself
    if (req.url === '/tab') tabLoads++;
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' })
      .end(req.url === '/first' ? page('first', LARGE) : page(req.url.slice(1), req.url === '/next' ? `<p>${NEXT_MARKER}</p>` : ''));
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const site = `http://127.0.0.1:${server.address().port}`;
  const mockFrom = fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).length : 0;
  const t0 = ctx.log.mark();
  const calls = [{ name: 'browser', args: { action: 'navigate', url: `${site}/tab` } },
    ...Array.from({ length: FETCHES }, () => ({ name: 'browser', args: { action: 'fetch_page', url: `${site}/first` } }))];
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify(calls)}`);
  await untilLine(ctx, t0, (r) => r.msg === 'unit.end' && r.unit_kind === 'message.turn', 60000);
  const seen = (msg) => ctx.log.after(t0).filter((r) => r.msg === msg);
  const opened = seen('cef.fetch.created').length;
  const left = seen('cef.fetch.created').filter((c) => !seen('cef.fetch.retired').some((r) => r.browser_key === c.browser_key)).map((c) => c.browser_key);
  // Each fetch_page call's own result as the model received it: the mock logs one tool-result row per request whose
  // last message is a tool result, so the three fetches leave three (the /tab navigate leaves one too). Its content is
  // cut at 600 characters: it holds the fetch_id but stops before the result's URL and page text.
  const fetchResults = mockRowsSince(ctx, mockFrom).filter((r) => r.kind === 'tool-result' && /browser\.fetch_page ok: fetch_id=/.test(r.content || ''));
  const fetchIds = [...new Set(fetchResults.map((r) => (/fetch_id=([0-9a-f-]{36})/.exec(r.content || '') || [])[1]).filter(Boolean))];
  // The whole result each of those calls gave the model, matched by the same fetch_id in the stored transcript.
  await untilTrue(() => toolResultTexts(ctx).filter((t) => /browser\.fetch_page ok: fetch_id=/.test(t)).length >= FETCHES, 15000,
    'the fetch results saved in the transcript').catch(() => {});
  const fullText = new Map();
  for (const text of toolResultTexts(ctx)) {
    const id = (/browser\.fetch_page ok: fetch_id=([0-9a-f-]{36})/.exec(text) || [])[1];
    if (id && !fullText.has(id)) fullText.set(id, text);
  }
  const finalUrl = `${site}/next`;
  const urlShown = fetchIds.filter((id) => (fullText.get(id) || '').includes(`URL: ${finalUrl}\nTitle:`));
  const bodyShown = urlShown.filter((id) => { const t = fullText.get(id); return t.indexOf(NEXT_MARKER) > t.indexOf(`URL: ${finalUrl}`); });
  // Counts only: the returned page text is untrusted, so it is not printed.
  console.log(`FETCH812 quit-after-fetch: mock_fetch_results=${fetchResults.length} distinct_fetch_ids=${fetchIds.length} transcript_next_url=${urlShown.length} transcript_next_body=${bodyShown.length}`);
  const loadsBefore = tabLoads;
  const t1 = ctx.log.mark();
  const oldGoneMs = await ctx.takeOver(20000);
  const marker = await untilLine(ctx, t1, (r) => r.msg === 'previous exit marker read', 30000);
  await untilTrue(() => tabLoads > loadsBefore, 30000, 'the open tab after the restart').catch(() => {});
  server.closeAllConnections();
  server.close();
  report(ctx, 'quit-after-fetch', t0, { fetches: opened, hidden_browsers_left: left.join(',') || 'none', old_app_gone_ms: oldGoneMs, previous_exit: marker?.decision,
      fetch_results: fetchResults.length, distinct_fetch_ids: fetchIds.length, fetch_results_with_next_url: urlShown.length, fetch_results_with_next_body: bodyShown.length },
    { 'every fetch opened a hidden browser': opened === FETCHES, 'no hidden browser left open': left.length === 0, 'the old app ended within 20 s': oldGoneMs !== null,
      'the next start calls the last end clean': marker?.decision === 'marker_clean' && marker.clean === true, 'the tab is back': tabLoads > loadsBefore,
      'all 3 fetch_page results reached the model': fetchResults.length === FETCHES, 'the 3 fetch results are distinct fetches': fetchIds.length === FETCHES,
      'every fetch result reports the /next URL': urlShown.length === FETCHES, 'every fetch result carries the /next page text': bodyShown.length === FETCHES });
}
