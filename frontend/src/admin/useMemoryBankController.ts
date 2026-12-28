import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { HostRestarted } from '../bridge/acrossDrops';
import type { PalaceArchive as PalaceMemoryArchive, PalaceMemory, PalaceMemoryMutation, PalaceMemoryPage } from '../bridge/generated/palace.gen';

export type MemoryBankDraft = PalaceMemory;
export interface MemoryBankController {
  readonly databases: readonly { name: string; description: string; created_at: string }[]; readonly database: string; readonly setDatabase: (value: string) => void;
  readonly refreshDatabases: (preferred?: string) => Promise<boolean>;
  readonly archive: PalaceMemoryArchive; readonly setArchive: (value: PalaceMemoryArchive) => void; readonly textFilter: string; readonly setTextFilter: (value: string) => void;
  readonly appliedText: string; readonly page: PalaceMemoryPage | null; readonly selectedID: number | null; readonly draft: MemoryBankDraft; readonly keywordText: string; readonly tagText: string;
  readonly loading: boolean; readonly databaseLoading: boolean; readonly reading: boolean; readonly refreshError: string | null; readonly readError: string | null; readonly saveError: string | null; readonly savedStatus: string | null; readonly mutationBusy: boolean; readonly pendingMutation: PalaceMemoryMutation | null; readonly editorFocusToken: number; readonly dirty: boolean;
  readonly loadPage: (database: string, offset?: number) => Promise<void>; readonly selectMemory: (id: number) => Promise<void>; readonly startNew: () => void; readonly discardDraft: () => void; readonly save: () => void; readonly remove: () => void; readonly retry: () => void; readonly reload: () => void; readonly find: () => void;
  readonly setDraftField: <K extends keyof MemoryBankDraft>(key: K, value: MemoryBankDraft[K]) => void; readonly setKeywordText: (value: string) => void; readonly setTagText: (value: string) => void; readonly targetBusy: boolean; readonly crossTargetBusy: boolean; readonly canPrevious: boolean; readonly canNext: boolean;
}

const blank = (): MemoryBankDraft => ({ id: 0, created_at: '', updated_at: '', memory_type: 'note', subject: '', content: '', keywords: [], tags: [], foundational: false, archived: false });
const message = (cause: unknown, fallback: string): string => { if (cause instanceof Error) return cause.message; if (typeof cause === 'object' && cause !== null && 'message' in cause && typeof cause.message === 'string') return cause.message; return fallback; };
const errorCode = (cause: unknown): string => typeof cause === 'object' && cause !== null && 'code' in cause && typeof cause.code === 'string' ? cause.code : '';
const commandID = (): string => { const id = globalThis.crypto?.randomUUID?.(); if (!id) throw new Error('Secure command IDs are unavailable.'); return id; };
const listText = (value: string): readonly string[] => value.split(/\r?\n/).map((item) => item.trim()).filter(Boolean);
const sameList = (a: readonly string[] = [], b: readonly string[] = []): boolean => a.length === b.length && a.every((value, index) => value === b[index]);
const sameMemory = (a: PalaceMemory, b: PalaceMemory): boolean => a.id === b.id && a.created_at === b.created_at && a.updated_at === b.updated_at && a.memory_type === b.memory_type && a.subject === b.subject && a.content === b.content && a.foundational === b.foundational && a.archived === b.archived && sameList(a.keywords, b.keywords) && sameList(a.tags, b.tags);
const requestMemory = (memory: PalaceMemory): PalaceMemory => { const { written_by: _writtenBy, ...input } = memory; return input; };
export const displayMemoryWriter = (value: PalaceMemory['written_by']): string => value?.label || 'writer not recorded';
export const displayMemoryDate = (value: string): string => { const date = new Date(value); return Number.isNaN(date.getTime()) ? value : date.toLocaleString(); };

export function useMemoryBankController(client: HostClient | null, enabled = true): MemoryBankController {
  const [databases, setDatabases] = useState<readonly { name: string; description: string; created_at: string }[]>([]); const [database, setDatabase] = useState('');
  const [archive, setArchive] = useState<PalaceMemoryArchive>('active'); const [textFilter, setTextFilter] = useState(''); const [appliedText, setAppliedText] = useState(''); const [page, setPage] = useState<PalaceMemoryPage | null>(null); const [selectedID, setSelectedID] = useState<number | null>(null); const [draft, setDraft] = useState<MemoryBankDraft>(blank); const [keywordText, setKeywordText] = useState(''); const [tagText, setTagText] = useState('');
  const [loading, setLoading] = useState(false); const [databaseLoading, setDatabaseLoading] = useState(client !== null && enabled); const [reading, setReading] = useState(false); const [refreshError, setRefreshError] = useState<string | null>(null); const [readError, setReadError] = useState<string | null>(null); const [saveError, setSaveError] = useState<string | null>(null); const [savedStatus, setSavedStatus] = useState<string | null>(null); const [mutationBusy, setMutationBusy] = useState(false); const [pendingMutation, setPendingMutation] = useState<PalaceMemoryMutation | null>(null); const [editorFocusToken, setEditorFocusToken] = useState(0);
  const pageGeneration = useRef(0); const readGeneration = useRef(0); const databaseGeneration = useRef(0); const mounted = useRef(true); const pendingRef = useRef<PalaceMemoryMutation | null>(null); const lastDatabase = useRef<string | null>(null); const savedDraftRef = useRef<MemoryBankDraft>(blank());
  const setPending = (value: PalaceMemoryMutation | null) => { pendingRef.current = value; setPendingMutation(value); };
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; pageGeneration.current += 1; readGeneration.current += 1; databaseGeneration.current += 1; }; }, []);
  const loadPage = useCallback(async (targetDatabase: string, offset = 0) => { if (!client || !enabled || !targetDatabase) return; const generation = ++pageGeneration.current; setLoading(true); setRefreshError(null); try { const next = await client.palaceMemoryQuery({ database: targetDatabase, text: appliedText, archive, offset, limit: 50 }); if (!mounted.current || generation !== pageGeneration.current || next.database !== targetDatabase) return; setPage(next); } catch (cause) { if (mounted.current && generation === pageGeneration.current) setRefreshError(message(cause, 'Memory search could not be refreshed.')); } finally { if (mounted.current && generation === pageGeneration.current) setLoading(false); } }, [archive, appliedText, client, enabled]);
  const refreshDatabases = useCallback(async (preferred?: string): Promise<boolean> => {
    if (!client || !enabled) return false;
    const generation = ++databaseGeneration.current; setDatabaseLoading(true); setRefreshError(null);
    try {
      const reply = await client.palaceDatabases();
      if (!mounted.current || generation !== databaseGeneration.current) return false;
      setDatabases(reply.databases);
      if (preferred && !reply.databases.some((item) => item.name === preferred)) {
        setRefreshError(`The saved database ${preferred} was absent from the refreshed Palace catalog.`);
        return false;
      }
      setDatabase((current) => preferred || (reply.databases.some((item) => item.name === current) ? current : reply.default_database || reply.databases[0]?.name || ''));
      return true;
    } catch (cause) {
      if (mounted.current && generation === databaseGeneration.current) setRefreshError(message(cause, 'Palace databases could not be read.'));
      return false;
    } finally { if (mounted.current && generation === databaseGeneration.current) setDatabaseLoading(false); }
  }, [client, enabled]);
  useEffect(() => { if (enabled) void refreshDatabases(); }, [enabled, refreshDatabases]);
  // The first database to be known clears nothing: what was typed before it was known is a draft for it.
  useEffect(() => { if (!enabled) return; const changed = !!lastDatabase.current && lastDatabase.current !== database; lastDatabase.current = database; if (changed) { readGeneration.current += 1; pageGeneration.current += 1; savedDraftRef.current = blank(); setPage(null); setSelectedID(null); setDraft(blank()); setKeywordText(''); setTagText(''); setReadError(null); setSaveError(null); setSavedStatus(null); } if (database) void loadPage(database, 0); }, [database, enabled]);
  useEffect(() => { if (enabled) { setPage(null); if (database) void loadPage(database, 0); } }, [archive, appliedText, enabled]);
  const dirty = !sameMemory(draft, savedDraftRef.current) || keywordText !== (savedDraftRef.current.keywords ?? []).join('\n') || tagText !== (savedDraftRef.current.tags ?? []).join('\n');
  const dirtyRef = useRef(dirty); dirtyRef.current = dirty;
  const readMemory = useCallback(async (id: number, discard = false) => { if (!client || !database) return; if (dirtyRef.current && !discard) { setReadError('Save or discard your draft before opening another memory.'); return; } const generation = ++readGeneration.current; setReadError(null); setSavedStatus(null); setReading(true); try { const value = await client.palaceMemoryGet({ database, memory_id: id }); if (!mounted.current || generation !== readGeneration.current || value.id !== id) return; savedDraftRef.current = value; setSelectedID(id); setDraft(value); setKeywordText((value.keywords ?? []).join('\n')); setTagText((value.tags ?? []).join('\n')); setEditorFocusToken((token) => token + 1); } catch (cause) { if (mounted.current && generation === readGeneration.current) setReadError(message(cause, 'Memory could not be opened.')); } finally { if (mounted.current && generation === readGeneration.current) setReading(false); } }, [client, database]);
  const selectMemory = useCallback((id: number) => readMemory(id), [readMemory]);
  const discardDraft = () => { if (pendingRef.current) return; const saved = savedDraftRef.current; setDraft(saved); setKeywordText((saved.keywords ?? []).join('\n')); setTagText((saved.tags ?? []).join('\n')); setReadError(null); setSaveError(null); setSavedStatus(null); };
  const changeDatabase = (value: string) => { if (!dirtyRef.current && !pendingRef.current) setDatabase(value); };
  const startNew = () => { if (dirtyRef.current) { setReadError('Save or discard your draft before starting a new memory.'); return; } readGeneration.current += 1; savedDraftRef.current = blank(); setSelectedID(null); setDraft(blank()); setKeywordText(''); setTagText(''); setReadError(null); setSaveError(null); setSavedStatus(null); setPending(null); setEditorFocusToken((token) => token + 1); };
  const mutate = useCallback(async (payload: PalaceMemoryMutation) => { if (!client) return; setPending(payload); setMutationBusy(true); setSaveError(null); setSavedStatus(null); try { const receipt = await client.palaceMemoryMutate(payload); if (!mounted.current) return; const next = receipt.action === 'delete' ? blank() : receipt.memory; savedDraftRef.current = next; setPending(null); setSavedStatus(`${receipt.action === 'delete' ? 'Deleted' : 'Saved'} successfully at ${displayMemoryDate(receipt.saved_at)}.`); setDraft(next); setKeywordText(receipt.action === 'delete' ? '' : (receipt.memory.keywords ?? []).join('\n')); setTagText(receipt.action === 'delete' ? '' : (receipt.memory.tags ?? []).join('\n')); setSelectedID(receipt.action === 'delete' ? null : receipt.memory.id); void loadPage(database, page?.offset ?? 0); } catch (cause) { if (mounted.current) { if (cause instanceof HostRestarted || errorCode(cause).startsWith('ERR-') || (cause instanceof Error && cause.message.startsWith('Invalid Palace memory'))) setPending(null); setSaveError(message(cause, 'Memory mutation outcome is uncertain. Retry with the same command.')); } } finally { if (mounted.current) setMutationBusy(false); } }, [client, database, loadPage, page?.offset]);
  const save = () => { if (pendingRef.current) { setSaveError('A prior command has no confirmed outcome. Retry it or start a new memory explicitly.'); return; } if (!database || !draft.content.trim()) { setSaveError('Choose a database and enter non-empty memory content.'); return; } void mutate({ command_id: commandID(), database, action: 'save', memory: requestMemory({ ...draft, keywords: keywordText === (draft.keywords ?? []).join('\n') ? draft.keywords : listText(keywordText), tags: tagText === (draft.tags ?? []).join('\n') ? draft.tags : listText(tagText) }) }); };
  const remove = () => { if (!draft.id || !window.confirm('Delete this memory permanently?')) return; void mutate({ command_id: commandID(), database, action: 'delete', memory: requestMemory(draft) }); };
  const retry = () => { if (pendingRef.current) void mutate(pendingRef.current); }; const reload = () => { if (selectedID !== null) { setPending(null); setSaveError(null); void readMemory(selectedID, true); } }; const find = () => { if (appliedText === textFilter) void loadPage(database, 0); else setAppliedText(textFilter); };
  const targetBusy = mutationBusy || reading || databaseLoading; const crossTargetBusy = targetBusy || pendingMutation !== null;
  const setDraftField = <K extends keyof MemoryBankDraft>(key: K, value: MemoryBankDraft[K]) => { setSavedStatus(null); setDraft((current) => ({ ...current, [key]: value })); };
  const changeKeywordText = (value: string) => { setSavedStatus(null); setKeywordText(value); }; const changeTagText = (value: string) => { setSavedStatus(null); setTagText(value); };
  const canPrevious = !!page && page.offset > 0; const canNext = !!page && page.offset + page.memories.length < page.total;

  return { databases, database, setDatabase: changeDatabase, refreshDatabases, archive, setArchive, textFilter, setTextFilter, appliedText, page, selectedID, draft, keywordText, tagText, loading, databaseLoading, reading, refreshError, readError, saveError, savedStatus, mutationBusy, pendingMutation, editorFocusToken, dirty, loadPage, selectMemory, startNew, discardDraft, save, remove, retry, reload, find, setDraftField, setKeywordText: changeKeywordText, setTagText: changeTagText, targetBusy, crossTargetBusy, canPrevious, canNext };
}
