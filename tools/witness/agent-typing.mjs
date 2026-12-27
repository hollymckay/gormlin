// An agent types into the three kinds of text field of a page nobody has touched: the whole text arrives, with an
// upper-case letter, umlauts and an emoji, and Enter submits the form. Two records must agree, and each one is read
// where it is written: the page says what it got (its own beacon, independent of the host), and the browser's readback
// of every field — the text the model itself was handed after each type call (gormlin_bugs:808) — must be that text.
import fs from 'node:fs';
import http from 'node:http';
import { sendPrompt, report, untilLine, untilTrue } from './scenarios.mjs';

// One text per field, each with an upper-case letter, umlauts and an emoji, and none a prefix of another: a field that
// reads back (or receives) another field's text cannot pass for its own.
const TEXTS = { note: 'Hallo Österreich, schöne Grüße 🙂', rich: 'Grüße aus Zürich, größte Freude 🎉', name: 'Müller-Weiß, Käthe, Zoë 🚀' };
const FIELDS = Object.keys(TEXTS);
const PAGE = `<!doctype html><meta charset="utf-8"><title>typing</title><form id="form"><textarea id="note"></textarea>
  <div id="rich" contenteditable style="border:1px solid; height:40px"></div><input id="name"><button>Send</button></form><script>
  const at = (id) => document.getElementById(id), events = [];
  let sent = 0, submits = 0;
  const tell = () => navigator.sendBeacon('/state', JSON.stringify({ n: ++sent, submits, events, note: at('note').value, rich: at('rich').textContent.replaceAll('\\u00a0', ' '), name: at('name').value }));
  for (const type of ['click', 'keydown', 'input']) addEventListener(type, (e) => {
    if (events.filter((x) => x.split(' ')[1] === e.target.id).length < 3) events.push([type, e.target.id, 'trusted=' + e.isTrusted, 'stamped=' + Math.round(e.timeStamp), 'seen=' + Math.round(performance.now()), 'page_focus=' + document.hasFocus()].join(' ')); tell(); }, true);
  at('form').onsubmit = (e) => { e.preventDefault(); submits++; tell(); };</script>`;

// mock-model.mjs logs every tool result it hands the model, cut at 600 characters. The browser's readback is the third
// member of its JSON result, so the value and its status sit inside that cut (the URL and title after them need not).
const READBACK = /"readback":"((?:[^"\\]|\\.)*)"/;
const STATUS = /"readback_status":"([a-z_]+)"/;
const OUTCOME = /"outcome":"([a-z_]+)"/;

const toolResults = (ctx) => (fs.existsSync(ctx.mockLog) ? fs.readFileSync(ctx.mockLog, 'utf8') : '').split('\n').filter(Boolean)
  .map((l) => { try { return JSON.parse(l); } catch { return {}; } }).filter((r) => r.kind === 'tool-result');

// The browser calls the model made and what each result gave it, in the order the model issued them. A result carries
// readback_status only for an input action (a navigation result has none); a cut or refused result keeps its row and
// fails its own check instead of disappearing.
// The mock logs a tool result once per model request whose last message it is, so a repeated request would repeat the
// row: one row per call id.
const browserReadbacks = (rows) => rows.filter((r, i) => /^call_wit_browser_/.test(r.for || '') && STATUS.test(r.content || '') &&
  rows.findIndex((x) => x.for === r.for) === i)
  .map((r) => {
    const value = READBACK.exec(r.content || '');
    let readback = null;
    try { readback = value ? JSON.parse(`"${value[1]}"`) : null; } catch { /* an escape that does not parse is no readback */ }
    return { call: r.for, outcome: (OUTCOME.exec(r.content) || [])[1] || null, status: (STATUS.exec(r.content) || [])[1] || null, readback };
  });

// A contenteditable box turns a typed space into a non-breaking one; the fixture comparison (here and in PAGE) treats
// the two alike. Only the comparison does: the readback is logged as handed over, and the product does not change it.
const sameAsTyped = (id, readback) => typeof readback === 'string' && readback.replaceAll('\u00a0', ' ') === TEXTS[id];

const callNumber = (call) => Number(String(call || '').split('_').pop());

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
  const before = toolResults(ctx).length; // earlier scenarios' tool results are in the same log
  const browser = (args) => ({ name: 'browser', args });
  const calls = [browser({ action: 'navigate', url: `http://127.0.0.1:${server.address().port}/` }),
    ...FIELDS.map((id) => browser({ action: 'type_into_selector', selector: `#${id}`, text: TEXTS[id], submit: id === 'name' }))];
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify(calls)}`);
  await untilLine(ctx, t0, (r) => r.msg === 'unit.end' && r.unit_kind === 'message.turn', 60000);
  await untilTrue(() => state.submits > 0, 3000, 'the page').catch(() => {}); // its last word may still be on its way
  let readbacks = [];
  await untilTrue(() => (readbacks = browserReadbacks(toolResults(ctx).slice(before))).length === FIELDS.length, 15000,
    'the model got the readback of all three fields').catch(() => {});
  server.close();
  for (const id of FIELDS) console.log(`page: ${id}=[${state[id] ?? ''}] ${state.events.filter((e) => e.split(' ')[1] === id).join(' | ')}`);
  const observed = FIELDS.map((id, i) => ({ id, ...(readbacks[i] || {}) }));
  for (const o of observed) console.log(`model: ${o.id} call=${o.call ?? 'none'} outcome=${o.outcome ?? 'none'} status=${o.status ?? 'none'} readback=${o.readback === null || o.readback === undefined ? 'none' : JSON.stringify(o.readback)}`);
  report(ctx, 'agent-typing', t0, {
    submits: state.submits,
    model_readbacks: observed.map((o) => `${o.id}:${o.status ?? 'none'}:${o.readback === null || o.readback === undefined ? 'none' : JSON.stringify(o.readback)}`).join(' '),
  }, {
    // The page's own beacon: independent of the model and of the browser's readback.
    ...Object.fromEntries(FIELDS.map((id) => [`the page's ${id} holds the text typed into ${id}`, state[id] === TEXTS[id]])),
    'one submit by Enter': state.submits === 1,
    'the model was handed one readback per type call, in the order it made them': readbacks.length === FIELDS.length &&
      readbacks.every((r, i) => i === 0 || callNumber(r.call) > callNumber(readbacks[i - 1].call)),
    ...Object.fromEntries(FIELDS.map((id, i) => [`the model's readback of ${id} is the text it typed`,
      readbacks[i]?.outcome === 'issued' && readbacks[i]?.status === 'observed' && sameAsTyped(id, readbacks[i]?.readback)])),
  });
}
