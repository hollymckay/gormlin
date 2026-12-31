// archive-months: archived chats and jobs are kept by month (ruling gormlin:198). Steps:
//  1. make two chats and two finished subagents (mock WITNESS_CHILD), archive the chats from the picker and the
//     children from the Board: each lands in transcripts/archive/<this month>/ or jobs/archive/child/<this month>/;
//  2. stop; put one chat and one child back flat, as an earlier version archived them, dated last month (the child's
//     updated_at, the chat's journal timestamps); prepare jobs offline, then start: chat filing follows publish. Check both
//     receipts; Board > Archived jobs and the picker's Archived list group by month;
//  3. press Delete this month for last month in both lists: each item goes through its own delete, the result is
//     said in plain words, and the month's files are gone;
//  4. delete this month's folders by hand, refresh, then restart: both lists are empty, with INFO receipts and
//     no archive WARN or ERROR.
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import path from 'node:path';
import { sleep } from './lib.mjs';
import { sendPrompt, untilLine, untilTrue, report } from './scenarios.mjs';

const pad = (n) => String(n).padStart(2, '0');
const monthOf = (d) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}`; // local time, as the host names its folders
const lastMonthDay = () => { const d = new Date(); d.setDate(1); d.setMonth(d.getMonth() - 1); d.setDate(15); d.setHours(12, 0, 0, 0); return d; };
const ls = (dir) => (fs.existsSync(dir) ? fs.readdirSync(dir) : []);
const archiveWords = /archiv|month|stamp|summar|transcript|leftover/i;

const picker = (page) => page.locator('[data-session-picker]');

async function newChat(ctx, title) {
  const { page } = ctx;
  const composer = page.getByLabel('Message', { exact: true });
  if (!(await composer.isVisible())) await page.getByRole('tab', { name: 'Chat', exact: true }).click();
  await picker(page).click();
  await page.locator('.conversationWorkflowControls__actions').getByRole('button', { name: 'New conversation' }).click();
  await sleep(2500);
  await sendPrompt(ctx, title);
  await page.getByText('mock reply').last().waitFor({ state: 'visible' });
  await picker(page).click();
  const current = page.locator('.conversationWorkflowControls__item').filter({ has: page.locator('[aria-current="true"]') });
  await current.locator('.conversationWorkflowControls__more').click();
  await current.getByRole('button', { name: /^Rename / }).click();
  await page.getByRole('textbox', { name: /^Rename / }).fill(title);
  await page.getByRole('button', { name: /^Save name for / }).click();
  await current.getByText(title, { exact: true }).waitFor();
  await page.keyboard.press('Escape');
}

async function archiveOneChat(ctx, title) {
  const { page } = ctx;
  await picker(page).click();
  const row = page.locator('.conversationWorkflowControls__item').filter({ hasText: title });
  await row.locator('.conversationWorkflowControls__more').click();
  await row.getByRole('button', { name: `Archive ${title}`, exact: true }).click();
  await row.waitFor({ state: 'detached' });
  await page.keyboard.press('Escape');
}

async function openBoardArchived(ctx) {
  const { page } = ctx;
  await page.getByRole('button', { name: 'Board' }).first().click();
  await sleep(1500);
  const show = page.getByRole('button', { name: 'Show archived jobs' });
  if (await show.isVisible().catch(() => false)) await show.click();
  else await page.getByRole('button', { name: 'Refresh archived jobs' }).click().catch(() => {});
  await sleep(3000);
  return page.locator('section[aria-labelledby="board-archived-heading"]');
}

async function openChatArchived(ctx) {
  const { page } = ctx;
  await page.getByRole('tab', { name: 'Chat' }).first().click().catch(() => {});
  await sleep(800);
  let toggle = page.getByRole('button', { name: /^Archived.$|^Hide archived$/ });
  if (!(await toggle.first().isVisible().catch(() => false))) {
    await picker(page).click();
    await sleep(800);
    toggle = page.getByRole('button', { name: /^Archived.$|^Hide archived$/ });
  }
  if ((await toggle.first().innerText()).startsWith('Hide')) { await toggle.first().click(); await sleep(300); }
  await toggle.first().click();
  await sleep(3000);
  return page.locator('.archivedConversations');
}

async function openAdminArchives(ctx) {
  const { page } = ctx;
  await page.getByRole('tab', { name: 'Admin', exact: true }).first().click();
  await page.locator('#admin-section-storage').click();
  const panel = page.locator('.storage__card').filter({ has: page.getByRole('heading', { name: 'Manage archives', exact: true }) });
  const jobs = panel.locator('section[aria-labelledby="storage-archived-jobs-heading"]');
  const chats = panel.locator('.archivedConversations');
  const showJobs = jobs.getByRole('button', { name: 'Show archived jobs', exact: true });
  if (await showJobs.isVisible()) await showJobs.click();
  const showChats = chats.getByRole('button', { name: /^Archived.$/ });
  if (await showChats.isVisible()) await showChats.click();
  return { jobs, chats };
}

const text = async (locator) => (await locator.innerText().catch(() => '')).replace(/\s+/g, ' ').trim();

async function deleteMonth(where, label) {
  await where.getByRole('button', { name: `Delete this month, ${label}` }).click();
  await where.getByRole('button', { name: `Confirm delete ${label}` }).click();
  const status = where.getByText(new RegExp(`(Deleted \\d+ of \\d+|Nothing is left in) .*${label}`));
  await status.first().waitFor({ state: 'visible', timeout: 60000 }).catch(() => {});
  return text(status.first());
}

export async function archiveMonths(ctx) {
  const { page } = ctx;
  const root = ctx.dataRoot;
  const thisMonth = monthOf(new Date());
  const last = lastMonthDay();
  const lastMonth = monthOf(last);
  const thisLabel = new Date().toLocaleString('en-US', { month: 'long', year: 'numeric' });
  const lastLabel = last.toLocaleString('en-US', { month: 'long', year: 'numeric' });
  const t0 = ctx.log.mark();

  // 1. Two chats and two finished subagents, archived through the UI.
  const retainedPrompt = 'Witness chat ready after archive migration';
  await sendPrompt(ctx, retainedPrompt);
  await page.getByText('mock reply').last().waitFor({ state: 'visible' });
  const titles = ['Archive witness One', 'Archive witness Two'];
  for (const title of titles) await newChat(ctx, title);
  for (const step of ['one', 'two']) {
    await sendPrompt(ctx, `witness archive months ${step} WITNESS_CHILD`);
    await page.locator('[aria-label^="Child result from"]').nth(step === 'one' ? 0 : 1).waitFor({ state: 'visible', timeout: 60000 });
    await sleep(2000);
  }
  await page.getByRole('button', { name: 'Board' }).first().click();
  for (let k = 0; k < 2; k++) {
    const archive = page.getByRole('button', { name: /^Archive .*witness child labels/ }).first();
    await archive.waitFor({ state: 'visible', timeout: 30000 });
    await archive.click();
    await sleep(2500);
  }
  await newChat(ctx, 'witness archive months current chat');
  for (const title of titles) await archiveOneChat(ctx, title);
  const chatMonth = path.join(root, 'transcripts', 'archive', thisMonth);
  const childMonth = path.join(root, 'jobs', 'archive', 'child', thisMonth);
  await untilTrue(() => ls(chatMonth).filter((f) => f.endsWith('.jsonl.gz')).length >= 2 && ls(childMonth).filter((f) => f.endsWith('.json')).length >= 2, 30000, 'two chats and two children in this month\'s folders');
  const afterArchive = { chats: ls(chatMonth).filter((f) => f.endsWith('.gz')), children: ls(childMonth).filter((f) => f.endsWith('.json')) };
  await ctx.shot('archive-months-archived');

  // 2. Recover one child's lost archive, then prepare again with the other child directly in jobs/archive/.
  const orphan = 'witness-deleted-command';
  const saved = [`jobs/archive/.leftovers/${orphan}.log`, `jobs/.leftovers/${orphan}.restored`, `jobs/.leftovers/${orphan}.actions`];
  const parked = path.join(root, 'jobs', '.archive-bulk');
  const prepareJobs = () => execFileSync(path.resolve(ctx.pkg, 'gormlin'), ['--prepare-job-recovery', '--data-root', root],
    { cwd: ctx.pkg, env: { ...process.env, DISPLAY: ctx.display }, encoding: 'utf8', timeout: 60000, maxBuffer: 1024 * 1024 });
  let flatChat = '', flatChild = '', jobsMoved = '', strandedMoved = '';
  const tBoot1 = ctx.log.mark();
  await ctx.restartApp(() => {
    const chatFlat = path.join(root, 'transcripts', 'archive');
    flatChat = afterArchive.chats[0];
    fs.renameSync(path.join(chatMonth, flatChat), path.join(chatFlat, flatChat));
    const transcript = path.join(chatFlat, flatChat);
    fs.utimesSync(transcript, last, last); // a flat archive is filed by its file time; the transcript is not read
    const summaryName = flatChat.replace(/\.jsonl\.gz$/, '.json');
    const summary = path.join(chatMonth, 'summaries', summaryName);
    if (fs.existsSync(summary)) fs.rmSync(summary); // derive the last message time from the transcript
    // The old writer could lose its plan after renaming archive, then repopulate jobs/archive/.
    const stranded = afterArchive.children[1].replace(/\.json$/, '');
    fs.mkdirSync(parked);
    const debris = [[`.${stranded}.archived.2738490251.tmp`, Buffer.from(`{\n  "archived_at": "${last.toISOString()}`)],
      ['.DS_Store', Buffer.from([0, 1, 255])]];
    for (const [name, bytes] of debris) fs.writeFileSync(path.join(parked, name), bytes);
    for (const f of ls(childMonth).filter((f) => f.startsWith(`${stranded}.`))) fs.renameSync(path.join(childMonth, f), path.join(parked, f));
    fs.writeFileSync(path.join(root, 'jobs', 'archive', `${orphan}.log`), 'retained output');
    fs.writeFileSync(path.join(root, 'jobs', `${orphan}.restored`), last.toISOString());
    const actions = path.join(root, 'jobs', `${orphan}.actions`);
    fs.mkdirSync(actions);
    fs.writeFileSync(path.join(actions, 'history'), 'retained journal');
    const before = new Set(ls(root));
    strandedMoved = prepareJobs();
    const kept = ls(root).find((f) => f.startsWith('jobs-preserved-') && !before.has(f));
    const intact = () => kept && debris.every(([name, bytes]) => fs.readFileSync(path.join(root, kept, 'jobs', '.archive-bulk', name)).equals(bytes));
    if (!intact() || fs.existsSync(parked) || !fs.existsSync(path.join(childMonth, afterArchive.children[1]))
      || !/jobs archive filed by month: moved=1 already_monthly=[1-9]\d* failed=0/.test(strandedMoved)) {
      throw new Error('Offline preparation did not recover the planless archive and preserve its non-job files.');
    }
    flatChild = afterArchive.children[0].replace(/\.json$/, '');
    const childFlat = path.join(root, 'jobs', 'archive', 'child');
    for (const f of ls(childMonth).filter((f) => f.startsWith(`${flatChild}.`))) fs.renameSync(path.join(childMonth, f), path.join(childFlat, f));
    // Interrupted old layout: sidecars already sorted by kind, envelope still directly in jobs/archive/.
    const kindEnvelope = path.join(childFlat, `${flatChild}.json`);
    const envelope = path.join(root, 'jobs', 'archive', `${flatChild}.json`);
    fs.renameSync(kindEnvelope, envelope);
    const job = JSON.parse(fs.readFileSync(envelope, 'utf8'));
    job.updated_at = last.toISOString();
    job.created_at = new Date(last.getTime() - 3600e3).toISOString();
    fs.writeFileSync(envelope, JSON.stringify(job));
    jobsMoved = prepareJobs();
    if (!fs.existsSync(path.join(childFlat, lastMonth, `${flatChild}.json`)) || fs.existsSync(kindEnvelope) || fs.existsSync(envelope)) {
      throw new Error('Offline job preparation did not file the flat child before startup.');
    }
    if (!intact() || fs.existsSync(parked) || !fs.existsSync(path.join(childMonth, afterArchive.children[1]))
      || fs.readFileSync(path.join(root, saved[0]), 'utf8') !== 'retained output'
      || fs.readFileSync(path.join(root, saved[1]), 'utf8') !== last.toISOString()
      || fs.readFileSync(path.join(root, saved[2], 'history'), 'utf8') !== 'retained journal') {
      throw new Error('Repeat preparation lost the stranded child, a leftover or a preserved non-job file.');
    }
  });
  await page.locator('.gormlinTranscript').getByText(retainedPrompt, { exact: true }).waitFor({ timeout: 15000 });
  await ctx.shot('archive-months-migration-boot-chat');
  const chatsMoved = await untilLine(ctx, tBoot1, (r) => r.msg === 'conversation archive filed by month', 60000);
  const filed = {
    chat: fs.existsSync(path.join(root, 'transcripts', 'archive', lastMonth, flatChat)),
    child: fs.existsSync(path.join(root, 'jobs', 'archive', 'child', lastMonth, `${flatChild}.json`)),
  };
  const admin = await openAdminArchives(ctx);
  for (const label of [thisLabel, lastLabel]) {
    const jobGroup = admin.jobs.locator('.archiveMonth').filter({ has: page.getByRole('group', { name: label, exact: true }) });
    const chatGroup = admin.chats.locator('.archiveMonth').filter({ has: page.getByRole('group', { name: label, exact: true }) });
    await jobGroup.locator('time[datetime]').nth(1).waitFor(); // Updated and archived dates
    await chatGroup.locator('time[datetime]').waitFor(); // Archived date
  }
  await ctx.shot('archive-months-admin-grouped');
  const board = await openBoardArchived(ctx);
  await ctx.shot('archive-months-board-grouped');
  const boardGrouped = await text(board);
  for (const label of [thisLabel, lastLabel]) await board.getByRole('group', { name: label, exact: true }).waitFor();
  const leftovers = board.locator('section[aria-label="Job files without envelopes"]');
  const row = leftovers.locator('li').filter({ has: page.getByText(orphan, { exact: true }) });
  for (const rel of saved) await row.getByText(rel, { exact: true }).waitFor();
  await row.getByRole('button', { name: 'Delete leftover files' }).click();
  await row.getByRole('button', { name: 'Delete these files for good' }).click();
  await row.waitFor({ state: 'detached' });
  if (saved.some((rel) => fs.existsSync(path.join(root, rel)))) throw new Error('Board left orphan files on disk.');
  const boardDelete = await deleteMonth(board, lastLabel);
  await sleep(1500);
  await ctx.shot('archive-months-board-after-delete');
  const { chats } = await openAdminArchives(ctx);
  await ctx.shot('archive-months-chats-grouped');
  const chatsGrouped = await text(chats);
  for (const label of [thisLabel, lastLabel]) await chats.getByRole('group', { name: label, exact: true }).waitFor();
  const chatsDelete = await deleteMonth(chats, lastLabel);
  await sleep(1500);
  await ctx.shot('archive-months-chats-after-delete');
  const lastMonthLeft = { chat: ls(path.join(root, 'transcripts', 'archive', lastMonth)).filter((f) => f.startsWith('gen-')),
    summaries: ls(path.join(root, 'transcripts', 'archive', lastMonth, 'summaries')),
    child: ls(path.join(root, 'jobs', 'archive', 'child', lastMonth)) };

  // Delete by hand while the folders are known, then refresh and restart.
  const handDelete = ctx.log.mark();
  fs.rmSync(chatMonth, { recursive: true });
  fs.rmSync(childMonth, { recursive: true });
  await chats.getByRole('button', { name: 'Refresh archived conversations' }).click();
  await chats.getByText('No archived conversations.').waitFor();
  await openBoardArchived(ctx);
  await board.getByText('Nothing is archived.').waitFor();
  const vanishedChat = await untilLine(ctx, handDelete, (r) => r.level === 'INFO' && r.msg === 'conversation archive month folder is gone' && r.month === thisMonth, 15000);
  const vanishedJob = await untilLine(ctx, handDelete, (r) => r.level === 'INFO' && r.msg === 'jobs archive month folders gone, forgotten' && r.kind === 'child' && r.months.includes(thisMonth), 15000);
  await ctx.restartApp();
  const boardEnd = await text(await openBoardArchived(ctx));
  await ctx.shot('archive-months-board-after-hand-delete');
  const chatsEnd = await text(await openChatArchived(ctx));
  await ctx.shot('archive-months-chats-after-hand-delete');
  const warns = ctx.log.after(handDelete).filter((r) => r.level === 'WARN' || r.level === 'ERROR');
  const archiveWarns = warns.filter((r) => archiveWords.test(JSON.stringify(r)));

  const boot = ctx.log.after(tBoot1);
  const firstBoot = boot.filter((r) => r.session_id === chatsMoved?.session_id);
  const published = firstBoot.findIndex((r) => r.msg === 'window after-publish work started');
  const moverDone = firstBoot.find((r) => r.msg === 'window after-publish task done' && r.task === 'archive_month_mover');
  const afterPublish = published >= 0 && chatsMoved && firstBoot.findIndex((r) => r.msg === chatsMoved.msg) > published;
  const onlineJobsMove = boot.some((r) => r.msg === 'jobs archive filed by month' || /^jobs layout migration/.test(r.msg));
  const paint = firstBoot.find((r) => r.event === 'chat.first_paint' && r.hook_wired && r['ui.outcome'] === 'ok');
  const paintGate = firstBoot.find((r) => r.msg === 'browser startup released' && r.cause === 'paint');
  const monthDeletes = boot.filter((r) => r.msg === 'archive.month.deleted' && r['ui.month'] === lastMonth);
  report(ctx, 'archive-months', t0, {
    this_month: thisMonth, last_month: lastMonth,
    migration_boot_session: chatsMoved?.session_id,
    online_jobs_move: onlineJobsMove,
    migration_started_after_publish: afterPublish,
    migration_done_ms_since_process_start: moverDone?.elapsed_ms_since_process_start,
    migration_boot_painted: paint ? JSON.stringify(paint) : 'missing',
    migration_boot_paint_ms_since_process_start: paintGate?.ms_since_process_start,
    delete_receipts: JSON.stringify(monthDeletes),
    vanished_chat_info: Boolean(vanishedChat), vanished_job_info: Boolean(vanishedJob),
    archived_into_this_month: `chats=${afterArchive.chats.length} children=${afterArchive.children.length}`,
    jobs_receipt: jobsMoved.trim(),
    stranded_receipt: strandedMoved.trim(),
    recovered_month_child: afterArchive.children[1],
    board_deleted_leftovers: saved.join(', '),
    chats_receipt: chatsMoved ? `listed=${chatsMoved.listed} moved=${chatsMoved.moved} already_monthly=${chatsMoved.already_monthly} months=${JSON.stringify(chatsMoved.months)} failed=${chatsMoved.failed} elapsed_ms=${chatsMoved.elapsed_ms}` : 'NO conversation archive filed by month line within 60 s',
    filed_into_last_month: `chat=${filed.chat} child=${filed.child}`,
    board_grouped: boardGrouped.slice(0, 600),
    board_delete_month: boardDelete || 'no result line',
    chats_grouped: chatsGrouped.slice(0, 600),
    chats_delete_month: chatsDelete || 'no result line',
    last_month_files_left: `chat=${lastMonthLeft.chat.length} summaries=${lastMonthLeft.summaries.length} child=${lastMonthLeft.child.length}`,
    board_after_hand_delete: boardEnd.slice(0, 300),
    chats_after_hand_delete: chatsEnd.slice(0, 300),
    warn_error_after_hand_delete: warns.map((r) => `${r.level}:${r.msg}`).join(' | ') || 'none',
    archive_warns_after_hand_delete: archiveWarns.map((r) => `${r.level}:${r.msg}`).join(' | ') || 'none',
  });
  const ok = afterPublish && moverDone && paint && monthDeletes.some((r) => r.surface === 'admin') && monthDeletes.some((r) => r.surface === 'board') && vanishedChat && vanishedJob && monthDeletes.length === 2
    && monthDeletes.every((r) => Number(r['ui.deleted']) === 1 && Number(r['ui.kept']) === 0 && Number(r['ui.failed']) === 0)
    && !onlineJobsMove && /jobs archive filed by month: moved=1 already_monthly=[1-9]\d* failed=0/.test(jobsMoved) && jobsMoved.includes('prepared job recovery') && chatsMoved?.moved === 1 && chatsMoved.already_monthly >= 1 && chatsMoved.failed === 0
    && filed.chat && filed.child && /Deleted 1 of 1/.test(boardDelete) && /Deleted 1 of 1/.test(chatsDelete)
    && lastMonthLeft.chat.length === 0 && lastMonthLeft.summaries.length === 0 && lastMonthLeft.child.length === 0 && /Nothing is archived/.test(boardEnd) && /No archived conversations/.test(chatsEnd) && archiveWarns.length === 0;
  if (!ok) throw new Error('archive-months: a step did not do what it should; see the lines above');
}
