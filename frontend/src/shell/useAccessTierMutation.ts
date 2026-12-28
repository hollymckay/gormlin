import { failureSentence } from './failureSentence';
import { trackAccessSave } from './accessSave';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { PermissionTier, ResolvedPermissionTier } from '../bridge/permissionTierProjection';

export interface AccessTierMutation {
  readonly busy: boolean;
  readonly error: string | null;
  readonly apply: (tier: PermissionTier | null, current: ResolvedPermissionTier | null) => void;
}

/** Writes one conversation tier through the same config authority Admin uses. */
export function useAccessTierMutation(client: HostClient, conversationId: string, announce: (priority: 'assertive' | 'polite', message: string) => void): AccessTierMutation {
  const [state, setState] = useState({ conversationId, busy: false, error: null as string | null });
  const epoch = useRef(0);
  useEffect(() => { epoch.current += 1; setState({ conversationId, busy: false, error: null }); }, [conversationId]);

  const apply = useCallback((tier: PermissionTier | null, current: ResolvedPermissionTier | null) => {
    const id = conversationId;
    const startedAt = epoch.current;
    if (!id || current === null) return;
    const commandId = crypto.randomUUID();
    setState({ conversationId: id, busy: true, error: null });
    // The host remembers the tier a conversation leaves for Plan, whichever path changed it.
    const save = client.applyConfig({ command_id: commandId,
      patch: { conversation_permission_tier: { conversation_id: id, ...(tier === null ? {} : { tier }) } } })
      .then((receipt) => {
        if (receipt.outcome !== 'applied') {
          throw Object.assign(new Error(receipt.message || 'Gormlin could not save the new access tier.'),
            { code: receipt.error_code ?? 'config_not_applied' });
        }
        return receipt;
      });
    trackAccessSave(id, save);
    void save
      .then((receipt) => {
        if (epoch.current === startedAt) announce('polite', `Access: ${tier === null ? 'Default' : tier === 'full' ? 'Full access' : tier === 'project' ? 'Project' : 'Plan'}`);
        void client.uiEvent({ level: 'info', event: 'composer.access_tier.set', surface: 'chat',
          operation_id: receipt.command_id, conversation_id: id, cause: 'composer_access_picker',
          fields: { decision: 'applied', from: current.tier, to: tier ?? 'default', config_revision: receipt.resulting_revision ?? receipt.observed_revision } }).catch(() => undefined);
      })
      .catch((cause: unknown) => {
        const detail = cause instanceof Error ? failureSentence(cause.message) : '';
        const causeCode = cause !== null && typeof cause === 'object' && 'code' in cause && typeof cause.code === 'string'
          ? cause.code : 'config_write_failed';
        const message = `Could not change access. The current tier is still ${current.tier === 'full' ? 'Full access' : current.tier === 'project' ? 'Project' : 'Plan'}.${detail ? ` ${detail}` : ''}`;
        if (epoch.current === startedAt) setState({ conversationId: id, busy: true, error: message });
        void client.uiEvent({ level: 'warn', event: 'composer.access_tier.set_failed', surface: 'chat',
          operation_id: commandId, conversation_id: id, cause: causeCode,
          fields: { decision: 'failed', from: current.tier, to: tier ?? 'default', config_revision: current.config_revision } }).catch(() => undefined);
      })
      .finally(() => { if (epoch.current === startedAt) setState((value) => ({ ...value, busy: false })); });
  }, [announce, client, conversationId]);

  return { busy: state.conversationId === conversationId && state.busy,
    error: state.conversationId === conversationId ? state.error : null, apply };
}
