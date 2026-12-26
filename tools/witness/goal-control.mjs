// Goal Pause and Stop against real work, each step checked (gormlin_bugs:776). A failed check fails the run.
import fs from 'node:fs';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { alive, reap, sendPrompt, untilLine, untilTrue } from './scenarios.mjs';

const calls = (...list) => `WITNESS_CALLS ${JSON.stringify(list.map(([name, args]) => ({ name, args })))}`;
const createGoal = (objective) => ['jobs', { action: 'goal_create', objective }];
const workerRun = (secs) => ['dag', { action: 'spec_submit', title: `witness run ${secs}`, tasks: [{ key: 't1', title: 'witness worker',
  standing_agent_id: process.env.WITNESS_AGENT || 'agent:prime:main', instructions: `witness task WITNESS_EXEC ${secs}`, depends_on: [] }] }];

// Presses a button of the goal line above the composer and returns the host's answer.
async function press(ctx, name) {
  const panel = ctx.page.locator('.goalPanel[data-state]:visible').first();
  await panel.waitFor({ timeout: 15000 });
  const toggle = panel.locator('.goalPanel__toggle');
  if (await toggle.getAttribute('aria-expanded') === 'false') await toggle.click();
  const t0 = ctx.log.mark();
  await panel.getByRole('button', { name, exact: true }).click({ timeout: 5000 });
  const action = name.split(' ')[0].toLowerCase();
  const answer = await untilLine(ctx, t0, (r) => r.msg === 'goal command answered' && r.action === action, 15000);
  if (!answer) throw new Error(`${name}: no answer from the host`);
  if (answer.follow_up_failed) {
    const why = ctx.log.after(t0).find((r) => r.msg === 'goal conversation child stop handling incomplete');
    throw new Error(`${name} reported a failure: ${why?.cause}`);
  }
  console.log(`${name}: ${answer.state}, no failure`);
}

const noGoalLine = (ctx) => ctx.page.locator('.goalPanel[data-state]:visible').first().waitFor({ state: 'hidden', timeout: 15000 });

// A message redirects a running goal turn; the goal is paused, by the agent or by the button; the same turn then
// starts a background command. The command must run, and the paused goal must not own it.
export async function goalPauseJob(ctx) {
  for (const [by, secs] of [['agent', 61], ['button', 62]]) {
    const out = path.join(ctx.dataRoot, `pause-job-${by}`);
    const t0 = ctx.log.mark();
    await sendPrompt(ctx, calls(createGoal(`pause by ${by}`), ['exec', { command: `sleep ${secs}` }]));
    await untilTrue(() => alive(secs) > 0, 30000, `the goal turn's sleep ${secs}`);
    if (by === 'button') await press(ctx, 'Pause');
    const composer = ctx.page.getByLabel('Message', { exact: true });
    await composer.fill(calls(...(by === 'agent' ? [['jobs', { action: 'goal_pause', goal_id: '$GOAL' }]] : []),
      ['exec', { command: `echo ran > ${out}`, background: true }]));
    await composer.press('Enter');
    await untilTrue(() => fs.existsSync(out), 30000, `the background command after a pause by ${by}`);
    const lines = ctx.log.after(t0);
    const outside = lines.find((r) => r.msg === 'background command started outside its held goal');
    const created = lines.find((r) => r.msg === 'goal state changed by a command' && r.action === 'create');
    if (!outside || outside.goal_state !== 'paused') throw new Error(`pause by ${by}: the command did not start in the paused goal's own turn`);
    if (created && created.source_operation_id !== outside.parent_operation_id) throw new Error(`pause by ${by}: the command ran in another turn`);
    console.log(`pause by ${by}: the command ran, outside the paused goal`);
    await sleep(1500);
    await ctx.shot(`pause-job-${by}`);
    await press(ctx, 'Stop goal');
    await noGoalLine(ctx);
    // The command that ran when the goal was paused by the button is the goal's own, though a message moved it to the background.
    if (by === 'button') await untilTrue(() => alive(secs) === 0, 15000, `sleep ${secs} stopped with its paused goal`);
    reap(secs);
  }
}

// Stop goal with a Jobs worker running, then with one a restart cut off. Neither may report a failure, and the next
// goal starts clean.
export async function goalStopWorker(ctx) {
  await sendPrompt(ctx, calls(createGoal('stop a running worker'), workerRun(117)));
  await untilTrue(() => alive(117) > 0, 45000, 'worker sleep 117');
  await press(ctx, 'Stop goal');
  await untilTrue(() => alive(117) === 0, 20000, 'worker sleep 117 stopped with its goal');
  await noGoalLine(ctx);

  await sendPrompt(ctx, calls(createGoal('stop after a restart'), workerRun(118)));
  await untilTrue(() => alive(118) > 0, 45000, 'worker sleep 118');
  await press(ctx, 'Pause');
  await ctx.restartApp();
  await press(ctx, 'Stop goal');
  await noGoalLine(ctx);
  if (alive(118)) throw new Error('worker sleep 118 outlived its goal');

  await sendPrompt(ctx, calls(createGoal('the next goal')));
  await press(ctx, 'Pause');
  if (await ctx.page.locator('.goalPanel[data-state]:visible [role=alert]').count()) throw new Error('the next goal shows an error');
  await ctx.shot('stop-worker-next-goal');
  await press(ctx, 'Resume');
  await press(ctx, 'Stop goal');
}