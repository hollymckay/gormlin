import { createContext, useContext, useEffect, useState } from 'react';
import type { JobsClient } from '../bridge/jobsClient';
import type { JobOutputPage, JobStatus, JobTarget, JobTerminalResult } from '../bridge/generated/jobs.gen';
import { reasonText } from '../control-plane/reasonText';
import { adminErrorText } from '../admin/adminErrorText';

/** The host's jobs reader. The shell provides it to every transcript it draws. */
export const JobNoticeSource = createContext<Pick<JobsClient, 'jobsStatus' | 'jobsOutput'> | null>(null);

/** The message jobResultInput writes (internal/conversation/job_source_authority.go). Only a
 * message the host declared a job result is read here; null means it is not one this build knows. */
export function jobResultOf(content: string): JobTerminalResult | null {
  try {
    const message = JSON.parse(content) as { readonly schema_version?: string; readonly result?: JobTerminalResult } | null;
    return message?.schema_version === 'gormlin.job.terminal-result.v1' && message.result ? message.result : null;
  } catch { return null; }
}

/** How the command ended, in one sentence. */
export function endingText(result: JobTerminalResult): string {
  const code = result.exit?.root_exit_code;
  if (result.outcome === 'succeeded') return 'It finished without an error.';
  if (result.outcome === 'cancelled') return 'It was cancelled before it finished.';
  if (code !== undefined && code < 0) return 'Something outside Gormlin ended it.'; // a signal: the system gives no exit code
  if (result.outcome === 'failed' && code !== undefined && code !== 0) return `It failed with exit code ${code}.`;
  return `${reasonText(result.reason_code)}.`;
}

// A finished job's record no longer changes, so one read serves every time its row is drawn again.
const LIMIT = 256;
const records = new Map<string, JobStatus>();

export function useJobStatus(target: JobTarget | undefined): { readonly status?: JobStatus; readonly error?: string } {
  const source = useContext(JobNoticeSource);
  const key = target ? `${target.job_id}/${target.job_attempt_id}` : '';
  const [read, setRead] = useState<{ readonly key: string; readonly error?: string }>({ key: '' });
  useEffect(() => {
    if (source === null || target === undefined || records.has(key)) return;
    let live = true;
    source.jobsStatus(target).then((status) => {
      records.set(key, status);
      if (records.size > LIMIT) records.delete(records.keys().next().value!);
      if (live) setRead({ key });
    }, (cause: unknown) => { if (live) setRead({ key, error: adminErrorText(cause, 'The command record could not be read.') }); });
    return () => { live = false; };
  }, [source, key]);
  return { status: records.get(key), error: read.key === key ? read.error : undefined };
}

const TAIL_BYTES = 16 * 1024;
export interface OutputTail { readonly text: string; readonly cut: boolean }

/** The end of the command's output, both streams in the order they were written. */
export async function readOutputTail(source: Pick<JobsClient, 'jobsOutput'>, target: JobTarget, end: number): Promise<OutputTail> {
  const cursor = Math.max(0, end - TAIL_BYTES);
  const page = await source.jobsOutput({ ...target, cursor, max_bytes: TAIL_BYTES });
  const text = outputText(page);
  // The first line of a tail starts somewhere inside a line.
  return { text: cursor > 0 ? text.slice(text.indexOf('\n') + 1) : text, cut: cursor > 0 };
}

function outputText(page: JobOutputPage): string {
  const decoders = { stdout: new TextDecoder(), stderr: new TextDecoder() };
  return page.parts.map((part) => part.gap ? '\n(part of the output was not kept)\n'
    : decoders[part.source ?? 'stdout'].decode(Uint8Array.from(atob(part.data_base64 ?? ''), (char) => char.charCodeAt(0)), { stream: true })).join('');
}