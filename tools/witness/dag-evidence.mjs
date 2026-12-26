// dag-evidence: a finished DAG run's Jobs view lists the output of the command its worker ran (gormlin_bugs:274).
// The run's ARTIFACTS list shows it under LOGS & TRANSCRIPTS as job-output-<job>-<attempt> with its exit code.
import { sleep, mono } from './lib.mjs';
import { alive, untilTrue, sendPrompt, report } from './scenarios.mjs';

const SECS = 3; // the worker runs `sleep 3`; the run is titled 'witness run 3'

export async function dagEvidence(ctx) {
  const { page } = ctx;
  const t0 = ctx.log.mark();
  await sendPrompt(ctx, `witness dagevidence WITNESS_DAG ${SECS}`);
  await untilTrue(() => alive(SECS) > 0, 60000, `worker sleep ${SECS} started`);
  await untilTrue(() => alive(SECS) === 0, 30000, `worker sleep ${SECS} ended`);
  await page.getByRole('tab', { name: 'Jobs' }).first().click();
  await page.locator('button:visible', { hasText: `witness run ${SECS}` }).first().click();
  const evidence = page.getByRole('region', { name: 'LOGS & TRANSCRIPTS' });
  const row = evidence.getByRole('listitem').filter({ hasText: /job-output-.*exit 0/s }).first();
  const shown = await row.waitFor({ state: 'visible', timeout: 30000 }).then(() => true).catch(() => false);
  const rowText = shown ? (await row.innerText()).replace(/\s+/g, ' ').trim() : '';
  const shownAt = mono();
  await ctx.shot('dagevidence-jobs-artifacts');
  await sleep(300);
  const unknownTask = ctx.log.after(t0).filter((r) => r.msg === 'command job DAG task not known');
  report(ctx, 'dag-evidence', t0, {
    jobs_view_row: shown ? rowText : 'NO job-output row with exit 0 under LOGS & TRANSCRIPTS within 30 s',
    prompt_to_row_ms: Math.round(shownAt - t0.mono),
    task_not_known_warns: unknownTask.length,
    exported_again_warns: ctx.log.after(t0).filter((r) => r.msg === 'run evidence exported again').map((r) => `${r.run_id}:${r.cause}`).join(',') || 'none',
  });
  if (!shown) throw new Error('dag-evidence: the finished run does not list its command output; see lines above');
}
