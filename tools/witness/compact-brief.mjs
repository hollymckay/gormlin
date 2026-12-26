// compact-brief: every compaction route asks for the same continuation brief (internal/contextbrief) and its
// receipts say which instruction it ran under and which headings the brief has. Four steps in the open chat,
// all through the mock model:
//   controlled-good   compact_controlled with a brief-shaped handoff: the handoff receipt has nothing missing, no WARN
//   controlled-bad    a handoff without headings: kept, and the WARN names every heading and the operation_id
//   summarize-good    compact_summarize, the mock's summary is a brief: chunk and ended receipts, the next request carries it
//   summarize-drop    a brief that drops the previous brief's ruling and in-flight id: kept, and the carry WARN
//   summarize-bad     a heading-less summary: kept, and the WARN with source=summary
import fs from 'node:fs';
import { mono, sentTo } from './lib.mjs';
import { sendPrompt, recordLine, untilTrue, requireAll } from './scenarios.mjs';

const BRIEF_KEYS = ['instruction_version', 'instruction_sha256', 'brief_headings_present', 'brief_headings_missing', 'brief_headings_empty',
  'items_checked', 'items_dropped', 'handoff_memory'];
const show = (r) => (r ? JSON.stringify(Object.fromEntries(['level', 'msg', 'operation_id', 'command_id', 'checkpoint_id', 'source', 'kind',
  'outcome', 'summary_bytes', 'handoff_bytes', ...BRIEF_KEYS].filter((k) => k in r).map((k) => [k, r[k]]))) : 'NONE');

const mockRows = (ctx) => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } });

// Wait until the send's turns are over: `turns` committed message.turn units in the sent chat after the mark.
async function settle(ctx, t0, turns) {
  const send = sentTo(ctx.log.after(t0));
  const done = () => ctx.log.after(t0).filter((r) => r.msg === 'unit.end' && r.unit_kind === 'message.turn' && r.fields?.conversation_id === send?.conversationId).length;
  await untilTrue(() => done() >= turns, 60000, `${turns} turn(s) ended`).catch(() => {});
  return done();
}

async function step(ctx, name, prompt, receipt, turns) {
  const t0 = ctx.log.mark();
  const mockBefore = mockRows(ctx).length;
  await sendPrompt(ctx, prompt);
  const hit = await recordLine(ctx, t0, receipt, 60000);
  const ended = await settle(ctx, t0, turns);
  const warn = ctx.log.after(t0).find((r) => r.msg === 'message: compaction brief missing headings') || null;
  const dropped = ctx.log.after(t0).find((r) => r.msg === 'message: compaction brief dropped items') || null;
  const finished = ctx.log.after(t0).find((r) => r.msg === 'message: controlled compaction finished') || null;
  const chunks = ctx.log.after(t0).filter((r) => r.msg === 'message: context summary chunk completed');
  const after = mockRows(ctx).slice(mockBefore);
  const summaryReq = after.find((r) => r.kind === 'chat' && r.summary_request);
  const next = after.filter((r) => r.kind === 'chat' && !r.summary_request && r.carried_brief).pop();
  await ctx.shot(`compact-brief-${name}`);
  console.log(`\n--- compact-brief ${name} ---`);
  console.log(`receipt: ${show(hit)}`);
  for (const c of chunks) console.log(`chunk:   ${show(c)}`);
  console.log(`warn:    ${show(warn)}`);
  console.log(`dropped: ${show(dropped)}`);
  if (finished) console.log(`finished: ${show(finished)}`);
  if (summaryReq) console.log(`summary request: system_asks_for_brief=${summaryReq.system_asks_for_brief} source_row_times=${JSON.stringify(summaryReq.source_row_times)} source_authors=${JSON.stringify(summaryReq.source_authors)}`);
  console.log(`next request carries: ${next ? JSON.stringify(next.carried_brief) : 'NO request carrying a brief'}`);
  return { receipt: hit, warn, dropped, finished, turns_ended: ended, next };
}

export async function compactBrief(ctx) {
  const out = {};
  const good = await step(ctx, 'controlled-good', 'witness brief WITNESS_COMPACT', /^message: controlled compaction handoff recorded$/, 2);
  out.controlled_good = `missing=${JSON.stringify(good.receipt?.brief_headings_missing)} warn=${good.warn ? 'YES' : 'none'} finished_missing=${JSON.stringify(good.finished?.brief_headings_missing)}`;
  const bad = await step(ctx, 'controlled-bad', 'witness brief WITNESS_COMPACT_BAD', /^message: controlled compaction handoff recorded$/, 2);
  out.controlled_bad = `missing=${JSON.stringify(bad.receipt?.brief_headings_missing)} warn=${bad.warn ? `${bad.warn.level} op=${bad.warn.operation_id} missing=${JSON.stringify(bad.warn.brief_headings_missing)}` : 'NONE'}`;
  const sgood = await step(ctx, 'summarize-good', 'witness brief WITNESS_SUMMARIZE s1', /^message: context compaction ended$/, 1);
  out.summarize_good = `outcome=${sgood.receipt?.outcome} missing=${JSON.stringify(sgood.receipt?.brief_headings_missing)} warn=${sgood.warn ? 'YES' : 'none'} next_has_marker=${Boolean(sgood.next?.has_summary_marker)}`;
  const sdrop = await step(ctx, 'summarize-drop', 'witness brief WITNESS_SUMMARIZE_DROP s3', /^message: context compaction ended$/, 1);
  out.summarize_drop = `outcome=${sdrop.receipt?.outcome} missing=${JSON.stringify(sdrop.receipt?.brief_headings_missing)} dropped_warn=${sdrop.dropped ? `${sdrop.dropped.level} op=${sdrop.dropped.operation_id} checked=${sdrop.dropped.items_checked} dropped=${sdrop.dropped.items_dropped}` : 'NONE'}`;
  const sbad = await step(ctx, 'summarize-bad', 'witness brief WITNESS_SUMMARIZE_BAD s2', /^message: context compaction ended$/, 1);
  out.summarize_bad = `outcome=${sbad.receipt?.outcome} missing=${JSON.stringify(sbad.receipt?.brief_headings_missing)} warn=${sbad.warn ? `${sbad.warn.level} op=${sbad.warn.operation_id} source=${sbad.warn.source}` : 'NONE'}`;
  for (const [k, v] of Object.entries(out)) console.log(`compact-brief: ${k}: ${v}`);
  ctx.results.push({ name: 'compact-brief', ...out, at_mono: Math.round(mono()) });
  const whole = (r) => r.receipt?.brief_headings_missing?.length === 0 && !r.warn;
  const warned = (r) => r.receipt?.brief_headings_missing?.length > 0 && r.warn?.level === 'WARN';
  requireAll('compact-brief', {
    'a whole handoff is recorded without a warning and carried on': whole(good) && good.finished && good.next?.has_handoff_marker,
    'a handoff without headings is kept and warned about': warned(bad) && bad.finished && bad.next?.has_handoff_marker,
    'a whole summary is saved without a warning and carried on': sgood.receipt?.outcome === 'done' && whole(sgood) && sgood.next?.has_summary_marker,
    'a summary that drops items is kept and warned about': sdrop.receipt?.outcome === 'done' && sdrop.dropped?.items_dropped === 2 && sdrop.next?.has_summary_marker,
    'a summary without headings is kept and warned about': sbad.receipt?.outcome === 'done' && warned(sbad) && sbad.next?.has_summary_marker,
  });
}
