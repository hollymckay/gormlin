import { failedActionVerb } from './toolActionVerbs';
// A failed call must not wear its success verb: the row says what could not be done.
const fixed: Record<string, string> = {
  web_search: 'Could not search the web', web_fetch: 'Could not fetch a page',
  recent_actions: 'Could not review recent actions', clock: 'Could not check the time', provider_models: 'Could not list provider models',
  computer_use: 'Could not use the computer', harness_screenshot: 'Could not capture the Gormlin window',
};
const fsVerbs: Record<string, string> = { Read: 'read', Edited: 'edit', Listed: 'list', Searched: 'search', Moved: 'move', Deleted: 'delete', Checked: 'check', Opened: 'open', Saved: 'save', Loaded: 'load' };
const refusalCodes = ['ERR-WEB-FETCH-EGRESS', 'ERR-TOOL-DENIED'];

export function failedToolAction(name: string, action: string): string {
  if (fixed[name] !== undefined) return fixed[name];
  if (name === 'fs') {
    const [verb, ...rest] = action.split(' ');
    if (fsVerbs[verb] !== undefined) return `Could not ${fsVerbs[verb]}${rest.length ? ` ${rest.join(' ')}` : ' files'}`;
  }
  return failedActionVerb(name, action) ?? action;
}

/** Refusal is declared by the error code, never guessed from wording.
 * The whole code counts: ERR-WEB-FETCH-EGRESS-CHECK is a check that could not run, not a refusal. */
export function failureWord(failure: string | undefined): 'refused' | 'failed' {
  return failure !== undefined && failure.match(/[\w-]+/g)?.some((word) => refusalCodes.includes(word)) ? 'refused' : 'failed';
}
