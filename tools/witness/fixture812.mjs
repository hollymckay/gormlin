// quit-after-fetch (bug 812): /first replaces itself with /next, whose body alone carries this text.
export const FIXTURE812_MARKER = 'next-document-body-marker-812';
export const FIXTURE812_SLOW_MARKER = 'first-held-response-812';

// For that fixture only: facts about the fetch_page results of the round just returned, read from the tool messages
// the model is actually sent, so the 600-character cut of the tool-result row does not hide the URL line or body.
// Every tool message after the last assistant message counts (calls may come back batched). A call is the fixture's
// when it is browser fetch_page of http://127.0.0.1:<port>/first; the final URL it must report is the same site's
// /next. Booleans, ids and the ok header's status only: the page text is never copied. `text` is the mock's
// message-to-string function.
export function fixture812Rows(msgs, text) {
  if (!msgs.some((m) => m.role === 'user' && /WITNESS_CALLS \[/.test(text(m)))) return [];
  const calls = new Map(msgs.flatMap((m) => (m.role === 'assistant' ? m.tool_calls || [] : [])).map((c) => [c.id, c.function || {}]));
  const rows = [];
  for (const t of msgs.slice(msgs.findLastIndex((m) => m.role === 'assistant') + 1).filter((m) => m.role === 'tool')) {
    const fn = calls.get(t.tool_call_id);
    let args = {}; try { args = JSON.parse(fn?.arguments || '{}'); } catch { /* not this fixture's call */ }
    const site = /^(http:\/\/127\.0\.0\.1:\d+)\/first$/.exec(args.url || '')?.[1];
    if (fn?.name !== 'browser' || args.action !== 'fetch_page' || !site) continue;
    const body = text(t);
    const fetchId = /fetch_page ok: fetch_id=(\S+)/.exec(body)?.[1] || '';
    // The tool's own status, taken from its ok header line only, the part before the security frame: the untrusted
    // page body is never searched for it, so page text printing "http_status=203" cannot pose as the status.
    // null when the result reported none (a failure, or a read whose status is unknown).
    const frameAt = body.indexOf('\nSECURITY FRAME source=');
    const header = frameAt < 0 ? '' : body.slice(0, frameAt);
    const status = /^browser\.fetch_page ok:[^\n]*\shttp_status=(\d+)(?=\s|$)/.exec(header)?.[1];
    const at = body.indexOf(`URL: ${site}/next\nTitle:`);
    rows.push({ kind: 'fixture812-result', for: t.tool_call_id, fetch_id: fetchId, http_status: status === undefined ? null : Number(status), ok: fetchId !== '', url_match: at >= 0,
      body_match: at >= 0 && body.indexOf(FIXTURE812_MARKER, at) > at,
      slow_match: at >= 0 && body.indexOf(FIXTURE812_SLOW_MARKER, at) > at, chars: body.length });
  }
  return rows;
}
