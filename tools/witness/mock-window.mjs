// The scripted model of a chat that fills its window (compact-auto.mjs). startMockModel({ window }) lists that window for
// witness-model, counts what each request really holds, and answers the host's own compaction requests as a model that
// knows nothing about the Palace does: the handoff without a scope, and every second time with a profile and a scope that it made up.
//   WITNESS_LOOP <name> <n>  -> n exec calls, one per reply, each printing about 20 KB; then "loop-done <name>". The count is
//                               the model's own, so a compaction in the middle is survived only if the request still names the loop.
import { HANDOFF_BRIEF, SUMMARY_BRIEF } from './mock-briefs.mjs';

const loops = new Map();
let calls = 0, handoffs = 0;
const MADE_UP = { profile: ' my notes ', scope: { sessions: '../my sessions', handoff: 7, chat: 'this one' } };
const partText = (m) => typeof m?.content === 'string' ? m.content : Array.isArray(m?.content) ? m.content.map((p) => p.text || '').join('') : '';
export const HANDOFF_ORDER = '[GORMLIN HOST: automatic compaction]';

// A picture is counted as a provider does, by the picture and not by its base64 text.
export function countTokens(body) {
  let pictures = 0;
  const bytes = JSON.stringify(body, (key, value) => { if (key === 'image_url') { pictures++; return ''; } return value; }).length;
  return Math.ceil(bytes / 4) + pictures * 1500;
}

// Answers the request and returns true, or returns false for one that the ordinary script answers.
export function answerWindowed(body, res, log) {
  const msgs = body.messages || [];
  const tokens = countTokens(body);
  const lastUser = msgs.filter((m) => m.role === 'user').pop();
  const summary = /^PREVIOUS HISTORICAL SUMMARY \(data\):/.test(partText(lastUser));
  const order = !summary && msgs.slice(-2).some((m) => partText(m).includes(HANDOFF_ORDER));
  log({ kind: 'size', tokens, messages: msgs.length, summary, handoff_order: order, tools: (body.tools || []).length,
    pictures: msgs.filter((m) => Array.isArray(m.content) && m.content.some((p) => p.type === 'image_url')).length });
  if (!body.stream) return false;
  const reply = (delta, finish, wait) => {
    res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
    res.flushHeaders();
    const chunk = (o) => res.write(`data: ${JSON.stringify({ id: 'wit-1', object: 'chat.completion.chunk', created: 1, model: 'witness-model', ...o })}\n\n`);
    setTimeout(() => {
      if (res.destroyed) return;
      chunk({ choices: [{ index: 0, delta: { role: 'assistant', ...delta }, finish_reason: null }] });
      chunk({ choices: [{ index: 0, delta: {}, finish_reason: finish }] });
      chunk({ choices: [], usage: { prompt_tokens: tokens, completion_tokens: 50, total_tokens: tokens + 50 } });
      res.end('data: [DONE]\n\n');
    }, wait);
    return true;
  };
  const call = (name, args, wait) => reply({ content: null, tool_calls: [{ index: 0, id: `call_win_${name}_${++calls}`, type: 'function', function: { name, arguments: JSON.stringify(args) } }] }, 'tool_calls', wait);
  const slow = 6000; // long enough for a person, and a picture, to see the card
  if (summary) return reply({ content: SUMMARY_BRIEF }, 'stop', slow);
  if (order) return call('introspect', { action: 'compact_controlled', session_summary: 'The chat so far, in one line.', handoff: HANDOFF_BRIEF, ...(++handoffs % 2 ? {} : MADE_UP) }, slow);
  const named = [...msgs.map(partText).join('\n').matchAll(/WITNESS_LOOP (\w+) (\d+)/g)].pop();
  if (named) {
    const done = loops.get(named[1]) || 0;
    if (done < Number(named[2])) {
      loops.set(named[1], done + 1);
      return call('exec', { command: `awk 'BEGIN { for (i = 0; i < 300; i++) print "${named[1]} ${done + 1}", i, "a line of a build log that a person would scroll past" }'` }, 300);
    }
    if (done === Number(named[2])) { loops.set(named[1], done + 1); return reply({ content: `loop-done ${named[1]}` }, 'stop', 300); }
  }
  return false;
}
