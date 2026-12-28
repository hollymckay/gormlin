import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { unanswered } from '../bridge/acrossDrops';
import { createPushedReadController } from '../bridge/stateTopic';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { setupCause } from './setupDiagnostics';
import { causeWords } from './onboardingCauseWords';
import { normalizePersonName, personNameProblem } from './personName';

/**
 * What the person asks their agents to call them, on the primary-agent step. It is General's person_name, the one
 * stored value Admin › General edits too: read when the step opens and written on Continue only when it changed.
 * The name is personal data, so the step's diagnostics say only whether it is set and how long it is.
 */
export interface PersonNameField {
  readonly loaded: boolean;
  readonly value: string;
  /** Why the value cannot be saved, or '' when it can (personName.ts). */
  readonly problem: string;
  /** The database setup routed the about role to, or '' when it routed none (General's about_database). */
  readonly aboutDatabase: string;
  readonly saving: boolean;
  readonly error: string;
  readonly setValue: (value: string) => void;
  readonly read: () => void;
  /** Writes a changed, valid name. True when nothing needed writing or the write was confirmed. */
  readonly save: () => Promise<boolean>;
}

const facts = (name: string) => ({ person_name_set: name !== '', person_name_chars: [...name].length });

export function usePersonName(client: HostClient, active: boolean): PersonNameField {
  const [saved, setSaved] = useState<string | null>(null);
  const [value, setValue] = useState('');
  const [aboutDatabase, setAboutDatabase] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const alive = useRef(true);
  const reporter = useRef<ReturnType<typeof createUIEventReporter>>();
  useEffect(() => {
    alive.current = true; reporter.current = createUIEventReporter((event) => client.uiEvent(event));
    return () => { alive.current = false; reporter.current?.dispose(); reporter.current = undefined; };
  }, [client]);
  // Typed text that is not saved: a read that comes late, as after a dropped connection, must not write over it.
  const guard = useRef({ dirty: false, saving: false });
  guard.current = { dirty: saved !== null && value !== saved, saving };
  const read = useCallback(async () => {
    try {
      const config = await client.readConfig(); if (!alive.current) return;
      const name = config.general.person_name ?? '';
      setSaved(name); if (!guard.current.dirty) setValue(name); setAboutDatabase(config.general.about_database ?? ''); setError('');
      reporter.current?.report({ level: 'debug', event: 'onboarding.person_name_read', surface: 'onboarding', fields: { config_revision: config.revision, ...facts(name) } });
    } catch (cause) {
      if (!alive.current) return;
      const code = setupCause(cause); setSaved(null); setError(`What to call you could not be read: ${causeWords(code)}.`);
      reporter.current?.report({ level: 'warn', event: 'onboarding.person_name_read_failed', surface: 'onboarding', cause: code,
        fields: { effect: 'the name field is hidden; the starting model still saves' } });
    }
  }, [client]);
  useEffect(() => { if (active) void read(); }, [active, read]);
  // Admin > General or another surface changed the name: follow it while the field is clean. Typed text or a running save is kept (logged).
  useEffect(() => active ? createPushedReadController(client, 'config', async () => {
    if (guard.current.dirty || guard.current.saving) {
      reporter.current?.report({ level: 'info', event: 'onboarding.person_name_push_read_skipped', surface: 'onboarding', fields: { cause: guard.current.saving ? 'busy' : 'unsaved_edits' } });
      return;
    }
    await read();
  }, { initialRead: false, minGapMs: 1000 }).dispose : undefined, [active, client, read]);

  const save = useCallback(async (): Promise<boolean> => {
    if (saved === null) return true;
    const name = normalizePersonName(value);
    if (name === saved) return true;
    if (personNameProblem(name) !== '') return false;
    setSaving(true); setError('');
    try {
      const receipt = await client.applyConfig({ patch: { general: { person_name: name } } });
      if (receipt.outcome !== 'applied') throw { code: receipt.error_code ?? receipt.outcome };
      reporter.current?.report({ level: 'info', event: 'onboarding.person_name_saved', surface: 'onboarding', fields: facts(name) });
      if (alive.current) { setSaved(name); setValue(name); }
      return true;
    } catch (cause) {
      const code = setupCause(cause);
      if (alive.current) setError(`What to call you ${unanswered(cause) ? 'could not be confirmed as saved' : 'was not saved'}: ${causeWords(code)}.`);
      reporter.current?.report({ level: 'warn', event: 'onboarding.person_name_save_failed', surface: 'onboarding', cause: code,
        fields: { ...facts(name), effect: 'stays on the step; nothing retried on its own' } });
      return false;
    } finally { if (alive.current) setSaving(false); }
  }, [client, saved, value]);

  return { loaded: saved !== null, value, problem: personNameProblem(value), aboutDatabase, saving, error, setValue, read: () => void read(), save };
}
