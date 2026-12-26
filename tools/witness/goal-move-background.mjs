// Scenario goal-move-background for tools/witness/ui-controls.mjs (gormlin_bugs:271): a goal's command is moved to
// the background, the goal is moved to a new chat, then the job ends. The goal must continue in the new chat, and no
// child wake may be held ("successor chain unavailable" was the cause wakes decided before a move were held with).
import { sleep, openGoals, sentTo, committedTurnOf } from './lib.mjs';
import { sendPrompt, alive, reap, untilTrue, rowBackground, recordLine, untilLine, report } from './scenarios.mjs';

export async function goalMoveBackground(ctx) {
  const { page } = ctx;
  await openGoals(page);
  await page.getByRole('button', { name: 'New goal' }).click();
  await page.getByLabel('Objective').fill('witness movebg WITNESS_GOAL 102');
  await page.getByLabel('Completion criteria').fill('the sleep ends');
  await page.getByRole('button', { name: 'Create goal' }).click();
  await page.getByRole('button', { name: 'Close goals' }).click().catch(() => {});
  await untilTrue(() => alive(102) > 0, 15000, 'goal sleep 102 started');
  await rowBackground(ctx).waitFor({ state: 'visible', timeout: 30000 });
  const t0 = ctx.log.mark();
  await rowBackground(ctx).click();
  const linked = await recordLine(ctx, t0, /^moved job linked to its goal$/, 8000);
  await untilLine(ctx, t0, (r) => r.msg === 'goal continuation boundary observed' && r.outcome === 'await_children', 20000);
  const tSlash = ctx.log.mark();
  await sendPrompt(ctx, '/new'); // the compact remote view has no tab strip; /new is the app's own new-chat command
  // Since wave 13 (ruling gormlin:190) /new starts on the model of the chat it came from, so no picker is needed:
  // witness the host's inheritance receipt. The picker stays as the fallback so the rest of the scenario still runs
  // (and the report says the inheritance was missing) if a build without it is tested.
  const inherited = await recordLine(ctx, tSlash, /^conversation\.model_choice\.inherited$/, 8000).catch(() => null);
  await sleep(1200);
  if (!inherited) {
    await page.getByRole('button', { name: /Message model/ }).click();
    await page.getByRole('button', { name: /witness-model/ }).first().click();
    await sleep(800);
  }
  const tNew = ctx.log.mark();
  await sendPrompt(ctx, 'witness movebg hello');
  // The hello turn's end-of-turn record, committed; without it the move below would race the turn.
  await untilLine(ctx, tNew, (r) => r.msg === 'conversation send attachment selected', 10000);
  const hello = sentTo(ctx.log.after(tNew));
  if (!hello) throw new Error('goal-move-background: the host logged no send for the hello prompt, so its turn is unknown');
  const helloTurn = await untilLine(ctx, tNew, committedTurnOf(hello), 20000);
  if (!helloTurn) throw new Error(`goal-move-background: no completed, committed message.turn for command ${hello.commandId} within 20 s of the hello prompt`);
  await page.getByRole('button', { name: /^Goals/ }).first().click();
  await page.getByRole('button', { name: /Goals in other chats/ }).click();
  await page.locator('#goals-panel').getByRole('button', { name: 'Move to this chat' }).click(); // the chat shows one too, under the panel
  const moved = await recordLine(ctx, t0, /^goal moved$/, 10000);
  // The panel keeps the list open; fold it back so goal-move (which opens it with one click) finds it as usual.
  await page.getByRole('button', { name: /Goals in other chats/ }).click().catch(() => {});
  await page.getByRole('button', { name: 'Close goals' }).click().catch(() => {});
  await sleep(3000); // the move's Resume finds the job running and waits: only the background job's `sleep 102` runs
  const sleepsAfterMove = alive(102);
  await ctx.shot('goal-movebg-moved');
  const t1 = ctx.log.mark();
  reap(102); // the background job ends: the goal's next turn (another `sleep 102`) must start in the new chat
  const resumed = await untilTrue(() => alive(102) > 0, 30000, 'the moved goal continued after its job ended').catch(() => null);
  await ctx.shot('goal-movebg-continued');
  const after = ctx.log.after(t1);
  const to = moved ? moved.to_conversation_id : '';
  const inNew = after.filter((r) => to && r.conversation_id === to && /goal|wake|continu/i.test(r.msg || ''));
  // Goal wakes only: the job's own result is still posted to the chat that started it (origin "job").
  const inOld = after.filter((r) => moved && r.conversation_id === moved.from_conversation_id && r.origin === 'goal');
  const held = ctx.log.after(t0).filter((r) => /child wake remains held|reconciliation incomplete/.test(r.msg || '') || /successor chain unavailable/.test(r.cause || ''));
  report(ctx, 'goal-move-background', t0, {
    new_chat_model: inherited ? `inherited ${inherited.vendor_model_id} from_source=${inherited.from_source}` : 'NOT inherited (picked by hand)',
    moved_job_linked: linked ? `${linked.goal_id} job=${linked.job_id}` : 'NO moved-job link line within 8s',
    moved: moved ? `${moved.from_conversation_id} -> ${moved.to_conversation_id}` : 'no goal moved receipt',
    sleeps_after_move_before_job_end: `${sleepsAfterMove} (1 = only the background job)`,
    continued_after_job_end_ms: resumed ? Math.round(resumed - t1.mono) : 'NO continuation within 30s of the job ending',
    wake_records_in_new_chat: inNew.map((r) => r.msg).slice(0, 6).join(' | ') || 'none',
    goal_wakes_in_old_chat: inOld.length,
    held_wake_lines: held.length ? held.map((r) => r.cause || r.msg).join(' | ').slice(0, 300) : 0,
    obsolete_wake_receipts: ctx.log.after(t0).filter((r) => r.msg === 'goal child wake finished as obsolete').length,
  }, {
    'the new chat starts on the same model': inherited,
    'the moved command belongs to the goal': linked,
    'the goal moved and still waits for the command': moved && sleepsAfterMove === 1,
    'it continues in the new chat only, with no wake held': resumed && inNew.length > 0 && inOld.length === 0 && held.length === 0,
  });
  await page.getByRole('button', { name: /^Goals/ }).first().click().catch(() => {});
  await page.getByRole('button', { name: /^Stop .*goal/ }).first().click().catch(() => {});
  await sleep(1000);
  reap(102);
  await page.getByRole('button', { name: 'Close goals' }).click().catch(() => {});
  await sleep(500);
}
