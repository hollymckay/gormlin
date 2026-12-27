// 348: Edit a heartbeat's prompt, press Pause all, then save the edit. The save must not put the stale
// pre-pause snapshot back: the schedule stays paused by Pause all, keeps its due time and keeps the new
// prompt. The agents tool's schedule_update then changes the prompt alone (a partial update) and the same
// holds. Resume all is offered for it and brings it back with the last prompt. The store's own lines for the
// create, the pause, both saves and the resume are required, correlated by schedule id, and printed beside
// what the panel showed. Each record is taken at the stage that wrote it, because the host rotates its log:
// a read made later holds only what the new file has, so a record written before the rotation is gone (CI
// 52141735984 lost the create, the pause and the Admin save that way). Every record is kept once, and the order
// check reads the file's own order when the file still holds all five, the order the harness saw them otherwise.
import { admin } from './local-model.mjs';
import { mono, sleep } from './lib.mjs';
import { report, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const RUN = new Date().toISOString().replace(/[-:T]/g, '').slice(8, 14);
const BEFORE = `WSTALE witness heartbeat before ${RUN}`;
const AFTER = `WSTALE witness heartbeat after ${RUN}`;
const TOOL = `WSTALE witness heartbeat by tool ${RUN}`;

const when = (v) => (typeof v === 'string' ? Date.parse(v) : NaN);
const sameTime = (a, b) => !Number.isNaN(when(a)) && when(a) === when(b);
const only = (r, names) => Array.isArray(r?.fields) && r.fields.length === names.length && names.every((n, i) => r.fields[i] === n);
// A save that left the schedule as Pause all had it: off, paused by Pause all, the created due time kept.
const stillPaused = (r, created) => r?.enabled === false && r.paused_by === 'pause_all' && r.due === 'kept' && sameTime(r.next_due_at, created?.next_due_at);

export async function heartbeatEditPause(ctx) {
  const { page } = ctx;
  const t0 = ctx.log.mark();
  // A schedule's destination is the agent's Main conversation, which the first chat turn makes.
  await sendPrompt(ctx, `witness heartbeat pause setup ${RUN}`);
  await page.getByText('mock reply').last().waitFor({ state: 'visible', timeout: 60000 });
  await admin(page, 'Agents');
  const beats = page.locator('#agent-heartbeats');
  await beats.waitFor({ timeout: 60000 });
  // The label's text holds the box's own text once it has any, so a label match by exact name stops finding a filled box.
  const instructions = beats.locator('form label').filter({ hasText: /^Instructions/ }).locator('textarea');
  await instructions.waitFor({ timeout: 30000 });
  const article = (prompt) => beats.locator('.heartbeat__schedule', { hasText: prompt });
  const shown = async (prompt) => { const a = article(prompt); return (await a.count()) ? a.first().innerText() : ''; };
  const heading = async (prompt) => { const a = article(prompt); return (await a.count()) ? a.first().locator('.heartbeat__heading strong').innerText() : ''; };
  const dueOf = (body) => (body.match(/(?:Next due|Saved due time): ([^\n]+)/) ?? [])[1] ?? '';
  // The panel's own words when it refuses a save, so a refusal is read instead of a timeout.
  const refusal = async () => { const a = beats.locator('[role="alert"]'); return (await a.count()) ? (await a.first().innerText()).trim() : ''; };

  // The store's records, each taken at the stage that writes it and kept once with the harness time it was seen:
  // the host rotates its log, so a single read at the end can no longer hold a record written before the rotation.
  const seen = [];
  const keep = (rec) => {
    if (!rec) return rec;
    const key = `${rec.msg}|${rec.schedule_id ?? ''}|${rec.revision ?? ''}|${rec.time}`;
    if (!seen.some((s) => s.key === key)) seen.push({ key, rec, at: mono() });
    return rec;
  };
  const orderOf = (rec) => (rec ? seen.findIndex((s) => s.rec === rec) : -1);
  // The newest record after the mark that this run does not hold yet: a read made after a rotation returns the
  // whole file, so the newest match is this stage's own and an earlier one already kept is not counted twice.
  const newestAfter = async (m, match, ms) => {
    const end = mono() + ms;
    while (mono() < end) {
      const kept = (r) => seen.some((s) => s.rec.msg === r.msg && s.rec.time === r.time);
      const hit = ctx.log.after(m).filter(match).filter((r) => !kept(r)).pop();
      if (hit) return hit;
      await sleep(100);
    }
    return null;
  };
  // A save must be newer than the save before it, so a read that still holds the earlier one cannot pass for this one.
  // Every write moves the revision on (Pause all too), so "above the last save" is what tells the two saves apart.
  const saveAfter = (m, above, ms) => newestAfter(m, (r) => r.msg === 'heartbeat.schedule_updated' && r.schedule_id === id && (r.revision ?? 0) > above, ms);

  // 1. This agent's heartbeat with a known prompt, enabled, so a due time is shown; the interval is left as it is.
  const mCreate = ctx.log.mark();
  await instructions.fill(BEFORE);
  await beats.getByLabel('Enable recurring work when saved', { exact: true }).check();
  await beats.getByRole('button', { name: 'Save heartbeat', exact: true }).click();
  await untilTrue(async () => /^Enabled/.test(await heading(BEFORE)) || (await refusal()) !== '', 30000, 'the new heartbeat is listed as Enabled, or the panel says why not');
  const refusedFirst = await refusal();
  if (refusedFirst) throw new Error(`heartbeat-edit-pause: the panel refused the new heartbeat: ${refusedFirst}`);
  const created = keep(await untilLine(ctx, mCreate, (r) => r.msg === 'heartbeat.schedule_created' && Boolean(r.schedule_id), 15000));
  if (!created) throw new Error('heartbeat-edit-pause: the host logged no heartbeat.schedule_created line for the new heartbeat');
  const id = created.schedule_id;
  const createdHeading = await heading(BEFORE);
  const dueEnabled = dueOf(await shown(BEFORE));
  console.log(`heartbeat-edit-pause: created as ${JSON.stringify(createdHeading)}; next due ${JSON.stringify(dueEnabled)}`);
  await ctx.shot('heartbeat-created');

  // 2. Change the prompt and nothing else.
  await article(BEFORE).getByRole('button', { name: 'Edit heartbeat', exact: true }).click();
  await untilTrue(async () => (await instructions.inputValue()) === BEFORE, 15000, 'the edit form holds the saved prompt');
  await instructions.fill(AFTER);
  await ctx.shot('heartbeat-editing');

  // 3. Pause all with the edit unsaved. The form is not a save, so it must keep the typed prompt.
  const pauseAll = beats.getByRole('button', { name: /^Pause all/i });
  await untilTrue(async () => pauseAll.isEnabled(), 20000, 'Pause all is offered for the new heartbeat');
  const mPause = ctx.log.mark();
  await pauseAll.click();
  await untilTrue(async () => /Paused by Pause all/.test(await heading(BEFORE)), 30000, 'Pause all pauses this heartbeat');
  const pauseRec = keep(await untilLine(ctx, mPause, (r) => r.msg === 'heartbeat.pause_all' && Array.isArray(r.schedule_ids) && r.schedule_ids.includes(id), 15000));
  const pausedHeading = await heading(BEFORE);
  const duePaused = dueOf(await shown(BEFORE));
  const formKept = (await instructions.inputValue()) === AFTER;
  const resume = beats.getByRole('button', { name: /^Resume all/i });
  const resumeTextPaused = await resume.innerText();
  console.log(`heartbeat-edit-pause: after Pause all: ${JSON.stringify(pausedHeading)}; saved due time ${JSON.stringify(duePaused)}; form holds the new prompt=${formKept}; ${JSON.stringify(resumeTextPaused)}`);
  await ctx.shot('heartbeat-paused-with-edit');

  // 4. Save the edit that the form still holds. The schedule is paused by Pause all as it was, the due time did not
  // move (the timing did not change), and the saved prompt is the new one.
  const mAdminSave = ctx.log.mark();
  await beats.getByRole('button', { name: 'Save heartbeat changes', exact: true }).click();
  await untilTrue(async () => (await article(AFTER).count()) > 0 || (await refusal()) !== '', 30000, 'the saved prompt is listed, or the panel says why not');
  const adminSave = keep(await saveAfter(mAdminSave, -1, 20000)); // no save of this schedule yet
  const refusedSave = await refusal();
  if (refusedSave) console.log(`heartbeat-edit-pause: the panel refused the save: ${refusedSave}`);
  const savedHeading = await heading(AFTER);
  const savedBody = await shown(AFTER);
  const dueSaved = dueOf(savedBody);
  // The Resume all count comes from a second read of the host, so give that read a moment before saying it is not offered.
  const resumable = await untilTrue(async () => resume.isEnabled(), 15000, 'Resume all is offered for the paused heartbeat')
    .then(() => true, (err) => { console.log(`heartbeat-edit-pause: ${err.message}`); return false; });
  console.log(`heartbeat-edit-pause: after saving the edit: ${JSON.stringify(savedHeading)}; due ${JSON.stringify(dueSaved)}; prompt listed=${savedBody.includes(AFTER)}; Resume all offered=${resumable} ${JSON.stringify(await resume.innerText())}`);
  await ctx.shot('heartbeat-saved-while-paused');

  // 5. The agent changes the prompt alone with the agents tool's schedule_update, while the schedule is still paused
  // by Pause all. The provider's tool is the agents family action schedule_update; the retired `schedule` tool is gone,
  // and a scripted call to it only searches for a tool the host no longer offers.
  const mTool = ctx.log.mark();
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'agents', args: { action: 'schedule_update', schedule_id: id, prompt: TOOL } }])}`);
  const named = keep(await untilLine(ctx, mTool, (r) => r.msg === 'schedule update sends named fields only' && r.schedule_id === id, 60000));
  const toolSave = keep(await saveAfter(mTool, adminSave?.revision ?? -1, 30000));
  const toolRefused = ctx.log.after(mTool).filter((r) => r.msg === 'schedule tool refused' && r.action === 'update').pop();
  await admin(page, 'Agents');
  await beats.waitFor({ timeout: 30000 });
  await beats.getByRole('button', { name: 'Refresh heartbeats', exact: true }).click();
  await untilTrue(async () => (await article(TOOL).count()) > 0, 30000, 'the tool\'s prompt is listed').catch((err) => console.log(`heartbeat-edit-pause: ${err.message}`));
  const toolHeading = await heading(TOOL);
  const toolBody = await shown(TOOL);
  const dueTool = dueOf(toolBody);
  console.log(`heartbeat-edit-pause: after the tool's update: ${JSON.stringify(toolHeading)}; due ${JSON.stringify(dueTool)}; prompt listed=${toolBody.includes(TOOL)}${toolRefused ? `; the tool refused: ${toolRefused.cause}` : ''}`);
  await ctx.shot('heartbeat-tool-updated');

  // 6. Resume all brings back exactly this schedule, with the last prompt.
  let resumed = false;
  let promptResumed = false;
  let dueResumed = '';
  let resumeRec = null;
  const resumeBtn = beats.getByRole('button', { name: /^Resume all/i });
  if (await resumeBtn.isEnabled().catch(() => false)) {
    const mResume = ctx.log.mark();
    await resumeBtn.click();
    await untilTrue(async () => /^Enabled/.test(await heading(TOOL)), 30000, 'Resume all enables the heartbeat again').catch((err) => console.log(`heartbeat-edit-pause: ${err.message}`));
    resumeRec = keep(await untilLine(ctx, mResume, (r) => r.msg === 'heartbeat.resume_all' && Array.isArray(r.schedule_ids) && r.schedule_ids.includes(id), 15000));
    const body = await shown(TOOL);
    resumed = /^Enabled/.test(await heading(TOOL));
    promptResumed = body.includes(TOOL);
    dueResumed = dueOf(body);
    await ctx.shot('heartbeat-resumed');
  }
  console.log(`heartbeat-edit-pause: after Resume all: enabled=${resumed}; prompt kept=${promptResumed}; next due ${JSON.stringify(dueResumed)}`);

  // The store's account, collected stage by stage (a final read of the log is not enough: see the header). Each
  // record is printed once, so the evidence survives a rotation that drops it from the file.
  const updates = [adminSave, toolSave].filter(Boolean);
  for (const { rec: r } of seen) {
    console.log('heartbeat-edit-pause: log ' + JSON.stringify({ msg: r.msg, schedule_id: r.schedule_id, enabled: r.enabled, paused_by: r.paused_by, next_due_at: r.next_due_at, revision: r.revision, fields: r.fields, due: r.due, timing: r.timing, schedule_ids: r.schedule_ids }));
  }
  // The file's own order says the most, so it is used whenever the file still holds all five records; a rotation
  // leaves it holding only some, and then the order is the one the harness saw them in, which follows the stages
  // it waited through. Either way every record must be there and the order must be the whole sequence.
  const records = [created, pauseRec, adminSave, toolSave, resumeRec];
  const final = ctx.log.after(t0); // one read of what the file holds now
  const indexInFile = (rec) => (rec ? final.findIndex((r) => r.msg === rec.msg && r.time === rec.time) : -1);
  const byFile = records.map(indexInFile);
  const fileHoldsAll = byFile.every((i) => i >= 0);
  const order = fileHoldsAll ? byFile : records.map(orderOf);
  const inOrder = order.every((v, i) => v >= 0 && (i === 0 || order[i - 1] < v));
  console.log(`heartbeat-edit-pause: order ${fileHoldsAll ? 'in the log file' : `as the harness saw it (the log file no longer holds all five: ${JSON.stringify(byFile)})`}: ${JSON.stringify(order)}`);

  const checks = {
    'the new heartbeat is listed as Enabled with a due time': /^Enabled/.test(createdHeading) && dueEnabled !== '',
    'the store created it enabled with a due time': created.enabled === true && !Number.isNaN(when(created.next_due_at)),
    'Pause all leaves the heartbeat paused by Pause all': /Paused by Pause all/.test(pausedHeading),
    'the store records Pause all naming this schedule': Boolean(pauseRec),
    'the open edit form keeps the new prompt through Pause all': formKept,
    'saving the edited prompt leaves it paused by Pause all': /Paused by Pause all/.test(savedHeading),
    'the list carries the new prompt after the save': savedBody.includes(AFTER),
    'the heartbeat is not shown as Enabled after the save': savedHeading !== '' && !/^Enabled/.test(savedHeading),
    'the due time is the same after the save': duePaused !== '' && dueSaved === duePaused,
    'Resume all is offered for the paused heartbeat': resumable,
    'the store records the Admin save as prompt only, still off, paused_by pause_all, created due time kept': only(adminSave, ['prompt']) && stillPaused(adminSave, created),
    'the schedule tool named the prompt alone and no timing': Boolean(named) && only(named, ['prompt']) && named.timing === 'unchanged',
    'the schedule tool was not refused': !toolRefused,
    'the store records the tool save as prompt only, still off, paused_by pause_all, created due time kept': Boolean(toolSave) && only(toolSave, ['prompt']) && stillPaused(toolSave, created) && toolSave.revision > adminSave?.revision,
    'the store records exactly these two saves for the schedule': updates.length === 2,
    'the list shows the tool\'s prompt, still paused by Pause all, same due time': /Paused by Pause all/.test(toolHeading) && toolBody.includes(TOOL) && dueTool !== '' && dueTool === duePaused,
    'Resume all brings it back with the tool\'s prompt': resumed && promptResumed,
    'the due time is the same after Resume all': dueResumed !== '' && dueResumed === duePaused,
    'the store records Resume all naming this schedule': Boolean(resumeRec),
    'the store lines come in order: created, Pause all, Admin save, tool save, Resume all': inOrder,
  };
  for (const [what, ok] of Object.entries(checks)) console.log(`heartbeat-edit-pause: ${ok ? 'PASS' : 'FAIL'} ${what}`);
  report(ctx, 'heartbeat-edit-pause', t0, {
    created_heading: createdHeading, paused_heading: pausedHeading, next_due_before_edit: dueEnabled, due_while_paused: duePaused, due_after_save: dueSaved, due_after_tool: dueTool, due_after_resume: dueResumed,
    form_kept_new_prompt: formKept, heading_after_save: savedHeading, heading_after_tool: toolHeading, resume_all_while_paused: resumeTextPaused,
    save_records: updates.length, created_next_due_at: created.next_due_at ?? 'not reported', admin_save_next_due_at: adminSave?.next_due_at ?? 'not reported', tool_save_next_due_at: toolSave?.next_due_at ?? 'not reported',
  }, checks);
}
