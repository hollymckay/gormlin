import { hasActiveConversationWork, runningTurn, type ConversationController } from './conversationControllerState';

/** Whether the composer should offer Stop: a turn is at work by the host's own list of running turns, or a message is
 * on its way into one: being submitted, not yet delivered, or just admitted (`asked`) while the host is being asked
 * for that list. An asked turn leaves `asked` when the host has answered, so none can stay busy on its own. */
export function hasComposerBusy(item: ConversationController | null | undefined, submitting: boolean,
  asked: ReadonlySet<string>): boolean {
  if (!item) return false;
  return submitting || hasActiveConversationWork(item)
    || item.inbox.some((row) => row.state === 'pending' || row.state === 'preparing' || asked.has(row.operation_id ?? ''))
    || item.localOperations.some((operation) => asked.has(operation.operationId ?? ''));
}

/** The turn a Stop press names: the running one, else the one just admitted. Undefined only until the host has given the
 * message's turn an id. */
export function turnToStop(item: ConversationController | null | undefined, asked: ReadonlySet<string>): string | undefined {
  const admitted = [...item?.inbox.filter((row) => row.state === 'preparing' || asked.has(row.operation_id ?? '')).map((row) => row.operation_id) ?? [],
    ...item?.localOperations.map((operation) => operation.operationId ?? '').filter((id) => asked.has(id)) ?? []].filter(Boolean);
  return runningTurn(item) ?? admitted[admitted.length - 1];
}
