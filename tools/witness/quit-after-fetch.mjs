// A page that replaces itself while it loads ends its fetch at the moment the next document arrives. The hidden browser
// of that fetch must close all the same, and a restart asked for after it must end the app and bring its tabs back.
import fs from 'node:fs';
import http from 'node:http';
import { FIXTURE812_MARKER } from './fixture812.mjs';
import { mono } from './lib.mjs';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

// The listener makes the browser ask the page before it closes it. The first page is large, so that taking it down
// lasts longer than asking for the close: without the fix every such close was lost on Linux and Windows.
const page = (title, body = '') => `<!doctype html><title>${title}</title><p>${title}</p><script>addEventListener('beforeunload', () => {});</script>${body}`;
const LARGE = `<script>for (let i = 0; i < 60000; i++) document.body.append(document.createElement('p'), 'x');
  setTimeout(() => location.replace('/next'), 300);</script><img src="/never">`;
const FETCHES = 3;
// Only the document /first replaces itself with carries FIXTURE812_MARKER. The mock model looks for it, and for the exact
// /next URL line, in each fetch result it is sent (the title and the URL asked for, /first, cannot supply either).
const NEXT_MARKER = FIXTURE812_MARKER;
// The first /next answer is held before its headers for longer than interactiveAfter (8 s, internal/tools/webfetch/
// load_wait.go): the fetch that reads a page whose load event has not fired reads it from 8 s on, and that read lands
// while /next is a pending successor over the committed /first document. The read must be refused, not answered with
// /first, and the fetch must end with /next once it commits. The other /next answers go out at once, so only one fetch
// waits: 11 s still fits the turn bound below (60 s) and the fetch's own noTextLimit (30 s).
const SLOW_NEXT_MS = 11000;

// The mock's rows written since `from` lines.
const mockRowsSince = (ctx, from) => (fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).slice(from)
  .map((l) => { try { return JSON.parse(l); } catch { return {}; } }) : []);

export async function quitAfterFetch(ctx) {
  let tabLoads = 0;
  let nextRequests = 0;
  let slowSentAt = null; // when the held /next answer was written (headers and body), in mono() ms
  let slowDelayMs = null; // the hold actually applied before that answer
  // A fetch may close its browser while an answer is still held: that is the failure this witness must show, not a
  // crash of the witness itself.
  const send = (res, title, body) => {
    try {
      if (res.destroyed || res.writableEnded) return false;
      res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' }).end(page(title, body));
      return true;
    } catch { return false; }
  };
  const server = http.createServer((req, res) => {
    res.on('error', () => {});
    if (req.url === '/never') return; // the picture never arrives: the page is still loading when it replaces itself
    if (req.url === '/tab') tabLoads++;
    if (req.url === '/next' && ++nextRequests === 1) {
      const held = mono();
      setTimeout(() => {
        slowDelayMs = Math.round(mono() - held);
        if (send(res, 'next', `<p>${NEXT_MARKER}</p>`)) slowSentAt = mono();
      }, SLOW_NEXT_MS);
      return;
    }
    send(res, req.url.slice(1), req.url === '/first' ? LARGE : req.url === '/next' ? `<p>${NEXT_MARKER}</p>` : '');
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const site = `http://127.0.0.1:${server.address().port}`;
  const mockFrom = fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).length : 0;
  const t0 = ctx.log.mark();
  const calls = [{ name: 'browser', args: { action: 'navigate', url: `${site}/tab` } },
    ...Array.from({ length: FETCHES }, () => ({ name: 'browser', args: { action: 'fetch_page', url: `${site}/first` } }))];
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify(calls)}`);
  // The turn ends only after every fetch result has reached the model, so a result still waiting for the held /next
  // cannot end it early. The bound is unchanged and still 5x the hold.
  await untilLine(ctx, t0, (r) => r.msg === 'unit.end' && r.unit_kind === 'message.turn', 60000);
  const turnEndedAt = mono();
  const seen = (msg) => ctx.log.after(t0).filter((r) => r.msg === msg);
  const opened = seen('cef.fetch.created').length;
  const left = seen('cef.fetch.created').filter((c) => !seen('cef.fetch.retired').some((r) => r.browser_key === c.browser_key)).map((c) => c.browser_key);
  // What the model was sent for each fetch_page of /first. The mock reads the whole tool message it receives (not the
  // 600 characters its tool-result row keeps) and logs one 'fixture812-result' row per call: the call id, the fetch id,
  // and whether the result is a success, names exactly <site>/next on its URL line, and holds the /next body marker after
  // it. Rows are counted per distinct call id; a result that is not a success has no fetch id and counts for nothing.
  const rowsNow = () => mockRowsSince(ctx, mockFrom).filter((r) => r.kind === 'fixture812-result');
  await untilTrue(() => new Set(rowsNow().map((r) => r.for)).size >= FETCHES, 10000, 'the model request after the last fetch').catch(() => {});
  // A failure is counted over every row, before the first row per call is kept: a call that succeeded once and failed in
  // a later row is a failure, and so is a row for a call id that was never one of the successes.
  const allRows = rowsNow();
  const failedRows = allRows.filter((r) => !r.ok).length;
  const byCall = new Map();
  for (const r of allRows) if (!byCall.has(r.for)) byCall.set(r.for, r);
  const results = [...byCall.values()];
  const okRows = results.filter((r) => r.ok);
  const fetchIds = new Set(okRows.map((r) => r.fetch_id));
  const urlShown = okRows.filter((r) => r.url_match).length;
  const bodyShown = okRows.filter((r) => r.body_match).length;
  // The held answer was really held, and it went out while the fetch that waited for it was still running: the turn
  // ends only after the model is sent every result, so a send at or before turnEndedAt was sent before completion.
  const slowHeld = slowDelayMs !== null && slowDelayMs >= SLOW_NEXT_MS && slowDelayMs < SLOW_NEXT_MS + 10000;
  const slowBeforeCompletion = slowHeld && slowSentAt !== null && slowSentAt <= turnEndedAt;
  // Counts, the hold and its order only: the returned page text is untrusted, so it is not printed.
  console.log(`FETCH812 quit-after-fetch: next_first_delay_ms=${slowDelayMs ?? 'none'} slow_sent_before_completion=${slowBeforeCompletion} turn_end_ms=${Math.round(turnEndedAt - t0.mono)} model_fetch_results=${results.length} ok=${okRows.length} failed_rows=${failedRows} distinct_fetch_ids=${fetchIds.size} model_next_url=${urlShown} model_next_body=${bodyShown}`);
  const loadsBefore = tabLoads;
  const t1 = ctx.log.mark();
  const oldGoneMs = await ctx.takeOver(20000);
  const marker = await untilLine(ctx, t1, (r) => r.msg === 'previous exit marker read', 30000);
  await untilTrue(() => tabLoads > loadsBefore, 30000, 'the open tab after the restart').catch(() => {});
  server.closeAllConnections();
  server.close();
  report(ctx, 'quit-after-fetch', t0, { fetches: opened, hidden_browsers_left: left.join(',') || 'none', old_app_gone_ms: oldGoneMs, previous_exit: marker?.decision,
      fetch_results: results.length, ok_fetch_results: okRows.length, failed_fetch_rows: failedRows, distinct_fetch_ids: fetchIds.size, fetch_results_with_next_url: urlShown, fetch_results_with_next_body: bodyShown,
      next_first_delay_ms: slowDelayMs ?? 'none', slow_next_sent_before_completion: slowBeforeCompletion },
    { 'every fetch opened a hidden browser': opened === FETCHES, 'no hidden browser left open': left.length === 0, 'the old app ended within 20 s': oldGoneMs !== null,
      'the next start calls the last end clean': marker?.decision === 'marker_clean' && marker.clean === true, 'the tab is back': tabLoads > loadsBefore,
      'all 3 fetch_page calls succeeded and reached the model': results.length === FETCHES && okRows.length === FETCHES, 'no fetch_page result was a failure': failedRows === 0 && results.length - okRows.length === 0, 'the 3 fetch results are distinct fetches': fetchIds.size === FETCHES,
      'every fetch result reports the /next URL': urlShown === FETCHES, 'every fetch result carries the /next page text': bodyShown === FETCHES,
      'the first /next answer was held 11 s before its headers': slowHeld, 'the held /next answer was sent before the fetch completed': slowBeforeCompletion });
}
