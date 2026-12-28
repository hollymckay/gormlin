import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { unanswered } from '../bridge/acrossDrops';
import { createPushedReadController } from '../bridge/stateTopic';
import type { StandingAgentDefinition } from '../bridge/configClient';
import { AGENTS_DATABASE, PRIME_ID, commandId, writeAgentDefFields } from '../admin/agentEntries';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { setupCause } from './setupDiagnostics';
import { causeWords } from './onboardingCauseWords';

/**
 * The primary agent's display name and the default thinking level on the starting-model step.
 *
 * Both are read when the step opens and written on Continue through the writes Admin already makes:
 * the name is the `name` line of the primary agent's agent_def entry (Admin › Standing agents), and the
 * level is General's default thinking level, which every agent that sets none of its own inherits
 * (Admin › General). Only a changed value is written. A failed read hides the two fields and never
 * blocks the starting model; a failed write keeps the person on the step with the cause and Retry.
 */
interface Base { readonly agent: StandingAgentDefinition; readonly level: string }
export interface PrimaryAgentFields {
  readonly loaded: boolean;
  readonly name: string;
  readonly level: string;
  /** The level the primary agent sets for itself, which wins over the default; absent when it sets none. */
  readonly ownLevel?: string;
  readonly saving: boolean;
  readonly error: string;
  readonly setName: (value: string) => void;
  readonly setLevel: (value: string) => void;
  readonly read: () => void;
  /** Writes what changed. True when nothing needed writing or every write was confirmed. */
  readonly save: () => Promise<boolean>;
}

export function usePrimaryAgentFields(client: HostClient, active: boolean): PrimaryAgentFields {
  const [base, setBase] = useState<Base | null>(null);
  const [name, setName] = useState('');
  const [level, setLevel] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const current = useRef<Base | null>(null);
  const alive = useRef(true);
  const reporter = useRef<ReturnType<typeof createUIEventReporter>>();
  useEffect(() => {
    alive.current = true; reporter.current = createUIEventReporter((event) => client.uiEvent(event));
    return () => { alive.current = false; reporter.current?.dispose(); reporter.current = undefined; };
  }, [client]);
  const adopt = (next: Base | null) => { current.current = next; setBase(next); };
  // Typed edits that are not saved: a read that comes late, as after a dropped connection, must not write over them.
  const guard = useRef({ dirty: false, saving: false });
  guard.current = { dirty: base !== null && (name !== base.agent.display_name || level !== base.level), saving };
  const read = useCallback(async () => {
    try {
      const config = await client.readConfig(); if (!alive.current) return;
      const agent = config.standing_agents.find((row) => row.standing_agent_id === PRIME_ID);
      if (!agent) throw { code: 'primary_agent_unlisted' };
      adopt({ agent, level: config.general.thinking_level }); setError('');
      if (!guard.current.dirty) { setName(agent.display_name); setLevel(config.general.thinking_level); }
      reporter.current?.report({ level: 'debug', event: 'onboarding.primary_agent_read', surface: 'onboarding',
        fields: { standing_agent_id: PRIME_ID, config_revision: config.revision, own_level: Boolean(agent.effort || agent.thinkingLevel) } });
    } catch (cause) {
      if (!alive.current) return;
      const code = setupCause(cause); adopt(null); setError(`The primary agent could not be read: ${causeWords(code)}.`);
      reporter.current?.report({ level: 'warn', event: 'onboarding.primary_agent_read_failed', surface: 'onboarding', cause: code,
        fields: { standing_agent_id: PRIME_ID, effect: 'name and thinking level hidden; the starting model still saves' } });
    }
  }, [client]);
  useEffect(() => { if (active) void read(); }, [active, read]);
  // The agent name or default thinking level changed elsewhere: follow it while both fields are clean. Typed edits or a running save are kept (logged).
  useEffect(() => active ? createPushedReadController(client, 'config', async () => {
    if (guard.current.dirty || guard.current.saving) {
      reporter.current?.report({ level: 'info', event: 'onboarding.primary_agent_push_read_skipped', surface: 'onboarding', fields: { standing_agent_id: PRIME_ID, cause: guard.current.saving ? 'busy' : 'unsaved_edits' } });
      return;
    }
    await read();
  }, { initialRead: false, minGapMs: 1000 }).dispose : undefined, [active, client, read]);

  const save = useCallback(async (): Promise<boolean> => {
    const start = current.current; if (!start) return true;
    const nextName = name.trim();
    const nameChanged = nextName !== start.agent.display_name; const levelChanged = level !== start.level;
    if (!nameChanged && !levelChanged) return true;
    if (!nextName) { setError('The primary agent needs a name.'); return false; }
    setSaving(true); setError('');
    let step = nameChanged ? 'name' : 'thinking_level';
    try {
      if (nameChanged) {
        const def = await client.palaceMemoryGet({ database: AGENTS_DATABASE, memory_id: start.agent.agent_def_entry });
        if (def.subject !== PRIME_ID) throw { code: 'primary_agent_definition_mismatch' };
        const content = writeAgentDefFields(def.content, { name: nextName, enabled: start.agent.enabled, standing: start.agent.standing,
          entries: { soul: start.agent.soul_entry ?? null, role: start.agent.role_entry ?? null, agent_instructions: start.agent.agent_instructions_entry ?? null } });
        await client.palaceMemoryMutate({ command_id: commandId('agent-def'), database: AGENTS_DATABASE, action: 'save',
          memory: { ...def, content } });
        // A retry after a later failure must not write the name again.
        if (alive.current) setName(nextName);
        adopt({ ...start, agent: { ...start.agent, display_name: nextName } });
      }
      step = 'thinking_level';
      if (levelChanged) {
        const receipt = await client.applyConfig({ patch: { general: { thinking_level: level } } });
        if (receipt.outcome !== 'applied') throw { code: receipt.error_code ?? receipt.outcome };
      }
      reporter.current?.report({ level: 'info', event: 'onboarding.primary_agent_saved', surface: 'onboarding',
        fields: { standing_agent_id: PRIME_ID, name_changed: nameChanged, thinking_level_changed: levelChanged, thinking_level: levelChanged ? level : null } });
      await read();
      return true;
    } catch (cause) {
      const code = setupCause(cause);
      if (alive.current) setError(`The primary agent's ${step === 'name' ? 'name' : 'thinking level'} ${unanswered(cause) ? 'could not be confirmed as saved' : 'was not saved'}: ${causeWords(code)}.`);
      reporter.current?.report({ level: 'warn', event: 'onboarding.primary_agent_save_failed', surface: 'onboarding', cause: code,
        fields: { standing_agent_id: PRIME_ID, step, effect: 'stays on the step; nothing retried on its own' } });
      return false;
    } finally { if (alive.current) setSaving(false); }
  }, [client, level, name, read]);

  const own = base?.agent.effort || base?.agent.thinkingLevel;
  return { loaded: base !== null, name, level, ...(own ? { ownLevel: own } : {}), saving, error, setName, setLevel, read: () => void read(), save };
}
