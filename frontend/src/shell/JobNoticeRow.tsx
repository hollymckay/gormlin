import { useContext, useEffect, useMemo, useState } from 'react';
import { adminErrorText } from '../admin/adminErrorText';
import type { JobOutputCoverage, JobTarget } from '../bridge/generated/jobs.gen';
import { StatusIndicator } from '../primitives/status-indicator';
import { stateFor } from '../state-vocab';
import { JOB_STATE, JobNoticeSource, endingText, jobResultOf, readOutputTail, useJobStatus, type OutputTail } from './jobNotice';
import { TranscriptRow } from './TranscriptRow';
import { useTranscriptRowValue } from './TranscriptRowState';
import { elapsedBetween, formatDuration, formatFullDate, spokenDuration } from './transcriptTiming';
import './JobNoticeRow.css';

/** A background command that ended, in the one transcript row: what ran, how it ended and how long it
 * took, with its output behind the row. The message the agent receives is data and is never drawn. */
export function JobNoticeRow({ content, itemID, rowStateKey }: { readonly content: string; readonly itemID: string; readonly rowStateKey: string }) {
  const result = useMemo(() => jobResultOf(content), [content]);
  const { status, error } = useJobStatus(result?.source);
  const [expanded, setExpanded] = useTranscriptRowValue(rowStateKey, 'job.expanded', false);
  const job = status?.job;
  const command = job ? [job.command.command, ...(job.command.args ?? [])].join(' ').trim() : '';
  const endedAt = result?.exit?.observed_at ?? result?.observed_at;
  const took = elapsedBetween(job?.created_at, endedAt);
  const state = stateFor(result ? JOB_STATE[result.outcome] : 'unavailable');
  const word = result ? state.word : 'ended';
  const summary = command.replace(/\s+/g, ' ');
  return <TranscriptRow kind="tool" stateKind={state.kind} name="Background command" summary={summary}
    glyph={<StatusIndicator state={state} showWord={false} />} stateWord={word} stateColor={state.textColorToken}
    duration={formatDuration(took)} contextMenuMessageId={itemID} contextMenuFailed={false}
    contextMenuMarkdown={`Background command ${word}${command ? `: ${command}` : ''}`}
    ariaLabel={['Background command', summary, word, took === undefined ? '' : `took ${spokenDuration(took)}`].filter(Boolean).join(', ')}
    expanded={expanded} onToggle={() => setExpanded((value) => !value)}>
    {result === null ? <p>Its result could not be read.</p> : <>
      <dl className="jobNotice__facts">
        <dt>How it ended</dt><dd>{endingText(result)}</dd>
        {took !== undefined && <><dt>Time taken</dt><dd>{spokenDuration(took)}</dd></>}
        <dt>Ended</dt><dd>{formatFullDate(endedAt)}</dd>
        {job?.cause && <><dt>Cause</dt><dd>{job.cause}</dd></>}
        {job && <><dt>Folder</dt><dd>{job.command.resolved_workdir}</dd></>}
      </dl>
      {error && <p role="status">{error}</p>}
      {command && <><div className="toolCallRow__auditLabel">What ran</div><pre className="toolCallRow__sourceText">{command}</pre></>}
      {status && (status.output ? <JobOutputTail target={result.source} coverage={status.output} /> : <p>Its output is not available.</p>)}
    </>}
  </TranscriptRow>;
}

function JobOutputTail({ target, coverage }: { readonly target: JobTarget; readonly coverage: JobOutputCoverage }) {
  const end = coverage.durable_through;
  const whole = coverage.closed && !coverage.unobserved_tail && coverage.dropped_bytes === 0;
  const source = useContext(JobNoticeSource);
  const [tail, setTail] = useState<OutputTail | null>(null);
  const [error, setError] = useState('');
  useEffect(() => {
    if (source === null || end === 0) return;
    let live = true;
    readOutputTail(source, target, end).then((next) => { if (live) setTail(next); },
      (cause: unknown) => { if (live) setError(adminErrorText(cause, 'The output could not be read.')); });
    return () => { live = false; };
  }, [source, target.job_id, target.job_attempt_id, end]);
  if (end === 0) return <p>{whole ? 'The command wrote no output.' : 'None of its output was kept.'}</p>;
  return <>
    <div className="toolCallRow__auditLabel">{tail?.cut ? 'End of its output (Jobs has the rest)' : 'Its output'}{whole ? '' : ', as far as it was kept'}</div>
    {error ? <p role="status">{error}</p> : <pre className="toolCallRow__sourceText jobNotice__output" tabIndex={0} aria-label="Command output">{tail?.text ?? 'Reading.'}</pre>}
  </>;
}