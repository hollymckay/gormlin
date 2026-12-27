// 348: Edit a heartbeat's prompt, press Pause all, then save the edit. The save must not put the stale
// pre-pause snapshot back: the schedule stays paused by Pause all, keeps its due time and keeps the new
// prompt. The agents tool's schedule_update then changes the prompt alone (a partial update) and the same holds. Resume all is
// offered for it and brings it back with the last prompt. The store's own lines for the create, the pause, both
// saves and the resume are required, correlated by schedule id, and printed beside what the panel showed.
import fs from 'node:fs';
import path from 'node:path';
import { gunzipSync } from 'node:zlib';
import { admin } from './local-model.mjs';
import { report, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const RUN = new Date().toISOString().replace(/[-:T]/g, '').slice(8, 14);
const BEFORE = `WSTALE witness heartbeat before ${RUN}`;
const AFTER = `WSTALE witness heartbeat after ${RUN}`;
const TOOL = `WSTALE witness heartbeat by tool ${RUN}`;

const when = (v) => (typeof v === 'string' ? Date.parse(v) : NaN);
const sameTime = (a, b) => !Number.isNaN(when(a)) && a === b;
const only = (r, names) => Array.isArray(r?.fields) && r.fields.length === names.length && names.every((n, i) => r.fields[i] === n);
// A save that left the schedule as Pause all had it: off, paused by Pause all, the created due time kept.
const stillPaused = (r, created) => r?.enabled === false && r.paused_by === 'pause_all' && r.due === 'kept' && sameTime(r.next_due_at, created?.next_due_at);

// FileSink starts each new generation with diag.log.rotated naming the gzip it just closed
// (internal/diag/file_sink_rotation.go). Follow those links back to our cursor, then consume
// forward in file order. Even a rotation between polls can't hide a third save or a refusal.
// Marks index the collected records, not timestamps, inodes or individual expected events.
async function heartbeatLog(file) {
  const records = [];
  let firstLine, offset, rotations = 0;
  function collect(buf) {
    const end = buf.lastIndexOf(0x0a) + 1; // leave any incomplete line for the next poll
    if (!end) return false;
    const head = buf.toString('utf8', 0, buf.indexOf(0x0a));
    if (firstLine === undefined) {
      firstLine = head;
      offset = end;
      return true;
    }
    if (head !== firstLine) {
      const { msg, segment } = JSON.parse(head);
      if (msg !== 'diag.log.rotated' || !/^gormlin\.log\.jsonl\.segment-\d+-\d+\.gz$/.test(segment) || ++rotations > 16) {
        throw new Error('heartbeat-edit-pause: cannot follow host log rotation chain within 16 segments');
      }
      const closed = gunzipSync(fs.readFileSync(path.join(path.dirname(file), segment)), { maxOutputLength: 32 << 20 });
      if (!collect(closed) || offset !== closed.length) throw new Error(`heartbeat-edit-pause: incomplete host log segment ${segment}`);
      console.log(`heartbeat-edit-pause: read rotated segment ${segment}; schedule records so far=${records.length}`);
      firstLine = head;
      offset = 0;
    }
    if (end < offset) throw new Error('heartbeat-edit-pause: host log truncated within a generation');
    for (const line of buf.toString('utf8', offset, end).split('\n')) {
      if (!line) continue;
      const r = JSON.parse(line);
      if (r.schedule_id || r.msg === 'heartbeat.pause_all' || r.msg === 'heartbeat.resume_all') records.push(r);
      if (records.length > 4096) throw new Error('heartbeat-edit-pause: more than 4096 schedule records');
    }
    offset = end;
    return true;
  }
  function refresh() {
    let active;
    try { active = fs.readFileSync(file); } catch (err) {
      if (err.code === 'ENOENT') return false; // between unlink and reopen; retry on the next poll
      throw err;
    }
    return collect(active);
  }
  await untilTrue(refresh, 10000, 'host log first complete line');
  return {
    mark() { refresh(); return records.length; },
    after(mark) { refresh(); return records.slice(mark); },
  };
}

export async function heartbeatEditPause(source) {
  const ctx = { ...source, log: await heartbeatLog(source.log.file) };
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

  // 1. This agent's heartbeat with a known prompt, enabled, so a due time is shown; the interval is left as it is.
  await instructions.fill(BEFORE);
  await beats.getByLabel('Enable recurring work when saved', { exact: true }).check();
  await beats.getByRole('button', { name: 'Save heartbeat', exact: true }).click();
  await untilTrue(async () => /^Enabled/.test(await heading(BEFORE)) || (await refusal()) !== '', 30000, 'the new heartbeat is listed as Enabled, or the panel says why not');
  const refusedFirst = await refusal();
  if (refusedFirst) throw new Error(`heartbeat-edit-pause: the panel refused the new heartbeat: ${refusedFirst}`);
  const createdHeading = await heading(BEFORE);
  const dueEnabled = dueOf(await shown(BEFORE));
  console.log(`heartbeat-edit-pause: created as ${JSON.stringify(createdHeading)}; next due ${JSON.stringify(dueEnabled)}`);
  await ctx.shot('heartbeat-created');
  const created = await untilLine(ctx, t0, (r) => r.msg === 'heartbeat.schedule_created' && Boolean(r.schedule_id), 15000);
  if (!created) throw new Error('heartbeat-edit-pause: the host logged no heartbeat.schedule_created line for the new heartbeat');
  const id = created.schedule_id;

  // 2. Change the prompt and nothing else.
  await article(BEFORE).getByRole('button', { name: 'Edit heartbeat', exact: true }).click();
  await untilTrue(async () => (await instructions.inputValue()) === BEFORE, 15000, 'the edit form holds the saved prompt');
  await instructions.fill(AFTER);
  await ctx.shot('heartbeat-editing');

  // 3. Pause all with the edit unsaved. The form is not a save, so it must keep the typed prompt.
  const pauseAll = beats.getByRole('button', { name: /^Pause all/i });
  await untilTrue(async () => pauseAll.isEnabled(), 20000, 'Pause all is offered for the new heartbeat');
  await pauseAll.click();
  await untilTrue(async () => /Paused by Pause all/.test(await heading(BEFORE)), 30000, 'Pause all pauses this heartbeat');
  const pausedHeading = await heading(BEFORE);
  const duePaused = dueOf(await shown(BEFORE));
  const formKept = (await instructions.inputValue()) === AFTER;
  const resume = beats.getByRole('button', { name: /^Resume all/i });
  const resumeTextPaused = await resume.innerText();
  console.log(`heartbeat-edit-pause: after Pause all: ${JSON.stringify(pausedHeading)}; saved due time ${JSON.stringify(duePaused)}; form holds the new prompt=${formKept}; ${JSON.stringify(resumeTextPaused)}`);
  await ctx.shot('heartbeat-paused-with-edit');

  // 4. Save the edit that the form still holds. The schedule is paused by Pause all as it was, the due time did not
  // move (the timing did not change), and the saved prompt is the new one.
  await beats.getByRole('button', { name: 'Save heartbeat changes', exact: true }).click();
  await untilTrue(async () => (await article(AFTER).count()) > 0 || (await refusal()) !== '', 30000, 'the saved prompt is listed, or the panel says why not');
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
  const isUpdate = (r) => r.msg === 'heartbeat.schedule_updated' && r.schedule_id === id;
  if (!await untilLine(ctx, t0, isUpdate, 15000)) throw new Error('heartbeat-edit-pause: the host did not log the Admin save');

  // 5. The provider sees agents.schedule_update; the family dispatches it to the schedule member as update.
  const toolMark = ctx.log.mark();
  await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'agents', args: { action: 'schedule_update', schedule_id: id, prompt: TOOL } }])}`);
  const isRefusal = (r) => r.msg === 'schedule tool refused' && r.action === 'update' && r.schedule_id === id;
  const outcome = await untilLine(ctx, toolMark, (r) => isUpdate(r) || isRefusal(r), 60000);
  if (!outcome) throw new Error('heartbeat-edit-pause: no store update or refusal after agents.schedule_update');
  if (isRefusal(outcome)) throw new Error(`heartbeat-edit-pause: agents.schedule_update refused: ${outcome.cause}`);
  await admin(page, 'Agents');
  await beats.waitFor({ timeout: 30000 });
  await beats.getByRole('button', { name: 'Refresh heartbeats', exact: true }).click();
  await untilTrue(async () => (await article(TOOL).count()) > 0, 30000, 'the tool\'s prompt is listed').catch((err) => console.log(`heartbeat-edit-pause: ${err.message}`));
  const toolHeading = await heading(TOOL);
  const toolBody = await shown(TOOL);
  const dueTool = dueOf(toolBody);
  console.log(`heartbeat-edit-pause: after the tool's update: ${JSON.stringify(toolHeading)}; due ${JSON.stringify(dueTool)}; prompt listed=${toolBody.includes(TOOL)}`);
  await ctx.shot('heartbeat-tool-updated');

  // 6. Resume all brings back exactly this schedule, with the last prompt.
  // The count comes from a separate list read. Let click wait for the button to become enabled.
  await resume.click({ timeout: 15000 });
  await untilTrue(async () => /^Enabled/.test(await heading(TOOL)), 30000, 'Resume all enables the heartbeat again');
  const body = await shown(TOOL);
  const resumed = /^Enabled/.test(await heading(TOOL));
  const promptResumed = body.includes(TOOL);
  const dueResumed = dueOf(body);
  await ctx.shot('heartbeat-resumed');
  console.log(`heartbeat-edit-pause: after Resume all: enabled=${resumed}; prompt kept=${promptResumed}; next due ${JSON.stringify(dueResumed)}`);

  // The store's account, correlated by schedule id. Every record is required: a line that is missing, or lacks a field
  // the check reads, is a failure and is named as one.
  await untilLine(ctx, t0, (r) => r.msg === 'heartbeat.resume_all' && Array.isArray(r.schedule_ids) && r.schedule_ids.includes(id), 10000);
  const lines = ctx.log.after(t0); // all schedule records since the mark, across generations
  const naming = (msg) => lines.find((r) => r.msg === msg && Array.isArray(r.schedule_ids) && r.schedule_ids.includes(id));
  const pauseRec = naming('heartbeat.pause_all');
  const resumeRec = naming('heartbeat.resume_all');
  const named = lines.find((r) => r.msg === 'schedule update sends named fields only' && r.schedule_id === id);
  const updates = lines.filter(isUpdate);
  const [adminSave, toolSave] = updates;
  for (const r of lines.filter((r) => r.schedule_id === id || /^heartbeat\.(pause_all|resume_all)$/.test(r.msg || ''))) {
    console.log('heartbeat-edit-pause: log ' + JSON.stringify({ msg: r.msg, schedule_id: r.schedule_id, enabled: r.enabled, paused_by: r.paused_by, next_due_at: r.next_due_at, revision: r.revision, fields: r.fields, due: r.due, timing: r.timing, schedule_ids: r.schedule_ids }));
  }
  const at = (r) => (r ? lines.indexOf(r) : -1);
  const createdRec = lines.find((r) => r.msg === 'heartbeat.schedule_created' && r.schedule_id === id);

  const checks = {
    'the new heartbeat is listed as Enabled with a due time': /^Enabled/.test(createdHeading) && dueEnabled !== '',
    'the store created it enabled with a due time': created.enabled === true && !Number.isNaN(when(created.next_due_at)),
    'Pause all leaves the heartbeat paused by Pause all': /Paused by Pause all/.test(pausedHeading),
    'the store records Pause all naming this schedule': Boolean(pauseRec),
    'the open edit form keeps the new prompt through Pause all': formKept,
    'saving the edited prompt leaves it paused by Pause all': /Paused by Pause all/.test(savedHeading),
    'the list carries the new prompt after the save': savedBody.includes(AFTER),
    'the heartbeat is not shown as Enabled after the save': savedHeading !== '' && !/^Enabled/.test(savedHeading),
    'the due time is the same after Pause all and the save': duePaused !== '' && duePaused === dueEnabled && dueSaved === duePaused,
    'Resume all is offered for the paused heartbeat': resumable,
    'the store records the Admin save as prompt only, still off, paused_by pause_all, created due time kept': only(adminSave, ['prompt']) && stillPaused(adminSave, created),
    'the schedule tool named the prompt alone and no timing': Boolean(named) && only(named, ['prompt']) && named.timing === 'unchanged',
    'the schedule tool was not refused': !lines.some(isRefusal),
    'the store records the tool save as prompt only, still off, paused_by pause_all, created due time kept': only(toolSave, ['prompt']) && stillPaused(toolSave, created) && toolSave.revision > adminSave?.revision,
    'the store records exactly these two saves for the schedule': updates.length === 2,
    'the list shows the tool\'s prompt, still paused by Pause all, same due time': /Paused by Pause all/.test(toolHeading) && toolBody.includes(TOOL) && dueTool !== '' && dueTool === duePaused,
    'Resume all brings it back with the tool\'s prompt': resumed && promptResumed,
    'the due time is the same after Resume all': dueResumed !== '' && dueResumed === duePaused,
    'the store records Resume all naming this schedule': Boolean(resumeRec),
    'the host lines come in order: created, Pause all, Admin save, named tool fields, tool save, Resume all': [createdRec, pauseRec, adminSave, named, toolSave, resumeRec].every((r, i, all) => at(r) >= 0 && (i === 0 || at(all[i - 1]) < at(r))),
  };
  for (const [what, ok] of Object.entries(checks)) console.log(`heartbeat-edit-pause: ${ok ? 'PASS' : 'FAIL'} ${what}`);
  report(ctx, 'heartbeat-edit-pause', t0, {
    created_heading: createdHeading, paused_heading: pausedHeading, next_due_before_edit: dueEnabled, due_while_paused: duePaused, due_after_save: dueSaved, due_after_tool: dueTool, due_after_resume: dueResumed,
    form_kept_new_prompt: formKept, heading_after_save: savedHeading, heading_after_tool: toolHeading, resume_all_while_paused: resumeTextPaused,
    save_records: updates.length, created_next_due_at: created.next_due_at ?? 'not reported', admin_save_next_due_at: adminSave?.next_due_at ?? 'not reported', tool_save_next_due_at: toolSave?.next_due_at ?? 'not reported',
  }, checks);
}
