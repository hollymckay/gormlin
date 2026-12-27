// Where agents work: started from a terminal in a project folder, that folder; started without a folder, as from Finder
// or the Dock (`open` on a Mac, "/" on Linux), the folder Gormlin in the person's home. One `pwd` and one relative write each.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { mac } from './lib.mjs';
import { requireAll, sendPrompt, untilTrue } from './scenarios.mjs';

export async function workFolder(ctx) {
  const project = path.join(path.dirname(ctx.mockLog), 'project');
  execFileSync('git', ['init', '-q', project]);
  const answers = () => fs.readFileSync(ctx.mockLog, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l)).filter((r) => r.kind === 'tool-result').map((r) => r.content);
  const cases = [['terminal', { cwd: project }, project, 'git-toplevel'], ['no-folder', mac ? { open: true } : { cwd: '/' }, path.join(os.homedir(), 'Gormlin'), 'default-folder']];
  for (const [name, start, folder, source] of cases) {
    const file = `witness-${name}-${process.pid}.txt`;
    await ctx.restartApp(undefined, start);
    const before = answers().length;
    await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'exec', args: { command: 'pwd' } }, { name: 'fs', args: { action: 'write', path: file, content: name } }])}`);
    await untilTrue(() => answers().length >= before + 2, 60000, `${name}: the answers to pwd and the write`);
    await ctx.page.getByText('calls-done').last().waitFor({ timeout: 30000 });
    const [pwd, write] = answers().slice(before);
    const root = ctx.log.all().filter((r) => r.msg === 'workspace root').pop();
    const written = path.join(folder, file);
    console.log(`${name}: pwd answered ${pwd}\n${name}: write answered ${write}\n${name}: log says ${root?.path} (${root?.source}); ${written} ${fs.existsSync(written) ? 'is there' : 'is NOT there'}`);
    await ctx.shot(name);
    requireAll(`work-folder ${name}`, { 'pwd is the folder': pwd.includes(`"stdout":"${folder}\\n"`), 'the log names the folder and why': root?.path === folder && root.source === source,
      'the file is in it': fs.existsSync(written) && fs.readFileSync(written, 'utf8') === name });
    fs.rmSync(written);
  }
}
