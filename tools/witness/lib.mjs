// Process and log helpers for tools/witness/ui-controls.mjs (Linux/WSL and macOS).
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import net from 'node:net';
import zlib from 'node:zlib';
import { performance } from 'node:perf_hooks';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
export { sleep };
export const mac = process.platform === 'darwin';

// An OS-chosen free loopback port. WSL here runs mirrored networking, so 127.0.0.1 is shared
// with Windows: a fixed port could collide with (or be seen by) the operator's own programs.
// Below the range the system hands out by itself (from 32768 on Linux, 49152 on macOS): a port from that range can go to
// some other connection before the app that is to listen on it has started.
export async function freePort() {
  for (let tries = 0; tries < 100; tries++) {
    const port = 20000 + Math.floor(Math.random() * 12000);
    const free = await new Promise((resolve) => {
      const srv = net.createServer();
      srv.once('error', () => resolve(false));
      srv.listen(port, '127.0.0.1', () => srv.close(() => resolve(true)));
    });
    if (free) return port;
  }
  throw new Error('no free port in 100 tries between 20000 and 32000');
}

// Xvfb on the first free display from :90. WSLg mounts /tmp/.X11-unix read-only,
// so `-displayfd` probing fails there; an explicit display number still serves
// clients over the abstract socket (Xvfb prints socket warnings and carries on).
// Several harnesses start at once in CI: the display's lock file says whose it is. One that took another's display
// for its own lost its app when the other one ended.
// macOS has no X display: the app opens its window on the logged-in desktop.
export async function startXvfb() {
  if (mac) return { display: 'desktop', stop: () => {} };
  for (let n = 90; n < 110; n++) {
    const child = spawn('Xvfb', [`:${n}`, '-screen', '0', '1440x900x24', '-nolisten', 'tcp'], { stdio: ['ignore', 'ignore', 'ignore'] });
    let died = false;
    child.once('exit', () => { died = true; });
    const mine = () => { try { return Number(fs.readFileSync(`/tmp/.X${n}-lock`, 'utf8')) === child.pid; } catch { return false; } };
    for (let i = 0; i < 60 && !died && !mine(); i++) await sleep(250);
    await sleep(1500);
    if (!died && mine()) return { display: `:${n}`, stop: () => child.kill('SIGTERM') };
    child.kill('SIGTERM');
  }
  throw new Error('no free Xvfb display between :90 and :109');
}

// The harness's own monotonic clock (ms). Date.now() and the log's time field are wall clock,
// and the WSL wall clock steps backwards by seconds during runs (dmesg: 'Time jumped backwards').
export const mono = () => performance.now();

// A send from the page, as the host recorded it (internal/bridge/conversation_send_origin.go): its chat and its
// command id (request_id; an inbox item's id is its command id too). null when no send was logged.
export const sentTo = (records) => {
  const r = records.find((x) => x.msg === 'conversation send attachment selected');
  return r && r.conversation_id && r.request_id ? { conversationId: r.conversation_id, commandId: r.request_id, at: Date.parse(r.time) } : null;
};
// The end-of-turn record of the send's chat (internal/message/turn_unit.go), finished and saved after the send. The
// host gives the turn a command id of its own, so the chat and the time are what join the two.
export const committedTurnOf = (send) => (r) => Boolean(send) && r.msg === 'unit.end' && r.unit_kind === 'message.turn' &&
  r.outcome === 'completed' && r.effect_state === 'committed' &&
  r.fields?.conversation_id === send.conversationId && Date.parse(r.ended_at) >= send.at;

const parse = (text) => {
  const out = [];
  for (const line of text.split('\n')) {
    if (!line) continue;
    try { out.push(JSON.parse(line)); } catch { /* a half-written tail line */ }
  }
  return out;
};

// The jsonl diagnostic log of a data root, read fresh on every call.
export class HostLog {
  constructor(dataRoot) { this.file = path.join(dataRoot, 'logs', 'gormlin.log.jsonl'); this.unpacked = new Map(); }
  all() { return fs.existsSync(this.file) ? parse(fs.readFileSync(this.file, 'utf8')) : []; }
  // A point in the log, taken when the harness acts: the file's length then, plus both clocks.
  // Lines are later selected by their position after it, never by their time field: after a
  // backwards clock step, lines written BEFORE the action carry later times than lines after it.
  mark() {
    const st = fs.existsSync(this.file) ? fs.statSync(this.file) : null;
    return { offset: st ? st.size : 0, segments: this.segments(), mono: mono(), wall: Date.now() };
  }
  // A full log is packed beside the file and begins anew (internal/diag/file_sink_retention.go); the names sort by time.
  segments() {
    const dir = path.dirname(this.file), name = `${path.basename(this.file)}.segment-`;
    return fs.existsSync(dir) ? fs.readdirSync(dir).filter((f) => f.startsWith(name) && f.endsWith('.gz')).sort() : [];
  }
  unpack(segment) {
    if (!this.unpacked.has(segment)) this.unpacked.set(segment, zlib.gunzipSync(fs.readFileSync(path.join(path.dirname(this.file), segment))));
    return this.unpacked.get(segment);
  }
  // Records written after the mark, in file order.
  after(m) {
    if (!m || typeof m.offset !== 'number') throw new Error('HostLog.after needs a mark from HostLog.mark(), not a time');
    if (!fs.existsSync(this.file)) return [];
    const packed = this.segments().filter((s) => !m.segments.includes(s)).map((s) => this.unpack(s));
    const buf = Buffer.concat([...packed, fs.readFileSync(this.file)]);
    let start = m.offset;
    if (start > 0 && buf[start - 1] !== 0x0a) { // the mark fell inside a line being written: that line began before the action
      const nl = buf.indexOf(0x0a, start);
      start = nl < 0 ? buf.length : nl + 1;
    }
    return parse(buf.subarray(start).toString('utf8'));
  }
  async waitFor(pred, timeoutMs, what) {
    const end = Date.now() + timeoutMs;
    while (Date.now() < end) {
      const hit = this.all().find(pred);
      if (hit) return hit;
      await sleep(250);
    }
    throw new Error(`timed out after ${timeoutMs}ms waiting for host log: ${what}`);
  }
}

// Start the Linux or macOS build on a display with its own data root and remote view. An ad-hoc signed Mac build
// would ask the person at the desktop for the Keychain password, so its browser profile uses the mock Keychain.
// It starts in the folder cwd; open starts the packaged Mac app as Finder does, and `open -W` ends when the app does.
export async function startApp({ pkg, dataRoot, port, display, outDir, extraArgs = [], cwd = pkg, open = false }) {
  fs.mkdirSync(dataRoot, { recursive: true });
  const args = ['--data-root', dataRoot, '--remote-listen', `127.0.0.1:${port}`, '--exit-after-seconds', '3600', ...(mac ? ['--browser-mock-keychain'] : []), ...extraArgs];
  const stderr = fs.openSync(path.join(outDir, 'gormlin-stderr.log'), 'a');
  const [command, argv] = open ? ['open', ['-n', '-W', path.resolve(pkg, '../..'), '--args', ...args]] : [path.join(pkg, 'gormlin'), args];
  const child = spawn(command, argv, { cwd, env: { ...process.env, DISPLAY: display }, stdio: ['ignore', stderr, stderr] });
  const kill = (sig) => open ? spawn('pkill', [`-${sig.slice(3)}`, '-f', `MacOS/gormlin --data-root ${dataRoot} `]) : child.kill(sig);
  let exited = null;
  child.once('exit', (code, sig) => { exited = { code, sig }; });
  const log = new HostLog(dataRoot);
  await log.waitFor((r) => r.msg === 'window receipt' && r.stage === 'host-ready', 90000, 'host-ready');
  await log.waitFor((r) => r.msg === 'remote listener serving', 30000, 'remote listener serving');
  return {
    log, child, args, exited: () => exited,
    async stop() {
      if (exited) return;
      kill('SIGTERM');
      for (let i = 0; i < 40 && !exited; i++) await sleep(250);
      if (!exited) kill('SIGKILL');
    },
  };
}

// How far the wall clock moved against the monotonic clock since the mark (0 when it did not step).
export const clockStepMs = (m) => Math.round((Date.now() - m.wall) - (mono() - m.mono));

// Milliseconds from the mark to a record's own timestamp. Both ends are wall clock, so the number
// is wrong if the clock stepped since the mark; the value says so rather than passing as a timing.
export function logClockMs(m, rec) {
  const ms = Date.parse(rec.time) - m.wall;
  const step = clockStepMs(m);
  return Math.abs(step) > 50 ? `${ms} (INVALID: the wall clock stepped ${step} ms since the click)` : ms;
}

// Places where a log's time field goes backwards by more than minMs from one line to the next.
// Concurrent writers interleave by a few ms; seconds is the clock moving (or a line stamped
// with an older time; the harness's own per-scenario clock check tells the two apart).
export function backwardSteps(records, minMs = 250) {
  const steps = [];
  for (let i = 1; i < records.length; i++) {
    const back = Date.parse(records[i - 1].time) - Date.parse(records[i].time);
    if (back > minMs) steps.push({ record: i + 1, at: records[i].time, back_ms: back, msg: records[i].msg });
  }
  return steps;
}

// Timing fields a control route logs; the witness prints whichever are present.
const TIMING_KEYS = ['queue_ms', 'waited_ms', 'kill_ms', 'serve_ms', 'save_ms', 'elapsed_ms', 'request_ms', 'disposition', 'outcome', 'cause'];
const ID_KEYS = ['operation_id', 'target_operation_id', 'job_id', 'run_id', 'task_id', 'goal_id', 'conversation_id', 'command_id', 'intent', 'action', 'lane'];

// Records (in file order) that look like a control route (or any record carrying a
// control-style timing), as one printable line each.
export function controlLines(records, patterns) {
  const re = patterns instanceof RegExp ? patterns : /stop|cancel|interrupt|control|background|pause|resume|send.?now|abandon/i;
  const lines = [];
  for (const r of records) {
    const hasTiming = ['queue_ms', 'kill_ms', 'request_ms', 'waited_ms'].some((k) => k in r);
    if (r.module === 'ui.events' && /\.shown$/.test(r.msg || '')) continue; // display chatter, not a control
    if (!(re.test(r.msg || '') || hasTiming)) continue;
    const parts = [`${r.time.slice(11, 23)} ${r.level} ${JSON.stringify(r.msg)} module=${r.module || ''}`];
    for (const k of [...ID_KEYS, ...TIMING_KEYS]) if (k in r) parts.push(`${k}=${JSON.stringify(r[k])}`);
    lines.push(parts.join(' '));
  }
  return lines;
}

// Open the Goals panel. The Goals button toggles, and a scenario that ran before
// may have left the panel open, so press it only when the panel is not showing.
export const openGoals = async (page) => {
  const newGoal = page.getByRole('button', { name: 'New goal' });
  if (await newGoal.isVisible()) return;
  await page.getByRole('button', { name: 'Goals', exact: true }).first().click();
  await newGoal.waitFor({ state: 'visible', timeout: 10000 });
};
