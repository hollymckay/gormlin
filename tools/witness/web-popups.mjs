// The agent's clicks. web-downloads: a web page offers files the ways sites do (an ordinary link, a file the page made, a link
// that opens a new tab, a window opened on the file). web-popups: it opens a tab, a small window that closes itself and a
// sign-in in a small window, and a link is clicked with Shift. On a Mac each new tab or window
// stopped the whole app (Dec 27 2026: chrome_browser_host_impl.cc Attach, a popup whose view was gone). A tab or window
// that was only there for a file must be gone as soon as the file is on its way, and a file must arrive whole although its
// tab is gone (gormlin_bugs:834). Every page says itself that it is open; what a person sees of it on a Mac's screen is
// mac-window.swift's part. The sign-in stands in for one like Google's; no real one is asked.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { mac, sleep } from './lib.mjs';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

const page = (name, body) => `<!doctype html><meta charset="utf-8"><title>${name}</title><style>a, button { display: block }</style><h1>${name}</h1><script>
  const tell = (what) => navigator.sendBeacon('/state', what);</script>${body}<script>
  tell('${name} open' + (window.opener ? ' with opener' : ''));</script>`;
const PAGES = {
  '/': page('start', `<a id="link" href="/second" target="_blank">a tab</a> <button id="window">a window</button>
    <a id="file-plain" href="/file/plain.txt">a file</a> <a id="file-zip" href="/file/archive.zip">an archive</a> <a id="file-dmg" href="/file/program.dmg">a program</a>
    <a id="file-tab" href="/file/tab.txt" target="_blank">a file in a new tab</a> <button id="file-window">a file in a window</button>
    <a id="slow-tab" href="/file/slowtab.txt" target="_blank">a slow file in a new tab</a> <button id="slow-window">a slow file in a window</button>
    <a id="slow-here" href="/file/slowhere.txt">a slow file</a>
    <a id="beside" href="/file/slowbeside.txt">a slow file, for a tab beside</a> <button id="slow-beside">${mac ? 'Cmd' : 'Ctrl'}+click on it</button>
    <button id="slow-closes">a window that closes itself while its file comes</button>
    <button id="sign-in">Sign in</button> <p id="who">Not signed in</p>
    <a id="apart" href="/apart">a page for a window of its own</a> <button id="shift">Shift+click on it</button>
    <a id="file-made" download="made.txt">a file the page made</a><script>
    document.getElementById('window').onclick = () => {
      const w = window.open('/window', 'w', 'popup,width=480,height=360');
      const seen = setInterval(() => { if (w && w.closed) { clearInterval(seen); tell('start saw the window closed'); } }, 100);
    };
    document.getElementById('file-window').onclick = () => window.open('/file/window.txt', 'f', 'popup,width=480,height=360');
    document.getElementById('shift').onclick = () => document.getElementById('apart').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, view: window, shiftKey: true }));
    document.getElementById('sign-in').onclick = () => {
      const w = window.open('/signin', 'signin', 'width=500,height=600');
      onmessage = (e) => { document.getElementById('who').textContent = 'Signed in as ' + e.data; const gone = setInterval(() => { if (w.closed) { clearInterval(gone); tell('signed in as ' + e.data + ' by ' + e.origin); } }, 100); };
    };
    document.getElementById('slow-beside').onclick = () => document.getElementById('beside').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, view: window, ${mac ? 'metaKey' : 'ctrlKey'}: true }));
    document.getElementById('slow-closes').onclick = () => window.open('/closes', 'c', 'popup,width=480,height=360');
    document.getElementById('slow-window').onclick = () => window.open('/file/slowwindow.txt', 's', 'popup,width=480,height=360');
    document.getElementById('file-made').href = URL.createObjectURL(new Blob(['bytes of made.txt']));</script>`),
  '/second': page('second', ''),
  '/window': page('window', '<script>setTimeout(() => window.close(), 5000);</script>'),
  '/apart': page('apart', '<script>setTimeout(() => window.close(), 5000);</script>'),
  '/signin': page('signin', '<script>location.href = "http://localhost:" + location.port + "/provider?back=" + encodeURIComponent(location.origin + "/signed");</script>'),
  '/provider': page('provider', '<p>Continue as Test Person</p><script>setTimeout(() => { location.href = new URLSearchParams(location.search).get("back") + "?as=Test+Person"; }, 5000);</script>'),
  '/signed': page('signed', '<script>opener.postMessage(new URLSearchParams(location.search).get("as"), location.origin); window.close();</script>'),
  '/closes': page('closes', '<a id="own" download href="/file/slowcloses.txt">a slow file</a><script>document.getElementById("own").click(); setTimeout(() => window.close(), 2000);</script>'),
  '/asks': page('asks', '<a id="slow-asks" download href="/file/slowasks.txt">a slow file</a><script>onbeforeunload = (e) => e.preventDefault();</script>'),
};
// Of a slow file, one each half second: long enough for what the agent does meanwhile.
const pieces = (file) => file === 'slowasks.txt' ? 60 : file.startsWith('slow') ? 24 : 1;
const bytesOf = (file) => `bytes of ${file}`.repeat(pieces(file));
const listed = (r) => r.msg === 'browser download state';
const ended = (r) => listed(r) && ['complete', 'failed', 'cancelled', 'interrupted'].includes(r.to);

// The windows on the scenario's own X display: the app's, and one for each popup that is on the screen.
const xWindows = (display) => {
  const xwininfo = (...args) => execFileSync('xwininfo', ['-display', display, ...args], { encoding: 'utf8' });
  return [...xwininfo('-root', '-children').matchAll(/^\s+(0x[0-9a-f]+) .*?(\d+)x(\d+)\+.*$/gm)].filter(([, , w, h]) => w > 100 && h > 100)
    .filter(([, id]) => /IsViewable/.test(xwininfo('-id', id))).map(([line]) => line.trim());
};

async function openSite(ctx) {
  const told = [], files = {}, needed = {}, sent = new Set();
  const server = http.createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req.setEncoding('utf8')) body += chunk;
    if (req.url === '/state') { console.log(`page: ${body}`); told.push(body); return res.end(); }
    const file = /^\/file\/(\w+\.\w+)$/.exec(req.url)?.[1];
    if (file) {
      const all = bytesOf(file), piece = `bytes of ${file}`.length;
      res.writeHead(200, { 'content-type': 'application/octet-stream', 'content-disposition': `attachment; filename="${file}"`, 'content-length': all.length });
      for (let at = 0; at < all.length; at += piece) { if (at) await sleep(500); res.write(all.slice(at, at + piece)); }
      sent.add(file);
      return res.end();
    }
    const asked = req.url.split('?')[0];
    res.writeHead(PAGES[asked] ? 200 : 404, { 'content-type': 'text/html; charset=utf-8' }).end(PAGES[asked] || '');
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up)); // localhost is this address too, and another site for the browser
  const home = `http://127.0.0.1:${server.address().port}/`;
  const t0 = ctx.log.mark();
  const answers = () => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter((l) => l.includes('"tool-result"') && l.includes('call_wit_browser_')).map((l) => JSON.parse(l).content);
  // The agent does one thing in the browser; answers what it was told of it.
  const ask = async (args) => {
    const before = answers().length;
    await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'browser', args }])}`);
    await untilTrue(() => answers().length > before, 30000, `an answer to ${args.action}`);
    return answers()[before];
  };
  const step = async (args, answer) => {
    told.length = 0;
    await ask(args);
    await untilTrue(() => told.includes(answer), 30000, answer);
  };
  const start = () => step({ action: 'navigate', url: home }, 'start open');

  // What is open: the tabs, the one that shows, the page windows the app opened since t and has not closed, and the windows
  // on the screen.
  const look = async (t) => {
    const asked = ctx.log.mark();
    await ask({ action: 'list_tabs' });
    const listing = await untilLine(ctx, asked, (r) => r.msg === 'browser tabs listed', 5000);
    const popups = ctx.log.after(t).filter((r) => r.msg === 'browser popup');
    const count = (kind) => popups.filter((r) => r.kind === kind).length;
    return { tabs: listing.tabs, shows: listing.active_tab_id, windows: count('popup_opened') - count('popup_closed'), screen: mac ? [] : xWindows(ctx.display) };
  };
  const same = (a, b) => a.tabs === b.tabs && a.shows === b.shows && a.windows === b.windows && a.screen.length === b.screen.length;
  const back = async (id, before, t) => {
    let now;
    const ok = await untilTrue(async () => same(before, now = await look(t)), 8000, 'the page as before').then(() => true, () => false);
    if (!ok) console.log(`${id}: before ${JSON.stringify(before)}\n${id}: now ${JSON.stringify(now)}`);
    return ok;
  };
  const running = (t) => !ctx.log.after(t).some(ended);

  // One part of the walk. When it breaks it is reported, and the walk goes on.
  const part = async (name, body) => {
    try { await body(); } catch (e) { console.log(`${name} BROKEN: ${e.message}`); needed[`${name} goes to its end`] = false; }
  };

  // Waits until the server has sent the whole file and its row has ended, and reads what was saved.
  const arrived = async (id, file, t) => {
    files[file] = 'not asked for';
    if (id !== 'file-made') await untilTrue(() => sent.has(file), 40000, `${file} sent whole`); // the page makes that one itself
    const done = await untilLine(ctx, t, ended, 40000);
    const target = ctx.log.after(t).find((r) => r.msg === 'browser download target');
    const saved = target ? path.join(target.folder, target.file) : '';
    files[file] = `${done?.to} ${path.basename(saved)}: ${saved && fs.existsSync(saved) ? fs.readFileSync(saved, 'utf8') : 'no file'}`;
    console.log(`${id}: ${files[file]}`);
    if (files[file].endsWith(`: ${bytesOf(file)}`)) fs.rmSync(saved); // only what this page served
  };

  const end = (name) => report(ctx, name, t0, {}, { ...needed, ...Object.fromEntries(Object.entries(files).map(([file, got]) =>
    [`${file} is saved with its bytes`, got.startsWith('complete ') && got.endsWith(`: ${bytesOf(file)}`)])) });
  return { server, home, told, needed, ask, step, start, look, back, running, part, arrived, end };
}

export async function webDownloads(ctx) {
  const { server, home, needed, ask, step, start, look, back, running, part, arrived, end } = await openSite(ctx);
  try {
    for (const [id, file] of [['file-plain', 'plain.txt'], ['file-zip', 'archive.zip'], ['file-dmg', 'program.dmg'], ['file-made', 'made.txt'], ['file-tab', 'tab.txt'],
      ['file-window', 'window.txt'], ['slow-tab', 'slowtab.txt'], ['slow-window', 'slowwindow.txt'], ['slow-beside', 'slowbeside.txt'], ['slow-closes', 'slowcloses.txt']]) await part(id, async () => {
      await start();
      const t = ctx.log.mark(), elsewhere = /-(tab|window|beside|closes)$/.test(id), before = elsewhere && await look(t);
      await ask({ action: 'click_selector', selector: `#${id}` });
      await untilLine(ctx, t, listed, 30000);
      if (elsewhere) needed[`${id} leaves nothing open${file.startsWith('slow') ? ', while the file still comes' : ''}`] = await back(id, before, t) && (!file.startsWith('slow') || running(t));
      await arrived(id, file, t);
    });

    // The tab a file still comes from is closed.
    await part('closing the tab a file comes from', async () => {
      let t = ctx.log.mark();
      const first = await look(t);
      await step({ action: 'new_tab', url: home }, 'start open');
      t = ctx.log.mark();
      await ask({ action: 'click_selector', selector: '#slow-here' });
      await untilLine(ctx, t, listed, 30000);
      await ask({ action: 'close_tab', tab_id: (await look(t)).shows });
      needed['a tab closes while its file still comes'] = await back('slow-here', first, t) && running(t);
      await arrived('slow-here', 'slowhere.txt', t);
    });

    // The same with a page that asks first: Stay keeps the tab, Leave closes it. Its link has the download attribute, for
    // Chromium asks the question already at the click on a link that leaves the page.
    await part('closing a page that asks', async () => {
      let t = ctx.log.mark();
      const first = await look(t);
      await step({ action: 'new_tab', url: `${home}asks` }, 'asks open');
      t = ctx.log.mark();
      const asks = await look(t);
      await ask({ action: 'click_selector', selector: '#slow-asks' });
      await untilLine(ctx, t, listed, 30000);
      const question = await ask({ action: 'close_tab', tab_id: asks.shows });
      await ask({ action: 'handle_dialog', dialog_action: 'dismiss' });
      needed['a page that asks is asked, and Stay keeps its tab'] = /close_waits_on_dialog/.test(question) && await back('slow-asks stay', asks, t);
      await ask({ action: 'close_tab', tab_id: asks.shows });
      await ask({ action: 'handle_dialog', dialog_action: 'accept' });
      needed['Leave closes it while its file still comes'] = await back('slow-asks leave', first, t) && running(t);
      await arrived('slow-asks', 'slowasks.txt', t);
    });
  } finally { server.close(); }
  end('web-downloads');
}

export async function webPopups(ctx) {
  const { server, home, told, needed, ask, step, start, look, back, part, end } = await openSite(ctx);
  // A page opens a window: the tabs stay as they are, and one window more is there, in the size the page asked for.
  const opens = async (id, args, answer, size) => {
    await start();
    const t = ctx.log.mark(), alone = await look(t);
    await step(args, answer);
    const opened = await look(t);
    console.log(`${id}: before ${JSON.stringify(alone)}, now ${JSON.stringify(opened)}`);
    needed[`${id} opens one small window, ${size}`] = opened.tabs === alone.tabs && opened.shows === alone.shows && opened.windows === 1 &&
      (mac || (opened.screen.length === alone.screen.length + 1 && opened.screen.some((w) => w.includes(` ${size}+`))));
    return { t, alone };
  };
  try {
    await part('a link that opens a tab', async () => {
      await start();
      const t = ctx.log.mark();
      const one = await look(t);
      await step({ action: 'click_selector', selector: '#link' }, 'second open');
      const two = await look(t);
      console.log(`tab: before ${JSON.stringify(one)}, now ${JSON.stringify(two)}`);
      needed['a link with target=_blank opens a tab and no window'] = two.tabs === one.tabs + 1 && two.shows !== one.shows && two.windows === 0 && two.screen.length === one.screen.length;
      await ask({ action: 'close_tab', tab_id: two.shows });
      needed['the page the tab was opened from shows again'] = await back('tab', one, t);
    });

    await part('a small window', async () => {
      const small = await opens('window.open', { action: 'click_selector', selector: '#window' }, 'window open with opener', '480x360');
      await untilTrue(() => told.includes('start saw the window closed'), 15000, 'the page saw its window close');
      needed['nothing is left of the window that closed itself'] = await back('window', small.alone, small.t);
    });

    await part('a window by Shift+click', async () => {
      const apart = await opens('Shift+click', { action: 'click_selector', selector: '#shift' }, 'apart open', '1000x720');
      needed['nothing is left of the window Shift+click opened'] = await back('shift', apart.alone, apart.t);
    });

    await part('a sign-in', async () => {
      const sign = await opens('the sign-in', { action: 'click_selector', selector: '#sign-in' }, 'provider open with opener', '500x600');
      await untilTrue(() => told.some((s) => s.startsWith('signed in as')), 15000, 'the first page to be signed in');
      needed['the first page is signed in through another site'] = told.includes(`signed in as Test Person by ${home.slice(0, -1)}`);
      needed['nothing is left of the sign-in window'] = await back('sign-in', sign.alone, sign.t);
    });
  } finally { server.close(); }
  end('web-popups');
}
