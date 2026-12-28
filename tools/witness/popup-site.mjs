// The web site mac-window.swift walks through: ordinary links to files, links that open a tab or a window, and files offered
// in those ways. Its texts are large and each stands on a line of its own, so that they can be read off the screen.
// Prints its address and runs until it is stopped.
import http from 'node:http';
import { sleep } from './lib.mjs';

const page = (title, heading, body) => `<!doctype html><meta charset="utf-8"><title>${title}</title>
  <style>body { font: 24px/1.5 sans-serif; margin: 16px; background: #fff; color: #000 } p { margin: 0 } .second { margin-left: 32px }</style><p id="heading">${heading}</p>${body}`;
const PAGES = {
  '/': page('First', 'This is the first page', `<p><a href="/file/plainfile.txt">Save an ordinary file</a></p>
    <p><a href="/file/archive.zip">Save an archive</a> <a class="second" href="/file/slowfile.txt" target="_blank">Slow file</a></p>
    <p><a href="/file/program.dmg">Save a program</a> <a class="second" href="/file/endless.txt" target="_blank">Endless file</a></p>
    <p><a href="/second" target="_blank">Open the second page</a> <a class="second" href="/file/besidefile.txt">Command file</a></p>
    <p><a href="#" id="small">Open a small window</a> <a class="second" href="/file/menufile.txt">Menu file</a></p>
    <p><a id="made" download="madefile.txt">Save what the page made</a> <a class="second" href="#" id="sign">Sign in</a></p>
    <p><a href="/file/newtab.txt" target="_blank">Save from a new tab</a> <a class="second" href="/apart">Shift page</a></p>
    <p><a href="#" id="own">Save from an own window</a> <a class="second" href="#" id="placed">Placed one</a></p><script>
    let closed = 0;
    const open = (id, url) => document.getElementById(id).onclick = (e) => {
      e.preventDefault();
      const w = window.open(url, id, 'popup,width=520,height=360');
      const seen = setInterval(() => { if (w && w.closed) { clearInterval(seen); document.getElementById('heading').textContent = 'Windows closed: ' + ++closed; } }, 100);
    };
    document.getElementById('sign').onclick = (e) => {
      e.preventDefault();
      window.open('/signin', 'signin', 'width=500,height=600');
      onmessage = (m) => { document.getElementById('heading').textContent = 'Signed in as ' + m.data; };
    };
    document.getElementById('placed').onclick = (e) => { e.preventDefault(); window.open('/apart', 'placed', 'width=400,height=200,left=60,top=300'); };
    open('small', '/small'); open('own', '/file/windowfile.txt');
    document.getElementById('made').href = URL.createObjectURL(new Blob(['bytes of madefile.txt']));</script>`),
  '/second': page('Second', 'This is the second page', '<p><a href="/third" target="_blank">Open the third page</a></p>'),
  '/third': page('Third', 'This is the third page', ''),
  '/apart': page('Apart', 'This page stands apart', ''),
  // A sign-in as with Google: a window of a size, through another site and back; it hands its result to the page and closes.
  '/signin': page('Signing in', 'One moment', '<script>location.href = "http://localhost:" + location.port + "/provider?back=" + encodeURIComponent(location.origin + "/signed");</script>'),
  '/provider': page('Provider', 'Another site asks who you are', '<p><a href="#" onclick="location.href = new URLSearchParams(location.search).get(\'back\') + \'?as=Test+Person\'">Continue as Test Person</a></p>'),
  '/signed': page('Signed', 'One moment', '<script>opener.postMessage(new URLSearchParams(location.search).get("as"), location.origin); window.close();</script>'),
  '/small': page('Title of it', 'This is the small window', '<p><a href="#" onclick="window.close()">Close it again</a></p>'),
};

const pieces = { 'besidefile.txt': 10, 'slowfile.txt': 30, 'endless.txt': 600 }; // one each second

const server = http.createServer(async (req, res) => {
  const file = /^\/file\/(\w+\.\w+)$/.exec(req.url)?.[1];
  if (file) {
    const piece = `bytes of ${file}`, count = pieces[file] || 1;
    res.writeHead(200, { 'content-type': 'application/octet-stream', 'content-disposition': `attachment; filename="${file}"`, 'content-length': piece.length * count });
    for (let i = 0; i < count; i++) { if (i) await sleep(1000); res.write(piece); }
    return res.end();
  }
  const asked = req.url.split('?')[0];
  res.writeHead(PAGES[asked] ? 200 : 404, { 'content-type': 'text/html; charset=utf-8' }).end(PAGES[asked] || '');
});
server.listen(0, '127.0.0.1', () => console.log(`http://127.0.0.1:${server.address().port}/`));
