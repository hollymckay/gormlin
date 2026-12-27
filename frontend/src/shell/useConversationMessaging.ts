import type { MutableRefObject } from 'react';
import type { Accepted, HostClient, HostReady } from '../bridge/client';
import type { ConversationJournal } from './useConversationJournal';
import { useConversationOperations } from './useConversationOperations';
import { useConversationInbox } from './useConversationInbox';
import { useComposerSendHold } from './useComposerSendHold';
import type { TurnQuestions } from './useGlobalWorkObservation';

export function useConversationMessaging(client: HostClient, journal: ConversationJournal,
  activeID: MutableRefObject<string | null>, ready: HostReady | null, turns: TurnQuestions,
  announce?: (level: 'polite' | 'assertive', text: string, clearIfCurrent?: string) => void,
  onTerminal?: (envelope: Record<string, unknown>) => void,
  onAcceptedInput?: (envelope: Accepted) => void) {
  const operations = useConversationOperations(client, journal, activeID, ready, turns, announce, onTerminal, onAcceptedInput);
  const composerSettings = useComposerSendHold(client, ready, activeID.current);
  const inbox = useConversationInbox(client, journal, activeID, turns, announce, composerSettings.sendHoldMS);
  return { operations, inbox, permissionTier: composerSettings.permissionTier,
    defaultPermissionTier: composerSettings.defaultPermissionTier };
}
