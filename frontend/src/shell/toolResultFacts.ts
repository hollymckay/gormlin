import { describeWebFetchResult } from './webFetchResultFacts'; import { unfoldToolView } from './foldedToolView'; import { actionVerb } from './toolActionVerbs'; import { describeJobsSystemAction, describeJobsSystemResult } from './jobsSystemToolResultFacts';
import { describeAskUserAction, describeAskUserResult } from './askUserToolResultFacts';
import { describePalaceResult } from './palaceToolResultFacts'; import { describeMcpResult } from './mcpToolResultFacts'; import { describeGoalToolResult } from './goalToolResultFacts'; import { describeFileWriteAction } from './fileWriteActionFacts';
import { browserResultAction, browserResultRow, describeBrowserAction, describeBrowserResult } from './browserToolResultFacts'; import { detachResultMessage } from '../jobs/jobActionText';

type Row = Record<string, unknown>;

function row(value: unknown): Row | null {
  if (typeof value === 'object' && value !== null && !Array.isArray(value)) return value as Row;
  if (typeof value !== 'string' || value.length > 128_000) return null;
  try { const parsed: unknown = JSON.parse(value); return typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed) ? parsed as Row : null; }
  catch { return null; }
}

function text(source: Row | null, ...keys: string[]): string {
  for (const key of keys) { const value = source?.[key]; if (typeof value === 'string' && value.trim() !== '') return value.trim(); }
  return '';
}

function finite(source: Row | null, ...keys: string[]): number | null {
  for (const key of keys) { const value = source?.[key]; if (typeof value === 'number' && Number.isFinite(value)) return value; } return null;
}

function short(value: string, limit = 72): string {
  const oneLine = value.replace(/\s+/g, ' ').trim(); return oneLine.length <= limit ? oneLine : `${oneLine.slice(0, limit - 1)}…`;
}
function words(value: string): string { return value.replace(/_/g, ' ').replace(/\s+/g, ' ').trim(); }

function requestFor(name: string, args: Row | null): Row | null {
  return name === 'palace' ? row(args?.request) : args;
}

function actionFor(name: string, args: Row | null, request: Row | null, rawResult?: string, status: 'running' | 'done' | 'error' | 'unobserved' = 'unobserved'): string {
  const action = text(request, 'action');
  const verb = actionVerb(name, action); if (verb !== null) return verb;
  if (name === 'exec') return 'Ran command';
  if (name === 'web_search') return 'Searched the web';
  if (name === 'web_fetch') return 'Fetched a page';
  if (name === 'recent_actions') return 'Reviewed recent actions';
  if (name === 'clock') return 'Checked the time';
  if (name === 'harness_screenshot') return 'Captured the Gormlin window';
  if (name === 'computer_use') return 'Used the computer';
  if (name === 'provider_models') return 'Listed provider models';
  if (name === 'context_compact') return action === 'controlled' ? 'Requested a context handoff' : 'Requested a conversation summary';
  if (name === 'skill') return action === 'load' ? `Loaded skill${target(args, name) ? ` ${target(args, name)}` : ''}` : 'Listed skills';
  if (name === 'dag_hold') return 'Requested an operator ruling';
  if (name === 'worker_control' && action === 'query') return 'Checked worker state';
  if (name === 'worker_control') return `${words(action || 'Controlled')} worker`;
  if (name === 'worker_recovery') return `${words(action || 'Checked')} native worker recovery`;
  if (name === 'mcp') return action === 'call' ? `Called MCP tool ${text(args, 'tool') || 'remote tool'}${text(args, 'server') ? ` on ${text(args, 'server')}` : ''}` : `${({ status: 'Checked external MCP servers', enable: 'Enabled external MCP server', disable: 'Disabled external MCP server', reconnect: 'Reconnected external MCP server', list_tools: 'Listed remote MCP tools', read_result: 'Read original MCP result' } as Record<string, string>)[action] || 'Used external MCP'}${target(args, name) ? ` · ${target(args, name)}` : ''}`;
  if (name === 'palace' || name.startsWith('palace_')) {
    const area = name === 'palace' ? text(args, 'area') : name.slice('palace_'.length);
    return `Palace ${words(area ? `${area} ${action || 'operation'}` : action || 'operation')}`;
  }
  const verbs: Record<string, string> = {
    read: 'Read', write: 'Wrote', edit: 'Edited', list: 'Listed', search: 'Searched', move: 'Moved', delete: 'Deleted', hash: 'Checked',
    spawn: 'Started child work', status: 'Checked child work', cancel: 'Cancelled child work', get: 'Opened', save: 'Saved', load: 'Loaded',
    output: 'Read job output', summarize: 'Summarized the conversation', controlled: 'Applied a controlled summary',
    forward: 'Read links', reverse: 'Read backlinks', query: 'Queried', find: 'Searched', publish: 'Prepared a review', show: 'Opened a diff',
    list_models: 'Listed models', list_jobs: 'Listed jobs', stop: 'Stopped work', retry: 'Retried recovery',
    inspect_native: 'Inspected native worker recovery', abandon_native: 'Recorded native worker abandonment', retry_native: 'Retried native worker recovery',
    steer: 'Sent a worker instruction', detach: 'Detached a worker wait', history: 'Read worker history',
  };
  if (name === 'fs') return action === 'write' ? describeFileWriteAction(target(args, name), rawResult, status, records(row(rawResult)).some((item) => item.written === true)) : `${verbs[action] ?? 'Used files'}${target(args, name) ? ` ${target(args, name)}` : ''}`;
  if (name === 'browser') return `${words(action || 'Used the browser')}${target(args, name) ? ` · ${target(args, name)}` : ''}`;
  if (action !== '') return `${verbs[action] ?? words(action)}${target(request, name) ? ` · ${target(request, name)}` : ''}`;
  return `${words(name)}${target(args, name) ? ` · ${target(args, name)}` : ''}`;
}

function target(args: Row | null, name: string): string {
  if (args === null) return '';
  const fields: Record<string, string[]> = {
    fs: ['path', 'directory', 'source', 'pattern'], exec: ['command', 'script', 'cmd'], browser: ['url', 'selector'],
    child: ['title', 'standing_agent_id'], standing_agent: ['standing_agent_id'],
    skill: ['name'], provider_models: ['vendor_model_id'], web_search: ['query'], web_fetch: ['url'],
    mcp: ['server', 'tool', 'server_name'], palace: ['database', 'subject', 'query'], palace_memory: ['database'],
    palace_recall: ['database', 'query'], palace_crosslink: ['database', 'query'], palace_citations: ['database', 'query'],
    review: ['title', 'intent'], dag_hold: ['question'], context_compact: ['scope'],
    worker_control: [], worker_recovery: [], jobs: [],
  };
  for (const key of fields[name] ?? ['path', 'database', 'id', 'title', 'query']) {
    const found = text(args, key);
    if (found !== '') return short(found);
  }
  return '';
}

function records(value: Row | null): Row[] {
  if (value === null) return [];
  const found = [value];
  const nestedKeys = ['receipt', 'data', 'result', 'memory', 'job', 'status', 'summary', 'inspection', 'target', 'command', 'reply', 'retry', 'abandonment', 'outcome'];
  for (let depth = 0; depth < 3; depth++) {
    for (const parent of found.slice()) for (const key of nestedKeys) {
      const nested = row(parent[key]); if (nested !== null && !found.includes(nested)) found.push(nested);
    }
  }
  return found;
}

function observedCount(rows: Row[]): number | null {
  for (const item of rows) {
    const count = finite(item, 'count', 'result_count', 'total');
    if (count !== null) return count;
    for (const key of ['results', 'items', 'memories', 'entries', 'jobs', 'skills', 'models', 'sources', 'links', 'paths', 'parts']) {
      if (Array.isArray(item[key])) return (item[key] as unknown[]).length;
    }
  }
  return null;
}

function statusFact(rows: Row[]): string {
  for (const item of rows) {
    const state = text(item, 'job_state', 'status', 'state', 'outcome', 'request_outcome');
    if (!state) continue;
    const values: Record<string, string> = {
      succeeded: 'succeeded', success: 'succeeded', completed: 'completed', done: 'completed',
      failed: 'failed', error: 'failed', cancelled: 'cancelled', canceled: 'cancelled',
      queued: 'was queued', accepted: 'was accepted', admitted: 'was admitted', running: 'is running',
      starting: 'is starting', in_progress: 'is in progress', not_found: 'was not found', replay: 'recovered the saved result',
      terminal: 'reached a terminal state', interrupted: 'was interrupted before its outcome was observed',
      released_unobserved: 'was released locally; remote outcome is unobserved', requested: 'was requested',
    };
    if (values[state]) return values[state];
  }
  return '';
}

function palaceResult(action: string, rows: Row[]): string {
  const receipt = rows.find((item) => item.action !== undefined) ?? rows[0] ?? null;
  const memory = row(receipt?.memory) ?? rows.find((item) => item.memory_type !== undefined) ?? null;
  const id = finite(memory, 'id', 'memory_id') ?? finite(receipt, 'memory_id', 'id');
  if (action === 'save' && id !== null) return `Saved memory #${id}`;
  if (action === 'delete' && id !== null) return `Deleted memory #${id}`;
  if (action === 'get' && memory !== null) return `Opened memory${id === null ? '' : ` #${id}`}${text(memory, 'subject') ? `: ${short(text(memory, 'subject'))}` : ''}`;
  const count = observedCount(rows);
  if (count !== null && ['list', 'search', 'query', 'find', 'forward', 'reverse'].includes(action)) return `${count} ${count === 1 ? 'result' : 'results'} returned`;
  const status = statusFact(rows);
  return status || '';
}

function specificResult(name: string, action: string, rows: Row[], rawArguments?: unknown, rawResult?: string): string {
  if (name === 'goals' && rawResult !== undefined) return describeGoalToolResult(action, rawResult); if (name.startsWith('palace_')) return palaceResult(action, rows);
  if (name === 'palace') {
    const args = row(rawArguments);
    const area = text(args, 'area');
    const detailed = describePalaceResult(area, action, rawResult);
    return detailed || palaceResult(action, rows);
  }
  if (name === 'exec') {
    const code = finite(rows[0] ?? null, 'exit_code');
    const state = statusFact(rows);
    const output = text(rows[0] ?? null, 'stdout', 'output');
    if (state || code !== null) return `${state || (code === 0 ? 'succeeded' : `finished with exit ${code}`)}${output ? ` · output: ${short(output)}` : ''}`;
    return '';
  }
  if (name === 'fs') {
    const count = observedCount(rows);
    if (count !== null && ['list', 'search'].includes(action)) return `${count} ${action === 'search' ? (count === 1 ? 'match' : 'matches') : (count === 1 ? 'file found' : 'files found')}`;
    const size = finite(rows[0] ?? null, 'bytes', 'size', 'content_bytes');
    const lines = finite(rows[0] ?? null, 'lines_returned', 'line_count', 'lines');
    if (action === 'read' && lines !== null) return `Read ${lines} ${lines === 1 ? 'line' : 'lines'}`;
    if (action === 'read' && size !== null) return `Read ${size} ${size === 1 ? 'byte' : 'bytes'}`;
    if (action === 'write' && rows.some((item) => item.written === true)) return rows.some((item) => item.append === true) ? 'Appended content' : 'Wrote the file';
    const edits = finite(rows[0] ?? null, 'edits_applied'); if (action === 'edit' && edits !== null) return `Applied ${edits} ${edits === 1 ? 'edit' : 'edits'}`;
    if (action === 'delete' && rows.some((item) => item.deleted === true)) return 'File removed';
    if (action === 'move' && rows.some((item) => text(item, 'destination') !== '')) return `Moved to ${short(text(rows[0], 'destination'))}`;
  }
  if (name === 'browser') {
    return describeBrowserResult(action, rows[0] ?? null);
  }
  if (name === 'web_search') {
    const count = observedCount(rows); const reason = text(rows[0] ?? null, 'fallback_reason');
    if (count !== null) return `${count} ${count === 1 ? 'result' : 'results'} returned${reason ? ` from DuckDuckGo. ${reason}` : ''}`;
  }
  if (name === 'skill') {
    const loaded = text(rows[0] ?? null, 'name'); if (action === 'load' && loaded) return `Loaded “${short(loaded)}”`;
    const count = observedCount(rows); if (action === 'list' && count !== null) return `${count} ${count === 1 ? 'skill' : 'skills'} available`;
  }
  if (name === 'subagent') {
    const operation = text(rows[0] ?? null, 'accepted_operation_id', 'operation_id');
    if (action === 'spawn' && operation) return 'Subagent work was admitted';
    const state = statusFact(rows); if (state) return state;
  }
  if (name === 'jobs') {
    const job = rows.find((item) => item.job_id !== undefined) ?? rows[0];
    const state = statusFact(rows);
    if (action === 'list') { const count = observedCount(rows); if (count !== null) return `${count} ${count === 1 ? 'job' : 'jobs'} returned`; }
    if (action === 'cancel') return 'Cancellation request recorded; process termination was not confirmed by this result';
    if (action === 'output') { const count = observedCount(rows); if (count !== null) return `${count} output ${count === 1 ? 'part' : 'parts'} returned`; }
    if (state) return `Job ${state}`;
  }
  if (name === 'context_compact') {
    const phase = text(rows[0] ?? null, 'phase');
    if (phase === 'requested' && action === 'controlled') return 'Request recorded; handoff will be prepared after this turn';
    if (action === 'summarize') { if (phase === 'requested') return 'Summary request recorded for the next provider step'; if (phase === 'already_summarized') return 'Already summarized with nothing new since; no second summary made'; }
  }
  if (name === 'review') {
    if (action === 'show' && text(rows[0] ?? null, 'state') === 'shown') return `Opened a diff of ${Number(rows[0]?.files)} files in What changes`;
    const proposal = text(rows[0] ?? null, 'proposal_id');
    const files = observedCount(rows);
    if (proposal) return `Prepared a proposal for review${files === null ? '' : ` · ${files} ${files === 1 ? 'file' : 'files'}`}`;
  }
  if (name === 'worker_control') {
    const inspection = rows.find((item) => item.state !== undefined && item.requested_operation_id !== undefined);
    const command = rows.find((item) => item.state !== undefined && item.action !== undefined);
    if (inspection) {
      const state = text(inspection, 'state'); const reason = text(inspection, 'reason');
      return `Worker state: ${state || 'not reported'}${inspection.live === true ? ', currently live' : inspection.live === false ? ', not currently live' : ''}${reason ? ` · ${short(reason, 65)}` : ''}`;
    }
    if (command) {
      const result = row(command.result) ?? command; const issued = result?.issued === true; const terminal = result?.terminal_observed === true; if (action === 'detach' && text(result, 'reason') === 'execution_deadline_before_detach') return 'Command reached its time limit and was not moved'; const repeat = ({ already_stopping: 'Worker was already stopping', already_ended: 'Worker had already ended', already_background: 'Command was already in the background', not_found: 'No matching worker or waiting command was found' } as Record<string, string>)[text(result, 'disposition')]; if (repeat && action !== 'steer') return repeat;
      if (action === 'stop') return terminal ? 'Worker stopped; terminal state observed' : issued || result?.local_cancellation_requested === true ? 'Stop requested; terminal state not yet observed' : 'Stop request recorded; issuance is not confirmed';
      const steered = action === 'steer' ? ({ moved: 'Worker reads the instruction now; its command went on in the background', cut: 'Worker turn cut; its next turn starts with the instruction', delivered: 'Worker reads the instruction at its next step' } as Record<string, string>)[text(result, 'disposition')] : undefined;
      if (steered) return steered;
      if (action === 'steer') return result?.request_handed_off === true || row(result?.steer_delivery)?.handed_off === true ? 'Instruction handed to the worker' : result?.steer_delivery ? 'Instruction queued for a safe boundary; delivery not yet confirmed' : 'Instruction request recorded; delivery is not confirmed';
      if (action === 'detach') return detachResultMessage(result?.detach ?? (command.detach_observed === true
        ? { detach_observation: command.detach_observation } : undefined), text(command, 'state'));
      return `${text(command, 'state') ? `Control request ${words(text(command, 'state'))}` : 'Control request recorded'}`;
    }
  }
  if (name === 'worker_recovery') {
    const phase = text(rows[0] ?? null, 'action'); const reply = rows.find((item) => item.reply !== undefined);
    const inspection = rows.find((item) => item.observation_id !== undefined && item.remote_outcome !== undefined);
    if (reply && phase === 'inspect_native' && inspection) return `Native worker inspected; provider outcome ${words(text(inspection, 'remote_outcome'))}`;
    if (reply && phase === 'abandon_native') return `Local recovery released; provider outcome ${words(text(rows.find((item) => item.remote_outcome !== undefined) ?? null, 'remote_outcome') || 'was not reported')}`;
    if (reply && phase === 'retry_native') return 'Native worker retry was admitted; completion is not yet known';
    const state = statusFact(rows); if (state) return state;
  }
  if (name === 'clock') {
    const current = text(rows[0] ?? null, 'local_time', 'time', 'utc_time'); if (current) return `Time observed: ${short(current)}`;
  }
  if (name === 'recent_actions') {
    const count = observedCount(rows); if (count !== null) return `${count} recent ${count === 1 ? 'action' : 'actions'} returned`;
  }
  if (name === 'standing_agent') {
    const id = text(rows[0] ?? null, 'standing_agent_id'); const rev = finite(rows[0] ?? null, 'revision', 'definition_revision');
    if (action === 'save' && rev !== null) return `Saved agent definition at revision ${rev}`;
    if (action === 'get' && id) return `Loaded agent “${short(id)}”`;
    if (action === 'list') { const list = rows.find((item) => Array.isArray(item.standing_agents)); if (list !== undefined) { const count = (list.standing_agents as unknown[]).length; const revision = finite(list, 'revision'); return `${count} ${count === 1 ? 'agent' : 'agents'} listed${revision === null ? '' : ` · revision ${revision}`}`; } const count = observedCount(rows); if (count !== null) return `${count} ${count === 1 ? 'agent' : 'agents'} listed`; }
  }
  if (name === 'provider_models') {
    const count = observedCount(rows); if (count !== null) return `${count} ${count === 1 ? 'model' : 'models'} returned`;
  }
  if (name === 'dag_hold') {
    const answer = text(rows[0] ?? null, 'answer', 'outcome', 'ruling');
    if (answer) return `Received operator ruling: ${short(answer, 70)}`;
  }
  const message = text(rows[0] ?? null, 'message', 'summary');
  if (message) return short(message, 100);
  const count = observedCount(rows);
  if (count !== null) return `${count} ${count === 1 ? 'item' : 'items'} returned`;
  return '';
}
export function describeToolAction(familyName: string, familyArguments: unknown, rawResult?: string, status: 'running' | 'done' | 'error' | 'unobserved' = 'unobserved'): string {
  const { name, rawArguments } = unfoldToolView(familyName, familyArguments);
  if (name === 'ask_user') return describeAskUserAction(rawResult);
  if (name === 'browser') return describeBrowserAction(rawArguments, rawResult);
  if (name === 'dag') { const action = describeJobsSystemAction(rawArguments, rawResult); if (action) return action; }
  const args = row(rawArguments); const request = requestFor(name, args);
  return short(actionFor(name, args, request, rawResult, status), 100);
}
export function describeToolResult(familyName: string, familyArguments: unknown, rawResult: string | undefined, metadata?: unknown): { text: string; running: boolean } {
  const { name, rawArguments } = unfoldToolView(familyName, familyArguments);
  if (rawResult === undefined || rawResult.trim() === '') return { text: 'result details were not returned', running: false };
  if (name === 'ask_user') return { text: describeAskUserResult(rawResult), running: false };
  if (name === 'browser') return { text: describeBrowserResult(browserResultAction(rawArguments, rawResult), browserResultRow(rawResult)), running: false };
  if (name === 'web_fetch') { const fetched = describeWebFetchResult(rawResult); if (fetched) return { text: fetched, running: false }; }
  if (name === 'dag') { const result = describeJobsSystemResult(rawArguments, rawResult); if (result) return { text: result, running: false }; }
  const args = row(rawArguments); const request = requestFor(name, args); const action = text(request, 'action');
  const parsed = row(rawResult); const rows = records(parsed);
  const running = rows.some((item) => ['running', 'in_progress'].includes(text(item, 'job_state', 'status', 'state')));
  if (running) return { text: 'still running', running: true };
  const specific = name === 'mcp' ? describeMcpResult(action, rawArguments, rawResult, metadata) : specificResult(name, action, rows, rawArguments, rawResult);
  if (specific) return { text: specific, running: false };
  if (parsed === null) {
    if (/\bERR-[A-Z0-9-]+\b/.test(rawResult)) return { text: 'returned a technical error code without a readable explanation', running: false };
    return { text: `returned “${short(rawResult, 100)}”`, running: false };
  }
  const state = statusFact(rows);
  if (state) return { text: state, running: false };
  return { text: 'a result was returned, but its details are not available here', running: false };
}

const errorCauses: Record<string, string> = {
  'ERR-TOOL-UNKNOWN': 'that action is not available', 'ERR-TOOL-TIMEOUT': 'the action timed out',
  'ERR-TOOL-DENIED': 'the action was not allowed', 'ERR-TOOL-RUNTIME-UNRESOLVED': 'the requested command runtime is unavailable',
  'ERR-TOOL-HASH-MISMATCH': 'the file changed since it was read', 'ERR-TOOL-PATH': 'the path could not be accessed',
  'ERR-WEB-SEARCH-CREDENTIAL': 'web search credentials are unavailable or were rejected',
  'ERR-WEB-SEARCH-QUOTA': 'Brave search is out of quota or credit. Use the browser to read a search results page instead.',
  'ERR-WEB-SEARCH-RATE-LIMIT': 'web search is temporarily limited; try again shortly', 'ERR-WEB-SEARCH-UNAVAILABLE': 'web search is unavailable',
  'ERR-WEB-SEARCH-PROVIDER': 'the search provider returned an unusable result', 'ERR-WEB-SEARCH-CANCELLED': 'the search was cancelled or timed out',
  'ERR-PROTOCOL-UNQUALIFIED': 'the request fields were invalid', 'ERR-PROTOCOL': 'the request could not be understood',
};
export function describeToolFailure(raw: string | undefined): string {
  if (!raw) return 'Gormlin could not complete the request; no cause was returned';
  const structured = row(raw);
  const code = text(structured, 'code', 'reason_code') || raw.match(/\bERR-[A-Z0-9-]+\b/)?.[0] || '';
  // Without a message, show the outcome and reason instead of raw JSON.
  const cause = text(structured, 'message', 'cause', 'error') || (structured === null ? raw : '');
  const cleaned = cause.replace(/\bERR-[A-Z0-9-]+\s*:?\s*/g, '').trim();
  if (cleaned !== '' && !/^\{?\s*"?code"?\s*:/.test(cleaned)) return short(cleaned, code.startsWith('ERR-WEB-SEARCH-') ? 220 : 120);
  if (structured !== null && code !== '' && !code.startsWith('ERR-')) return short(`${words(text(structured, 'outcome') || 'failed')}: ${words(code)}`, 120);
  if (code) return errorCauses[code] ?? 'Gormlin reported a technical problem; the cause was not available';
  return 'Gormlin could not complete the request; no readable cause was returned';
}
