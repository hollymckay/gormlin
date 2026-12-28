import { acrossEveryDrop, HostRestarted, type LastingRequests } from './acrossDrops';
import {
  SchemaPalaceDatabaseCreate, SchemaPalaceDatabases, SchemaPalaceMemoryGet, SchemaPalaceMemoryMutate, SchemaPalaceMemoryQuery,
  SchemaPalaceRecent, SchemaPalaceSet,
} from './generated/palace.gen';
import type {
  PalaceArchive, PalaceDatabaseCreate, PalaceDatabaseCreateReceipt, PalaceDatabasesReply, PalaceMemory, PalaceMemoryMutation,
  PalaceMemoryPage, PalaceMemoryReceipt, PalaceRecentReply,
} from './generated/palace.gen';
import { PALACE_MEMORY_MAX_CONTENT_BYTES, PALACE_REQUEST_DEADLINE_MS } from './palaceConstants';
import { palaceGraphRequests, type PalaceGraphClient } from './palaceGraphClient';
import { palaceIndexRequests, type PalaceIndexClient } from './palaceIndexClient';
import { palaceRecallRequests, type PalaceRecallClient } from './palaceRecallClient';
import { palaceCitationRequests, type PalaceCitationClient } from './palaceCitationClient';
import { palaceSimilarityRequests, type PalaceSimilarityClient } from './palaceSimilarityClient';
import { palaceSemanticRequests, type PalaceSemanticClient } from './palaceSemanticClient';
import { palaceBootstrapRequests, type PalaceBootstrapClient } from './palaceBootstrapClient';
import type { PalaceRequest } from './palaceTransport';

export interface PalaceClient extends PalaceBootstrapClient, PalaceSemanticClient, PalaceIndexClient, PalaceGraphClient, PalaceRecallClient, PalaceCitationClient, PalaceSimilarityClient {
  readonly palaceDatabases: () => Promise<PalaceDatabasesReply>;
  readonly palaceDatabaseCreate: (payload: PalaceDatabaseCreate) => Promise<PalaceDatabaseCreateReceipt>;
  readonly palaceRecent: (payload: { readonly database?: string; readonly limit?: number }) => Promise<PalaceRecentReply>;
  readonly palaceSet: (payload: { readonly database?: string; readonly memory: Partial<PalaceMemory> }) => Promise<PalaceMemory>;
  readonly palaceMemoryQuery: (payload: { readonly database: string; readonly text?: string; readonly archive?: PalaceArchive; readonly offset?: number; readonly limit?: number }) => Promise<PalaceMemoryPage>;
  readonly palaceMemoryGet: (payload: { readonly database: string; readonly memory_id: number }) => Promise<PalaceMemory>;
  readonly palaceMemoryMutate: (payload: PalaceMemoryMutation) => Promise<PalaceMemoryReceipt>;
}

const bytes = (value: string): number => new TextEncoder().encode(value).length;

// Pre-flight checks give the operator a specific message (and keep a large
// draft) before the round trip; the host validates every request again.
function validateMutation(payload: PalaceMemoryMutation): void {
  const m = payload.memory;
  if (payload.action === 'save' && bytes(m.content) > PALACE_MEMORY_MAX_CONTENT_BYTES) throw new Error('Memory content exceeds the 8 MiB maximum. Your draft has been kept.');
  if (!payload.command_id || bytes(payload.command_id) > 128 || !payload.database) throw new Error('Invalid Palace memory mutation identity.');
  if (payload.action === 'save' && (m.content.length === 0 || bytes(m.subject) > 1024 || bytes(m.memory_type) > 128)) throw new Error('Invalid Palace memory fields.');
}

function validateDatabaseCreate(payload: PalaceDatabaseCreate): void {
  if (!payload.command_id || bytes(payload.command_id) > 128 || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(payload.name) || bytes(payload.description) > 256) throw new Error('Invalid Palace database name, description, or command identity.');
  if (/^(con|prn|aux|nul|com[1-9]|lpt[1-9])$/i.test(payload.name)) throw new Error('That database name is reserved on Windows.');
}

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here.
// The ones a settings page saves with go on over a dropped connection.
export function palaceRequests(request: PalaceRequest, { setting, once }: LastingRequests): PalaceClient {
  const query = (schema: string, payload: Record<string, unknown>) => request('query', schema, payload, [schema], PALACE_REQUEST_DEADLINE_MS);
  const command = (schema: string, payload: Record<string, unknown>) => request('command', schema, payload, [schema], PALACE_REQUEST_DEADLINE_MS);
  const save = (send: PalaceRequest, schema: string, payload: Record<string, unknown>) => send('command', schema, payload, [schema], PALACE_REQUEST_DEADLINE_MS);
  // After a restart nobody knows whether a new memory was saved: it is looked for among the newest before anyone saves it again.
  const newest = async ({ database, memory }: PalaceMemoryMutation): Promise<PalaceMemory | undefined> => {
    const page = await acrossEveryDrop(() => query(SchemaPalaceMemoryQuery, { database, text: '', archive: 'all', offset: 0, limit: 50 })) as PalaceMemoryPage;
    for (const item of page.memories) {
      if (item.subject !== memory.subject || item.memory_type !== memory.memory_type) continue;
      const found = await acrossEveryDrop(() => query(SchemaPalaceMemoryGet, { database, memory_id: item.id })) as PalaceMemory;
      if (found.content === memory.content) return found;
    }
    return undefined;
  };
  return {
    ...palaceBootstrapRequests(request), ...palaceGraphRequests(request), ...palaceSemanticRequests(request), ...palaceIndexRequests(request), ...palaceRecallRequests(request), ...palaceCitationRequests(request), ...palaceSimilarityRequests(request),
    async palaceDatabases() { return (await query(SchemaPalaceDatabases, {})) as PalaceDatabasesReply; },
    async palaceDatabaseCreate(payload) { validateDatabaseCreate(payload); return (await save(once, SchemaPalaceDatabaseCreate, { ...payload })) as PalaceDatabaseCreateReceipt; },
    async palaceRecent(payload) { return (await query(SchemaPalaceRecent, { database: payload.database ?? '', limit: Math.max(1, Math.min(100, payload.limit ?? 50)) })) as PalaceRecentReply; },
    async palaceSet(payload) { return (await command(SchemaPalaceSet, { database: payload.database ?? '', memory: payload.memory })) as PalaceMemory; },
    async palaceMemoryQuery(payload) {
      const body = { database: payload.database, text: payload.text ?? '', archive: payload.archive ?? 'active', offset: payload.offset ?? 0, limit: payload.limit ?? 50 };
      return (await query(SchemaPalaceMemoryQuery, body)) as PalaceMemoryPage;
    },
    async palaceMemoryGet(payload) { return (await setting('query', SchemaPalaceMemoryGet, { ...payload }, [SchemaPalaceMemoryGet], PALACE_REQUEST_DEADLINE_MS)) as PalaceMemory; },
    async palaceMemoryMutate(payload) {
      validateMutation(payload);
      try {
        const receipt = (await save(payload.action === 'save' && payload.memory.id ? setting : once, SchemaPalaceMemoryMutate, { ...payload })) as PalaceMemoryReceipt;
        // An answer given a second time comes without the text (internal/bridge/command_once.go).
        return payload.action === 'save' && !receipt.memory.content ? { ...receipt, memory: { ...receipt.memory, content: payload.memory.content } } : receipt;
      } catch (cause) {
        if (!(cause instanceof HostRestarted) || payload.action !== 'save') throw cause;
        const memory = await newest(payload);
        if (!memory) throw cause;
        return { command_id: payload.command_id, database: payload.database, action: 'save', memory, saved_at: memory.updated_at } as PalaceMemoryReceipt;
      }
    },
  };
}
