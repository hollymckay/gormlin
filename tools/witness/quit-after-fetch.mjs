// A page that replaces itself while it loads ends its fetch at the moment the next document arrives. The hidden browser
// of that fetch must close all the same, and a restart asked for after it must end the app and bring its tabs back.
//
// Three fetches of one /first, made one after another by the mock model's WITNESS_CALLS script (one call per reply):
//   1. /first never finishes loading (its picture never arrives) and replaces itself 300 ms in; the first /next answer
//      is held 11 s before its headers, longer than interactiveAfter (8 s, internal/tools/webfetch/load_wait.go), so
//      the fetch's 8 s read lands while /next is still a pending successor.
//   2. /first loads completely (load fired, nothing still loading) and replaces itself 300 ms after that load; the
//      second /next answer is held 2 s before its headers, 500 ms past settleAfterLoad (1.5 s), so the fetch's first
//      read in readRenderedPage is refused while the successor's headers are still on their way. This successor is
//      also the only answer served with HTTP 203 (/first and every other answer keep 200), so the status in this
//      fetch's own ok header shows it is the successor's current status, not the first document's before the settle,
//      and this fetch is the one that must log 'web_fetch page being replaced' under its own fetch_id.
//   3. /first never finishes loading as before, and its /next answer is not held: the fast control that must keep
//      working.
// Every fetch must end with the /next document. The first /next body alone also carries FIXTURE812_SLOW_MARKER, so a
// successful model result that holds it is that held answer, and it must already be among the results the model was
// sent when the turn's own end-of-turn record says the turn completed and was saved (lib.mjs sentTo/committedTurnOf):
// a wait that only runs out of time never counts as completion.
import fs from 'node:fs';
import http from 'node:http';
import { FIXTURE812_MARKER, FIXTURE812_SLOW_MARKER } from './fixture812.mjs';
import { mono, sentTo, committedTurnOf } from './lib.mjs';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

// The listener makes the browser ask the page before it closes it. The first page is large, so that taking it down
// lasts longer than asking for the close: without the fix every such close was lost on Linux and Windows.
const page = (title, body = '') => `<!doctype html><title>${title}</title><p>${title}</p><script>addEventListener('beforeunload', () => {});</script>${body}`;
const LARGE = `<script>for (let i = 0; i < 60000; i++) document.body.append(document.createElement('p'), 'x');
  setTimeout(() => location.replace('/next'), 300);</script><img src="/never">`;
// The second case has nothing left to wait for, so the fetch's 1.5 s settle starts at its load event; the successor
// starts 300 ms into that settle and is still on the way when the settle ends.
const LOADS_FULLY = `<script>addEventListener('load', () => setTimeout(() => location.replace('/next'), 300));</script>`;
const FETCHES = 3;
// Only the document /first replaces itself with carries FIXTURE812_MARKER. The mock model looks for it, and for the exact
// /next URL line, in each fetch result it is sent (the title and the URL asked for, /first, cannot supply either).
const NEXT_MARKER = FIXTURE812_MARKER;
// This marker is in the first /next body alone, beside the common one: a successful result that holds it can only
// come from the fetch that waited for that held answer.
const SLOW_MARKER = FIXTURE812_SLOW_MARKER;
// The first hold, before the first /next's headers. A page whose /never picture never arrives is read from 8 s on if
// it looks readable, and that read must land while /next is a pending successor over the committed /first document:
// it has to be refused, not answered with /first, and the fetch must end with /next once /next commits. The other two
// answers go out sooner, so only one fetch waits 11 s: that still fits the turn bound below (60 s) and noTextLimit
// (30 s, internal/tools/webfetch/load_wait.go).
const SLOW_NEXT_MS = 11000;
// The second hold, before the second /next's headers: 2000 ms is 500 ms past the settle, so readRenderedPage's first
// read happens while the replacement is in flight.
const SECOND_NEXT_MS = 2000;
const SETTLE_AFTER_LOAD_MS = 1500; // settleAfterLoad, internal/tools/webfetch/definition.go
// The second case's successor alone answers with 203, so the second fetch result's own ok header proves the status it
// carries is the successor's current one; every other answer (/first included) stays 200.
const SECOND_NEXT_HTTP = 203;
const PLAIN_HTTP = 200;

// The mock's rows written since `from` lines.
const mockRowsSince = (ctx, from) => (fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).slice(from)
  .map((l) => { try { return JSON.parse(l); } catch { return {}; } }) : []);

export async function quitAfterFetch(ctx) {
  let tabLoads = 0;
  let firstRequests = 0; // /first requests in arrival order: the script's three fetch_page calls, one reply apart
  let nextRequests = 0; // /next requests in arrival order: one per fetch that replaced itself
  let slowDelayMs = null; // the hold actually applied before the first /next answer, in mono() ms
  let slowSentAt = null;
  let rowsBeforeSlow = null;
  let secondDelayMs = null; // the hold actually applied before the second /next answer
  const nextStatuses = []; // the HTTP status served for each /next request, in arrival order
  // A fetch may close its browser while an answer is still held: that is the failure this witness must show, not a
  // crash of the witness itself.
  const send = (res, title, body, status = PLAIN_HTTP) => {
    try {
      if (res.destroyed || res.writableEnded) return false;
      res.writeHead(status, { 'content-type': 'text/html; charset=utf-8' }).end(page(title, body));
      return true;
    } catch { return false; }
  };
  // The first /first request is the first fetch, the second is the fully loaded page, the third is the fast control.
  const firstPage = () => (++firstRequests === 2 ? LOADS_FULLY : LARGE);
  const answerNext = (res) => {
    const nth = ++nextRequests;
    const status = nth === 2 ? SECOND_NEXT_HTTP : PLAIN_HTTP; // only the second case's successor is not a plain 200
    nextStatuses.push(status);
    const body = `<p>${NEXT_MARKER}${nth === 1 ? ' ' + SLOW_MARKER : ''}</p>`;
    if (nth > 2) return send(res, 'next', body, status); // the third fetch's /next is not held at all
    const held = mono();
    const hold = nth === 1 ? SLOW_NEXT_MS : SECOND_NEXT_MS;
    setTimeout(() => {
      const delay = Math.round(mono() - held);
      if (nth === 1) rowsBeforeSlow = rowsThisTurn().length;
      if (!send(res, 'next', body, status)) return;
      if (nth === 1) {
        slowDelayMs = delay;
        slowSentAt = mono();
      } else secondDelayMs = delay;
    }, hold);
    return undefined;
  };
  const server = http.createServer((req, res) => {
    res.on('error', () => {});
    if (req.url === '/never') return; // the picture never arrives: the page is still loading when it replaces itself
    if (req.url === '/tab') tabLoads++;
    if (req.url === '/first') return send(res, 'first', firstPage());
    if (req.url === '/next') return answerNext(res);
    send(res, req.url.slice(1), '');
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const site = `http://127.0.0.1:${server.address().port}`;
  const mockFrom = fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).length : 0;
  const rowsThisTurn = () => mockRowsSince(ctx, mockFrom).filter((r) => r.kind === 'fixture812-result');
  const t0 = ctx.log.mark();
  const calls = [{ name: 'browser', args: { action: 'navigate', url: `${site}/tab` } },
    ...Array.from({ length: FETCHES }, () => ({ name: 'browser', args: { action: 'fetch_page', url: `${site}/first` } }))];
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify(calls)}`);
  // What the model was sent for each fetch_page of /first. The mock reads the whole tool message it receives (not the
  // 600 characters its tool-result row keeps) and logs one 'fixture812-result' row per call: the call id, the fetch id,
  // whether the result is a success, names exactly <site>/next on its URL line, holds the /next body marker after it,
  // and carries the slow marker that only the first held /next body has. Rows are counted per distinct
  // call id; a result that is not a success has no fetch id and counts for nothing.
  // The turn is over when its own send's end-of-turn record says completed and saved, joined by chat and time exactly
  // as scenarios.mjs does it (sentTo/committedTurnOf). The rows the model had been sent at that moment are kept: a
  // held answer that reached the model before completion is in them, one delivered after it cannot be.
  let completion = null;
  let rowsAtCompletion = null;
  const completedAt = await untilTrue(() => {
    const after = ctx.log.after(t0);
    completion = after.find(committedTurnOf(sentTo(after))) || null;
    if (completion) rowsAtCompletion = rowsThisTurn();
    return completion !== null;
  }, 60000, 'the fetch prompt\'s own completed, committed message.turn').catch(() => null);
  const seen = (msg) => ctx.log.after(t0).filter((r) => r.msg === msg);
  const opened = seen('cef.fetch.created').length;
  const left = seen('cef.fetch.created').filter((c) => !seen('cef.fetch.retired').some((r) => r.browser_key === c.browser_key)).map((c) => c.browser_key);
  // A fetch result still waiting for an answer cannot reach the model, so the completion above cannot come early; this
  // second wait only gives the mock's own log row time to land, and never stands in for a completion.
  await untilTrue(() => new Set(rowsThisTurn().map((r) => r.for)).size >= FETCHES, 10000, 'the model request after the last fetch').catch(() => {});
  // A failure is counted over every row, before the first row per call is kept: a call that succeeded once and failed in
  // a later row is a failure, and so is a row for a call id that was never one of the successes.
  const allRows = rowsThisTurn();
  const failedRows = allRows.filter((r) => !r.ok).length;
  const byCall = new Map();
  for (const r of allRows) if (!byCall.has(r.for)) byCall.set(r.for, r);
  const results = [...byCall.values()];
  const okRows = results.filter((r) => r.ok);
  const fetchIds = new Set(okRows.map((r) => r.fetch_id));
  const urlShown = okRows.filter((r) => r.url_match).length;
  const bodyShown = okRows.filter((r) => r.body_match).length;
  // The script makes one call per reply, so the mock numbers the three fetch_page calls in script order: sorting the
  // rows by that number names the second case's row, whatever order the rows reached the log in. That row's own ok
  // header must carry 203 (its successor's status, never the first document's), and its fetch must have logged the
  // replacement under its own id, not another fetch's.
  const callOrder = (r) => Number(/(\d+)$/.exec(String(r.for || ''))?.[1] ?? NaN);
  const secondRow = [...results].sort((a, b) => callOrder(a) - callOrder(b))[1] || null;
  const replaceReceipts = seen('web_fetch page being replaced');
  const secondReplace = secondRow?.fetch_id ? replaceReceipts.find((r) => r.fetch_id === secondRow.fetch_id) || null : null;
  const onlySecond203 = nextStatuses.length === FETCHES && nextStatuses[1] === SECOND_NEXT_HTTP && nextStatuses.filter((s) => s === SECOND_NEXT_HTTP).length === 1;
  // The held answers were really held, and each went out while its fetch was still running. The first one is tied to
  // this turn by its own marker: exactly one successful call holds it, and it was among the rows the model had been
  // sent when the turn's own record appeared, so the fetch that waited for it ended before completion.
  const slowHeld = slowDelayMs !== null && slowDelayMs >= SLOW_NEXT_MS && slowDelayMs < SLOW_NEXT_MS + 10000;
  const secondHeld = secondDelayMs !== null && secondDelayMs >= SETTLE_AFTER_LOAD_MS && secondDelayMs < SECOND_NEXT_MS + 5000;
  const slowCalls = new Set(allRows.filter((r) => r.ok && r.slow_match).map((r) => r.for));
  const slowAtCompletion = (rowsAtCompletion || []).slice(rowsBeforeSlow ?? 0).filter((r) => r.ok && r.slow_match && r.for === results[0]?.for);
  const slowBeforeCompletion = slowHeld && slowSentAt !== null && completedAt !== null && slowSentAt <= completedAt &&
    rowsBeforeSlow === 0 && slowCalls.size === 1 && slowAtCompletion.length > 0;
  // Counts, the holds and their order only: the returned page text is untrusted, so it is not printed.
  console.log(`FETCH812 quit-after-fetch: next_first_delay_ms=${slowDelayMs ?? 'none'} next_second_delay_ms=${secondDelayMs ?? 'none'} turn_completed=${completion !== null} turn_end_ms=${completedAt === null ? 'none' : Math.round(completedAt - t0.mono)} slow_sent_before_completion=${slowBeforeCompletion} slow_calls=${slowCalls.size} slow_at_completion=${slowAtCompletion.length} first_requests=${firstRequests} next_requests=${nextRequests} model_fetch_results=${results.length} ok=${okRows.length} failed_rows=${failedRows} distinct_fetch_ids=${fetchIds.size} model_next_url=${urlShown} model_next_body=${bodyShown} next_statuses=${nextStatuses.join(',') || 'none'} second_row_http_status=${secondRow?.http_status ?? 'none'} second_fetch_id=${secondRow?.fetch_id || 'none'} replace_receipts=${replaceReceipts.length} second_replace_fetch_id=${secondReplace?.fetch_id || 'none'} only_second_203=${onlySecond203}`);
  const loadsBefore = tabLoads;
  const t1 = ctx.log.mark();
  const oldGoneMs = await ctx.takeOver(20000);
  const marker = await untilLine(ctx, t1, (r) => r.msg === 'previous exit marker read', 30000);
  await untilTrue(() => tabLoads > loadsBefore, 30000, 'the open tab after the restart').catch(() => {});
  server.closeAllConnections();
  server.close();
  report(ctx, 'quit-after-fetch', t0, { fetches: opened, hidden_browsers_left: left.join(',') || 'none', old_app_gone_ms: oldGoneMs, previous_exit: marker?.decision,
      fetch_results: results.length, ok_fetch_results: okRows.length, failed_fetch_rows: failedRows, distinct_fetch_ids: fetchIds.size, fetch_results_with_next_url: urlShown, fetch_results_with_next_body: bodyShown,
      next_first_delay_ms: slowDelayMs ?? 'none', next_second_delay_ms: secondDelayMs ?? 'none', next_statuses: nextStatuses.join(',') || 'none',
      second_next_http: SECOND_NEXT_HTTP, second_row_http_status: secondRow?.http_status ?? 'none', second_fetch_id: secondRow?.fetch_id || 'none',
      replace_receipts: replaceReceipts.length, second_replace_fetch_id: secondReplace?.fetch_id || 'none',
      slow_marked_calls: slowCalls.size, slow_marked_results_at_completion: slowAtCompletion.length,
      turn_completed: completion !== null, slow_next_sent_before_completion: slowBeforeCompletion, first_requests: firstRequests, next_requests: nextRequests },
    { 'every fetch opened a hidden browser': opened === FETCHES, 'no hidden browser left open': left.length === 0, 'the old app ended within 20 s': oldGoneMs !== null,
      'the next start calls the last end clean': marker?.decision === 'marker_clean' && marker.clean === true, 'the tab is back': tabLoads > loadsBefore,
      'the fetch turn completed and was saved': completion !== null,
      'each case requested /first and its own /next': firstRequests === FETCHES && nextRequests === FETCHES,
      'all 3 fetch_page calls succeeded and reached the model': results.length === FETCHES && okRows.length === FETCHES, 'no fetch_page result was a failure': failedRows === 0 && results.length - okRows.length === 0, 'the 3 fetch results are distinct fetches': fetchIds.size === FETCHES,
      'every fetch result reports the /next URL': urlShown === FETCHES, 'every fetch result carries the /next page text': bodyShown === FETCHES,
      'the first /next answer was held 11 s before its headers': slowHeld, 'the second /next answer was held past the 1.5 s settle': secondHeld,
      'the held /next answer was among the results the model was sent before the turn was saved': slowBeforeCompletion,
      'only the second /next answer was served with HTTP 203': onlySecond203,
      'the second fetch result carries its successor\'s own status 203': secondRow !== null && secondRow.url_match === true && secondRow.http_status === SECOND_NEXT_HTTP,
      'the second fetch logged its page being replaced with its own fetch_id': secondReplace !== null });
}
