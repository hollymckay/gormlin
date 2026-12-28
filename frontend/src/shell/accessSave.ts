// The access choice each conversation is saving now. A send made after the choice waits for it (useConversationInbox).
const saves = new Map<string, Promise<unknown>>();

export function trackAccessSave(conversationId: string, save: Promise<unknown>): void {
  saves.set(conversationId, save);
  const settled = () => { if (saves.get(conversationId) === save) saves.delete(conversationId); };
  save.then(settled, settled);
}

export const accessSave = (conversationId: string): Promise<unknown> | undefined => saves.get(conversationId);
