// The agent's clicks: a web page offers files the ways sites do (an ordinary link, a file the page made, a link that opens
// a new tab, a window opened on the file), and opens a tab and a window that closes itself. On a Mac each new tab or window
// stopped the whole app (Dec 27 2026: chrome_browser_host_impl.cc Attach, a popup whose view was gone). Every page says
// itself that it is open; what a person sees of it on a Mac's screen is mac-window.swift's part.
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

const page = (name, body) => `<!doctype html><meta charset="utf-8"><title>${name}</title><h1>${name}</h1><script>
  const tell = (what) => navigator.sendBeacon('/state', what);</script>${body}<script>
  tell('${name} open' + (window.opener ? ' with opener' : ''));</script>`;
const PAGES = {
  '/': page('start', `<a id="link" href="/second" target="_blank">a tab</a> <button id="window">a window</button>
    <a id="file-plain" href="/file/plain.txt">a file</a> <a id="file-zip" href="/file/archive.zip">an archive</a> <a id="file-dmg" href="/file/program.dmg">a program</a>
    <a id="file-tab" href="/file/tab.txt" target="_blank">a file in a new tab</a> <button id="file-window">a file in a window</button>
    <a id="file-made" download="made.txt">a file the page made</a><script>
    document.getElementById('window').onclick = () => {
      const w = window.open('/window', 'w', 'popup,width=480,height=360');
      const seen = setInterval(() => { if (w && w.closed) { clearInterval(seen); tell('start saw the window closed'); } }, 100);
    };
    document.getElementById('file-window').onclick = () => window.open('/file/window.txt', 'f', 'popup,width=480,height=360');
    document.getElementById('file-made').href = URL.createObjectURL(new Blob(['bytes of made.txt']));</script>`),
  '/second': page('second', ''),
  '/window': page('window', '<script>setTimeout(() => window.close(), 1500);</script>'),
};

export async function webPopups(ctx) {
  const told = [], files = {};
  const server = http.createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req.setEncoding('utf8')) body += chunk;
    if (req.url === '/state') { console.log(`page: ${body}`); told.push(body); return res.end(); }
    const file = /^\/file\/(\w+\.\w+)$/.exec(req.url)?.[1];
    if (file) return res.writeHead(200, { 'content-type': 'application/octet-stream', 'content-disposition': `attachment; filename="${file}"` }).end(`bytes of ${file}`);
    res.writeHead(PAGES[req.url] ? 200 : 404, { 'content-type': 'text/html; charset=utf-8' }).end(PAGES[req.url] || '');
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const home = `http://127.0.0.1:${server.address().port}/`;
  const t0 = ctx.log.mark();
  const act = (args) => sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'browser', args }])}`);
  const step = async (args, answer) => {
    told.length = 0;
    await act(args);
    await untilTrue(() => told.includes(answer), 30000, answer);
  };
  const start = () => step({ action: 'navigate', url: home }, 'start open');
  try {
    for (const [id, file] of [['file-plain', 'plain.txt'], ['file-zip', 'archive.zip'], ['file-dmg', 'program.dmg'], ['file-made', 'made.txt'], ['file-tab', 'tab.txt'],
      ['file-window', 'window.txt']]) {
      await start();
      const t = ctx.log.mark();
      await act({ action: 'click_selector', selector: `#${id}` });
      const done = await untilLine(ctx, t, (r) => r.msg === 'browser download state' && ['complete', 'failed', 'cancelled', 'interrupted'].includes(r.to), 30000);
      const saved = done?.path || '';
      files[file] = `${done?.to} ${path.basename(saved)}: ${saved && fs.existsSync(saved) ? fs.readFileSync(saved, 'utf8') : 'no file'}`;
      console.log(`${id}: ${files[file]}`);
      if (files[file].endsWith(`: bytes of ${file}`)) fs.rmSync(saved); // only what this page served
    }
    await start();
    await step({ action: 'click_selector', selector: '#link' }, 'second open');

    await start();
    await step({ action: 'click_selector', selector: '#window' }, 'window open with opener');
    await untilTrue(() => told.includes('start saw the window closed'), 15000, 'the page saw its window close');
  } finally { server.close(); }
  report(ctx, 'web-popups', t0, {}, Object.fromEntries(Object.entries(files).map(([file, got]) =>
    [`${file} is saved with its bytes`, got.startsWith('complete ') && got.endsWith(`: bytes of ${file}`)])));
}