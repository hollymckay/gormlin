// child-labels: a child result card keeps its label after its child job is archived and the host restarts, and a
// card whose child job file was deleted by hand shows the plain 'a worker' label (SURVEY-W14-archive item 2).
// Steps: spawn one subagent (mock WITNESS_CHILD), wait for its result card in the parent chat, archive the child
// from the Board, restart, look at the card; then stop, delete the archived child job file, start, look again.
// The host log must have no 'child result label unavailable' line and the UI no
// transcript.child_result_label_unavailable warning after either restart.
import fs from 'node:fs';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { sendPrompt, untilLine, report } from './scenarios.mjs';

const TITLE = 'witness child labels';
const card = (page) => page.locator('[aria-label^="Child result from"]').first();

async function cardLabel(ctx, step) {
  const { page } = ctx;
  if (!(await card(page).isVisible().catch(() => false))) await page.getByRole('tab', { name: 'Chat' }).first().click().catch(() => {});
  await card(page).waitFor({ state: 'visible', timeout: 60000 });
  await sleep(1500); // the label read is batched and answered after the card mounts
  await ctx.shot(`childlabels-${step}`);
  return card(page).getAttribute('aria-label');
}

const failures = (ctx, mark) => ctx.log.after(mark).filter((r) => r.msg === 'child result label unavailable' || r.msg === 'transcript.child_result_label_unavailable');

export async function childLabels(ctx) {
  const { page } = ctx;
  const t0 = ctx.log.mark();
  await sendPrompt(ctx, 'witness childlabels WITNESS_CHILD');
  const before = await cardLabel(ctx, 'before-archive');
  await page.getByRole('button', { name: 'Board' }).first().click();
  const archive = page.getByRole('button', { name: new RegExp(`^Archive .*${TITLE}`) }).first();
  await archive.waitFor({ state: 'visible', timeout: 30000 });
  await ctx.shot('childlabels-board');
  const tArchive = ctx.log.mark();
  await archive.click();
  const dropped = await untilLine(ctx, tArchive, (r) => r.msg === 'conversation.child.assignment_dropped', 15000);
  const jobID = dropped?.job_id;

  const tRestart1 = ctx.log.mark();
  await ctx.restartApp();
  const archivedLabel = await cardLabel(ctx, 'after-archive-restart');
  const archiveRead = await untilLine(ctx, tRestart1, (r) => r.msg === 'conversation.child.result_label_archive_read', 10000);
  // Remount the card (another stage tab and back): the label is not read or reported again.
  const tRemount = ctx.log.mark();
  await page.getByRole('button', { name: 'Board' }).first().click();
  await sleep(800);
  await cardLabel(ctx, 'after-remount');
  const remountReads = ctx.log.after(tRemount).filter((r) => r.msg === 'child result labels read').length;
  const afterArchive = failures(ctx, tRestart1);

  const tRestart2 = ctx.log.mark();
  let removed = 'none';
  await ctx.restartApp(async (dataRoot) => {
    if (!jobID) throw new Error('child archive did not identify the saved job');
    const archive = path.join(dataRoot, 'jobs', 'archive', 'child');
    const months = fs.readdirSync(archive).filter((dir) => /^\d{4}-\d{2}$/.test(dir));
    const file = [...months.map((month) => path.join(archive, month)), archive]
      .map((dir) => path.join(dir, `${jobID}.json`)).find((candidate) => fs.existsSync(candidate));
    if (!file) throw new Error(`archived child file is missing: ${jobID}`);
    fs.rmSync(file);
    removed = file;
  });
  const deletedLabel = await cardLabel(ctx, 'after-delete-restart');
  const plain = await untilLine(ctx, tRestart2, (r) => r.msg === 'conversation.child.result_label_plain', 10000);
  const afterDelete = failures(ctx, tRestart2);

  report(ctx, 'child-labels', t0, {
    label_before_archive: before,
    archived_child_job: jobID ?? 'NO conversation.child.assignment_dropped line within 15 s of Archive',
    label_after_archive_restart: archivedLabel,
    archive_read_line: archiveRead ? `found=${archiveRead.found} jobs_read=${archiveRead.jobs_read} results_indexed=${archiveRead.results_indexed} elapsed_ms=${archiveRead.elapsed_ms} level=${archiveRead.level}` : 'none',
    label_reads_on_remount: remountReads,
    deleted_file: removed,
    label_after_delete_restart: deletedLabel,
    plain_label_line: plain ? `level=${plain.level} cause=${plain.cause}` : 'none',
    label_failures_after_archive: afterArchive.map((r) => `${r.level}:${r.msg}`).join(',') || 'none',
    label_failures_after_delete: afterDelete.map((r) => `${r.level}:${r.msg}`).join(',') || 'none',
  });
  if (!archivedLabel?.includes(TITLE) || !archiveRead?.found || archiveRead.jobs_read !== 1 || !deletedLabel?.startsWith('Child result from a worker') || !plain || afterArchive.length || afterDelete.length) {
    throw new Error('child-labels: expected one exact archived job read, both labels and no label failure; see lines above');
  }
}
