// phone-resume: a phone whose socket drops reconnects without reloading, resumes the open chat from its cursor
// (no second transcript read) and the host keeps streaming that chat's frames to it.
import fs from 'node:fs';
import { sleep, mono, logClockMs, sentTo, committedTurnOf } from './lib.mjs';
import { sendPrompt } from './scenarios.mjs';

export async function phoneResume(ctx) {
  const { page: first, log } = ctx;
  const phone = await (await first.context().browser().newContext()).newPage();
  const consoleLog = ctx.mockLog.replace(/[^/]*$/, 'phone-resume-console.log');
  phone.on('console', (m) => fs.appendFileSync(consoleLog, `${new Date().toISOString()} ${m.type()} ${m.text()}\n`));
  await phone.setViewportSize({ width: 390, height: 844 });
  const sockets = [];
  await phone.routeWebSocket(/\/lan\/ws/, (ws) => { ws.connectToServer(); sockets.push(ws); });
  // Log lines are picked by their position after a mark, never by their time field: the WSL clock steps
  // backwards during runs, and a time filter then returns the phone's FIRST connection as its reconnect.
  const atGoto = log.mark();
  await phone.goto(first.url());
  await phone.getByLabel('Message', { exact: true }).waitFor({ timeout: 30000 });
  // The first attach has to be finished (and painted) before the link drops: only then is there a cursor to resume from.
  const firstAttach = await untilLine(log, atGoto, (r) => r.msg === 'viewer.resume', 30000);
  if (!firstAttach) throw new Error('phone-resume: the phone never finished its first attach');
  await sleep(1500);
  const atDrop = log.mark();
  sockets.at(-1).close({ code: 1013, reason: 'witness: link dropped' }); // the page's own socket goes away: the phone leaves Wi-Fi range
  const reconnected = await untilLine(log, atDrop, (r) => r.msg === 'remote viewer connected', 30000);
  const reconnectSeenMs = Math.round(mono() - atDrop.mono);
  await sleep(2500);
  const mine = (r) => [r.endpoint, r.endpoint_id, r['ui.endpoint_id']].includes(reconnected?.endpoint); // other viewers (the main page) log too
  const resume = log.after(atDrop).find((r) => r.msg === 'viewer.resume' && r['ui.decision'] === 'resumed' && mine(r));
  const watch = log.after(atDrop).find((r) => r.msg === 'viewer frames watch registered' && mine(r));
  const atSend = log.mark();
  await sendPrompt({ page: phone }, 'witness phoneresume WITNESS_SLOW 8');
  await sleep(6000);
  // The slow reply must be saved before the next scenario starts a turn of its own (a chat runs one turn at a time).
  const slow = sentTo(log.after(atSend).filter(mine));
  if (!slow) throw new Error('phone-resume: the host logged no send from the phone for the slow prompt, so its turn is unknown');
  const slowTurn = await untilLine(log, atSend, committedTurnOf(slow), 30000);
  if (!slowTurn) throw new Error(`phone-resume: no completed, committed message.turn for command ${slow.commandId} within 30 s of the slow prompt`);
  const posted = log.after(atSend).filter((r) => r.msg === 'viewer frames posted' && mine(r) && r.attachment_id === watch?.attachment_id);
  const hydrates = log.after(atDrop).filter((r) => r.msg === 'conversation attach served' && r.attachment_id === watch?.attachment_id);
  await ctx.shot('phone-resume-after').catch(() => {});
  await phone.screenshot({ path: `${ctx.mockLog.replace(/[^/]*$/, '')}phone-resume.png` });
  const extra = {
    reconnected: reconnected ? `remote viewer connected endpoint=${reconnected.endpoint}, seen ${reconnectSeenMs} ms after the drop (harness clock, 200 ms poll); log time ${logClockMs(atDrop, reconnected)} ms after it (log clock)` : 'NO reconnect within 30 s',
    resume_event: resume ? JSON.stringify(Object.fromEntries(Object.entries(resume).filter(([k]) => k.startsWith('ui.')))) : 'NONE',
    transcript_reads_after_drop: hydrates.length,
    watch_registered: watch ? `${watch.cause} attachment=${watch.attachment_id} after=${watch.after_sequence}` : 'NONE',
    frames_pushed_while_streaming: posted.length,
  };
  ctx.results.push({ name: 'phone-resume', ...extra });
  console.log('\n--- phone-resume ---');
  for (const [k, v] of Object.entries(extra)) console.log(`phone-resume: ${k}=${v}`);
  await phone.close();
  if (!reconnected || !resume || !watch || posted.length === 0 || hydrates.length) throw new Error('phone-resume: reconnect, resume, watch or streaming missing, or the transcript was read again; see lines above');
}

// The first record written after the mark that matches, or null after ms (harness monotonic clock).
async function untilLine(log, mark, match, ms) {
  const end = mono() + ms;
  while (mono() < end) { const hit = log.after(mark).find(match); if (hit) return hit; await sleep(200); }
  return null;
}
