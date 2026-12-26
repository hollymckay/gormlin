// command-sweep: finished command jobs are deleted by the storage sweep, never archived (gormlin:199), and the
// command jobs an earlier version archived are deleted by the same pass. A running command and one whose result
// cannot be shown delivered stay. The real caller is Admin > Storage > Run now; the host log's receipt
// 'storage sweep: finished commands deleted' must count what happened, and the job files on disk must agree.
//
// The sweep's age is at least one hour, so the scenario ages the jobs instead of waiting: it stops the app, moves
// every command job's time back two days in its file (the same file a previous run of the app would have left),
// moves two finished ones into jobs/archive/command as an earlier version's sweep did, and starts the app again.
import fs from 'node:fs';
import path from 'node:path';
import { sleep, mono } from './lib.mjs';
import { alive, reap, untilTrue, sendPrompt, untilLine, rowBackground, report } from './scenarios.mjs';

const hot = (root) => path.join(root, 'jobs', 'command');
const archive = (root) => path.join(root, 'jobs', 'archive', 'command');
const envelopes = (dir) => (fs.existsSync(dir) ? fs.readdirSync(dir).filter((f) => f.endsWith('.json') && !f.startsWith('.')) : []);
const read = (file) => JSON.parse(fs.readFileSync(file, 'utf8'));

async function finishedExec(ctx, step) {
  const before = await ctx.page.getByText('tool-result-seen').count();
  await sendPrompt(ctx, `witness cmdsweep ${step} WITNESS_EXEC 1`);
  await untilTrue(async () => (await ctx.page.getByText('tool-result-seen').count()) > before, 30000, `${step}: exec turn finished`);
}

// Move every command job's own times back by ms; move the named ones into the archive folder with their side files.
function ageAndArchive(root, ms, toArchive) {
  fs.mkdirSync(archive(root), { recursive: true });
  for (const name of envelopes(hot(root))) {
    const file = path.join(hot(root), name);
    const job = read(file);
    const back = (t) => (t ? new Date(Date.parse(t) - ms).toISOString() : t);
    job.created_at = back(job.created_at);
    job.updated_at = back(job.updated_at);
    fs.writeFileSync(file, JSON.stringify(job));
    if (!toArchive.includes(job.id)) continue;
    for (const side of fs.readdirSync(hot(root)).filter((f) => f.startsWith(`${job.id}.`))) {
      fs.renameSync(path.join(hot(root), side), path.join(archive(root), side));
    }
  }
}

export async function commandSweep(ctx) {
  const { page } = ctx;
  const t0 = ctx.log.mark();
  // Three foreground commands that finish at once.
  for (const step of ['a', 'b', 'c']) await finishedExec(ctx, step);
  // One moved to the background, which finishes after the move and is delivered to the chat as a wake.
  await sendPrompt(ctx, 'witness cmdsweep bg WITNESS_EXEC 6');
  await rowBackground(ctx).waitFor({ state: 'visible', timeout: 30000 });
  await untilTrue(() => alive(6) > 0, 15000, 'sleep 6 started');
  await rowBackground(ctx).click();
  await untilTrue(() => alive(6) === 0, 30000, 'sleep 6 ended');
  const delivered = await untilLine(ctx, t0, (r) => r.msg === 'job result delivery recorded' && r.state === 'wake_enrolled', 30000);
  await sleep(1500);
  const root = ctx.dataRoot;
  const finished = envelopes(hot(root)).map((n) => read(path.join(hot(root), n))).filter((j) => j.state === 'done');
  const foreground = finished.filter((j) => !j.body?.waiter?.transfer_command_id).map((j) => j.id);
  const background = finished.filter((j) => j.body?.waiter?.transfer_command_id).map((j) => j.id);
  const toArchive = foreground.slice(0, 2);
  console.log(`command-sweep: finished=${finished.length} foreground=${foreground.join(',')} background=${background.join(',')} to_archive=${toArchive.join(',')}`);

  await ctx.restartApp(() => ageAndArchive(root, 48 * 3600 * 1000, toArchive));
  const filesBefore = { hot: envelopes(hot(root)).length, archived: envelopes(archive(root)).length };
  // One still running when the pass runs (fresh, so it is also young; the running check comes first).
  await sendPrompt(ctx, 'witness cmdsweep running WITNESS_EXEC 104');
  await untilTrue(() => alive(104) > 0, 30000, 'sleep 104 started');

  await page.getByRole('tab', { name: 'Admin' }).first().click();
  await page.locator('#admin-section-storage').click();
  // The panel reads its settings after it opens; the new label must be there and the old one gone.
  const label = await page.getByText('Delete finished commands after').first().waitFor({ state: 'visible', timeout: 15000 }).then(() => true).catch(() => false);
  const oldLabel = await page.getByText('Delete archived command jobs after').count();
  await ctx.shot('cmdsweep-storage-settings');
  const t1 = ctx.log.mark();
  await page.getByRole('button', { name: 'Run now' }).click();
  const receipt = await untilLine(ctx, t1, (r) => r.msg === 'storage sweep: finished commands deleted', 60000);
  const finishedLine = await untilLine(ctx, t1, (r) => r.msg === 'storage sweep finished', 60000);
  await page.getByText(/Deleted \d+\./).first().waitFor({ state: 'visible', timeout: 30000 }).catch(() => {});
  const shownAt = mono();
  await ctx.shot('cmdsweep-run-now-result');
  const resultText = (await page.locator('.storage__result').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
  const left = { hot: envelopes(hot(root)), archived: envelopes(archive(root)) };
  const keys = ['listed_hot', 'listed_archived', 'deleted', 'too_young', 'kept_running', 'kept_undelivered', 'kept_resources', 'kept_goal', 'kept_restored', 'failed', 'bytes_freed', 'elapsed_ms'];
  report(ctx, 'command-sweep', t1, {
    background_delivery: delivered ? `job_id=${delivered.job_id} state=${delivered.state}` : 'NO wake_enrolled delivery line',
    files_before_pass: `hot=${filesBefore.hot} archived=${filesBefore.archived}`,
    receipt: receipt ? keys.map((k) => `${k}=${receipt[k]}`).join(' ') : 'NO storage sweep: finished commands deleted line within 60 s',
    sweep_finished: finishedLine ? `deleted=${finishedLine.deleted} archived=${finishedLine.archived} failed=${finishedLine.failed} command=${finishedLine.command}` : 'none',
    files_left: `hot=${left.hot.length} (${left.hot.join(',')}) archived=${left.archived.length}`,
    admin_label_shown: label, old_label_count: oldLabel,
    ui_result: resultText || 'none',
    click_to_result_ms: Math.round(shownAt - t1.mono),
  });
  reap(104);
  const ok = receipt && receipt.deleted === finished.length && receipt.kept_running >= 1 && receipt.failed === 0 && left.archived.length === 0 && label && oldLabel === 0;
  if (!ok) throw new Error('command-sweep: the pass did not delete exactly the finished commands; see lines above');
}
