// Find in page, with real keys in the app's own window (xdotool). Every page reports what it shows: the hits that stand
// in its visible part, and its selection. Until Dec 28 2026 the hits were counted and the page stayed where it was (CEF
// issue #4372, tools/ceffindscroll), and after a click in the page Ctrl+F opened the bar but the letters went to the page.
import { execFileSync, spawn } from 'node:child_process';
import http from 'node:http';
import path from 'node:path';
import { mac, sleep } from './lib.mjs';
import { report, untilTrue } from './scenarios.mjs';

const HITS = { 120: 'first', 300: 'second', 700: 'last' };
const lines = Array.from({ length: 900 }, (_, i) => `<p>Line ${i + 1}. ${HITS[i + 1] ? `Here a <b id="${HITS[i + 1]}">heron</b> stands, the ${HITS[i + 1]} one.` : 'Plain words.'}</p>`).join('');
const page = (name, style, body, script = '') => `<!doctype html><meta charset="utf-8"><title>${name}</title>
  <style>body { margin: 0; background: #14161b; color: #d6d9e0; font: 16px/24px sans-serif } p { margin: 0; padding: 0 16px } ${style}</style>${body}<script>${script}
  setInterval(() => { const seen = [...document.querySelectorAll('b')].filter((b) => { const r = b.getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; }).map((b) => b.id);
    navigator.sendBeacon('/state', JSON.stringify({ page: '${name}', seen, selected: String(getSelection()), own: document.title })); }, 100);</script>`;
const PAGES = {
  '/window': page('window', '', lines),
  '/box': page('box', 'body { height: 100vh; overflow: hidden } div { height: 100vh; overflow: auto }', `<div>${lines}</div>`),
  '/own': page('own', '', lines, 'onkeydown = (e) => { if (e.ctrlKey && e.key === "f") { e.preventDefault(); document.title = "the page took the key"; } };'),
};

export async function findInPage(ctx) {
  if (mac) { console.log('find-in-page: Linux only, xdotool presses the keys'); return; }
  const states = {}; // what each page said last; a page in the background goes on reporting
  let state = {};
  const server = http.createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req.setEncoding('utf8')) body += chunk;
    if (req.url === '/state') { const said = JSON.parse(body); Object.assign(states[said.page] ??= {}, said); return res.end(); }
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' }).end(PAGES[req.url] || '');
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const env = { ...process.env, DISPLAY: ctx.display };
  const x = (...args) => execFileSync('xdotool', args.map(String), { env, encoding: 'utf8' });
  const key = (...keys) => x('key', '--delay', 60, ...keys);
  const t0 = ctx.log.mark(), needed = {};
  // Opens a page in a tab of its own, as a link from another program does, and clicks into it.
  const open = async (name) => {
    spawn(path.join(ctx.pkg, 'gormlin'), ['--data-root', ctx.dataRoot, `http://127.0.0.1:${server.address().port}/${name}`], { env, stdio: 'ignore' });
    await untilTrue(() => states[name], 30000, `the page ${name}`);
    state = states[name];
    await sleep(1500);
    const [, id] = /(\d+)/.exec(x('search', '--onlyvisible', '--name', '^Gormlin$'));
    const [, left, top, width, height] = /X=(-?\d+)\s+Y=(-?\d+)[\s\S]*WIDTH=(\d+)\s+HEIGHT=(\d+)/.exec(x('getwindowgeometry', '--shell', id)).map(Number);
    x('mousemove', left + Math.round(width * 0.7), top + Math.round(height * 0.7), 'click', 1);
    await sleep(500);
  };
  const shows = async (what, id) => {
    needed[what] = await untilTrue(() => state.seen.length === 1 && state.seen[0] === id, 5000, what).then(() => true, () => false);
    console.log(`${what}: ${JSON.stringify(state)}`);
  };
  try {
    for (const name of ['window', 'box']) {
      await open(name);
      key('ctrl+f'); await sleep(700);
      x('type', '--delay', 40, 'heron');
      await shows(`${name}: typing goes to the first hit`, 'first');
      key('Return'); await shows(`${name}: Enter goes to the second`, 'second');
      key('Return'); await shows(`${name}: Enter goes to the last`, 'last');
      key('Return'); await shows(`${name}: Enter starts again at the first`, 'first');
      key('shift+Return'); await shows(`${name}: Shift+Enter goes back round to the last`, 'last');
      key('Escape');
      needed[`${name}: Escape leaves the hit selected`] = await untilTrue(() => state.selected === 'heron', 5000, 'the selection').then(() => true, () => false);
      key('ctrl+f'); await sleep(700);
      key('Return'); await shows(`${name}: the bar opened again still has the word`, 'first');
      key('Escape');
    }
    await open('own');
    key('ctrl+f');
    needed['a page with a find of its own gets Ctrl+F'] = await untilTrue(() => state.own === 'the page took the key', 5000, 'the key').then(() => true, () => false);
  } finally { server.close(); }
  report(ctx, 'find-in-page', t0, {}, needed);
}
