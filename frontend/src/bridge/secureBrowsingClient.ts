import type { LastingRequests } from './acrossDrops';
import { SchemaSecureBrowsing } from './generated/secureBrowsing.gen';
import type { Reply, Request, Settings } from './generated/secureBrowsing.gen';

export type { ReachRule, Registration, SessionState, SessionView } from './generated/secureBrowsing.gen';
export type SecureBrowsingView = Reply;
export type SecureBrowsingSettings = Settings;

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here.
export function secureBrowsingRequests({ setting, once }: LastingRequests) {
  const call = async (kind: 'query' | 'command', payload: Request, deadlineMs?: number): Promise<SecureBrowsingView> =>
    (await (kind === 'query' || payload.action === 'save' ? setting : once)(kind, SchemaSecureBrowsing, { ...payload }, [SchemaSecureBrowsing], deadlineMs)) as SecureBrowsingView;
  const command = (action: Request['action'], settings?: Settings, deadlineMs?: number) =>
    call('command', { action, command_id: crypto.randomUUID(), ...(settings ? { settings } : {}) }, deadlineMs);
  return {
    secureBrowsingRead: (): Promise<SecureBrowsingView> => call('query', { action: 'read' }),
    /** Saves the settings; the host refuses invalid ones with the exact cause. */
    secureBrowsingSave: (settings: Settings): Promise<SecureBrowsingView> => command('save', settings),
    /** Starts a sign-in in a secure tab; discovery and the tab open run first, so it may take a few seconds. */
    secureBrowsingSignIn: (): Promise<SecureBrowsingView> => command('sign_in', undefined, 60_000),
    secureBrowsingCancelSignIn: (): Promise<SecureBrowsingView> => command('cancel_sign_in'),
    secureBrowsingSignOut: (): Promise<SecureBrowsingView> => command('sign_out'),
  };
}
