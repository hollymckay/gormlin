// UI control scenarios for tools/witness/ui-controls.mjs. Each one drives a real
// button in the React UI (over the remote view), then reports what the host
// log says about the same press. `ctx` comes from ui-controls.mjs.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { sleep, controlLines, openGoals, mono, logClockMs, sentTo, committedTurnOf } from './lib.mjs';
import { DOWNLOAD_BODY } from './mock-model.mjs';

// Exact command line match: only the `sleep N` process itself. CI runs scenarios side by side on one machine, so every
// scenario sleeps a number of seconds that no other one uses.
export const alive = (secs) => {
  try { return execFileSync('pgrep', ['-fx', `sleep ${secs}`]).toString().trim().split('\n').length; } catch { return 0; }
};
export const reap = (secs) => { try { execFileSync('pkill', ['-fx', `sleep ${secs}`]); } catch { /* none left */ } };

export async function untilTrue(fn, ms, what) {
  const end = mono() + ms;
  while (mono() < end) { if (await fn()) return mono(); await sleep(100); }
  throw new Error(`timed out after ${ms}ms: ${what}`);
}

export async function sendPrompt(ctx, text) {
  const composer = ctx.page.getByLabel('Message', { exact: true });
  if (!(await composer.isVisible())) await ctx.page.getByRole('tab', { name: 'Chat' }).first().click(); // an earlier scenario left another stage tab open
  await composer.fill(text);
  await ctx.page.getByRole('button', { name: 'Send message' }).click();
}

export const rowBackground = (ctx) => ctx.page.locator('button.runInBackground__row').first();

// Start a turn whose exec runs `sleep <secs>`, and wait until the UI shows it running.
async function startLongExec(ctx, secs, step) {
  await sendPrompt(ctx, `witness ${step} WITNESS_EXEC ${secs}`);
  await rowBackground(ctx).waitFor({ state: 'visible', timeout: 30000 });
  await untilTrue(() => alive(secs) > 0, 15000, `sleep ${secs} process started`);
  await ctx.shot(`${step}-running`);
}

// The first host log record written after the mark t0 (ctx.log.mark()) whose message matches, or null after ms.
export async function recordLine(ctx, t0, re, ms) {
  const end = mono() + ms;
  while (mono() < end) { const hit = ctx.log.after(t0).find((r) => re.test(r.msg || '')); if (hit) return hit; await sleep(200); }
  return null;
}

export async function untilLine(ctx, t0, match, ms) {
  const end = mono() + ms;
  while (mono() < end) { const hit = ctx.log.after(t0).find(match); if (hit) return hit; await sleep(200); }
  return null;
}

// `required` names each result the scenario must have and whether it had it: one false fails the scenario.
export function report(ctx, name, t0, extra, required = {}) {
  const lines = controlLines(ctx.log.after(t0));
  console.log(`\n--- ${name}: host log control lines since the click (${lines.length}) ---`);
  for (const l of lines) console.log(l);
  for (const [k, v] of Object.entries(extra)) console.log(`${name}: ${k}=${v}`);
  ctx.results.push({ name, ...extra, log_lines: lines.length });
  requireAll(name, required);
}

export function requireAll(name, required) {
  const missing = Object.keys(required).filter((what) => !required[what]);
  if (missing.length) throw new Error(`${name}: missing: ${missing.join('; ')}`);
}

export const scenarios = {
  // Stop the running turn: its exec child must die and the composer come back.
  async stop(ctx) {
    await startLongExec(ctx, 91, 'stop');
    const t0 = ctx.log.mark();
    await ctx.page.getByRole('button', { name: 'Stop current chat' }).click();
    const gone = await untilTrue(() => alive(91) === 0, 20000, 'sleep 91 killed after Stop');
    await rowBackground(ctx).waitFor({ state: 'detached', timeout: 20000 });
    const ui = mono();
    await ctx.page.getByText('Stopped.', { exact: true }).and(ctx.page.locator('.gormlinComposer__stopNote')).waitFor({ state: 'visible', timeout: 5000 }); // the press is answered in words
    await ctx.shot('stop-after');
    await sleep(500);
    report(ctx, 'stop', t0, { click_to_process_gone_ms: Math.round(gone - t0.mono), click_to_ui_idle_ms: Math.round(ui - t0.mono), process_alive_after: alive(91) });
  },

  // Move the running exec to the background: the process keeps running, the turn goes on. When it ends, the chat says so
  // in one row of words (gormlin_bugs:825), before and after a restart, and never shows the message the agent received.
  async background(ctx) {
    await startLongExec(ctx, 92, 'bg');
    const t0 = ctx.log.mark();
    await rowBackground(ctx).click();
    await ctx.page.getByText('tool-result-seen').last().waitFor({ state: 'visible', timeout: 30000 });
    const turn = mono();
    await ctx.shot('bg-after');
    await sleep(500);
    const stillRunning = alive(92) > 0;
    reap(92); // the command ends with an error
    const notice = ctx.page.getByRole('button', { name: /^Background command, sleep 92, failed, took / });
    const drawn = async () => {
      await notice.waitFor({ state: 'visible', timeout: 30000 });
      return await ctx.page.getByRole('button', { name: /^Background command/ }).count() === 1 && !(await ctx.page.locator('.gormlinTranscript').innerText()).includes('schema_version');
    };
    const live = await drawn();
    await ctx.shot('bg-ended');
    await notice.click();
    const facts = await ctx.page.getByText(/^(It failed with exit code \d+|The system or another program ended it)\.$/).waitFor({ state: 'visible', timeout: 5000 }).then(() => true, () => false);
    const output = await ctx.page.getByText('The command wrote no output.').waitFor({ state: 'visible', timeout: 5000 }).then(() => true, () => false);
    const open = await drawn();
    await ctx.shot('bg-ended-open');
    await ctx.restartApp();
    const restored = await drawn();
    await ctx.shot('bg-ended-restored');
    report(ctx, 'background', t0, { click_to_turn_continues_ms: Math.round(turn - t0.mono), process_alive_after: stillRunning }, { 'the moved command still runs': stillRunning,
      'the chat says once that the command ended, without its data': live, 'the row opens to how it ended': facts, 'the open row has no data either': open, 'and to its output': output, 'the row is there after a restart': restored });  },

  // Send now: a typed message interrupts the running turn and is delivered at once.
  async 'send-now'(ctx) {
    await startLongExec(ctx, 93, 'sendnow');
    await ctx.page.getByLabel('Message', { exact: true }).fill('witness followup after interrupt');
    await ctx.shot('sendnow-typed');
    const t0 = ctx.log.mark();
    await ctx.page.getByRole('button', { name: 'Send now', exact: true }).first().click();
    const gone = await untilTrue(() => alive(93) === 0, 20000, 'sleep 93 killed by Send now');
    await ctx.page.getByText('mock reply').last().waitFor({ state: 'visible', timeout: 30000 });
    const reply = mono();
    await ctx.shot('sendnow-after');
    await sleep(500);
    report(ctx, 'send-now', t0, { click_to_process_gone_ms: Math.round(gone - t0.mono), click_to_followup_reply_ms: Math.round(reply - t0.mono) });
  },
};

// A one-task DAG run whose worker runs `sleep <secs>`; leaves the Board open on it.
async function startDagRun(ctx, secs, step) {
  await sendPrompt(ctx, `witness ${step} WITNESS_DAG ${secs}`);
  await untilTrue(() => alive(secs) > 0, 60000, `worker sleep ${secs} started`);
  await ctx.page.getByRole('button', { name: 'Board' }).first().click();
  await ctx.page.getByRole('button', { name: `Stop witness run ${secs}`, exact: true }).waitFor({ state: 'visible', timeout: 15000 });
  await ctx.shot(`${step}-board-running`);
}

// Board run-row Stop: the whole DAG run stops and its worker's exec dies.
scenarios['dag-stop'] = async (ctx) => {
  await startDagRun(ctx, 94, 'dagstop');
  const t0 = ctx.log.mark();
  await ctx.page.getByRole('button', { name: 'Stop witness run 94', exact: true }).click();
  const gone = await untilTrue(() => alive(94) === 0, 30000, 'worker sleep 94 killed by Stop run');
  // The record is written after the effect; wait for it (or say it never came).
  const rec = await recordLine(ctx, t0, /DAG control (served|recorded|stops were sent)/, 8000);
  await ctx.shot('dagstop-after');
  report(ctx, 'dag-stop', t0, { click_to_process_gone_ms: Math.round(gone - t0.mono), click_to_record_log_clock_ms: rec ? logClockMs(t0, rec) : 'no DAG control served/recorded line within 8s', process_alive_after: alive(94) }, { 'the host\'s DAG control record': rec });
};

// Board run detail "Stop all": the same DAG stop from the run header.
scenarios['dag-stop-all'] = async (ctx) => {
  await startDagRun(ctx, 95, 'dagstopall');
  await ctx.page.getByRole('button', { name: 'Show run details for witness run 95', exact: true }).click();
  const stopAll = ctx.page.getByRole('button', { name: /Stop job: all work in selected run witness run 95/ });
  await stopAll.waitFor({ state: 'visible', timeout: 15000 });
  await ctx.shot('dagstopall-detail');
  const t0 = ctx.log.mark();
  await stopAll.click();
  const gone = await untilTrue(() => alive(95) === 0, 30000, 'worker sleep 95 killed by Stop all');
  const rec = await recordLine(ctx, t0, /DAG control (served|recorded|stops were sent)/, 8000);
  await ctx.shot('dagstopall-after');
  report(ctx, 'dag-stop-all', t0, { click_to_process_gone_ms: Math.round(gone - t0.mono), click_to_record_log_clock_ms: rec ? logClockMs(t0, rec) : 'no DAG control served/recorded line within 8s', process_alive_after: alive(95) }, { 'the host\'s DAG control record': rec });
};

async function openJobsRun(ctx, secs, step) {
  await startDagRun(ctx, secs, step);
  await ctx.page.getByRole('tab', { name: 'Jobs' }).first().click();
  // Earlier scenarios left finished runs in the list; select this scenario's run by its title.
  await ctx.page.locator('button:visible', { hasText: `witness run ${secs}` }).first().click();
  await ctx.page.getByRole('button', { name: 'Stop DAG' }).waitFor({ state: 'visible', timeout: 15000 });
  await ctx.shot(`${step}-jobs`);
}

const DAG_RECORD = /DAG control (served|recorded|stops were sent)/;
async function dagEnd(ctx, name, secs, t0, shotName) {
  const gone = await untilTrue(() => alive(secs) === 0, 30000, `worker sleep ${secs} killed`);
  const rec = await recordLine(ctx, t0, DAG_RECORD, 8000);
  await ctx.shot(shotName);
  report(ctx, name, t0, { click_to_process_gone_ms: Math.round(gone - t0.mono), click_to_record_log_clock_ms: rec ? logClockMs(t0, rec) : 'no DAG control served/recorded line within 8s', process_alive_after: alive(secs) }, { 'the host\'s DAG control record': rec });
}

// Jobs tab "Stop DAG" in the run header.
scenarios['dag-stop-jobs'] = async (ctx) => {
  await openJobsRun(ctx, 96, 'dagjobs');
  const t0 = ctx.log.mark();
  await ctx.page.getByRole('button', { name: 'Stop DAG' }).click();
  await dagEnd(ctx, 'dag-stop-jobs', 96, t0, 'dagjobs-after');
};

// Jobs tab: select the task node, press "Cancel task".
scenarios['dag-cancel-task'] = async (ctx) => {
  await openJobsRun(ctx, 97, 'dagcancel');
  await ctx.page.locator('th[scope=row] button', { hasText: 'witness long task' }).first().click(); // the task's row in the Table view (the Graph canvas has no size in a headless page)
  const cancel = ctx.page.getByRole('button', { name: 'Cancel task' });
  await cancel.waitFor({ state: 'visible', timeout: 15000 });
  await ctx.shot('dagcancel-task-selected');
  const t0 = ctx.log.mark();
  await cancel.click();
  await dagEnd(ctx, 'dag-cancel-task', 97, t0, 'dagcancel-after');
};

// The newest mock-model chat request whose prompt matches, read from the mock's own log.
function mockChat(ctx, re) {
  const rows = fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } });
  return rows.reverse().find((r) => r.kind === 'chat' && re.test(r.prompt || '')) || null;
}

// /compact on a chat: the agent's handoff becomes this chat's new starting context.
// Proves: the same conversation continues (no successor, no new tab), and the next
// request sends the handoff instead of the history it replaced.
scenarios['compact-in-place'] = async (ctx) => {
  const t0 = ctx.log.mark();
  await sendPrompt(ctx, 'witness compact WITNESS_COMPACT');
  const committed = await recordLine(ctx, t0, /context_rollover\.committed_in_place/, 60000);
  const legacy = await recordLine(ctx, t0, /context_rollover\.committed$/, 500);
  // The chat itself must say the compaction finished, not only the context panel (Jeff, 2026-11-24 13:46 PT).
  const row = ctx.page.getByText(/Context compacted\. This chat continues from/).first();
  const rowSeenMs = await row.waitFor({ state: 'visible', timeout: 15000 }).then(() => Math.round(mono() - t0.mono), () => null);
  await ctx.shot('compact-after-handoff');
  // The context meter must stop showing the pre-compaction count (gormlin_bugs:249).
  const meterLine = await recordLine(ctx, t0, /^context meter after compaction$/, 15000);
  const bar = ctx.page.locator('.usage-strip__context-bar').first();
  const meterAfter = await bar.evaluate((el) => `${el.getAttribute('data-measurement')} ${el.getAttribute('aria-valuenow')}`).catch((e) => `unreadable: ${e.message}`);
  const t1 = ctx.log.mark();
  await sendPrompt(ctx, 'witness after-compact probe');
  // An earlier scenario's 'mock reply' may already be on screen: wait for the probe request itself.
  let probe = null;
  await untilTrue(() => (probe = mockChat(ctx, /after-compact probe/)) !== null, 30000, 'the probe request reached the model').catch(() => {});
  const probeLine = await recordLine(ctx, t1, /message: (context checkpoint projected|prepared context)/, 2000);
  const keyframeLine = await recordLine(ctx, t1, /^message\.context_measurement_after_compaction$/, 2000);
  await ctx.shot('compact-probe-answered');
  report(ctx, 'compact-in-place', t0, {
    committed_in_place: committed ? `${committed.conversation_id} checkpoint=${committed.checkpoint_id} covered_generation=${committed.covered_generation}` : 'NO committed_in_place line within 60s',
    legacy_successor_line: legacy ? 'PRESENT (a successor conversation was made)' : 'none',
    chat_row: rowSeenMs === null ? 'NO compaction row visible in the chat within 15s' : `visible ${rowSeenMs} ms after send`,
    chat_notice_line: committed ? (committed.chat_notice || 'field missing') : 'n/a',
    next_request_has_handoff: probe ? probe.has_handoff_marker : 'no probe request seen',
    next_request_has_old_prompt: probe ? probe.has_compact_prompt : 'no probe request seen',
    next_request_messages: probe ? probe.messages : 'n/a',
    probe_context_line: probeLine ? probeLine.msg : 'none',
    meter_after_compaction: meterLine ? `outcome=${meterLine.outcome} stale=${meterLine.stale_input_tokens} estimate=${meterLine.estimate_input_tokens} read_ms=${meterLine.read_ms}` : 'NO meter-after-compaction line within 15s',
    meter_face_after_compaction: meterAfter,
    probe_keyframe: probe ? (probe.keyframe || 'none') : 'no probe request seen',
    keyframe_after_compaction_line: keyframeLine ? `stale=${keyframeLine.stale_input_tokens} estimate=${keyframeLine.estimated_input_tokens}` : 'none',
  }, {
    'the compaction committed in the same chat': committed && !legacy,
    'the chat says it was compacted': rowSeenMs !== null,
    'the next request carries the handoff, not the old prompt': probe?.has_handoff_marker && !probe.has_compact_prompt,
  });
};

// A browser download saves with no dialog into the download folder (the system
// Downloads folder unless Admin sets one), or is refused with the reason
// (gormlin_bugs:257). Set XDG_DOWNLOAD_DIR to an unusable path to see the refusal.
scenarios['browser-download'] = async (ctx) => {
  const t0 = ctx.log.mark();
  const name = `gormlin-witness-${Date.now()}.txt`;
  await sendPrompt(ctx, `witness download WITNESS_DOWNLOAD http://127.0.0.1:${ctx.mock.port}/download/${name}`);
  const target = await recordLine(ctx, t0, /^browser download (target|refused)$/, 30000);
  const final = await untilLine(ctx, t0, (r) => r.msg === 'browser download state' && ['complete', 'failed', 'cancelled', 'interrupted'].includes(r.to), 30000);
  const savedPath = final?.path || '';
  let onDisk = null;
  if (savedPath) {
    try { onDisk = fs.readFileSync(savedPath, 'utf8'); fs.rmSync(savedPath); } catch (e) { console.log(`browser-download: ${e.message}`); }
  }
  report(ctx, 'browser-download', t0, {
    target_line: target ? `${target.msg} source=${target.folder_source} folder=${target.folder} ${target.file || ''}${target.code ? ` code=${target.code} cause=${target.cause}` : ''}` : 'NO target/refused line within 30s',
    final_state: final ? `${final.from}->${final.to} path=${final.path || ''} failure=${final.failure || ''}` : 'NO terminal download state within 30s',
    file_on_disk: onDisk === null ? 'missing' : JSON.stringify(onDisk),
    mock_served: fs.existsSync(ctx.mockLog) && fs.readFileSync(ctx.mockLog, 'utf8').includes(`"name":"${name}"`),
  }, {
    'the download completed': final?.to === 'complete',
    'the finished file with the bytes the server sent': path.basename(savedPath) === name && onDisk === DOWNLOAD_BODY,
  });
};
// fs read of a PNG returns an image, not a refusal. On Chat Completions a tool round's images go as image_url parts
// in ONE user message right after the tool messages, but only to a model its host lists as taking images
// (internal/provider/openai/chat_tool_images.go, gormlin_bugs:261). The harness's host is kind "custom", whose
// listing Gormlin reads no modalities from (internal/provider/compatinfo/list_decode.go reads them for OpenRouter
// only), so witness-model's vision is unreported: host_image_line shows "tool-result images not sent to this model"
// cause=model_vision_unreported, and the request holds the saved reference as text ("[image attachment was not
// attached as media to this model; ...]"). On a vision route, image_after_tool, shapes (role:part types the mock
// received) and tool_message_names_image show the image itself arriving after the tool message.
scenarios['image-read'] = async (ctx) => {
  const t0 = ctx.log.mark();
  await ctx.shot('image-read-source'); // the PNG this scenario reads
  const png = fs.readdirSync(path.dirname(ctx.mockLog)).filter((f) => f.endsWith('.png')).sort().pop();
  await sendPrompt(ctx, `witness image WITNESS_IMAGE ${path.join(path.dirname(ctx.mockLog), png)}`);
  let after = null;
  await untilTrue(() => {
    const rows = fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } });
    after = rows.reverse().find((r) => r.kind === 'chat' && r.last_role === 'tool' && /WITNESS_IMAGE/.test(r.prompt || '')) || null;
    return after !== null;
  }, 30000, 'the request after the fs read').catch(() => {});
  const line = await recordLine(ctx, t0, /fs read (returned image|refused)/, 2000);
  // The tool result text the model was sent for that call (the mock logs it as a tool-result row).
  const rows = fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } });
  const sent = rows.reverse().find((r) => r.kind === 'tool-result' && /image\/png/.test(r.content || ''));
  const reference = sent && /image attachment was not attached as media to this model; media type image\/png; \d+ bytes; reference gormlin-objects:\/\//.test(sent.content);
  await ctx.shot('image-read-after');
  report(ctx, 'image-read', t0, {
    fs_read: line ? `${line.msg} ${line.media_type || ''} ${line.size_bytes || ''}` : 'no fs read receipt',
    next_request_has_image: after ? after.has_image : 'no request after the tool result',
    next_request_image_after_tool: after ? after.image_after_tool : 'n/a',
    next_request_shapes: after ? (after.shapes || []).join(' ') : 'n/a',
    host_image_line: ((r) => r ? `${r.msg} delivery=${r.delivery} cause=${r.cause || ''} image_count=${r.image_count} bytes=${r.bytes} tool_call_ids=${r.tool_call_ids}` : 'NO chat completions tool-image line (sent/withheld/not sent)')(ctx.log.after(t0).find((r) => /tool-result images (sent|withheld|not sent)/.test(r.msg || ''))),
    tool_message_names_image: sent ? /attached in the user message after the tool results/.test(sent.content) : 'no tool-result row',
    next_request_image_reference: after && after.has_image ? 'n/a (image sent as media)' : reference ? 'yes (text reference with media type, size and object URI)' : 'NO: the model got neither the image nor its reference',
  }, { 'the read returned the image': line?.msg === 'fs read returned image', 'the model got the image or its reference': after?.has_image || reference });
};

// Goals panel "Move to this chat": a goal running in one chat is attached to a new
// chat; the turn already running finishes where it is and the next turn runs in
// the new chat.
scenarios['goal-move'] = async (ctx) => {
  const { page } = ctx;
  await openGoals(page);
  await page.getByRole('button', { name: 'New goal' }).click();
  await page.getByLabel('Objective').fill('witness move WITNESS_GOAL 98');
  await page.getByLabel('Completion criteria').fill('the sleep ends');
  await page.getByRole('button', { name: 'Create goal' }).click();
  await untilTrue(() => alive(98) > 0, 15000, 'goal sleep 98 started in the first chat');
  await page.getByRole('button', { name: 'Close goals' }).click();
  await sendPrompt(ctx, '/new'); // the compact remote view has no tab strip; /new is the app's own new-chat command
  await sleep(2000);
  await page.getByRole('button', { name: /^Goals/ }).first().click();
  await page.getByRole('button', { name: /Goals in other chats/ }).click();
  await ctx.shot('goal-move-elsewhere');
  const t0 = ctx.log.mark();
  await page.locator('#goals-panel').getByRole('button', { name: 'Move to this chat' }).click(); // the chat shows one too, under the panel
  const moved = await recordLine(ctx, t0, /^goal moved$/, 10000);
  await ctx.shot('goal-move-after');
  reap(98); // end the old chat's running turn; the goal's next turn must start in the new chat
  await untilTrue(() => alive(98) > 0, 30000, 'the next goal turn started').catch(() => {});
  const after = moved ? ctx.log.after(t0).filter((r) => r.conversation_id === moved.to_conversation_id && /goal|wake|continu/i.test(r.msg || '')) : [];
  await ctx.shot('goal-move-continued');
  report(ctx, 'goal-move', t0, {
    moved: moved ? `${moved.from_conversation_id} -> ${moved.to_conversation_id}` : 'no goal moved receipt',
    next_turn_running: alive(98) > 0,
    goal_records_in_new_chat: after.map((r) => r.msg).slice(0, 6).join(' | ') || 'none',
  }, { 'the goal moved': moved, 'its next turn runs in the new chat': alive(98) > 0 && after.length > 0 });
  await page.getByRole('button', { name: /^Stop .*goal/ }).first().click().catch(() => {});
  await sleep(1000);
  reap(98);
  await page.getByRole('button', { name: 'Close goals' }).click().catch(() => {}); // leave the page as the next scenario expects it
  await sleep(500);
};

// Phone-sized remote view: every top-bar control is on screen and can be pressed.
scenarios['phone-topbar'] = async (ctx) => {
  const { page } = ctx;
  const before = page.viewportSize();
  const t0 = ctx.log.mark();
  const result = {}, required = {};
  for (const [w, h] of [[390, 844], [360, 740], [320, 640]]) {
    await page.setViewportSize({ width: w, height: h });
    await sleep(800);
    // Jeff's chats have long titles (2026-11-25: the Goals flag was off screen behind one). Give the compact
    // picker a long title so the layout is measured the way his phone sees it; React rewrites it on its next render.
    await page.evaluate(() => { const t = document.querySelector('.conversationWorkflowControls__summaryCurrent'); if (t) t.textContent = 'Release-blocker pass: wave 13 rulings, ceremony deletes, per-item config, provider deltas and the Linux crash'; });
    await sleep(200);
    await ctx.shot(`phone-topbar-${w}`);
    const boxes = await page.evaluate(() => [...document.querySelectorAll('.gormlinTopBar > *, .gormlinTopBar button')].map((el) => {
      const r = el.getBoundingClientRect();
      return { name: el.getAttribute('aria-label') || el.className, x: Math.round(r.x), w: Math.round(r.width), h: Math.round(r.height), right: Math.round(r.right) };
    }).filter((b) => b.name));
    const goals = boxes.find((b) => /^Goals/.test(b.name));
    result[`w${w}_goals`] = goals ? `x=${goals.x} w=${goals.w} right=${goals.right} visible=${goals.w > 0 && goals.right <= w}` : 'not rendered';
    result[`w${w}_offscreen`] = boxes.filter((b) => b.w === 0 || b.right > w).map((b) => `${b.name}(${b.x},${b.w})`).join(' ') || 'none';
    // The picker's button must end before the Goals flag starts (a long title used to paint over it).
    const picker = await page.evaluate(() => { const b = document.querySelector('.conversationWorkflowControls__summary'); if (!b) return null; const r = b.getBoundingClientRect(); return { right: Math.round(r.right), clipped: b.scrollWidth > b.clientWidth }; });
    result[`w${w}_picker_right`] = picker ? `${picker.right}${goals ? (picker.right <= goals.x ? ' (clear of Goals)' : ` OVERLAPS Goals at x=${goals.x}`) : ''}` : 'no picker';
    // The one test that matters on a phone: tapping where the flag is drawn opens Goals.
    const trigger = page.getByRole('button', { name: /^Goals/ }).first();
    const opened = await trigger.click({ timeout: 3000 }).then(() => page.getByRole('dialog', { name: 'Persistent goals' }).isVisible()).catch((e) => `click failed: ${e.message.split('\n')[0]}`);
    result[`w${w}_tap_opens_goals`] = opened;
    required[`Goals on screen and clear of the chat picker at ${w} px`] = goals && goals.w > 0 && goals.right <= w && (!picker || picker.right <= goals.x);
    required[`a tap opens Goals at ${w} px`] = opened === true;
    await page.getByRole('button', { name: 'Close goals' }).click({ timeout: 2000 }).catch(() => {});
  }
  await page.setViewportSize(before);
  report(ctx, 'phone-topbar', t0, result, required);
};

// A phone on slow Wi-Fi attaches a photo while a reply is streaming: the upload finishes and the
// remote session stays connected (it used to drop on a 10 s write deadline and lose the upload).
scenarios['phone-attach'] = async (ctx) => {
  const { page } = ctx;
  const before = page.viewportSize();
  await page.setViewportSize({ width: 390, height: 844 });
  const cdp = await page.context().newCDPSession(page);
  await cdp.send('Network.enable');
  await cdp.send('Network.emulateNetworkConditions', { offline: false, latency: 150, downloadThroughput: 150_000, uploadThroughput: 60_000 });
  const t0 = ctx.log.mark();
  await sendPrompt(ctx, 'witness phoneattach WITNESS_SLOW 25');
  await sleep(1500);
  const photo = path.join(path.dirname(ctx.mockLog), 'phone-photo.png');
  fs.copyFileSync(fs.readdirSync(path.dirname(ctx.mockLog)).filter((f) => f.endsWith('.png')).sort().map((f) => path.join(path.dirname(ctx.mockLog), f)).pop(), photo);
  const chooser = page.waitForEvent('filechooser', { timeout: 10000 });
  await page.getByRole('button', { name: /^Attach file/ }).first().click();
  await (await chooser).setFiles(photo);
  let ready = null;
  await untilTrue(() => (ready = ctx.log.after(t0).find((r) => r.msg === 'image import reply' && r.state === 'ready') || null) !== null, 90000, 'upload ready').catch(() => {});
  const dropped = ctx.log.after(t0).filter((r) => r.msg === 'remote viewer ended');
  await ctx.shot('phone-attach-after');
  await cdp.send('Network.emulateNetworkConditions', { offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: -1 });
  await page.setViewportSize(before);
  // The slow reply streams for ~25 s and the upload is ready after a few. A goal created by the next scenario would
  // queue behind this still-running turn (a chat runs one turn at a time), so wait until the turn is saved.
  await untilTrue(() => { const after = ctx.log.after(t0); return after.some(committedTurnOf(sentTo(after))); }, 60000, 'the slow prompt\'s own completed, committed message.turn');
  report(ctx, 'phone-attach', t0, {
    upload: ready ? `${ready.msg} ${logClockMs(t0, ready)} ms after the send (log clock)` : 'no ready receipt within 90 s',
    remote_sessions_dropped: dropped.length ? dropped.map((r) => r.cause).join(' | ').slice(0, 300) : 0,
  }, { 'the upload finished': ready, 'the remote session stayed connected': dropped.length === 0 });
};

// A goal card's Resume carries a longer accessible name, so match on the visible word.
const goalButton = (page, word) => page.locator('button:visible', { hasText: new RegExp(`^${word}$`) }).first();

// Goals: create a goal whose turn runs a long exec, then Pause, Resume and Stop goal from the panel.
// A goal turn's command moved to the background: the goal waits for that job
// instead of starting another turn at once, and continues when the job ends
// (gormlin_bugs:254, ruling gormlin:184).
scenarios['goal-background-wait'] = async (ctx) => {
  const { page } = ctx;
  await openGoals(page);
  await page.getByRole('button', { name: 'New goal' }).click();
  await page.getByLabel('Objective').fill('witness wait WITNESS_GOAL 101');
  await page.getByLabel('Completion criteria').fill('the sleep ends');
  await page.getByRole('button', { name: 'Create goal' }).click();
  await page.getByRole('button', { name: 'Close goals' }).click().catch(() => {});
  await untilTrue(() => alive(101) > 0, 15000, 'goal sleep 101 started');
  await rowBackground(ctx).waitFor({ state: 'visible', timeout: 30000 });
  const t0 = ctx.log.mark();
  await rowBackground(ctx).click();
  const linked = await recordLine(ctx, t0, /^moved job linked to its goal$/, 8000);
  const refused = ctx.log.after(t0).find((r) => r.msg === 'foreground command background move unsettled');
  const held = await recordLine(ctx, t0, /^goal continuation boundary observed$/, 20000);
  await sleep(6000); // a goal that does not wait starts its next turn (another `sleep 101`) within a second or two
  const sleepsWhileWaiting = alive(101);
  const readyWhileWaiting = ctx.log.after(t0).filter((r) => r.msg === 'goal continuation boundary observed' && r.outcome === 'continuation_ready').length;
  await ctx.shot('goal-bg-waiting');
  const t1 = ctx.log.mark();
  reap(101); // the job ends: the goal should now continue, and its next turn runs `sleep 101` again
  const resumed = await untilTrue(() => alive(101) > 0, 30000, 'the goal continued after its job ended').catch(() => null);
  await ctx.shot('goal-bg-continued');
  report(ctx, 'goal-background-wait', t0, {
    background_press: refused ? `REFUSED: ${refused.cause}` : 'moved',
    moved_job_linked: linked ? `${linked.goal_id} job=${linked.job_id}` : 'NO moved-job link line within 8s',
    boundary_after_move: held ? `${held.outcome}${held.outcome_reason ? ' ' + held.reason : ''} children=${held.outstanding_child_count}` : 'no boundary within 20s',
    sleeps_while_waiting: sleepsWhileWaiting,
    continuation_ready_while_waiting: readyWhileWaiting,
    continued_after_job_end_ms: resumed ? Math.round(resumed - t1.mono) : 'NO continuation within 30s of the job ending',
  }, {
    'the moved command belongs to the goal': !refused && linked,
    'the goal waits for it': held?.outcome === 'await_children' && sleepsWhileWaiting === 1 && readyWhileWaiting === 0,
    'the goal continues when it ends': resumed,
  });
  await page.getByRole('button', { name: /^Stop .*goal/ }).first().click().catch(() => {});
  await sleep(1000);
  reap(101);
};

scenarios['goal-pause-resume'] = async (ctx) => {
  const { page } = ctx;
  await openGoals(page);
  await page.getByRole('button', { name: 'New goal' }).click();
  await page.getByLabel('Objective').fill('witness goal WITNESS_GOAL 99');
  await page.getByLabel('Completion criteria').fill('the sleep ends');
  await page.getByRole('button', { name: 'Create goal' }).click();
  await untilTrue(() => alive(99) > 0, 15000, 'goal worker sleep 99 started');
  await ctx.shot('goal-running');
  const press = async (name, label, goneAfter) => {
    const t0 = ctx.log.mark();
    await goalButton(page, name).click();
    if (goneAfter) await untilTrue(() => alive(99) === 0, 30000, `sleep 99 gone after ${label}`);
    await sleep(1500);
    await ctx.shot(`goal-${label}`);
    report(ctx, `goal-${label}`, t0, { click_to_process_gone_ms: goneAfter ? Math.round(mono() - t0.mono) : 'n/a (pause/resume leave running work alone)', process_alive_after: alive(99) }, { 'pause and resume leave the running command alone': goneAfter || alive(99) === 1 });
    return t0;
  };
  await press('Pause', 'pause', false);
  await goalButton(page, 'Resume').waitFor({ state: 'visible', timeout: 15000 });
  await press('Resume', 'resume', false);
  await goalButton(page, 'Pause').waitFor({ state: 'visible', timeout: 15000 });
  const t0 = ctx.log.mark();
  await page.getByRole('button', { name: /^Stop .*goal/ }).first().click();
  const gone = await untilTrue(() => alive(99) === 0, 30000, 'sleep 99 killed by Stop goal');
  await sleep(1500);
  await ctx.shot('goal-stop');
  report(ctx, 'goal-stop', t0, { click_to_process_gone_ms: Math.round(gone - t0.mono), process_alive_after: alive(99) });
};
