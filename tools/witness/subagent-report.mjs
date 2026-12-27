// subagent-report: a subagent that finishes after its first turn tells the agent that started it (gormlin_bugs:802).
// Steps: the agent spawns a subagent (mock WITNESS_SUBREPORT_PARENT); the subagent starts one worker, says SUBFIRST and
// ends its turn; the worker finishes and wakes it; it calls message_main to the agent that started it (SUBMSG) and ends
// with SUBLATE. The parent must hold each of the three texts exactly once. The mock logs, for each request it gets, how
// often each text is in what the model was sent; a parent request is one whose chat started with the parent's prompt.
//
// jobs-later-turn: a Jobs worker that takes another turn after task_complete gives its parent no second result. The
// worker starts a slow subagent and calls task_complete; the subagent's result wakes the worker again (AFTERDONE).
// The host log must show that later turn and no result captured from it.
import fs from 'node:fs';
import { sleep, mono } from './lib.mjs';
import { sendPrompt, requireAll } from './scenarios.mjs';

const readMock = (ctx) => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).flatMap((line) => { try { return [JSON.parse(line)]; } catch { return []; } });
const chats = (ctx, parent) => readMock(ctx).filter((r) => r.kind === 'chat' && r[parent]);
// report() from scenarios.mjs also prints every control-looking line of the log (hundreds here); these scenarios print their own.
function finish(ctx, name, extra, required) {
  for (const [k, v] of Object.entries(extra)) console.log(`${name}: ${k}=${v}`);
  ctx.results.push({ name, ...extra });
  requireAll(name, required);
}
const captured = (ctx, t0) => ctx.log.after(t0).filter((r) => r.msg === 'conversation.child.result_captured');
const show = (ctx, t0, msgs) => {
  for (const r of ctx.log.after(t0).filter((x) => msgs.includes(x.msg))) {
    const keys = ['sender_id', 'target_id', 'code', 'cause', 'child_origin_id', 'source_kind', 'source_operation_id', 'outcome', 'item_id', 'conversation_id', 'sequence', 'sequence_now', 'sequence_at_settle', 'work_origin_id'];
    console.log(`${r.time.slice(11, 23)} ${r.level} ${JSON.stringify(r.msg)} ${keys.filter((k) => k in r).map((k) => `${k}=${JSON.stringify(r[k])}`).join(' ')}`);
  }
};

export async function subagentReport(ctx) {
  const t0 = ctx.log.mark();
  const MARKS = ['SUBFIRST', 'SUBMSG', 'SUBLATE'];
  await sendPrompt(ctx, 'witness subreport WITNESS_SUBREPORT_PARENT');
  const end = mono() + 90000;
  while (mono() < end && !chats(ctx, 'sub_parent').some((r) => MARKS.every((k) => r.marks[k] >= 1))) await sleep(1000);
  await sleep(10000); // a text delivered twice arrives as one more turn of the parent
  const reqs = chats(ctx, 'sub_parent');
  const last = reqs.at(-1)?.marks ?? {};
  const most = Object.fromEntries(MARKS.map((k) => [k, Math.max(0, ...reqs.map((r) => r.marks[k]))]));
  await ctx.shot('subreport-after');
  console.log('\n--- subagent-report: host log lines of the route ---');
  show(ctx, t0, ['agents.message_main.accepted', 'agents.message_main.refused', 'conversation.child.result_captured', 'enrollment settled', 'settled enrollment revived', 'conversation.inbox.agent_message_delivered', 'conversation.inbox.agent_message_refused']);
  const count = (k) => `${k}: in the parent's last request ${last[k] ?? 0}, most in any request ${most[k]}`;
  finish(ctx, 'subagent-report', {
    parent_requests: reqs.length, ...Object.fromEntries(MARKS.map((k) => [k, count(k)])),
    message_main_accepted: ctx.log.after(t0).filter((r) => r.msg === 'agents.message_main.accepted').length,
    message_main_refused: ctx.log.after(t0).filter((r) => r.msg === 'agents.message_main.refused').map((r) => r.code).join(',') || 'none',
    captured_sources: captured(ctx, t0).map((r) => r.source_kind).join(','),
  }, Object.fromEntries(MARKS.map((k) => [`the parent holds ${k} exactly once`, last[k] === 1 && most[k] === 1])));
}

export async function jobsLaterTurn(ctx) {
  const t0 = ctx.log.mark();
  await sendPrompt(ctx, 'witness jobslate WITNESS_JOBSLATE_PARENT');
  const end = mono() + 120000;
  const workerRan = () => readMock(ctx).some((r) => r.kind === 'jobs-later-turn'); // the mock logs it when it answers the worker's later turn
  while (mono() < end && !workerRan()) await sleep(1000);
  await sleep(15000); // a second result would be captured and published within this
  await ctx.shot('jobslate-after');
  console.log('\n--- jobs-later-turn: host log lines of the route ---');
  show(ctx, t0, ['conversation.child.result_captured', 'enrollment settled', 'settled enrollment revived']);
  const reqs = chats(ctx, 'jobs_parent');
  const sources = captured(ctx, t0).map((r) => r.source_kind);
  finish(ctx, 'jobs-later-turn', {
    parent_requests: reqs.length, jobslate_in_parent: Math.max(0, ...reqs.map((r) => r.marks.AFTERDONE)),
    captured_sources: sources.join(','),
  }, {
    'the worker took a later turn after task_complete': workerRan(),
    'no result was captured from a later turn': !sources.includes('conversation_result'),
    'the parent never received the later text': Math.max(0, ...reqs.map((r) => r.marks.AFTERDONE)) === 0,
  });
}
