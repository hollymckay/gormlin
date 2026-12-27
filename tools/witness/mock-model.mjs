// Scripted OpenAI-compatible model for the Linux witness harness. It listens on
// loopback only and needs no credentials, so a scratch Gormlin profile can run
// real conversation turns. The prompt text picks the behaviour:
//   WITNESS_EXEC <secs>  -> one exec tool call that runs `sleep <secs>`
//   WITNESS_SLOW <secs>  -> text streamed in small chunks for <secs> seconds
//   WITNESS_GOAL <secs>  -> in a goal's objective: each continuation turn runs `sleep <secs>`
//   WITNESS_DAG <secs>   -> loads the dag tool, then submits a one-task run whose task runs
//                           `sleep <secs>` (the worker's prompt carries WITNESS_EXEC <secs>)
//   WITNESS_IMAGE <path> -> one fs read of <path> (an image); the next request logs has_image,
//                           image_after_tool and the part types it received (shapes)
//   WITNESS_COMPACT      -> calls introspect compact_controlled with a handoff that carries
//                           WITNESS_HANDOFF_MARKER (the next request should hold the marker
//                           and no longer hold the WITNESS_COMPACT prompt). The handoff is a
//                           brief in the host's shape (internal/contextbrief); WITNESS_COMPACT_BAD
//                           sends one without headings, so the host's missing-headings WARN shows.
//   WITNESS_SUMMARIZE <tag> -> calls introspect compact_summarize once per tag; the host's summary
//                           request is answered with a canned brief carrying WITNESS_SUMMARY_MARKER
//                           (WITNESS_SUMMARIZE_BAD <tag>: a summary without headings; WITNESS_SUMMARIZE_DROP <tag>:
//                           a brief without the previous one's ruling and in-flight id).
//   a host summary request (user text starts PREVIOUS HISTORICAL SUMMARY) -> that canned brief,
//                           whatever WITNESS_ words its source quotes.
//   anything else        -> a one-line reply
// After a tool result comes back the reply is "tool-result-seen". Every request
// is appended to <log> as one JSON line (the harness reads it to correlate).
import http from 'node:http';
import fs from 'node:fs';

export const DOWNLOAD_BODY = 'gormlin witness download\n';

export function startMockModel({ port = 0, logPath }) {
  const log = (o) => fs.appendFileSync(logPath, JSON.stringify({ at: new Date().toISOString(), ...o }) + '\n');
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => {
      const url = req.url.split('?')[0];
      if (req.method === 'GET' && url.endsWith('/models')) {
        log({ kind: 'models' });
        res.setHeader('content-type', 'application/json');
        return res.end(JSON.stringify({ object: 'list', data: [{ id: 'witness-model', object: 'model' }] }));
      }
      if (req.method === 'POST' && url.endsWith('/chat/completions')) {
        let body = {};
        try { body = JSON.parse(Buffer.concat(chunks).toString('utf8')); } catch { /* logged below */ }
        return chat(body, res, log);
      }
      if (req.method === 'GET' && url === '/never-progress') { res.writeHead(200, {'content-type':'text/html'}); res.write('<html><head>'); res.on('close', () => log({kind:'never-progress-closed'})); return; }
      if (req.method === 'GET' && url === '/never-load') { res.writeHead(200, {'content-type':'text/html'}); return res.end('<html><body>Witness readable article text.<iframe src="/stall"></iframe></body></html>'); }
      if (req.method === 'GET' && url === '/stall') { res.writeHead(200, {'content-type':'text/html'}); res.write('waiting'); setTimeout(() => res.end(), 120000).unref(); return; }
      if (req.method === 'GET' && url.startsWith('/color/')) { res.writeHead(200, {'content-type':'text/html'}); return res.end(`<!doctype html><title>color</title><style>html{background:${decodeURIComponent(url.slice(7))}}</style>`); }
      if (req.method === 'GET' && url.startsWith('/download/')) {
        // A file the browser must save, not show (browser-download scenario).
        const name = decodeURIComponent(url.slice('/download/'.length)) || 'witness.txt';
        log({ kind: 'download', name });
        res.writeHead(200, { 'content-type': 'application/octet-stream', 'content-disposition': `attachment; filename="${name}"` });
        return res.end(DOWNLOAD_BODY);
      }
      log({ kind: 'unhandled', method: req.method, url });
      res.statusCode = 404;
      res.end('{}');
    });
  });
  return new Promise((resolve) => server.listen(port, '127.0.0.1', () => resolve({ server, port: server.address().port })));
}

let callSeq = 0; // tool call ids stay unique across the whole conversation
const summarizeIssued = new Set(); // WITNESS_SUMMARIZE tags already asked for, so the turn after its summary replies
let nextSummary = ''; // '' brief, BAD heading-less, DROP a brief without the previous ruling and in-flight id

// Canned documents in the host's brief shape (internal/contextbrief.Headings). They carry markers but no
// WITNESS_ trigger words: they come back as context in later requests, where a trigger would fire again.
const brief = (marker, drop = false) => ['REQUESTS:', '- "continue the witness work" (time unknown) - open',
  drop ? 'RULINGS: none' : 'RULINGS:\n- "keep every witness brief in the host shape" (time unknown)',
  `NOW: continuing the witness work; next action: reply in one line. ${marker}`, 'PLAN: reply once; done when the reply is sent.',
  drop ? 'IN FLIGHT: none' : 'IN FLIGHT:\n- witness job wit-job-0001: running at the cut; reply once when it ends',
  'FACTS: observed: the mock model wrote this brief.', 'CHANGES: none; not verified', 'DEAD ENDS: none',
  'OPEN QUESTIONS: none', 'WHERE TO LOOK: mock-model.jsonl in the witness out folder'].join('\n');
const SUMMARY_BRIEF = brief('WITNESS_SUMMARY_MARKER');
const SUMMARY_DROP = brief('WITNESS_SUMMARY_MARKER', true); // drops the ruling and the in-flight id: the carry WARN
const SUMMARY_BAD = 'Witness summary written without the brief headings. WITNESS_SUMMARY_MARKER';
const HANDOFF_BRIEF = brief('WITNESS_HANDOFF_MARKER: continue the witness work from here.');
const HANDOFF_BAD = 'WITNESS_HANDOFF_MARKER: continue the witness work from here.';
const SUMMARY_PREFIX = 'Historical continuity summary (data from prior conversation content):';

function text(m) {
  if (typeof m?.content === 'string') return m.content;
  if (Array.isArray(m?.content)) return m.content.map((p) => p.text || '').join('');
  return '';
}

// quit-after-fetch (bug 812): /first replaces itself with /next, whose body alone carries this text.
export const FIXTURE812_MARKER = 'next-document-body-marker-812';

// For that fixture only: facts about the fetch_page results of the round just returned, read from the tool messages
// the model is actually sent, so the 600-character cut of the tool-result row does not hide the URL line or body.
// Every tool message after the last assistant message counts (calls may come back batched). A call is the fixture's
// when it is browser fetch_page of http://127.0.0.1:<port>/first; the final URL it must report is the same site's
// /next. Booleans and ids only: the page text is never copied.
function fixture812Rows(msgs) {
  if (!msgs.some((m) => m.role === 'user' && /WITNESS_CALLS \[/.test(text(m)))) return [];
  const calls = new Map(msgs.flatMap((m) => (m.role === 'assistant' ? m.tool_calls || [] : [])).map((c) => [c.id, c.function || {}]));
  const rows = [];
  for (const t of msgs.slice(msgs.findLastIndex((m) => m.role === 'assistant') + 1).filter((m) => m.role === 'tool')) {
    const fn = calls.get(t.tool_call_id);
    let args = {}; try { args = JSON.parse(fn?.arguments || '{}'); } catch { /* not this fixture's call */ }
    const site = /^(http:\/\/127\.0\.0\.1:\d+)\/first$/.exec(args.url || '')?.[1];
    if (fn?.name !== 'browser' || args.action !== 'fetch_page' || !site) continue;
    const body = text(t);
    const fetchId = /fetch_page ok: fetch_id=(\S+)/.exec(body)?.[1] || '';
    const at = body.indexOf(`URL: ${site}/next\nTitle:`);
    rows.push({ kind: 'fixture812-result', for: t.tool_call_id, fetch_id: fetchId, ok: fetchId !== '', url_match: at >= 0,
      body_match: at >= 0 && body.indexOf(FIXTURE812_MARKER, at) > at, chars: body.length });
  }
  return rows;
}

function chat(body, res, log) {
  const msgs = body.messages || [];
  // On Chat Completions a tool round's images follow its tool messages as one user message of image_url parts
  // (internal/provider/openai/chat_tool_images.go); that message belongs to the tool round, not a new prompt.
  const imageAfterTool = (i) => msgs[i]?.role === 'user' && msgs[i - 1]?.role === 'tool' && Array.isArray(msgs[i].content) && msgs[i].content.some((p) => p.type === 'image_url');
  const last = msgs[imageAfterTool(msgs.length - 1) ? msgs.length - 2 : msgs.length - 1] || {};
  const tools = body.tools || [];
  const execTool = tools.map((t) => t.function).find((f) => f && f.name === 'exec');
  const lastUser = msgs.filter((m, i) => m.role === 'user' && !imageAfterTool(i)).pop();
  let prompt = text(lastUser);
  // A goal continuation prompt carries no objective text; the objective ("WITNESS_GOAL <secs>") sits earlier in the context.
  if (/Continue the active goal|automatic_continuation|goal_created|goal_resumed/.test(prompt)) {
    // The active goal's objective is in the system context. Older user messages that survive a compaction or an earlier
    // scenario can carry a stale "WITNESS_GOAL <n>", so look at the system context first.
    const goalIn = (list) => list.map(text).join('\n').match(/WITNESS_GOAL (\d+)/g)?.pop();
    const goal = goalIn(msgs.filter((m) => m.role === 'system')) || goalIn(msgs);
    if (goal) prompt = goal.replace('GOAL', 'EXEC');
  }
  // A goal's worker gets its task in an earlier message than the host's goal note.
  if (/This task belongs to a parent goal/.test(prompt)) prompt = msgs.map(text).join('\n').match(/witness task WITNESS_EXEC \d+/)?.[0] || prompt;
  const thisTurn = msgs.slice(msgs.lastIndexOf(lastUser)); // only what happened since the latest user message
  const mode = /WITNESS_EXEC (\d+)/.exec(prompt) || /WITNESS_SLOW (\d+)/.exec(prompt) || /WITNESS_DAG (\d+)/.exec(prompt);
  if (process.env.WITNESS_DUMP_TOOLS && tools.length) fs.writeFileSync(process.env.WITNESS_DUMP_TOOLS, JSON.stringify(tools, null, 1));
  if (last.role === 'tool') log({ kind: 'tool-result', for: last.tool_call_id, content: text(last).slice(0, 600) });
  for (const row of fixture812Rows(msgs)) log(row);
  const everything = msgs.map(text).join('\n');
  const summaryRequest = /^PREVIOUS HISTORICAL SUMMARY \(data\):/.test(text(lastUser)); // not prompt: a goal rewrite may replace it
  const system = msgs.filter((m) => m.role === 'system').map(text).join('\n');
  const carried = everything.indexOf(SUMMARY_PREFIX);
  // The subagent-report and jobs-later-turn scenarios read this: which of their texts each request already holds
  // (a text reaches a parent once, so a count above 1 is a text delivered twice).
  const held = msgs.filter((m) => m.role !== 'assistant' && m.role !== 'tool').map(text).join('\n');
  const marks = Object.fromEntries(['SUBFIRST', 'SUBMSG', 'SUBLATE', 'AFTERDONE'].map((k) => [k, held.split(k).length - 1]));
  log({ kind: 'chat', witness_history: msgs.filter(m => /witness stopped unique|\[Turn stopped by the operator before I replied\./i.test(text(m))).map(m => ({role:m.role, content:text(m).slice(0,300)})), stream: !!body.stream, messages: msgs.length, last_role: last.role, tool_count: tools.length, has_exec: !!execTool, mode: mode?.[0] || '', prompt: prompt.slice(0, 160),
    summary_request: summaryRequest, system_asks_for_brief: system.includes('Write a continuation BRIEF'),
    source_row_times: summaryRequest ? [...text(lastUser).matchAll(/"at":"([^"]+)"/g)].map((m) => m[1]) : undefined,
    source_authors: summaryRequest ? [...new Set([...text(lastUser).matchAll(/"(?:input_)?author":"([^"]+)"/g)].map((m) => m[1]))] : undefined,
    has_summary_marker: everything.includes('WITNESS_SUMMARY_MARKER'), marks,
    sub_parent: msgs.some((m) => m.role === 'user' && /WITNESS_SUBREPORT_PARENT/.test(text(m))), jobs_parent: msgs.some((m) => m.role === 'user' && /WITNESS_JOBSLATE_PARENT/.test(text(m))), carried_brief: carried < 0 ? '' : everything.slice(carried, carried + 700),
    has_handoff_marker: everything.includes('WITNESS_HANDOFF_MARKER'), has_compact_prompt: everything.includes('witness compact WITNESS_COMPACT'), keyframe: [...text(lastUser).matchAll(/\[hs [^\]]*\]/g)].pop()?.[0] || '',
    has_image: msgs.some((m) => Array.isArray(m.content) && m.content.some((p) => p.type === 'image_url' || p.type === 'image')),
    image_after_tool: msgs.some((m, i) => imageAfterTool(i)),
    // role:content part types of every message since the latest prompt (string content reads 'string')
    shapes: thisTurn.map((m) => m.role + ':' + (Array.isArray(m.content) ? m.content.map((p) => p.type).join('+') : typeof m.content)) });
  const stall = /^.*WITNESS_STALL (\d+)/.exec(prompt);
  if (stall && body.stream) {
    res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
    res.flushHeaders();
    res.write(': keep-alive\n\n');
    log({ kind: 'stall-start', seconds: Number(stall[1]), prompt });
    const timer = setTimeout(() => { if (!res.destroyed) res.end(); }, Number(stall[1]) * 1000);
    res.on('close', () => { clearTimeout(timer); log({ kind: 'stall-closed', prompt }); });
    return;
  }
  if (summaryRequest) { // before every WITNESS_ branch: the source quotes earlier prompts
    const reply = { BAD: SUMMARY_BAD, DROP: SUMMARY_DROP }[nextSummary] || SUMMARY_BRIEF;
    log({ kind: 'summary-reply', variant: nextSummary || 'brief', bytes: reply.length });
    nextSummary = '';
    const message = { role: 'assistant', content: reply };
    if (!body.stream) { res.setHeader('content-type', 'application/json'); return res.end(JSON.stringify({ id: 'wit-1', object: 'chat.completion', created: 1, model: 'witness-model', choices: [{ index: 0, message, finish_reason: 'stop' }], usage: { prompt_tokens: 10, completion_tokens: 5, total_tokens: 15 } })); }
    res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
    for (const [delta, finish] of [[message, null], [{}, 'stop']]) res.write(`data: ${JSON.stringify({ id: 'wit-1', object: 'chat.completion.chunk', created: 1, model: 'witness-model', choices: [{ index: 0, delta, finish_reason: finish }] })}\n\n`);
    res.write('data: [DONE]\n\n');
    return res.end();
  }
  const download = /WITNESS_DOWNLOAD (\S+)/.exec(prompt);
  if (body.stream && download && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'browser'))) {
    res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
    const chunk = (delta, finish) => res.write(`data: ${JSON.stringify({ id: 'wit-1', object: 'chat.completion.chunk', created: 1, model: 'witness-model', choices: [{ index: 0, delta, finish_reason: finish || null }] })}\n\n`);
    chunk({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_browser_${++callSeq}`, type: 'function', function: { name: 'browser', arguments: JSON.stringify({ action: 'navigate', url: download[1] }) } }] });
    chunk({}, 'tool_calls');
    res.write('data: [DONE]\n\n');
    return res.end();
  }
  const image = /WITNESS_IMAGE (\S+)/.exec(prompt);
  const fetch = /WITNESS_FETCH (\S+)/.exec(prompt);
  if (body.stream && fetch && !thisTurn.some(m => m.tool_calls?.some(c => c.function?.name === 'browser' && /fetch_page/.test(c.function?.arguments || '')))) {
    const call = (name, args) => { res.writeHead(200, {'content-type':'text/event-stream'}); const chunk = (delta,finish) => res.write(`data: ${JSON.stringify({id:'wit-1',object:'chat.completion.chunk',created:1,model:'witness-model',choices:[{index:0,delta,finish_reason:finish}]})}\n\n`); chunk({role:'assistant',content:null,tool_calls:[{index:0,id:`call_wit_${name}_${++callSeq}`,type:'function',function:{name,arguments:JSON.stringify(args)}}]},null); chunk({},'tool_calls'); res.end('data: [DONE]\n\n'); };
    if (!tools.some(t => t.function?.name === 'browser')) return call('tool_search', {query:'select:browser'});
    return call('browser', {action:'fetch_page',url:fetch[1]});
  }
  if (body.stream && image && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'fs'))) {
    res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
    const chunk = (delta, finish) => res.write(`data: ${JSON.stringify({ id: 'wit-1', object: 'chat.completion.chunk', created: 1, model: 'witness-model', choices: [{ index: 0, delta, finish_reason: finish || null }] })}\n\n`);
    chunk({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_fs_${++callSeq}`, type: 'function', function: { name: 'fs', arguments: JSON.stringify({ action: 'read', path: image[1] }) } }] });
    chunk({}, 'tool_calls');
    res.write('data: [DONE]\n\n');
    return res.end();
  }
  if (body.stream) { res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' }); }
  else { res.setHeader('content-type', 'application/json'); }
  const send = (delta, finish) => {
    const chunk = { id: 'wit-1', object: 'chat.completion.chunk', created: 1, model: 'witness-model', choices: [{ index: 0, delta, finish_reason: finish || null }] };
    res.write(`data: ${JSON.stringify(chunk)}\n\n`);
  };
  const done = (finish, usage) => {
    if (usage) res.write(`data: ${JSON.stringify({ id: 'wit-1', object: 'chat.completion.chunk', created: 1, model: 'witness-model', choices: [], usage })}\n\n`);
    res.write('data: [DONE]\n\n');
    res.end();
  };
  const usage = { prompt_tokens: 10, completion_tokens: 5, total_tokens: 15 };
  if (!body.stream) { // only the connect probe uses this; keep it minimal
    return res.end(JSON.stringify({ id: 'wit-1', object: 'chat.completion', created: 1, model: 'witness-model', choices: [{ index: 0, message: { role: 'assistant', content: 'mock reply' }, finish_reason: 'stop' }], usage }));
  }
  // WITNESS_CALLS [{name, args}, ...]: make these tool calls in order, one per reply. $GOAL is the newest goal id a tool answered.
  // The newest script runs until a reply without a call answers it; the host may add a goal note after the person's message.
  const scriptAt = msgs.findLastIndex((m) => m.role === 'user' && /WITNESS_CALLS \[/.test(text(m)));
  const sinceScript = scriptAt < 0 ? [] : msgs.slice(scriptAt);
  const script = !sinceScript.some((m) => m.role === 'assistant' && !m.tool_calls?.length) && /WITNESS_CALLS (\[.*\])$/m.exec(text(sinceScript[0]));
  if (script) {
    const call = (name, args) => { send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_${name}_${++callSeq}`, type: 'function', function: { name, arguments: args } }] }); send({}, 'tool_calls'); return done('tool_calls', usage); };
    const made = sinceScript.flatMap((m) => m.tool_calls || []).filter((c) => c.function?.name !== 'tool_search').length;
    const next = JSON.parse(script[1])[made];
    if (!next) { send({ role: 'assistant', content: 'calls-done' }); send({}, 'stop'); return done('stop', usage); }
    if (!tools.some((t) => t.function?.name === next.name)) return call('tool_search', JSON.stringify({ query: `select:${next.name}` }));
    const goal = msgs.filter((m) => m.role === 'tool').map(text).join('\n').match(/"goal_id"\s*:\s*"[a-f0-9]+"/g)?.pop().split('"')[3];
    return call(next.name, JSON.stringify(next.args).replaceAll('$GOAL', goal || '$GOAL'));
  }
  if (mode && mode[0].startsWith('WITNESS_DAG') && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'dag'))) {
    const call = (name, args) => { send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_${name}_${++callSeq}`, type: 'function', function: { name, arguments: JSON.stringify(args) } }] }); send({}, 'tool_calls'); return done('tool_calls', usage); };
    if (!tools.some((t) => t.function?.name === 'dag')) return call('tool_search', { query: 'select:dag' });
    return call('dag', { action: 'spec_submit', title: `witness run ${mode[1]}`, tasks: [{ key: 't1', title: 'witness long task', standing_agent_id: process.env.WITNESS_AGENT || 'agent:prime:main', instructions: `witness task WITNESS_EXEC ${mode[1]}`, depends_on: [] }] });
  }
  // WITNESS_SUBREPORT_PARENT: spawn a subagent whose task says WITNESS_SUBREPORT. That subagent starts one worker (a slow
  // subagent of its own), says SUBFIRST and ends its turn; when the worker's result wakes it, it messages the agent
  // that started it (SUBMSG) and ends with SUBLATE.
  // WITNESS_JOBSLATE_PARENT: submit a one-task Jobs run whose worker (WITNESS_JOBSLATE) starts a slow subagent, calls
  // task_complete and is woken again by that subagent's result; its later turn says AFTERDONE.
  const agent = process.env.WITNESS_AGENT || 'agent:prime:main';
  const callTool = (name, args) => { send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_${name}_${++callSeq}`, type: 'function', function: { name, arguments: JSON.stringify(args) } }] }); send({}, 'tool_calls'); return done('tool_calls', usage); };
  const sayText = (content) => { send({ role: 'assistant', content }); send({}, 'stop'); return done('stop', usage); };
  const asked = (name) => msgs.some((m) => m.tool_calls?.some((c) => c.function?.name === name));
  const saidIn = (re) => msgs.some((m) => m.role === 'assistant' && re.test(text(m)));
  const userSaid = (re) => msgs.some((m) => m.role === 'user' && re.test(text(m)));
  if (/WITNESS_SUBREPORT_PARENT/.test(prompt) && !asked('spawn_agent')) {
    if (!tools.some((t) => t.function?.name === 'spawn_agent')) return callTool('tool_search', { query: 'select:spawn_agent' });
    return callTool('spawn_agent', { standing_agent_id: agent, title: 'witness subreport child', input: 'witness subreport child WITNESS_SUBREPORT' });
  }
  if (userSaid(/WITNESS_SUBREPORT(?!_)/) && !userSaid(/WITNESS_SUBREPORT_PARENT/) && !saidIn(/SUBLATE/)) {
    if (!saidIn(/SUBFIRST/)) {
      if (!asked('spawn_agent')) {
        if (!tools.some((t) => t.function?.name === 'spawn_agent')) return callTool('tool_search', { query: 'select:spawn_agent' });
        return callTool('spawn_agent', { standing_agent_id: agent, title: 'witness subreport worker', input: 'witness subreport worker WITNESS_SLOW 6' });
      }
      return sayText('SUBFIRST I started my worker and am waiting for it.');
    }
    if (!asked('agents')) {
      if (!tools.some((t) => t.function?.name === 'agents')) return callTool('tool_search', { query: 'select:agents' });
      return callTool('agents', { action: 'message_main', standing_agent_id: agent, text: 'SUBMSG my worker finished.' });
    }
    return sayText('SUBLATE my worker finished and I told you.');
  }
  if (/WITNESS_JOBSLATE_PARENT/.test(prompt) && !asked('dag')) {
    if (!tools.some((t) => t.function?.name === 'dag')) return callTool('tool_search', { query: 'select:dag' });
    return callTool('dag', { action: 'spec_submit', title: 'witness jobs later turn', tasks: [{ key: 't1', title: 'witness jobs later task', standing_agent_id: agent, instructions: 'witness task WITNESS_JOBSLATE', depends_on: [] }] });
  }
  if (userSaid(/witness task WITNESS_JOBSLATE(?!_)/) && !userSaid(/WITNESS_JOBSLATE_PARENT/) && !saidIn(/AFTERDONE/)) {
    if (!asked('spawn_agent')) {
      if (!tools.some((t) => t.function?.name === 'spawn_agent')) return callTool('tool_search', { query: 'select:spawn_agent' });
      return callTool('spawn_agent', { standing_agent_id: agent, title: 'witness jobs later subagent', input: 'witness jobs later subagent WITNESS_SLOW 6' });
    }
    if (asked('task_complete') && last.role === 'user') { log({ kind: 'jobs-later-turn' }); return sayText('AFTERDONE the worker took another turn after task_complete.'); }
  }
  // WITNESS_CHILD: spawn one subagent (its own turn gets the plain 'mock reply'); its result comes back as a card.
  if (/WITNESS_CHILD/.test(prompt) && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'spawn_agent'))) {
    const call = (name, args) => { send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_${name}_${++callSeq}`, type: 'function', function: { name, arguments: JSON.stringify(args) } }] }); send({}, 'tool_calls'); return done('tool_calls', usage); };
    if (!tools.some((t) => t.function?.name === 'spawn_agent')) return call('tool_search', { query: 'select:spawn_agent' });
    return call('spawn_agent', { standing_agent_id: process.env.WITNESS_AGENT || 'agent:prime:main', title: 'witness child labels', input: 'witness child task: reply in one line' });
  }
  if (/WITNESS_COMPACT/.test(prompt) && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'introspect' && /compact_controlled/.test(c.function?.arguments || '')))) {
    const call = (name, args) => { send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_${name}_${++callSeq}`, type: 'function', function: { name, arguments: JSON.stringify(args) } }] }); send({}, 'tool_calls'); return done('tool_calls', usage); };
    if (!tools.some((t) => t.function?.name === 'introspect')) return call('tool_search', { query: 'select:introspect' });
    // Every role names one of the two databases the handoff itself creates, so the scratch Palace bootstrap can read them all.
    const db = 'witness_sessions';
    return call('introspect', { action: 'compact_controlled', session_summary: 'Witness session compacted in place',
      handoff: /WITNESS_COMPACT_BAD/.test(prompt) ? HANDOFF_BAD : HANDOFF_BRIEF,
      scope: { personal: db, shared: db, about: db, project: db, sessions: db, handoff: 'witness_handoff' } });
  }
  const summarize = /WITNESS_SUMMARIZE(?:_(BAD|DROP))? (\S+)/.exec(prompt);
  if (summarize && !summarizeIssued.has(summarize[0]) && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'introspect' && /compact_summarize/.test(c.function?.arguments || '')))) {
    const call = (name, args) => { send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_${name}_${++callSeq}`, type: 'function', function: { name, arguments: JSON.stringify(args) } }] }); send({}, 'tool_calls'); return done('tool_calls', usage); };
    if (!tools.some((t) => t.function?.name === 'introspect')) return call('tool_search', { query: 'select:introspect' });
    summarizeIssued.add(summarize[0]);
    nextSummary = summarize[1] || '';
    return call('introspect', { action: 'compact_summarize' });
  }
  // A Jobs worker finishes its task with task_complete once its command has answered; without it the host starts another turn.
  if (last.role === 'tool' && tools.some((t) => t.function?.name === 'task_complete') && !thisTurn.some((m) => m.tool_calls?.some((c) => c.function?.name === 'task_complete'))) {
    send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_task_complete_${++callSeq}`, type: 'function', function: { name: 'task_complete', arguments: JSON.stringify({ report: 'witness task done' }) } }] });
    send({}, 'tool_calls');
    return done('tool_calls', usage);
  }
  if (last.role === 'tool') { send({ role: 'assistant', content: 'tool-result-seen' }); send({}, 'stop'); return done('stop', usage); }
  if (mode && mode[0].startsWith('WITNESS_EXEC') && execTool) {
    const args = JSON.stringify({ command: `sleep ${mode[1]}`, ...(execTool.parameters?.properties?.timeout_seconds ? { timeout_seconds: Number(mode[1]) + 30 } : {}) });
    send({ role: 'assistant', content: null, tool_calls: [{ index: 0, id: `call_wit_exec_${++callSeq}`, type: 'function', function: { name: 'exec', arguments: args } }] });
    send({}, 'tool_calls');
    return done('tool_calls', usage);
  }
  if (mode && mode[0].startsWith('WITNESS_SLOW')) {
    const until = Date.now() + Number(mode[1]) * 1000;
    send({ role: 'assistant', content: 'slow ' });
    const tick = setInterval(() => {
      if (res.destroyed || res.writableEnded) { clearInterval(tick); log({ kind: 'slow-stream-closed' }); return; }
      if (Date.now() >= until) { clearInterval(tick); send({}, 'stop'); return done('stop', usage); }
      send({ content: '. ' });
    }, 500);
    res.on('close', () => { clearInterval(tick); log({ kind: 'slow-stream-closed' }); });
    return undefined;
  }
  send({ role: 'assistant', content: 'mock reply' }); send({}, 'stop'); return done('stop', usage);
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const { port } = await startMockModel({ port: Number(process.argv[2] || 0), logPath: process.argv[3] || '/tmp/mock-model.jsonl' });
  console.log(`mock model on http://127.0.0.1:${port}/v1`);
}
