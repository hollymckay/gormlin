/** Claude Code install consent and direct sign-in launch for onboarding/Admin. */
import { useCallback, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { ClaudeCodeInstallCommandLine, type ClaudeCodeInstallReply, type ClaudeCodeInstallState } from '../bridge/generated/providers.gen';
import { causeTypeOf, refusalPresentation } from '../bridge/refusalCause';
import { transportDropCause } from '../bridge/transportDropCause';
import { stateFor, type PresentationState } from '../state-vocab';

/** Only installation needs a consent panel. Sign-in is a direct operator action. */
export type SetupPanel = 'none' | 'install';

export interface SetupProgress {
  readonly state: PresentationState;
  readonly line: string;
  readonly cause?: string;
}

const INSTALL_LINE: Readonly<Record<ClaudeCodeInstallState, string>> = {
  starting: 'Starting the install', running: 'Installing Claude Code',
  done: 'Claude Code installed', failed: 'The install did not finish',
};
const INSTALL_STATE: Readonly<Record<ClaudeCodeInstallState, PresentationState>> = {
  starting: stateFor('pending'), running: stateFor('running'),
  done: stateFor('completed'), failed: stateFor('failed'),
};

function refusalWord(reason: unknown): string {
  const classified = refusalPresentation(causeTypeOf(reason));
  if (classified) return classified.word;
  const code = reason && typeof reason === 'object' && 'code' in reason && typeof reason.code === 'string' ? reason.code : '';
  return code === 'no-host' ? 'Host unavailable' : code || 'Not observed';
}

/** Neither command is sent twice, so after a dropped connection the outcome is what a new check of the machine finds. */
const outcomeUnknown = (what: string): SetupProgress =>
  ({ state: stateFor('pending'), line: `The connection to Gormlin was lost while ${what}. It may have gone on: check again.` });

const installProgress = (record: ClaudeCodeInstallReply): SetupProgress => {
  if (!record.claude_found && (record.state === 'done' || (record.state === 'failed' && record.npm_path && record.exit_code === 0))) {
    return { state: stateFor('failed'), line: 'The install command finished, but Claude Code was not found. Check your PATH, then check again.', cause: 'Executable not observed' };
  }
  return {
    state: INSTALL_STATE[record.state], line: INSTALL_LINE[record.state],
    ...(!record.cause_type ? {} : { cause: refusalPresentation(record.cause_type)?.word ?? record.cause_type }),
  };
};

export interface ClaudeCodeSetup {
  readonly panel: SetupPanel;
  /** The fixed install command, empty outside its consent panel. */
  readonly commandLine: string;
  readonly busy: boolean;
  readonly progress: SetupProgress | null;
  readonly openInstall: () => void;
  readonly launchSignIn: () => Promise<void>;
  readonly close: () => void;
  readonly run: () => Promise<boolean>;
}

export function useClaudeCodeSetup(client: HostClient): ClaudeCodeSetup {
  const [panel, setPanel] = useState<SetupPanel>('none');
  const [commandLine, setCommandLine] = useState('');
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState<SetupProgress | null>(null);
  const running = useRef(false);

  const close = useCallback(() => {
    if (running.current) return;
    setPanel('none'); setCommandLine(''); setProgress(null);
  }, []);

  const openInstall = useCallback(() => {
    if (running.current) return;
    setPanel('install'); setCommandLine(ClaudeCodeInstallCommandLine); setProgress(null);
  }, []);

  const launchSignIn = useCallback(async () => {
    if (running.current) return;
    running.current = true; setBusy(true);
    setProgress({ state: stateFor('running'), line: 'Opening the sign-in window' });
    try {
      const reply = await client.launchClaudeCodeSignIn({ command_id: crypto.randomUUID() });
      setProgress(reply.state === 'launched'
        ? { state: stateFor('running'), line: 'Sign-in window opened — finish there, then check again' }
        : { state: stateFor('failed'), line: 'The sign-in did not launch',
          ...(!reply.cause_type ? {} : { cause: refusalPresentation(reply.cause_type)?.word ?? reply.cause_type }) });
    } catch (reason) {
      setProgress(transportDropCause(reason) !== null ? outcomeUnknown('the sign-in window opened')
        : { state: stateFor('failed'), line: 'The sign-in did not launch', cause: refusalWord(reason) });
    } finally { running.current = false; setBusy(false); }
  }, [client]);

  const run = useCallback(async (): Promise<boolean> => {
    if (running.current || panel !== 'install' || commandLine === '') return false;
    running.current = true; setBusy(true);
    const command_id = crypto.randomUUID();
    try {
      setProgress({ state: stateFor('pending'), line: INSTALL_LINE.starting });
      const reply = await client.installClaudeCode({ command_id, consented_command_line: commandLine },
        (record) => setProgress(installProgress(record)));
      setProgress(installProgress(reply));
      return reply.state === 'done' && reply.claude_found;
    } catch (reason) {
      setProgress(transportDropCause(reason) !== null ? outcomeUnknown('Claude Code was being installed')
        : { state: stateFor('failed'), line: 'The install did not start', cause: refusalWord(reason) });
      return false;
    } finally { running.current = false; setBusy(false); }
  }, [client, commandLine, panel]);

  return { panel, commandLine, busy, progress, openInstall, launchSignIn, close, run };
}
