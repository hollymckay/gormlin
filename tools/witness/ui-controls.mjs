#!/usr/bin/env node
// Witness harness: drives real UI controls of the Linux Gormlin build (in WSL) or the Mac app.
//
//   node tools/witness/ui-controls.mjs [--scenarios stop,background,send-now,dag-stop,...|all]
//        [--pkg <dir with gormlin + cef>] [--out <dir>] [--port <free port, default OS-chosen>]
//        [--data-root ~/.gormlin-witness] [--keep-data] [--app-args "--debug=bridge,dag,goals"]
//        [--limit-seconds <n>: a scenario still running then fails, and its logs are kept]
//
// What it starts (all scratch, all loopback): Xvfb on a free display (Linux), a scripted
// OpenAI-compatible model (mock-model.mjs), the app with its own
// --data-root and --remote-listen, and a headless Chromium (Playwright) that
// opens the remote view of the same React bundle. See tools/witness/README.md.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';
import { startXvfb, startApp, HostLog, sleep, freePort, mac, mono, clockStepMs, backwardSteps } from './lib.mjs';
import { startMockModel } from './mock-model.mjs';
import { scenarios } from './scenarios.mjs';
import { phoneResume } from './phone-resume.mjs';
import { hiddenScreenshot } from './hidden-screenshot.mjs';
import { agentTyping } from './agent-typing.mjs';
import { webDownloads, webPopups } from './web-popups.mjs';
import { quitAfterFetch } from './quit-after-fetch.mjs';
import { findInPage } from './find-in-page.mjs';
import { goalCountClosed } from './goal-count.mjs';
import { phoneRetry } from './phone-retry.mjs';
import { goalMoveBackground } from './goal-move-background.mjs';
import { dagEvidence } from './dag-evidence.mjs';
import { commandSweep } from './command-sweep.mjs';
import { goalPauseJob, goalStopWorker } from './goal-control.mjs';
import { childLabels } from './child-labels.mjs';
import { archiveMonths } from './archive-months.mjs';
import { composer, firstDay, setupShown, setupWalk } from './first-day.mjs';
import { subagentReport, jobsLaterTurn } from './subagent-report.mjs';
import { compactBrief } from './compact-brief.mjs';
import { COMPACT_AUTO_WINDOW, compactAuto } from './compact-auto.mjs';
import { workFolder } from './work-folder.mjs';
import { boardClose, dagShortId, execMissingFolder, fileNameDownload } from './small-2.mjs';
import { imageNotice, returnedMessages, sendAfterAccess, sendDuringSave, sendWithoutAccess } from './send-after-access.mjs';
import { accessInTurn } from './access-in-turn.mjs';
import { helperAndFolder } from './helper-and-folder.mjs';
import { heartbeatEditPause } from './heartbeat-edit-pause.mjs';
import { setupReconnect } from './setup-reconnect.mjs';
import { phase1Queue, phase1Stop, phase1Fetch, phase1Checkpoint, phase1Stall, phase1FetchId, phase1Escape, phase1QueueSibling, phase1Progress } from './phase1.mjs';

scenarios['first-day'] = firstDay;
scenarios['phone-resume'] = phoneResume;
scenarios['hidden-screenshot'] = hiddenScreenshot;
scenarios['agent-typing'] = agentTyping;
scenarios['web-popups'] = webPopups;
scenarios['web-downloads'] = webDownloads;
scenarios['quit-after-fetch'] = quitAfterFetch;
scenarios['find-in-page'] = findInPage;
scenarios['goal-count-closed'] = goalCountClosed;
scenarios['phone-retry'] = phoneRetry;
scenarios['goal-move-background'] = goalMoveBackground;
scenarios['dag-evidence'] = dagEvidence;
scenarios['command-sweep'] = commandSweep;
scenarios['goal-pause-job'] = goalPauseJob;
scenarios['goal-stop-worker'] = goalStopWorker;
scenarios['child-labels'] = childLabels;
scenarios['archive-months'] = archiveMonths;
scenarios['subagent-report'] = subagentReport;
scenarios['jobs-later-turn'] = jobsLaterTurn;
scenarios['compact-brief'] = compactBrief;
scenarios['compact-auto'] = compactAuto;
scenarios['work-folder'] = workFolder;
scenarios['board-close'] = boardClose;
scenarios['file-name-download'] = fileNameDownload;
scenarios['exec-missing-folder'] = execMissingFolder;
scenarios['dag-short-id'] = dagShortId;
scenarios['heartbeat-edit-pause'] = heartbeatEditPause;
scenarios['send-after-access'] = sendAfterAccess;
scenarios['send-during-save'] = sendDuringSave;
scenarios['send-without-access'] = sendWithoutAccess;
scenarios['image-notice'] = imageNotice;
scenarios['returned-messages'] = returnedMessages;
scenarios['access-in-turn'] = accessInTurn;
scenarios['helper-and-folder'] = helperAndFolder;
scenarios['setup-reconnect'] = setupReconnect;
scenarios['phase1-queue'] = phase1Queue;
scenarios['phase1-stop'] = phase1Stop;
scenarios['phase1-fetch'] = phase1Fetch;
scenarios['phase1-checkpoint'] = phase1Checkpoint;
scenarios['phase1-stall'] = phase1Stall;
scenarios['phase1-escape'] = phase1Escape;
scenarios['phase1-queue-sibling'] = phase1QueueSibling;
scenarios['phase1-progress'] = phase1Progress;
scenarios['phase1-fetch-id'] = phase1FetchId;

const arg = (name, dflt) => { const i = process.argv.indexOf(`--${name}`); return i < 0 ? dflt : (process.argv[i + 1] ?? true); };
const flag = (name) => process.argv.includes(`--${name}`);
const home = os.homedir();

if (process.platform !== 'linux' && !mac) throw new Error('ui-controls.mjs runs on WSL/Linux and macOS only');
const newestBuild = () => {
  if (mac) { // build-macos.sh leaves the packaged app in the checkout
    const p = path.resolve(import.meta.dirname, '../../dist/Gormlin.app/Contents/MacOS');
    if (fs.existsSync(path.join(p, 'gormlin'))) return p;
    throw new Error(`${p} has no gormlin; run tools/build-macos.sh first`);
  }
  const cache = path.join(home, '.cache');
  const dirs = fs.readdirSync(cache).filter((d) => d.startsWith('gormlin-linux-build-')).sort();
  for (const d of dirs.reverse()) { const p = path.join(cache, d, 'package', 'Gormlin'); if (fs.existsSync(path.join(p, 'gormlin'))) return p; }
  throw new Error('no Linux build found under ~/.cache/gormlin-linux-build-*; run tools/build-linux.sh first');
};
const pkg = arg('pkg', null) ?? newestBuild();
const dataRoot = arg('data-root', path.join(home, '.gormlin-witness'));
const port = arg('port', null) ? Number(arg('port', 0)) : await freePort();
const stamp = new Date().toISOString().replace(/[:.]/g, '-');
const limitSeconds = Number(arg('limit-seconds', 0));
const outDir = arg('out', path.join(home, 'gormlin-witness-out', stamp));
const asked = String(arg('scenarios', 'all'));
const names = asked === 'all' ? Object.keys(scenarios) : asked.split(',').filter(Boolean);
for (const n of names) if (!scenarios[n]) throw new Error(`unknown scenario ${n}; have ${Object.keys(scenarios).join(', ')}`);
// This script wipes its data root; it only ever does that to a root named for the witness.
if (!/witness|scratch/i.test(path.basename(dataRoot))) throw new Error(`refusing data root ${dataRoot}: its name must contain "witness" or "scratch"`);
if (!flag('keep-data')) fs.rmSync(dataRoot, { recursive: true, force: true });
fs.mkdirSync(outDir, { recursive: true });

const tools = process.env.WITNESS_TOOLS || path.join(home, 'gormlin-witness-tools');
const { chromium } = createRequire(`${tools}/`)('playwright-core'); // npm i playwright-core && npx playwright-core install chromium, in that folder

console.log(`pkg=${pkg}\ndata_root=${dataRoot}\nout=${outDir}\nscenarios=${names.join(',')}`);
const xvfb = await startXvfb();
const mock = await startMockModel({ logPath: path.join(outDir, 'mock-model.jsonl'), window: names.includes('compact-auto') ? COMPACT_AUTO_WINDOW : 0 });
// bridge, dag and goals log their route lines (request arrived / served / recorded) only when enabled,
// and the default level is WARN, so the INFO receipts the harness waits for (remote listener
// serving, controls, compaction) need --log-level=info.
const extraArgs = String(arg('app-args', '--debug=bridge,dag,goals --log-level=info')).split(/\s+/).filter(Boolean);
let app = await startApp({ pkg, dataRoot, port, display: xvfb.display, outDir, extraArgs });
console.log(`display=${xvfb.display} mock=http://127.0.0.1:${mock.port}/v1 app=http://127.0.0.1:${port} app_args=${app.args.join(' ')}`);
const browser = await chromium.launch();
const results = [];
let failed = false;
try {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  // The page's own console (bridge.reconnect, host.views.*, viewer.resume ...) is the only record of a client-side close.
  const consoleLog = path.join(outDir, 'page-console.log');
  page.on('console', (m) => fs.appendFileSync(consoleLog, `${new Date().toISOString()} ${m.type()} ${m.text()}\n`));
  page.on('pageerror', (e) => fs.appendFileSync(consoleLog, `${new Date().toISOString()} pageerror ${e.message}\n`));
  let n = 0;
  const shot = async (label) => { const f = path.join(outDir, `${String(++n).padStart(2, '0')}-${label}.png`); await page.screenshot({ path: f }); console.log(`screenshot ${f}`); };
  // restartApp stops the app, runs change(dataRoot) on its data root while it is down (a person's by-hand change; may be
  // omitted), starts it again on the same root and port (start: startApp's cwd or open), waits for this boot's own ready lines, and reloads the
  // page; with stay the page is left as it is, to connect again by itself.
  const restartApp = async (change, start = {}, stay = false) => {
    await app.stop();
    if (change) await change(dataRoot);
    const log = new HostLog(dataRoot);
    const m = log.mark(); // startApp's own waits read the whole log and would find the first boot's lines
    app = await startApp({ pkg, dataRoot, port, display: xvfb.display, outDir, extraArgs, ...start });
    for (const [msg, stage] of [['window receipt', 'host-ready'], ['remote listener serving', undefined]]) {
      const end = Date.now() + 90000;
      while (!log.after(m).some((r) => r.msg === msg && (stage === undefined || r.stage === stage))) {
        if (Date.now() > end) throw new Error(`restart: no '${msg}' after the restart within 90 s`);
        await sleep(250);
      }
    }
    if (stay) return;
    await page.goto(`http://127.0.0.1:${port}/`);
    await composer(page).or(setupShown(page)).first().waitFor({ timeout: 60000 });
    await sleep(2000);
  };
  // takeOver starts the build a second time as the restart button does (--restart-running). It answers how long the running
  // app then took to end, or null when it had not within ms; that app is then killed.
  const takeOver = async (ms) => {
    const old = app;
    const from = mono();
    app = await startApp({ pkg, dataRoot, port, display: xvfb.display, outDir, extraArgs: [...extraArgs, '--restart-running'] });
    while (!old.exited() && mono() - from < ms) await sleep(50);
    console.log(`the old app's end: ${JSON.stringify(old.exited())}`);
    if (old.exited()) return Math.round(mono() - from);
    old.child.kill('SIGKILL');
    return null;
  };
  const ctx = { page, pkg, display: xvfb.display, log: new HostLog(dataRoot), takeOver, shot, results, mock, mockLog: path.join(outDir, 'mock-model.jsonl'), dataRoot, restartApp };
  await page.goto(`http://127.0.0.1:${port}/`);
  await connectModel(ctx);
  for (const name of names) {
    console.log(`\n=== scenario ${name} ===`);
    const at = ctx.log.mark();
    let limit;
    const over = new Promise((_, reject) => { if (limitSeconds) limit = setTimeout(() => reject(new Error(`still running after ${limitSeconds} s`)), limitSeconds * 1000); });
    try { await Promise.race([scenarios[name](ctx), over]); } catch (e) { failed = true; console.log(`scenario ${name} FAILED: ${e.message}`); await shot(`${name}-failed`).catch(() => {}); } finally { clearTimeout(limit); }
    // Log lines are picked by position, so a step cannot mix them up; durations taken from log times can be off by it.
    const step = clockStepMs(at);
    console.log(`clock: ${Math.abs(step) > 50 ? `the wall clock STEPPED ${step} ms during ${name} (Date.now against the monotonic clock)` : `steady during ${name}`}`);
  }
} finally {
  await browser.close();
  await app.stop();
  xvfb.stop();
  mock.server.close();
  const steps = backwardSteps(new HostLog(dataRoot).all());
  // A step that falls in a quiet stretch of the log leaves no backwards pair, so this undercounts; the clock: lines do not.
  console.log(`\nhost log time going backwards by > 250 ms between consecutive lines: ${steps.length || 'none'} (a lower bound; see the clock: lines)`);
  for (const s of steps) console.log(`  record ${s.record} at ${s.at}: ${s.back_ms} ms back (${s.msg})`);
  results.push({ name: 'host-log-backward-steps', steps });
  fs.writeFileSync(path.join(outDir, 'results.json'), JSON.stringify(results, null, 1));
  fs.copyFileSync(path.join(dataRoot, 'logs', 'gormlin.log.jsonl'), path.join(outDir, 'gormlin.log.jsonl'));
  console.log(`\nresults.json, gormlin.log.jsonl and screenshots are in ${outDir}`);
}
process.exit(failed ? 1 : 0);

// First-run setup with the scripted model as a custom OpenAI-compatible host (no price, loopback), which also chooses
// it. A kept data root that already has it skips this.
async function connectModel(ctx) {
  const { page } = ctx;
  // The shell mounts under the first-run page for a moment, so let the page settle before choosing.
  await composer(page).or(setupShown(page)).first().waitFor();
  await sleep(3000);
  if (await setupShown(page).isVisible()) await setupWalk(ctx);
  await ctx.shot('model-chosen');
}
