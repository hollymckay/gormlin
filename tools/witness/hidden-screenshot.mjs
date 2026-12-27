// A page that is not showing (the app's Browser panel was never opened) can be
// screenshotted: the picture is the page as it is now, not a refusal and not an
// older frame, and the page is back out of sight afterwards.
import fs from 'node:fs';
import path from 'node:path';
import { sendPrompt, untilLine, report } from './scenarios.mjs';

export async function hiddenScreenshot(ctx) {
  const t0 = ctx.log.mark();
  const seen = [];
  for (const color of ['rgb(255, 0, 200)', 'rgb(48, 255, 0)']) {
    const t = ctx.log.mark();
    const url = `http://127.0.0.1:${ctx.mock.port}/color/${encodeURIComponent(color)}`;
    await sendPrompt(ctx, `WITNESS_CALLS ${JSON.stringify([{ name: 'browser', args: { action: 'navigate', url } }, { name: 'browser', args: { action: 'screenshot' } }])}`);
    const done = await untilLine(ctx, t, (r) => (r.msg === 'browser action completed' && r.action === 'screenshot') || r.msg === 'browser capture failed', 30000);
    if (!done?.uri) throw new Error(`no screenshot of the hidden page: ${done?.cause || 'no result within 30 s'}`);
    const lent = ctx.log.after(t).find((r) => r.msg === 'cef.capture.hidden');
    if (!lent) throw new Error('the page was not hidden, so this run shows nothing');
    const digest = done.uri.split('/').pop();
    const jpeg = fs.readFileSync(path.join(ctx.dataRoot, 'objects', 'sha256', digest.slice(0, 2), digest.slice(2, 4), digest)).toString('base64');
    const got = await ctx.page.evaluate(async (data) => {
      const image = await createImageBitmap(await (await fetch(`data:image/jpeg;base64,${data}`)).blob());
      const canvas = new OffscreenCanvas(image.width, image.height).getContext('2d');
      canvas.drawImage(image, 0, 0);
      return [[0.1, 0.1], [0.5, 0.5], [0.9, 0.9]].map(([x, y]) => [...canvas.getImageData(image.width * x, image.height * y, 1, 1).data].slice(0, 3));
    }, jpeg);
    const want = color.match(/\d+/g).map(Number);
    if (got.some((pixel) => pixel.some((v, i) => Math.abs(v - want[i]) > 12))) throw new Error(`the picture is not the page: wanted ${want}, got ${JSON.stringify(got)}`);
    seen.push(`${color} in ${done.elapsed_ms} ms (lent ${lent.lent_ms} ms)`);
  }
  const stuck = ctx.log.after(t0).find((r) => r.msg === 'cef.capture.hidden_return_failed');
  if (stuck) throw new Error(`the page was not put back: ${stuck.cause}`);
  report(ctx, 'hidden-screenshot', t0, { pictures: seen.join('; ') });
}
