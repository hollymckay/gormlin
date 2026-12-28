// A web page opens a tab from a link, that tab opens another, and a page opens a window that closes itself. On a Mac each
// of these stopped the whole app (Dec 27 2026: chrome_browser_host_impl.cc Attach, a popup whose view was already gone).
// Every page says itself that it is open, and, for the log, that it has drawn a frame.
import http from 'node:http';
import { sendPrompt, report, untilTrue } from './scenarios.mjs';

const page = (name, body) => `<!doctype html><meta charset="utf-8"><title>${name}</title><h1>${name}</h1>${body}<script>
  const tell = (what) => navigator.sendBeacon('/state', what);
  tell('${name} open' + (window.opener ? ' with opener' : ''));
  requestAnimationFrame(() => tell('${name} drew a frame'));</script>`;
const PAGES = {
  '/': page('start', `<a id="link" href="/second" target="_blank">a tab</a> <button id="window">a window</button><script>
    document.getElementById('window').onclick = () => {
      const w = window.open('/window', 'w', 'popup,width=480,height=360');
      const seen = setInterval(() => { if (w && w.closed) { clearInterval(seen); tell('start saw the window closed'); } }, 100);
    };</script>`),
  '/second': page('second', '<a id="link" href="/third" target="_blank">another tab</a>'),
  '/third': page('third', ''),
  '/window': page('window', '<script>setTimeout(() => window.close(), 1500);</script>'),
};

export async function webPopups(ctx) {
  const told = [];
  const server = http.createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req.setEncoding('utf8')) body += chunk;
    if (req.url === '/state') { console.log(`page: ${body}`); told.push(body); return res.end(); }
    res.writeHead(PAGES[req.url] ? 200 : 404, { 'content-type': 'text/html; charset=utf-8' }).end(PAGES[req.url] || '');
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const home = `http://127.0.0.1:${server.address().port}/`;
  const t0 = ctx.log.mark();
  const step = async (args, answer) => {
    await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'browser', args }])}`);
    await untilTrue(() => told.includes(answer), 30000, answer);
  };
  try {
    await step({ action: 'navigate', url: home }, 'start open');
    await step({ action: 'click_selector', selector: '#link' }, 'second open');
    await step({ action: 'click_selector', selector: '#link' }, 'third open');
    await ctx.shot('web-popups-tabs');
    told.length = 0;
    await step({ action: 'navigate', url: home }, 'start open');
    await step({ action: 'click_selector', selector: '#window' }, 'window open with opener');
    await untilTrue(() => told.includes('start saw the window closed'), 15000, 'the page saw its window close');
  } finally { server.close(); }
  report(ctx, 'web-popups', t0, {}, { 'the window opened and closed, and the page that opened it lives on': told.includes('start saw the window closed') });
}
