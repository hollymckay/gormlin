// 348: Edit a heartbeat's prompt, press Pause all, then save the edit. The save must not put the stale
// pre-pause snapshot back: the schedule stays paused by Pause all, keeps its due time and keeps the new
// prompt, and Resume all is offered for it and brings it back with that prompt. The store's own lines for
// the create, the pause and the save are printed beside what the panel showed, so the two accounts agree.
import { admin } from './local-model.mjs';
import { report, sendPrompt, untilTrue } from './scenarios.mjs';

const RUN = new Date().toISOString().replace(/[-:T]/g, '').slice(8, 14);
const BEFORE = `WSTALE witness heartbeat before ${RUN}`;
const AFTER = `WSTALE witness heartbeat after ${RUN}`;

export async function heartbeatEditPause(ctx) {
  const { page } = ctx;
  const t0 = ctx.log.mark();
  // A schedule's destination is the agent's Main conversation, which the first chat turn makes.
  await sendPrompt(ctx, `witness heartbeat pause setup ${RUN}`);
  await page.getByText('mock reply').last().waitFor({ state: 'visible', timeout: 60000 });
  await admin(page, 'Agents');
  const beats = page.locator('#agent-heartbeats');
  await beats.waitFor({ timeout: 60000 });
  const instructions = beats.getByLabel('Instructions', { exact: true });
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

  // 5. Resume all is offered for a schedule paused by Pause all, and brings it back with the new prompt.
  let resumed = false;
  let promptResumed = false;
  let dueResumed = '';
  if (resumable) {
    await resume.click();
    await untilTrue(async () => /^Enabled/.test(await heading(AFTER)), 30000, 'Resume all enables the heartbeat again');
    const body = await shown(AFTER);
    resumed = true;
    promptResumed = body.includes(AFTER);
    dueResumed = dueOf(body);
    await ctx.shot('heartbeat-resumed');
  }
  console.log(`heartbeat-edit-pause: after Resume all: enabled=${resumed}; prompt kept=${promptResumed}; next due ${JSON.stringify(dueResumed)}`);

  // The store's account of the same three presses. A field the line does not carry is left out of the checks.
  const lines = ctx.log.after(t0).filter((r) => /^heartbeat\./.test(r.msg || ''));
  const created = lines.find((r) => r.msg === 'heartbeat.schedule_created' && r.schedule_id);
  const id = created?.schedule_id;
  const updates = lines.filter((r) => r.msg === 'heartbeat.schedule_updated' && r.schedule_id === id);
  const lastUpdate = updates.at(-1);
  for (const r of lines.filter((r) => r.schedule_id === id || /^heartbeat\.(pause_all|resume_all)$/.test(r.msg || ''))) {
    console.log('heartbeat-edit-pause: log ' + JSON.stringify({ msg: r.msg, schedule_id: r.schedule_id, enabled: r.enabled, paused_by: r.paused_by, next_due_at: r.next_due_at, revision: r.revision, changed: r.changed, schedule_ids: r.schedule_ids }));
  }
  const storeDueKept = !created?.next_due_at || !lastUpdate?.next_due_at || created.next_due_at === lastUpdate.next_due_at;
  const storeSaysPaused = typeof lastUpdate?.enabled !== 'boolean' || lastUpdate.enabled === false;

  const checks = {
    'the new heartbeat is listed as Enabled with a due time': /^Enabled/.test(createdHeading) && dueEnabled !== '',
    'Pause all leaves the heartbeat paused by Pause all': /Paused by Pause all/.test(pausedHeading),
    'the open edit form keeps the new prompt through Pause all': formKept,
    'saving the edited prompt leaves it paused by Pause all': /Paused by Pause all/.test(savedHeading),
    'the list carries the new prompt after the save': savedBody.includes(AFTER),
    'the heartbeat is not shown as Enabled after the save': !/^Enabled/.test(savedHeading),
    'the due time is the same after the save': duePaused !== '' && dueSaved === duePaused,
    'Resume all is offered for the paused heartbeat': resumable,
    'Resume all brings it back with the new prompt': resumed && promptResumed,
    'the due time is the same after Resume all': dueResumed !== '' && dueResumed === duePaused,
    'the store keeps the due time across the save': storeDueKept,
    'the store records the save with the heartbeat still paused': storeSaysPaused,
  };
  for (const [what, ok] of Object.entries(checks)) console.log(`heartbeat-edit-pause: ${ok ? 'PASS' : 'FAIL'} ${what}`);
  report(ctx, 'heartbeat-edit-pause', t0, {
    created_heading: createdHeading, paused_heading: pausedHeading, next_due_before_edit: dueEnabled, due_while_paused: duePaused, due_after_save: dueSaved, due_after_resume: dueResumed,
    form_kept_new_prompt: formKept, heading_after_save: savedHeading, resume_all_while_paused: resumeTextPaused,
    save_records: updates.length, created_next_due_at: created?.next_due_at ?? 'not reported', saved_next_due_at: lastUpdate?.next_due_at ?? 'not reported',
  }, checks);
}
