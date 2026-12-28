import type { LastingRequests } from './acrossDrops';
import { SchemaStorage } from './generated/storage.gen';
import type { StorageAction, StorageReply, StorageSettings } from './generated/storage.gen';

export type { StorageReply, StorageSettings };

// Replies come from Gormlin's own host and are typed by the generated wire layer (go run ./tools/wiregen).
export function storageRequests({ setting, once }: LastingRequests) {
  const call = async (kind: 'query' | 'command', action: StorageAction, extra: Record<string, unknown> = {}, deadlineMs?: number): Promise<StorageReply> =>
    (await (action === 'sweep' ? once : setting)(kind, SchemaStorage, { action, ...extra }, [SchemaStorage], deadlineMs)) as StorageReply;
  return {
    storageRead: (): Promise<StorageReply> => call('query', 'read'),
    /** Replaces the settings; the last save wins. Refused fields come back as problems, with nothing stored. */
    storageSave: (settings: StorageSettings): Promise<StorageReply> => call('command', 'save', { command_id: crypto.randomUUID(), settings }),
    /** Measures the areas; walking many files can take a few seconds. */
    storageSizes: (): Promise<StorageReply> => call('query', 'sizes', {}, 120_000),
    /** Runs one cleanup pass now and waits for its result; compressing can take minutes. */
    storageSweepNow: (): Promise<StorageReply> => call('command', 'sweep', { command_id: crypto.randomUUID() }, 30 * 60_000),
  };
}