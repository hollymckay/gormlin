import { createContext, useContext, useEffect, useState } from 'react';
import type { JobsClient } from '../bridge/jobsClient';
import type { JobOutcome, JobStatus, JobTarget, JobTerminalResult } from '../bridge/generated/jobs.gen';
import { adminErrorText } from '../admin/adminErrorText';

/** The host's jobs reader. The shell provides it to every transcript it draws. */
export const JobNoticeSource = createContext<Pick<JobsClient, 'jobsStatus' | 'jobsOutput'> | null>(null);

/** Each way a command can end, by the state the row shows for it. */
export const JOB_STATE = { succeeded: 'completed', failed: 'failed', cancelled: 'cancelled', interrupted: 'interrupted' } as const satisfies Record<JobOutcome, string>;

/** The message jobResultInput writes (internal/conversation/job_source_authority.go). Only a message the
 * host declared a job result is read here; null means this build cannot tell what it says. */
export function jobResultOf(content: string): JobTerminalResult | null {
  try {
    const message = JSON.parse(content) as { readonly schema_version?: string; readonly result?: Partial<JobTerminalResult> } | null;
    const result = message?.schema_version === 'gormlin.job.terminal-result.v1' ? message.result : undefined;
    return result?.outcome !== undefined && Object.keys(JOB_STATE).includes(result.outcome) && typeof result.source?.job_id === 'string' ? result as JobTerminalResult : null;
  } catch { return null; }
}

/** How the command ended, in one sentence. */
export function endingText(result: JobTerminalResult): string {
  const code = result.exit?.root_exit_code;
  if (result.outcome === 'succeeded') return 'It finished without an error.';
  if (result.outcome === 'cancelled') return 'It was cancelled before it finished.';
  if (result.outcome === 'interrupted') return 'It was interrupted before it finished, for example because Gormlin was closed.';
  if (code === undefined) return 'It failed, and it left no exit code.';
  return code < 0 ? 'The system or another program ended it.' : `It failed with exit code ${code}.`; // a signal leaves -1
}

// A finished job's record no longer changes, so one read serves every row that shows it, also while that read is
// still under way. A failed read is not kept: the host may only have been out of reach.
const LIMIT = 256;
interface Reading { readonly answer: Promise<JobStatus>; status?: JobStatus }
const readings = new Map<string, Reading>();

function read(source: Pick<JobsClient, 'jobsStatus'>, key: string, target: JobTarget): Reading {
  const known = readings.get(key);
  if (known) return known;
  const reading: Reading = { answer: source.jobsStatus(target) };
  readings.set(key, reading);
  if (readings.size > LIMIT) readings.delete(readings.keys().next().value!);
  reading.answer.then((status) => { reading.status = status; }, () => { if (readings.get(key) === reading) readings.delete(key); });
  return reading;
}

export function useJobStatus(target: JobTarget | undefined): { readonly status?: JobStatus; readonly error?: string } {
  const source = useContext(JobNoticeSource);
  const key = target ? `${target.job_id}/${target.job_attempt_id}` : '';
  const [answer, setAnswer] = useState<{ readonly key: string; readonly status?: JobStatus; readonly error?: string }>({ key: '' });
  useEffect(() => {
    if (source === null || target === undefined) return;
    let live = true;
    read(source, key, target).answer.then((status) => { if (live) setAnswer({ key, status }); },
      (cause: unknown) => { if (live) setAnswer({ key, error: adminErrorText(cause, 'The command record could not be read.') }); });
    return () => { live = false; };
  }, [source, key]);
  return answer.key === key ? answer : { status: readings.get(key)?.status };
}

const TAIL_BYTES = 16 * 1024;
export interface OutputTail { readonly text: string; readonly cut: boolean }

/** The end of the command's output, both streams in the order they were written. */
export async function readOutputTail(source: Pick<JobsClient, 'jobsOutput'>, target: JobTarget, end: number): Promise<OutputTail> {
  const cut = end > TAIL_BYTES;
  let cursor = cut ? end - TAIL_BYTES - 1 : 0; // one byte early, to see whether the tail starts on a new line
  let decoders = { stdout: new TextDecoder(), stderr: new TextDecoder() };
  let text = '';
  while (cursor < end) { // a page also ends after 128 parts, long before its bytes when a command writes in small pieces
    const page = await source.jobsOutput({ ...target, cursor, max_bytes: end - cursor });
    for (const part of page.parts) {
      if (part.gap) {
        text += '\n(part of the output was not kept)\n';
        decoders = { stdout: new TextDecoder(), stderr: new TextDecoder() };
      } else text += decoders[part.source ?? 'stdout'].decode(Uint8Array.from(atob(part.data_base64 ?? ''), (char) => char.charCodeAt(0)), { stream: true });
    }
    if (page.next_cursor <= cursor) break;
    cursor = page.next_cursor;
  }
  return { text: cut ? text.slice(text.indexOf('\n') + 1) : text, cut };
}