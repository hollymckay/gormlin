// An agent types into the three kinds of text field of a page nobody has touched: the whole text arrives, with an
// upper-case letter, umlauts and an emoji, and Enter submits the form. The page itself says what it got.
import http from 'node:http';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

const TEXT = 'Hallo Österreich, schöne Grüße 🙂';
const FIELDS = ['note', 'rich', 'name'];
const PAGE = `<!doctype html><meta charset="utf-8"><title>typing</title><form id="form"><textarea id="note"></textarea>
  <div id="rich" contenteditable style="border:1px solid; height:40px"></div><input id="name"><button>Send</button></form><script>
  const at = (id) => document.getElementById(id), events = [];
  let sent = 0, submits = 0;
  const tell = () => navigator.sendBeacon('/state', JSON.stringify({ n: ++sent, submits, events, note: at('note').value, rich: at('rich').textContent.replaceAll('\\u00a0', ' '), name: at('name').value }));
  for (const type of ['click', 'keydown', 'input']) addEventListener(type, (e) => {
    if (events.filter((x) => x.split(' ')[1] === e.target.id).length < 3) events.push([type, e.target.id, 'trusted=' + e.isTrusted, 'stamped=' + Math.round(e.timeStamp), 'seen=' + Math.round(performance.now()), 'page_focus=' + document.hasFocus()].join(' ')); tell(); }, true);
  at('form').onsubmit = (e) => { e.preventDefault(); submits++; tell(); };</script>`;

export async function agentTyping(ctx) {
  let state = { n: 0, submits: 0, events: [] };
  const server = http.createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req.setEncoding('utf8')) body += chunk;
    if (req.url === '/state') { const got = JSON.parse(body); if (got.n > state.n) state = got; return res.end(); }
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' }).end(PAGE);
  });
  await new Promise((up) => server.listen(0, '127.0.0.1', up));
  const t0 = ctx.log.mark();
  const browser = (args) => ({ name: 'browser', args });
  const calls = [browser({ action: 'navigate', url: `http://127.0.0.1:${server.address().port}/` }),
    ...FIELDS.map((id) => browser({ action: 'type_into_selector', selector: `#${id}`, text: TEXT, submit: id === 'name' }))];
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify(calls)}`);
  await untilLine(ctx, t0, (r) => r.msg === 'unit.end' && r.unit_kind === 'message.turn', 60000);
  await untilTrue(() => state.submits > 0, 3000, 'the page').catch(() => {}); // its last word may still be on its way
  server.close();
  for (const id of FIELDS) console.log(`page: ${id}=[${state[id] ?? ''}] ${state.events.filter((e) => e.split(' ')[1] === id).join(' | ')}`);
  report(ctx, 'agent-typing', t0, { submits: state.submits },
    { ...Object.fromEntries(FIELDS.map((id) => [`the whole text in ${id}`, state[id] === TEXT])), 'one submit by Enter': state.submits === 1 });
}