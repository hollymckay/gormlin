// A page that replaces itself while it loads ends its fetch at the moment the next document arrives. The hidden browser
// of that fetch must close all the same, and a restart asked for after it must end the app and bring its tabs back.
import http from 'node:http';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

// The listener makes the browser ask the page before it closes it. The first page is large, so that taking it down
// lasts longer than asking for the close: without the fix every such close was lost on Linux and Windows.
const page = (title, body = '') => `<!doctype html><title>${title}</title><p>${title}</p><script>addEventListener('beforeunload', () => {});</script>${body}`;
const LARGE = `<script>for (let i = 0; i < 60000; i++) document.body.append(document.createElement('p'), 'x');
  setTimeout(() => location.replace('/next'), 300);</script><img src="/never">`;
const FETCHES = 3;

export async function quitAfterFetch(ctx) {
  let tabLoads = 0;
  const server = http.createServer((req, res) => {
    if (req.url === '/never') return; // the picture never arrives: the page is still loading when it replaces itself
    if (req.url === '/tab') tabLoads++;
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' })
      .end(req.url === '/first' ? page('first', LARGE) : page(req.url.slice(1)));
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const site = `http://127.0.0.1:${server.address().port}`;
  const t0 = ctx.log.mark();
  const calls = [{ name: 'browser', args: { action: 'navigate', url: `${site}/tab` } },
    ...Array.from({ length: FETCHES }, () => ({ name: 'browser', args: { action: 'fetch_page', url: `${site}/first` } }))];
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify(calls)}`);
  await untilLine(ctx, t0, (r) => r.msg === 'unit.end' && r.unit_kind === 'message.turn', 60000);
  const seen = (msg) => ctx.log.after(t0).filter((r) => r.msg === msg);
  const opened = seen('cef.fetch.created').length;
  const left = seen('cef.fetch.created').filter((c) => !seen('cef.fetch.retired').some((r) => r.browser_key === c.browser_key)).map((c) => c.browser_key);
  const loadsBefore = tabLoads;
  const t1 = ctx.log.mark();
  const oldGoneMs = await ctx.takeOver(20000);
  const marker = await untilLine(ctx, t1, (r) => r.msg === 'previous exit marker read', 30000);
  await untilTrue(() => tabLoads > loadsBefore, 30000, 'the open tab after the restart').catch(() => {});
  server.closeAllConnections();
  server.close();
  report(ctx, 'quit-after-fetch', t0, { fetches: opened, hidden_browsers_left: left.join(',') || 'none', old_app_gone_ms: oldGoneMs, previous_exit: marker?.decision },
    { 'every fetch opened a hidden browser': opened === FETCHES, 'no hidden browser left open': left.length === 0, 'the old app ended within 20 s': oldGoneMs !== null,
      'the next start calls the last end clean': marker?.decision === 'marker_clean' && marker.clean === true, 'the tab is back': tabLoads > loadsBefore });
}
