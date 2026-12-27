import { failure } from './clientTypes';

/** A control press (Stop, Send now) waits this long for the host's reply. Other commands wait without a limit; a
 * control press that is lost on the way must not hang silently, because the person pressed it to take control. */
export const CONTROL_DEADLINE_MS = 4_000;

export interface ControlMiss {
  readonly attempt: number;
  readonly elapsed_ms: number;
  readonly cause: string;
  readonly retrying: boolean;
}

/** Runs one control command with a bounded wait. A missing reply is reported, the command is sent once more, and a
 * second miss fails with plain text (`notReached`) the caller shows. A command that could act twice passes one
 * attempt. Any other failure is the host's own answer and is thrown unchanged. */
export async function runControl<R>(send: (deadlineMs: number) => Promise<R>, notReached: string, onMiss?: (miss: ControlMiss) => void, attempts = 2): Promise<R> {
  const started = Date.now();
  for (let attempt = 1; ; attempt += 1) {
    try { return await send(CONTROL_DEADLINE_MS); }
    catch (error) {
      if ((error as { code?: unknown } | null)?.code !== 'reply-timeout') throw error;
      const retrying = attempt < attempts;
      onMiss?.({ attempt, elapsed_ms: Date.now() - started, cause: 'reply-timeout', retrying });
      if (!retrying) throw { ...failure('control-not-reached', 'gormlin.bridge.v1', null, notReached), delivery: 'uncertain' as const };
    }
  }
}
